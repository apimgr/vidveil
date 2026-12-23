// SPDX-License-Identifier: MIT
package engine

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/mode"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/retry"
	"github.com/apimgr/vidveil/src/server/service/sourcehealth"
	"github.com/apimgr/vidveil/src/server/service/utl"
)

// Feature represents optional engine capabilities
type Feature int

const (
	FeaturePagination Feature = iota
	FeatureSorting
	FeatureFiltering
	FeatureThumbnailPreview
)

// Capabilities describes what data an engine can provide
// Per IDEA.md Engine Capability Declaration
type Capabilities struct {
	// Can provide PreviewURL
	HasPreview bool `json:"has_preview"`
	// Can provide DownloadURL
	HasDownload bool `json:"has_download"`
	// Can provide duration
	HasDuration bool `json:"has_duration"`
	// Can provide view count
	HasViews bool `json:"has_views"`
	// Can provide rating
	HasRating bool `json:"has_rating"`
	// Can provide quality badge
	HasQuality bool `json:"has_quality"`
	// Can provide upload date
	HasUploadDate bool `json:"has_upload_date"`
	// e.g., "data-preview", "data-mediabook", "api"
	PreviewSource string `json:"preview_source"`
	// "api", "html", "json_extraction"
	APIType string `json:"api_type"`
}

// TorClientProvider provides HTTP clients that can route through Tor
// Per PART 31: Used when UseNetwork is enabled to anonymize engine queries
type TorClientProvider interface {
	// GetHTTPClient returns an HTTP client, optionally routed through Tor
	// useTor: true = route through Tor, false = direct connection
	GetHTTPClient(useTor bool) *http.Client
	// OutboundEnabled returns true if Tor outbound is available
	OutboundEnabled() bool
	// UseNetworkEnabled returns true if Tor network routing is configured server-wide
	UseNetworkEnabled() bool
}

// Context keys used while rendering engine results.
type contextKey string

const (
	// ShowAIContextKey carries whether the visitor explicitly opted into AI-generated content.
	ShowAIContextKey contextKey = "show_ai_content"
)

func WithShowAIContent(ctx context.Context, show bool) context.Context {
	return context.WithValue(ctx, ShowAIContextKey, show)
}

func ShowAIContentFromContext(ctx context.Context) bool {
	show, _ := ctx.Value(ShowAIContextKey).(bool)
	return show
}

// SearchEngine interface defines what a search engine must implement
type SearchEngine interface {
	Name() string
	DisplayName() string
	Search(ctx context.Context, query string, page int) ([]model.VideoResult, error)
	IsAvailable() bool
	SupportsFeature(feature Feature) bool
	Tier() int
	Capabilities() Capabilities
}

// ConfigurableSearchEngine interface for engines that support configuration
type ConfigurableSearchEngine interface {
	SearchEngine
	SetEnabled(enabled bool)
}

// HealthTracker interface for engines that expose runtime health stats
type HealthTracker interface {
	GetStats() model.EngineHealthStats
}

// CircuitResetter is implemented by engines that support circuit breaker reset.
type CircuitResetter interface {
	ResetCircuitBreaker()
}

// TorConfigurableEngine interface for engines that support Tor outbound
// Per PART 31: Engines implementing this can route queries through Tor
type TorConfigurableEngine interface {
	SetTorProvider(provider TorClientProvider)
}

// BaseEngine provides common functionality for all engines
// Per PART 31: Supports Tor outbound network for anonymized queries
type BaseEngine struct {
	name          string
	displayName   string
	baseURL       string
	tier          int
	enabled       bool
	enabledMu     sync.RWMutex
	timeout       time.Duration
	useSpoofedTLS bool
	appConfig     *config.AppConfig
	httpClient    *http.Client
	spoofedClient *http.Client
	// Per PART 31: Provides Tor-routed HTTP clients
	torProvider    TorClientProvider
	circuitBreaker *retry.CircuitBreaker
	retryConfig    *retry.RetryConfig
	capabilities   Capabilities

	// Runtime health stats (protected by statsMu)
	statsMu        sync.Mutex
	totalSuccesses uint64
	totalFailures  uint64
	lastSuccessAt  time.Time
	sourceGone     bool
	// Rolling average latency in ms (exponential moving average, alpha=0.2)
	avgLatencyMs float64
	// rateLimitedUntil tracks when this engine may be queried again after a 429
	rateLimitedUntil time.Time

	// Per-engine outbound throttle: enforce a minimum interval between requests
	// to avoid triggering engine-side rate limits.
	throttleMu         sync.Mutex
	lastRequestAt      time.Time
	minRequestInterval time.Duration
}

// NewBaseEngine creates a new base engine
func NewBaseEngine(name, displayName, baseURL string, tier int, appConfig *config.AppConfig) *BaseEngine {
	timeoutSecs := configuredEngineTimeout(name, appConfig)
	timeout := time.Duration(timeoutSecs) * time.Second

	return &BaseEngine{
		name:               name,
		displayName:        displayName,
		baseURL:            baseURL,
		tier:               tier,
		enabled:            true,
		timeout:            timeout,
		useSpoofedTLS:      appConfig.Search.SpoofTLS,
		appConfig:          appConfig,
		httpClient:         createHTTPClient(timeoutSecs),
		spoofedClient:      utl.CreateHTTPClientWithFingerprint(timeout, "chrome"),
		circuitBreaker:     retry.NewCircuitBreaker(engineCircuitBreakerConfig(name)),
		retryConfig:        engineRetryConfig(),
		minRequestInterval: configuredRequestInterval(name, appConfig),
	}
}

func configuredEngineTimeout(name string, appConfig *config.AppConfig) int {
	timeout := appConfig.Search.EngineTimeout
	if override := appConfig.Search.EngineTimeouts[name]; override > 0 {
		return override
	}
	return timeout
}

func engineCircuitBreakerConfig(name string) *retry.CircuitBreakerConfig {
	config := retry.DefaultCircuitBreakerConfig(name)
	config.FailureThreshold = 5
	config.SuccessThreshold = 2
	config.Timeout = 30 * time.Second
	return config
}

func engineRetryConfig() *retry.RetryConfig {
	return &retry.RetryConfig{
		MaxAttempts: 4, InitialDelay: time.Second, MaxDelay: 30 * time.Second,
		Multiplier: 2.0, Jitter: 0.5,
	}
}

func configuredRequestInterval(name string, appConfig *config.AppConfig) time.Duration {
	interval := appConfig.Search.EngineRequestInterval
	if override, ok := appConfig.Search.EngineRequestIntervals[name]; ok {
		interval = override
	}
	return time.Duration(interval) * time.Millisecond
}

// Name returns the engine identifier
func (e *BaseEngine) Name() string {
	return e.name
}

// DisplayName returns the human-readable name
func (e *BaseEngine) DisplayName() string {
	return e.displayName
}

// Tier returns the engine tier (1=major, 2=popular, 3=additional)
func (e *BaseEngine) Tier() int {
	return e.tier
}

// IsAvailable checks if the engine is currently enabled and not rate-limited
func (e *BaseEngine) IsAvailable() bool {
	if !e.IsEnabled() {
		return false
	}
	e.statsMu.Lock()
	defer e.statsMu.Unlock()
	return time.Now().After(e.rateLimitedUntil)
}

// IsEnabled reports configuration state without considering upstream health.
func (e *BaseEngine) IsEnabled() bool {
	e.enabledMu.RLock()
	defer e.enabledMu.RUnlock()
	return e.enabled
}

// SetEnabled sets the enabled state
func (e *BaseEngine) SetEnabled(enabled bool) {
	e.enabledMu.Lock()
	defer e.enabledMu.Unlock()
	e.enabled = enabled
}

// SetUseSpoofedTLS sets whether to use spoofed TLS fingerprint for Cloudflare bypass
func (e *BaseEngine) SetUseSpoofedTLS(use bool) {
	e.useSpoofedTLS = use
}

// Capabilities returns the engine's data capabilities
func (e *BaseEngine) Capabilities() Capabilities {
	return e.capabilities
}

// SetCapabilities sets the engine's data capabilities
func (e *BaseEngine) SetCapabilities(caps Capabilities) {
	e.capabilities = caps
}

// BaseURL returns the engine's base URL
func (e *BaseEngine) BaseURL() string {
	return e.baseURL
}

// SetTorProvider sets the Tor client provider for outbound connections
// Per PART 31: When set and UseNetwork is enabled, engine queries are anonymized
func (e *BaseEngine) SetTorProvider(provider TorClientProvider) {
	e.torProvider = provider
}

// GetClient returns the appropriate HTTP client using the server-wide Tor setting.
func (e *BaseEngine) GetClient() *http.Client {
	// Check if Tor outbound is enabled server-wide
	if e.torProvider != nil && e.torProvider.UseNetworkEnabled() && e.torProvider.OutboundEnabled() {
		return e.torProvider.GetHTTPClient(true)
	}

	// Standard behavior: use spoofed TLS if enabled, otherwise regular client
	if e.useSpoofedTLS && e.spoofedClient != nil {
		return e.spoofedClient
	}
	return e.httpClient
}

// getClientForCtx keeps request-scoped client selection aligned with the
// server-wide Tor setting; visitors cannot override outbound routing.
func (e *BaseEngine) getClientForCtx(ctx context.Context) *http.Client {
	_ = ctx
	return e.GetClient()
}

// RequestModifier is a function that can modify a request before it's sent
type RequestModifier func(*http.Request)

// MakeRequest performs an HTTP request with proper headers
func (e *BaseEngine) MakeRequest(ctx context.Context, reqURL string) (*http.Response, error) {
	return e.MakeRequestWithMod(ctx, reqURL, nil)
}

// MakeRequestWithMod performs an HTTP request with optional modifier
// Uses circuit breaker and retry logic for resilience
func (e *BaseEngine) MakeRequestWithMod(ctx context.Context, reqURL string, mod RequestModifier) (*http.Response, error) {
	// Check circuit breaker first
	if !e.circuitBreaker.AllowRequest() {
		return nil, retry.ErrCircuitOpen
	}

	if err := e.waitForRequestInterval(ctx); err != nil {
		return nil, err
	}

	var resp *http.Response
	var lastErr error
	start := time.Now()

	// Execute with retry logic
	err := retry.ExecuteWithRetry(ctx, e.retryConfig, func() error {
		var attemptErr error
		resp, lastErr, attemptErr = e.requestAttempt(ctx, reqURL, mod)
		return attemptErr
	})

	if err != nil {
		e.circuitBreaker.RecordFailure()
		e.recordFailureStat()
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, err
	}

	e.circuitBreaker.RecordSuccess()
	e.recordSuccessStat(time.Since(start).Milliseconds())
	return resp, nil
}

func (e *BaseEngine) waitForRequestInterval(ctx context.Context) error {
	if e.minRequestInterval <= 0 {
		return nil
	}
	e.throttleMu.Lock()
	if !e.lastRequestAt.IsZero() {
		wait := e.minRequestInterval - time.Since(e.lastRequestAt)
		if wait > 0 {
			e.throttleMu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			e.throttleMu.Lock()
		}
	}
	e.lastRequestAt = time.Now()
	e.throttleMu.Unlock()
	return nil
}

func (e *BaseEngine) requestAttempt(ctx context.Context, reqURL string, mod RequestModifier) (*http.Response, error, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, nil, err
	}
	e.setRequestHeaders(req)
	if mod != nil {
		mod(req)
	}
	resp, err := e.getClientForCtx(ctx).Do(req)
	if err != nil {
		return nil, err, classifyHTTPError(err)
	}
	if err := e.checkResponseStatus(resp); err != nil {
		return nil, nil, err
	}
	return resp, nil, nil
}

func (e *BaseEngine) setRequestHeaders(req *http.Request) {
	req.Header.Set("User-Agent", e.GetUserAgent())
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("Upgrade-Insecure-Requests", "1")
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Site", "none")
	req.Header.Set("Sec-Fetch-User", "?1")
	if e.appConfig != nil && e.appConfig.Engines.UserAgent.IsChromiumBased() {
		req.Header.Set("Sec-Ch-Ua", e.appConfig.Engines.UserAgent.SecChUa())
		req.Header.Set("Sec-Ch-Ua-Mobile", "?0")
		req.Header.Set("Sec-Ch-Ua-Platform", e.appConfig.Engines.UserAgent.SecChUaPlatform())
	} else if e.appConfig == nil {
		req.Header.Set("Sec-Ch-Ua", `"Google Chrome";v="131", "Chromium";v="131", "Not_A Brand";v="24"`)
		req.Header.Set("Sec-Ch-Ua-Mobile", "?0")
		req.Header.Set("Sec-Ch-Ua-Platform", `"Windows"`)
	}
}

func (e *BaseEngine) checkResponseStatus(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusRequestTimeout, http.StatusTooManyRequests:
		drainAndClose(resp.Body)
		if resp.StatusCode == http.StatusTooManyRequests {
			e.recordRateLimit(resp.Header.Get("Retry-After"))
		}
		return &retry.HTTPStatusError{Status: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	if resp.StatusCode >= 400 {
		e.recordGoneSource(resp.StatusCode)
		drainAndClose(resp.Body)
		return fmt.Errorf("upstream returned HTTP status %d", resp.StatusCode)
	}
	e.statsMu.Lock()
	e.sourceGone = false
	e.statsMu.Unlock()
	return nil
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if retryAt, err := http.ParseTime(value); err == nil {
		if wait := time.Until(retryAt); wait > 0 {
			return wait
		}
		return 0
	}
	return -1
}

func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, body)
	_ = body.Close()
}

func (e *BaseEngine) recordRateLimit(retryAfter string) {
	cooldown := 60 * time.Second
	if seconds, err := strconv.Atoi(retryAfter); err == nil && seconds > 0 {
		cooldown = time.Duration(seconds) * time.Second
	}
	e.statsMu.Lock()
	e.rateLimitedUntil = time.Now().Add(cooldown)
	e.statsMu.Unlock()
}

func (e *BaseEngine) recordGoneSource(status int) {
	if status != http.StatusNotFound && status != http.StatusGone {
		return
	}
	e.statsMu.Lock()
	e.sourceGone = true
	e.statsMu.Unlock()
	if logger, ok := debugLogger.(interface {
		Warn(string, map[string]interface{})
	}); ok {
		sourcehealth.ReportGone(e.name, e.baseURL, status, time.Now(), logger.Warn)
	}
}

// recordSuccessStat updates runtime health stats on a successful request
func (e *BaseEngine) recordSuccessStat(latencyMs int64) {
	e.statsMu.Lock()
	defer e.statsMu.Unlock()
	e.totalSuccesses++
	e.lastSuccessAt = time.Now()
	// Exponential moving average (alpha = 0.2)
	if e.avgLatencyMs == 0 {
		e.avgLatencyMs = float64(latencyMs)
	} else {
		e.avgLatencyMs = 0.8*e.avgLatencyMs + 0.2*float64(latencyMs)
	}
}

// recordFailureStat updates runtime health stats on a failed request
func (e *BaseEngine) recordFailureStat() {
	e.statsMu.Lock()
	defer e.statsMu.Unlock()
	e.totalFailures++
}

// GetStats returns runtime health statistics for this engine
func (e *BaseEngine) GetStats() model.EngineHealthStats {
	e.statsMu.Lock()
	successes := e.totalSuccesses
	failures := e.totalFailures
	lastSuccess := e.lastSuccessAt
	avgLatency := e.avgLatencyMs
	rateLimitedUntil := e.rateLimitedUntil
	sourceGone := e.sourceGone
	e.statsMu.Unlock()

	cbState := e.circuitBreaker.GetState()
	cbFailures := e.circuitBreaker.FailureCount()
	lastFailure := e.circuitBreaker.LastFailureTime()

	var uptimePct float64
	total := successes + uint64(failures)
	if total > 0 {
		uptimePct = float64(successes) / float64(total) * 100
	}

	now := time.Now()
	circuitState := cbState.String()
	if sourceGone {
		circuitState = "error"
	}
	return model.EngineHealthStats{
		CircuitState:     circuitState,
		CircuitFailures:  cbFailures,
		LastFailureAt:    lastFailure,
		TotalSuccesses:   successes,
		TotalFailures:    failures,
		LastSuccessAt:    lastSuccess,
		AvgLatencyMs:     int64(avgLatency),
		UptimePct:        uptimePct,
		RateLimitedUntil: rateLimitedUntil,
		IsRateLimited:    now.Before(rateLimitedUntil),
	}
}

// classifyHTTPError converts an HTTP error to a retryable error type
func classifyHTTPError(err error) error {
	if err == nil {
		return nil
	}
	var networkError net.Error
	var requestError *url.Error
	if errors.As(err, &requestError) {
		err = requestError.Err
	}
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout()) {
		return fmt.Errorf("%w: %w", retry.ErrTimeout, err)
	}
	var operationError *net.OpError
	var dnsError *net.DNSError
	var tlsRecordError tls.RecordHeaderError
	var tlsAlertError tls.AlertError
	if errors.As(err, &operationError) || errors.As(err, &dnsError) || errors.As(err, &tlsRecordError) || errors.As(err, &tlsAlertError) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return fmt.Errorf("%w: %w", retry.ErrNetworkError, err)
	}
	return err
}

// GetCircuitBreakerState returns the current circuit breaker state for this engine
func (e *BaseEngine) GetCircuitBreakerState() retry.CircuitBreakerState {
	return e.circuitBreaker.GetState()
}

// ResetCircuitBreaker resets the circuit breaker to closed state
func (e *BaseEngine) ResetCircuitBreaker() {
	e.circuitBreaker.Reset()
}

// IsCircuitOpen returns true if the circuit breaker is open
func (e *BaseEngine) IsCircuitOpen() bool {
	return e.circuitBreaker.GetState() == retry.CircuitBreakerStateOpen
}

// AddCookies is a helper to add cookies to a request
func AddCookies(cookies map[string]string) RequestModifier {
	return func(req *http.Request) {
		for name, value := range cookies {
			req.AddCookie(&http.Cookie{Name: name, Value: value})
		}
	}
}

// BuildSearchURL builds the search URL with query and page
func (e *BaseEngine) BuildSearchURL(path string, query string, page int) string {
	return fmt.Sprintf("%s%s", e.baseURL, strings.ReplaceAll(strings.ReplaceAll(path, "{query}", url.QueryEscape(query)), "{page}", strconv.Itoa(page)))
}

// GenerateResultID generates a unique ID for a result
func GenerateResultID(url, source string) string {
	hash := sha256.Sum256([]byte(url + source))
	return hex.EncodeToString(hash[:8])
}

// createHTTPClient creates an HTTP client with timeout and browser-like TLS
func createHTTPClient(timeoutSecs int) *http.Client {
	// Create a cookie jar to persist cookies across requests
	jar, _ := cookiejar.New(nil)

	// Use a transport with browser-like TLS settings
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			MaxVersion: tls.VersionTLS13,
			// Use cipher suites that match Chrome
			CipherSuites: []uint16{
				tls.TLS_AES_128_GCM_SHA256,
				tls.TLS_AES_256_GCM_SHA384,
				tls.TLS_CHACHA20_POLY1305_SHA256,
				tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
				tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
				tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
				tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
			},
		},
		MaxIdleConns:        100,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  false,
		TLSHandshakeTimeout: 10 * time.Second,
	}

	return &http.Client{
		Timeout:   time.Duration(timeoutSecs) * time.Second,
		Transport: transport,
		Jar:       jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			// Preserve headers on redirect
			for key, val := range via[0].Header {
				if _, ok := req.Header[key]; !ok {
					req.Header[key] = val
				}
			}
			return nil
		},
	}
}

// DefaultUserAgent is the fallback user agent when config is nil
// Windows 11 Chrome x86_64 - most common browser/OS combination for best compatibility
const DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// GetUserAgent returns the configured user agent string
// Uses search.useragent config for customizable user agent without rebuild
func (e *BaseEngine) GetUserAgent() string {
	if e.appConfig != nil {
		return e.appConfig.Engines.UserAgent.String()
	}
	return DefaultUserAgent
}

// DebugLogger is the minimal logging interface engines need to route debug
// output through the governed debug.log pipeline (AI.md PART 11 - rotation,
// retention, and text format) instead of bare stdlib log.Printf, which
// writes straight to stderr and bypasses all of that.
type DebugLogger interface {
	Debug(message string, fields map[string]interface{})
}

// debugLogger is wired in by main.go via SetDebugLogger once the
// application's AppLogger is constructed. Nil until then (e.g. in tests),
// in which case logDebug falls back to stdlib log.Printf.
var debugLogger DebugLogger

// SetDebugLogger wires the application logger into the engine package so
// engine debug output is written to the governed debug.log file instead of
// stderr, per AI.md PART 11.
func SetDebugLogger(l DebugLogger) {
	debugLogger = l
}

// logDebug routes a debug-level log line through the wired AppLogger when
// available, falling back to stdlib log.Printf otherwise.
func logDebug(message string, fields map[string]interface{}) {
	if debugLogger != nil {
		debugLogger.Debug(message, fields)
		return
	}
	log.Printf("[DEBUG ENGINE] %s %v", message, fields)
}

// debugLogEngineResponse logs response metadata when --debug is enabled.
// Per AI.md PART 11 debug logs must be raw text, one event per line - never
// dump the full HTML body, which is noisy and not useful for diagnosis.
func debugLogEngineResponse(engineName, requestURL string, bodyLen int) {
	if !mode.IsDebugEnabled() {
		return
	}
	logDebug("engine response received", map[string]interface{}{
		"engine":         engineName,
		"request_url":    requestURL,
		"response_bytes": bodyLen,
	})
}

// debugLogEngineParseResult logs the parsed video URLs when --debug is
// enabled. Helps identify extraction successes/failures and missing fields
// without dumping raw HTML - per AI.md PART 11 we log just the parsed URLs.
func debugLogEngineParseResult(engineName string, results []model.VideoResult, fieldStats map[string]int) {
	if !mode.IsDebugEnabled() {
		return
	}

	urls := make([]string, 0, len(results))
	for _, r := range results {
		urls = append(urls, r.URL)
	}

	fields := map[string]interface{}{
		"engine": engineName,
		"count":  len(results),
		"urls":   strings.Join(urls, ","),
	}
	for field, count := range fieldStats {
		fields[field] = count
	}

	logDebug("engine parsed results", fields)
}
