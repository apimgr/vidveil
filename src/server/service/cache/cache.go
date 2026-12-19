// SPDX-License-Identifier: MIT
// AI.md PART 9: Caching (see also PART 12 for full configuration)
package cache

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/common/connectionurl"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/metric"
	"github.com/redis/go-redis/v9"
)

// CacheType represents the type of cache backend
type CacheType string

var debugCacheLogging atomic.Bool

// SetDebugLogging controls operator-only cache diagnostics.
func SetDebugLogging(enabled bool) {
	debugCacheLogging.Store(enabled)
}

func logCacheOperation(operation, key string, hit bool, started time.Time) {
	if !debugCacheLogging.Load() {
		return
	}
	slog.Debug("cache",
		"operation", operation,
		"key", logging.SanitizeLogFields(map[string]interface{}{"key": key})["key"],
		"hit", hit,
		"duration_us", time.Since(started).Microseconds(),
	)
}

const (
	CacheTypeMemory CacheType = "memory"
	CacheTypeValkey CacheType = "valkey"
	CacheTypeRedis  CacheType = "redis"
)

// SearchResultCache defines the interface for a distributed search result cache
type SearchResultCache interface {
	Get(key string) (*model.SearchResponse, bool)
	Set(key string, response *model.SearchResponse)
	Delete(key string)
	Clear()
	Size() int
	Stats() map[string]interface{}
	Close() error
	// Check reports whether the configured cache backend is reachable.
	Check(context.Context) error
}

// CacheConfig holds cache configuration
type CacheConfig struct {
	Type    CacheType     `yaml:"type"`
	TTL     time.Duration `yaml:"ttl"`
	Timeout time.Duration `yaml:"timeout"`
	MaxSize int           `yaml:"max_size"`
	// URL takes precedence over Addr when set (redis:// or valkey://)
	URL string `yaml:"url"`
	// Valkey/Redis connection settings
	Addr     string `yaml:"addr"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`
	Prefix   string `yaml:"prefix"`
	// TLS settings per AI.md PART 12
	TLS           bool `yaml:"tls"`
	TLSSkipVerify bool `yaml:"tls_skip_verify"`
	TLSCA         string
	TLSCert       string
	TLSKey        string
	// Connection pool per AI.md PART 12
	PoolSize int `yaml:"pool_size"`
	MinIdle  int `yaml:"min_idle"`
}

// NewSearchResultCache creates a new cache based on configuration
func NewSearchResultCache(cfg CacheConfig) (SearchResultCache, error) {
	ttl := cfg.TTL
	if ttl == 0 {
		// Unnamed project cache entries use cache.ttl's 1h default.
		ttl = time.Hour
	}

	switch cfg.Type {
	case CacheTypeValkey, CacheTypeRedis:
		return NewValkeyCache(cfg, ttl)
	default:
		return NewSearchCache(ttl, cfg.MaxSize), nil
	}
}

// SearchCache provides in-memory caching for search results
type SearchCache struct {
	entries map[string]*cacheEntry
	mu      sync.RWMutex
	ttl     time.Duration
	maxSize int
	bytes   int64
	ctx     context.Context
	cancel  context.CancelFunc
}

type cacheEntry struct {
	response  *model.SearchResponse
	createdAt time.Time
	bytes     int64
}

// NewSearchCache creates a new search cache
func NewSearchCache(ttl time.Duration, maxSize int) *SearchCache {
	if ttl == 0 {
		ttl = time.Hour
	}
	if maxSize == 0 {
		maxSize = 1000
	}

	ctx, cancel := context.WithCancel(context.Background())
	c := &SearchCache{
		entries: make(map[string]*cacheEntry),
		ttl:     ttl,
		maxSize: maxSize,
		ctx:     ctx,
		cancel:  cancel,
	}

	// Start cleanup goroutine
	go c.cleanup()

	return c
}

// Close stops the cache cleanup goroutine
func (c *SearchCache) Close() error {
	c.cancel()
	return nil
}

// Check reports an in-process cache as healthy.
func (c *SearchCache) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	want := &model.SearchResponse{Ok: true, Message: "healthz:probe"}
	c.Set("healthz:probe", want)
	got, ok := c.Get("healthz:probe")
	c.Delete("healthz:probe")
	if !ok || got == nil || got.Ok != want.Ok || got.Message != want.Message {
		return fmt.Errorf("in-process cache probe value mismatch")
	}
	return ctx.Err()
}

// Get retrieves a cached search response
func (c *SearchCache) Get(key string) (*model.SearchResponse, bool) {
	started := time.Now()
	c.mu.RLock()
	defer c.mu.RUnlock()

	entry, ok := c.entries[key]
	if !ok {
		metric.CacheMissesTotal.WithLabelValues("search").Inc()
		logCacheOperation("get", key, false, started)
		return nil, false
	}

	// Check if expired
	if time.Since(entry.createdAt) > c.ttl {
		metric.CacheMissesTotal.WithLabelValues("search").Inc()
		logCacheOperation("get", key, false, started)
		return nil, false
	}

	metric.CacheHitsTotal.WithLabelValues("search").Inc()
	logCacheOperation("get", key, true, started)
	return entry.response, true
}

// Set stores a search response in cache
func (c *SearchCache) Set(key string, response *model.SearchResponse) {
	started := time.Now()
	encoded, err := json.Marshal(response)
	var entryBytes int64
	if err == nil {
		entryBytes = int64(len(encoded))
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	// Evict oldest entries if at capacity
	if len(c.entries) >= c.maxSize {
		c.evictOldest()
	}

	if prior, exists := c.entries[key]; exists {
		c.bytes -= prior.bytes
	}
	c.entries[key] = &cacheEntry{
		response:  response,
		createdAt: time.Now(),
		bytes:     entryBytes,
	}
	c.bytes += entryBytes
	metric.CacheSize.WithLabelValues("search").Set(float64(len(c.entries)))
	metric.CacheBytes.WithLabelValues("search").Set(float64(c.bytes))
	logCacheOperation("set", key, false, started)
}

// Delete removes a specific key from cache
func (c *SearchCache) Delete(key string) {
	started := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, exists := c.entries[key]; exists {
		c.bytes -= entry.bytes
	}
	delete(c.entries, key)
	metric.CacheSize.WithLabelValues("search").Set(float64(len(c.entries)))
	metric.CacheBytes.WithLabelValues("search").Set(float64(c.bytes))
	logCacheOperation("delete", key, false, started)
}

// Clear removes all entries from cache
func (c *SearchCache) Clear() {
	started := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]*cacheEntry)
	c.bytes = 0
	metric.CacheSize.WithLabelValues("search").Set(0)
	metric.CacheBytes.WithLabelValues("search").Set(0)
	logCacheOperation("clear", "", false, started)
}

// Size returns the current number of cached entries
func (c *SearchCache) Size() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}

// Stats returns cache statistics
func (c *SearchCache) Stats() map[string]interface{} {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return map[string]interface{}{
		"size":     len(c.entries),
		"max_size": c.maxSize,
		"ttl_sec":  c.ttl.Seconds(),
	}
}

// evictOldest removes the oldest 10% of entries
func (c *SearchCache) evictOldest() {
	// Find oldest entries
	type keyTime struct {
		key string
		t   time.Time
	}

	var items []keyTime
	for k, v := range c.entries {
		items = append(items, keyTime{k, v.createdAt})
	}

	// Sort by time (oldest first)
	for i := 0; i < len(items)-1; i++ {
		for j := i + 1; j < len(items); j++ {
			if items[j].t.Before(items[i].t) {
				items[i], items[j] = items[j], items[i]
			}
		}
	}

	// Remove oldest 10%
	toRemove := len(items) / 10
	if toRemove < 1 {
		toRemove = 1
	}

	for i := 0; i < toRemove && i < len(items); i++ {
		if entry := c.entries[items[i].key]; entry != nil {
			c.bytes -= entry.bytes
			delete(c.entries, items[i].key)
		}
		logCacheOperation("evict", items[i].key, false, time.Now())
		metric.CacheEvictions.WithLabelValues("search").Inc()
	}
}

// cleanup periodically removes expired entries
func (c *SearchCache) cleanup() {
	ticker := time.NewTicker(c.ttl / 2)
	defer ticker.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			c.mu.Lock()
			now := time.Now()
			for key, entry := range c.entries {
				if now.Sub(entry.createdAt) > c.ttl {
					c.bytes -= entry.bytes
					delete(c.entries, key)
					logCacheOperation("evict", key, false, now)
				}
			}
			metric.CacheSize.WithLabelValues("search").Set(float64(len(c.entries)))
			metric.CacheBytes.WithLabelValues("search").Set(float64(c.bytes))
			c.mu.Unlock()
		}
	}
}

// CacheKey generates a cache key for a search query.
// Per AI.md PART 9 key naming: hierarchical colon-separated segments,
// lowercase (e.g. "search:{query}:{page}:{engines}").
func CacheKey(query string, page int, engines []string) string {
	key := "search:" + strings.ToLower(query) + ":" + strconv.Itoa(page)
	if len(engines) > 0 {
		for _, e := range engines {
			key += ":" + strings.ToLower(e)
		}
	}
	return key
}

// ValkeyCache provides distributed caching using Valkey/Redis
type ValkeyCache struct {
	client *redis.Client
	prefix string
	ttl    time.Duration
	mu     sync.RWMutex
	closed bool
}

// NewValkeyCache creates a new Valkey/Redis cache using go-redis, honoring the
// AI.md PART 12 connection settings (auth, TLS, pool sizing).
func NewValkeyCache(cfg CacheConfig, ttl time.Duration) (*ValkeyCache, error) {
	prefix := cfg.Prefix
	if prefix == "" {
		prefix = "vidveil:"
	}

	opts, err := valkeyConnectionOptions(cfg)
	if err != nil {
		return nil, err
	}
	applyClientSettings(opts, cfg)
	tlsConfig, err := valkeyTLSConfig(cfg, opts.TLSConfig)
	if err != nil {
		return nil, err
	}
	if tlsConfig != nil {
		opts.TLSConfig = tlsConfig
	}
	client, err := connectValkeyClient(opts, cfg.Timeout)
	if err != nil {
		return nil, fmt.Errorf("valkey/redis connection failed: %w", err)
	}

	return &ValkeyCache{
		client: client,
		prefix: prefix,
		ttl:    ttl,
	}, nil
}

func valkeyTLSConfig(cfg CacheConfig, existing *tls.Config) (*tls.Config, error) {
	if !cfg.TLS && cfg.TLSCA == "" && cfg.TLSCert == "" && cfg.TLSKey == "" {
		return existing, nil
	}
	tlsConfig := &tls.Config{InsecureSkipVerify: cfg.TLSSkipVerify}
	if existing != nil {
		tlsConfig = existing.Clone()
		tlsConfig.InsecureSkipVerify = cfg.TLSSkipVerify
	}
	if cfg.TLSCA != "" {
		pool, err := cacheCertificatePool(cfg.TLSCA)
		if err != nil {
			return nil, err
		}
		tlsConfig.RootCAs = pool
		tlsConfig.InsecureSkipVerify = false
	}
	if err := addValkeyClientCertificate(tlsConfig, cfg.TLSCert, cfg.TLSKey); err != nil {
		return nil, err
	}
	return tlsConfig, nil
}

func cacheCertificatePool(path string) (*x509.CertPool, error) {
	caPEM, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read cache TLS CA file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("cache TLS CA file contains no certificates")
	}
	return pool, nil
}

func addValkeyClientCertificate(tlsConfig *tls.Config, certificatePath, keyPath string) error {
	if (certificatePath == "") != (keyPath == "") {
		return fmt.Errorf("cache TLS client certificate and key must be configured together")
	}
	if certificatePath == "" {
		return nil
	}
	certificate, err := tls.LoadX509KeyPair(certificatePath, keyPath)
	if err != nil {
		return fmt.Errorf("load cache TLS client certificate: %w", err)
	}
	tlsConfig.Certificates = append(tlsConfig.Certificates, certificate)
	return nil
}

func connectValkeyClient(opts *redis.Options, timeout time.Duration) (*redis.Client, error) {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	client := redis.NewClient(opts)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, err
	}
	return client, nil
}

func applyClientSettings(opts *redis.Options, cfg CacheConfig) {
	if cfg.PoolSize > 0 {
		opts.PoolSize = cfg.PoolSize
	}
	if cfg.MinIdle > 0 {
		opts.MinIdleConns = cfg.MinIdle
	}
	if cfg.Timeout > 0 {
		opts.DialTimeout = cfg.Timeout
		opts.ReadTimeout = cfg.Timeout
		opts.WriteTimeout = cfg.Timeout
	}
}

func valkeyConnectionOptions(cfg CacheConfig) (*redis.Options, error) {
	// Per AI.md PART 12: url takes precedence over host/port when set.
	if cfg.URL != "" {
		return valkeyURLOptions(cfg.URL)
	}
	return valkeyHostOptions(cfg)
}

func valkeyURLOptions(rawURL string) (*redis.Options, error) {
	if strings.HasPrefix(strings.ToLower(rawURL), "unix://") {
		return valkeyUnixSocketURLOptions(rawURL)
	}
	return valkeyNetworkURLOptions(rawURL)
}

func valkeyUnixSocketURLOptions(rawURL string) (*redis.Options, error) {
	parsed, err := url.Parse(connectionurl.NormalizeUserInfo(rawURL))
	if err != nil || parsed.Path == "" || !filepath.IsAbs(parsed.Path) {
		return nil, fmt.Errorf("valkey/redis unix socket URL must contain an absolute socket path")
	}
	options := &redis.Options{Network: "unix", Addr: parsed.Path}
	if parsed.User != nil {
		options.Username = parsed.User.Username()
		options.Password, _ = parsed.User.Password()
	}
	for key := range parsed.Query() {
		if key != "db" {
			return nil, fmt.Errorf("unsupported valkey/redis unix socket URL option")
		}
	}
	if rawDB := parsed.Query().Get("db"); rawDB != "" {
		db, parseErr := strconv.Atoi(rawDB)
		if parseErr != nil || db < 0 {
			return nil, fmt.Errorf("valkey/redis unix socket URL database index is invalid")
		}
		options.DB = db
	}
	return options, nil
}

func valkeyNetworkURLOptions(rawURL string) (*redis.Options, error) {
	connection, err := url.Parse(connectionurl.NormalizeUserInfo(rawURL))
	if err != nil {
		return nil, fmt.Errorf("valkey/redis url parse failed")
	}
	switch strings.ToLower(connection.Scheme) {
	case "valkey", "redis":
		connection.Scheme = "redis"
	case "valkeys", "rediss":
		connection.Scheme = "rediss"
	default:
		return nil, fmt.Errorf("valkey/redis URL scheme is invalid")
	}
	query := connection.Query()
	tlsMode := strings.ToLower(query.Get("tls"))
	skipVerify := query.Get("tls_skip_verify")
	query.Del("tls")
	query.Del("tls_skip_verify")
	connection.RawQuery = query.Encode()
	options, err := redis.ParseURL(connection.String())
	if err != nil {
		return nil, fmt.Errorf("valkey/redis url parse failed")
	}
	if err := applyValkeyURLTLSOptions(options, connection, tlsMode, skipVerify); err != nil {
		return nil, err
	}
	return options, nil
}

func applyValkeyURLTLSOptions(options *redis.Options, connection *url.URL, tlsMode, skipVerify string) error {
	if tlsMode != "" {
		tlsEnabled, err := config.ParseBool(tlsMode, false)
		if err != nil {
			return fmt.Errorf("valkey/redis URL TLS option is invalid")
		}
		if tlsEnabled {
			options.TLSConfig = &tls.Config{ServerName: connection.Hostname(), MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}
		} else {
			options.TLSConfig = nil
		}
	}
	if skipVerify == "" {
		return nil
	}
	if options.TLSConfig == nil {
		return fmt.Errorf("valkey/redis tls_skip_verify requires TLS to be enabled")
	}
	parsedSkipVerify, err := config.ParseBool(skipVerify, false)
	if err != nil {
		return fmt.Errorf("valkey/redis URL TLS verification option is invalid")
	}
	options.TLSConfig.InsecureSkipVerify = parsedSkipVerify
	return nil
}

func valkeyHostOptions(cfg CacheConfig) (*redis.Options, error) {
	addr := cfg.Addr
	if strings.HasPrefix(strings.ToLower(addr), "unix://") {
		parsed, err := url.Parse(addr)
		if err != nil || parsed.Path == "" || !filepath.IsAbs(parsed.Path) || parsed.RawQuery != "" {
			return nil, fmt.Errorf("valkey/redis unix socket host must contain an absolute socket path without a query")
		}
		return &redis.Options{Network: "unix", Addr: parsed.Path, Username: cfg.Username, Password: cfg.Password, DB: cfg.DB}, nil
	}
	if addr == "" {
		addr = "localhost:6379"
	}
	return &redis.Options{Addr: addr, Username: cfg.Username, Password: cfg.Password, DB: cfg.DB}, nil
}

// Get retrieves a cached search response from Valkey/Redis
func (v *ValkeyCache) Get(key string) (*model.SearchResponse, bool) {
	started := time.Now()
	v.mu.RLock()
	closed := v.closed
	v.mu.RUnlock()
	if closed {
		metric.CacheMissesTotal.WithLabelValues("search").Inc()
		logCacheOperation("get", key, false, started)
		return nil, false
	}

	ctx := context.Background()
	data, err := v.client.Get(ctx, v.prefix+key).Bytes()
	if err != nil {
		metric.CacheMissesTotal.WithLabelValues("search").Inc()
		logCacheOperation("get", key, false, started)
		return nil, false
	}

	var response model.SearchResponse
	if err := json.Unmarshal(data, &response); err != nil {
		metric.CacheMissesTotal.WithLabelValues("search").Inc()
		logCacheOperation("get", key, false, started)
		return nil, false
	}
	metric.CacheHitsTotal.WithLabelValues("search").Inc()
	logCacheOperation("get", key, true, started)
	return &response, true
}

// Set stores a search response in Valkey/Redis
func (v *ValkeyCache) Set(key string, response *model.SearchResponse) {
	started := time.Now()
	v.mu.RLock()
	closed := v.closed
	v.mu.RUnlock()
	if closed {
		return
	}

	data, err := json.Marshal(response)
	if err != nil {
		return
	}

	ctx := context.Background()
	v.client.Set(ctx, v.prefix+key, data, v.ttl)
	logCacheOperation("set", key, false, started)
}

// Delete removes a specific key from Valkey/Redis
func (v *ValkeyCache) Delete(key string) {
	started := time.Now()
	v.mu.RLock()
	closed := v.closed
	v.mu.RUnlock()
	if closed {
		return
	}

	ctx := context.Background()
	v.client.Del(ctx, v.prefix+key)
	logCacheOperation("delete", key, false, started)
}

// Clear removes all entries with our prefix from Valkey/Redis
func (v *ValkeyCache) Clear() {
	started := time.Now()
	v.mu.RLock()
	closed := v.closed
	v.mu.RUnlock()
	if closed {
		return
	}

	ctx := context.Background()
	var cursor uint64
	for {
		keys, nextCursor, err := v.client.Scan(ctx, cursor, v.prefix+"*", 100).Result()
		if err != nil {
			break
		}
		if len(keys) > 0 {
			v.client.Del(ctx, keys...)
		}
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}
	logCacheOperation("clear", "", false, started)
}

// Size returns the approximate number of cached entries
func (v *ValkeyCache) Size() int {
	v.mu.RLock()
	closed := v.closed
	v.mu.RUnlock()
	if closed {
		return 0
	}

	ctx := context.Background()
	var count int
	var cursor uint64
	for {
		keys, nextCursor, err := v.client.Scan(ctx, cursor, v.prefix+"*", 100).Result()
		if err != nil {
			break
		}
		count += len(keys)
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}
	return count
}

// Stats returns cache statistics
func (v *ValkeyCache) Stats() map[string]interface{} {
	v.mu.RLock()
	defer v.mu.RUnlock()

	stats := map[string]interface{}{
		"type":    "valkey",
		"prefix":  v.prefix,
		"ttl_sec": v.ttl.Seconds(),
		"closed":  v.closed,
	}

	if !v.closed {
		ctx := context.Background()
		if info, err := v.client.Info(ctx, "memory", "stats").Result(); err == nil {
			stats["info"] = info
		}
		if opts := v.client.Options(); opts != nil {
			stats["addr"] = opts.Addr
			stats["db"] = opts.DB
		}
	}

	return stats
}

// Close closes the Valkey/Redis connection
func (v *ValkeyCache) Close() error {
	v.mu.Lock()
	v.closed = true
	v.mu.Unlock()
	return v.client.Close()
}

// Check verifies external cache reachability for health reporting.
func (v *ValkeyCache) Check(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	key := v.prefix + "healthz:probe"
	value := `{"ok":true,"message":"healthz:probe"}`
	if err := v.client.Set(ctx, key, value, time.Second).Err(); err != nil {
		return err
	}
	defer v.client.Del(context.Background(), key)
	got, err := v.client.Get(ctx, key).Result()
	if err != nil {
		return err
	}
	if got != value {
		return fmt.Errorf("configured cache probe value mismatch")
	}
	return v.client.Del(ctx, key).Err()
}

// Compile-time interface check
var _ SearchResultCache = (*SearchCache)(nil)
var _ SearchResultCache = (*ValkeyCache)(nil)

// WarmCacheData holds pre-computed data for cache warming per AI.md PART 9
type WarmCacheData struct {
	// BlocklistSummary contains per-source counts and freshness, never rules.
	BlocklistSummary map[string]any
	// GeoIPInfo contains database metadata, never database contents.
	GeoIPInfo map[string]any
}

// WarmableCache extends SearchResultCache with warming capability
type WarmableCache interface {
	SearchResultCache
	// Warm pre-populates cache with frequently accessed data
	Warm(ctx context.Context, data WarmCacheData) error
}

type warmCacheEntry struct {
	key   string
	value []byte
	ttl   time.Duration
}

func marshalWarmCacheData(data WarmCacheData) ([]warmCacheEntry, error) {
	entries := make([]warmCacheEntry, 0, 2)
	if len(data.BlocklistSummary) > 0 {
		value, err := json.Marshal(data.BlocklistSummary)
		if err != nil {
			return nil, fmt.Errorf("encode blocklist cache summary: %w", err)
		}
		entries = append(entries, warmCacheEntry{key: "security:blocklist", value: value, ttl: time.Hour})
	}
	if len(data.GeoIPInfo) > 0 {
		value, err := json.Marshal(data.GeoIPInfo)
		if err != nil {
			return nil, fmt.Errorf("encode GeoIP cache metadata: %w", err)
		}
		entries = append(entries, warmCacheEntry{key: "geoip:info", value: value, ttl: 7 * 24 * time.Hour})
	}
	return entries, nil
}

// Warm pre-populates the in-memory cache with startup data per AI.md PART 9
// This reduces cold-start latency for frequently accessed data
func (c *SearchCache) Warm(ctx context.Context, data WarmCacheData) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Cache is for search results only — warming is a no-op for SearchCache
	// GeoIP, blocklist, and config are handled by their respective services
	// This method exists for interface compliance and future extensibility
	return nil
}

// Warm pre-populates the Valkey/Redis cache with startup data per AI.md PART 9
func (v *ValkeyCache) Warm(ctx context.Context, data WarmCacheData) error {
	v.mu.RLock()
	if v.closed {
		v.mu.RUnlock()
		return nil
	}
	v.mu.RUnlock()

	entries, err := marshalWarmCacheData(data)
	if err != nil {
		return err
	}
	pipe := v.client.Pipeline()
	for _, entry := range entries {
		pipe.Set(ctx, v.prefix+entry.key, entry.value, entry.ttl)
	}

	// Execute pipeline
	_, err = pipe.Exec(ctx)
	return err
}
