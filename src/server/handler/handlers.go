// SPDX-License-Identifier: MIT
package handler

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"html/template"
	"image"
	"image/jpeg"
	// register PNG decoder for image.Decode
	_ "image/png"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/go-chi/chi/v5"

	"github.com/apimgr/vidveil/src/common/apiroute"
	"github.com/apimgr/vidveil/src/common/dbstore"
	humanformat "github.com/apimgr/vidveil/src/common/format"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/common/markdown"
	"github.com/apimgr/vidveil/src/common/sanitize"
	"github.com/apimgr/vidveil/src/common/servertiming"
	"github.com/apimgr/vidveil/src/common/theme"
	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/cache"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/engine"
	"github.com/apimgr/vidveil/src/server/service/health"
	"github.com/apimgr/vidveil/src/server/service/maintenance"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	signalstate "github.com/apimgr/vidveil/src/server/signal"
)

// templatesFS holds the embedded templates filesystem
var templatesFS fs.FS

const searchPageSearchTimeout = 6 * time.Second

func searchPageContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, searchPageSearchTimeout)
}

// SetTemplatesFS sets the embedded templates filesystem
func SetTemplatesFS(fsys fs.FS) {
	templatesFS = fsys
}

// contextKey is an unexported type for context keys in the handler package.
// Using a custom type prevents collisions with string keys from other packages (SA1029).
type contextKey string

// OriginalPathKey is the context key for storing the original request path before extension stripping.
const OriginalPathKey contextKey = "vidveil.originalPath"

// csrfContextKeyType is an exported struct type for the CSRF context key.
// Using an exported struct type prevents collisions and lets the server package
// reference handler.CSRFTokenKey without exporting the contextKey string type.
type csrfContextKeyType struct{}

// CSRFTokenKey is the context key used by the CSRF middleware to store the token.
// The server package writes the key; the handler package reads it.
var CSRFTokenKey = csrfContextKeyType{}

// cSRFTokenFromRequest reads the CSRF token from the request context.
// Returns an empty string when the CSRF middleware did not run (e.g., bypassed request).
func cSRFTokenFromRequest(r *http.Request) string {
	v, _ := r.Context().Value(CSRFTokenKey).(string)
	return v
}

// gpcContextKeyType is an exported struct type for the GPC opt-out context key.
type gpcContextKeyType struct{}

// GPCOptOutKey is the context key the privacy-signals middleware sets to true
// when a browser-emitted opt-out signal (Sec-GPC, or DNT when the operator opts
// in) is honored for the request, per AI.md PART 11 "Privacy Signal Headers".
var GPCOptOutKey = gpcContextKeyType{}

// GPCOptOut reports whether the current request carried an honored privacy
// opt-out signal. Handlers use it to skip personalization, behavioral
// analytics, and any non-essential cookie for the request lifecycle.
func GPCOptOut(r *http.Request) bool {
	v, _ := r.Context().Value(GPCOptOutKey).(bool)
	return v
}

const (
	ageVerifyCookieName = "age_verified"
	ageVerifyCookieDays = 30
)

// TorStatusChecker is the interface for Tor service in handlers
// Per PART 31: Supports both status checking and outbound network routing
type TorStatusChecker interface {
	IsEnabled() bool
	IsRunning() bool
	IsStarting() bool
	GetInfo() map[string]interface{}
	// Per PART 31: Get Tor-routed or direct client
	GetHTTPClient(useTor bool) *http.Client
	// Per PART 31: Is use_network configured?
	UseNetworkEnabled() bool
	// Per PART 31: Is Tor SOCKS available?
	OutboundEnabled() bool
}

// I2PStatusChecker exposes only the public-safe state needed by health/status pages.
type I2PStatusChecker interface {
	Enabled() bool
	IsRunning() bool
	State() string
	Status() string
	Address() string
	Provider() string
	CheckHealth(context.Context) error
}

// GeoIPChecker is a minimal interface for GeoIP content restriction checks
type GeoIPChecker interface {
	RestrictedContentIDs(ipStr string, isTorUser bool) []string
}

// Cookie names for server-rendered app-specific preferences, shared by the
// JavaScript and no-JavaScript preference flows per AI.md PART 16.
const resultsPerPageCookieName = "vidveil_pref_results_per_page"
const openNewTabCookieName = "vidveil_pref_open_new_tab"
const engineSelectionCookieName = "vidveil_pref_engines_selected"
const engineSelectionValueCookieName = "vidveil_pref_engines"

// previewFirstCookieName persists the filters-panel "preview first" result
// ordering across searches for no-JS clients (see getRequestPreviewFirst) —
// unlike duration/quality/sort, which are pure per-request URL state, this
// preference needs to survive navigating away from the query string it was
// set on (e.g. clicking through to a fresh search from the homepage).
const previewFirstCookieName = "vidveil_pref_preview_first"

// getRequestTheme returns the user's theme preference from their cookie, falling
// back to the server-configured default. Valid values: "dark", "light", "auto".
func (h *SearchHandler) getRequestTheme(r *http.Request) string {
	if c, err := r.Cookie("theme"); err == nil {
		switch c.Value {
		case "dark", "light", "auto":
			return c.Value
		}
	}
	if h.appConfig != nil {
		return h.appConfig.Web.UI.Theme
	}
	return "dark"
}

// getThemeColor resolves the browser-chrome "theme-color" hex for the given
// theme preference from the single-source-of-truth Go palette
// (src/common/theme/colors.go), so the value never has to be duplicated as a
// literal in a template or in JS. "auto" and "dark" both resolve to the dark
// palette server-side (matching the project default per AI.md PART 16 —
// prefers-color-scheme is applied client-side once JS runs).
func getThemeColor(themeName string) string {
	if themeName == "light" {
		return theme.ThemePaletteLight.Background
	}
	return theme.ThemePaletteDark.Background
}

// nextTheme returns the next mode in the cycle: dark -> light -> auto -> dark,
// per AI.md PART 16 "Theme Cycle Logic". The header toggle's POST target is
// always this computed value rather than a hardcoded one, so repeated clicks
// keep cycling instead of sticking after the first click.
func nextTheme(current string) string {
	switch current {
	case "dark":
		return "light"
	case "light":
		return "auto"
	default:
		// "auto" or empty/unset
		return "dark"
	}
}

// searchContext adds request-scoped content restrictions before engine results
// are returned to API or browser clients.
// Returns restriction result or nil if no restriction
// isTorRequest checks if the request is coming via Tor hidden service
func (h *SearchHandler) isTorRequest(r *http.Request) bool {
	return urlvar.IsTorRequest(r)
}

func (h *SearchHandler) searchContext(r *http.Request, ctx context.Context) context.Context {
	if h.geoipSvc == nil {
		return ctx
	}
	ids := h.geoipSvc.RestrictedContentIDs(getClientIP(r), h.isTorRequest(r))
	return engine.WithRestrictedContentIDs(ctx, ids)
}

// newSearchSessionID creates a per-render token shared with the browser's
// infinite-scroll requests. A fresh token for each HTML response keeps native
// page navigation repeatable while allowing later streamed batches to dedup
// against the server-rendered first batch.
func newSearchSessionID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

// getClientIP extracts the client's real IP address per AI.md PART 12
// "Client IP Detection" — proxy headers only honored when the immediate
// peer passes the trusted_proxies gate.
func getClientIP(r *http.Request) string {
	return urlvar.ResolveClientIP(r)
}

// SearchHandler holds dependencies for HTTP handlers
type SearchHandler struct {
	appConfig                *config.AppConfig
	dataDir                  string
	configDir                string
	engineMgr                *engine.EngineManager
	searchCache              cache.SearchResultCache
	cacheDegraded            bool
	rateLimitFallback        func() bool
	metrics                  *ServerMetrics
	torSvc                   TorStatusChecker
	i2pSvc                   I2PStatusChecker
	geoipSvc                 GeoIPChecker
	secretsMgr               *secret.Manager
	store                    *database.AppDatabase
	healthRegistry           *health.Registry
	healthSnapshotMu         sync.RWMutex
	healthSnapshot           *healthResponseSnapshot
	maintenanceStatus        atomic.Pointer[maintenance.MaintenanceStatus]
	tokenManager             *apitoken.Manager
	ownerAudit               OwnerTokenAuditLogger
	ownerTokenDelivery       func(http.ResponseWriter, *http.Request, string)
	ownerTokenImportDelivery func(http.ResponseWriter, *http.Request, string)
	favoriteMetadataFetcher  func(context.Context, string) (importFavoriteEntry, bool)
	sched                    SchedulerHealth
	recentSearchMu           sync.Mutex
	recentSearches           []recentSearch
	cliVersionsMu            sync.Mutex
	cliVersionsSig           string
	cliVersionsCache         map[string]cliBinarySnapshot
}

func (h *SearchHandler) SetMaintenanceStatus(status *maintenance.MaintenanceStatus) {
	if status == nil {
		h.maintenanceStatus.Store(nil)
		h.RefreshHealthSnapshot()
		return
	}
	statusCopy := *status
	h.maintenanceStatus.Store(&statusCopy)
	h.RefreshHealthSnapshot()
}

func (h *SearchHandler) currentMaintenanceStatus() (*maintenance.MaintenanceStatus, bool) {
	if status := h.maintenanceStatus.Load(); status != nil {
		statusCopy := *status
		statusCopy.Diagnostic = ""
		return &statusCopy, true
	}
	dataDir := h.dataDir
	if dataDir == "" {
		dataDir = config.GetAppPaths("", "").Data
	}
	status, active := maintenance.ReadMaintenanceStatus(dataDir)
	if status != nil {
		status.Diagnostic = ""
	}
	return status, active
}

func (h *SearchHandler) maintenanceRetryAfterSeconds() int {
	if h.appConfig != nil {
		if interval, err := time.ParseDuration(h.appConfig.Server.Maintenance.SelfHealing.RetryInterval); err == nil && interval >= time.Second {
			seconds := int(interval / time.Second)
			if interval%time.Second != 0 {
				seconds++
			}
			return seconds
		}
	}
	return int(maintenance.MaintenanceRetryInterval / time.Second)
}

// SchedulerHealth is the minimal scheduler interface the /server/healthz check
// needs (AI.md PART 13). The interface keeps the handler package free of a
// scheduler import.
type SchedulerHealth interface {
	HeartbeatFresh() bool
}

type OwnerTokenAuditLogger interface {
	Audit(event, actorID, actorType, actorIP, result string, details map[string]interface{})
}

func (h *SearchHandler) SetOwnerTokenAuditLogger(logger OwnerTokenAuditLogger) {
	h.ownerAudit = logger
}

// SetSecretsManager wires the app-secrets manager used to derive the
// rotating {security_id} token for the security.txt Contact: line per
// AI.md PART 11 "Security Reports".
func (h *SearchHandler) SetSecretsManager(m *secret.Manager) {
	h.secretsMgr = m
}

// NewSearchHandler creates a new handler instance
func NewSearchHandler(appConfig *config.AppConfig, engineMgr *engine.EngineManager) *SearchHandler {
	// Use default config if nil per AI.md PART 5
	if appConfig == nil {
		appConfig = config.DefaultAppConfig()
	}
	searchCache, cacheDegraded := newSearchResultCache(appConfig.Server.Cache, appConfig.Runtime.ConfigDir)

	return &SearchHandler{
		appConfig:     appConfig,
		engineMgr:     engineMgr,
		searchCache:   searchCache,
		cacheDegraded: cacheDegraded,
	}
}

// newSearchResultCache builds the configurable search-result cache per AI.md
// PART 12 from the server cache config, selecting the memory/valkey/redis
// driver. On any backend error it falls back to the in-process memory cache so
// search never hard-fails on a missing external cache.
func newSearchResultCache(cc config.CacheConfig, configDir string) (cache.SearchResultCache, bool) {
	if cc.Type == "none" {
		return nil, false
	}
	addr := cacheBackendAddress(cc)
	if configDir == "" {
		configDir = config.GetAppPaths("", "").Config
	}
	tlsFiles, err := resolveCacheTLSFiles(filepath.Join(configDir, "ssl"), cc)
	if err != nil {
		log.Printf("cache: %v", err)
		return memorySearchFallback(cc), true
	}
	backend, err := cache.NewSearchResultCache(cacheBackendConfig(cc, addr, tlsFiles))
	if err != nil {
		log.Printf("cache: %s backend unavailable (%v); using in-process memory cache", cc.Type, err)
		return memorySearchFallback(cc), true
	}
	return backend, false
}

func cacheBackendAddress(cc config.CacheConfig) string {
	if cc.URL != "" || cc.Host == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(cc.Host), "unix://") {
		return cc.Host
	}
	return net.JoinHostPort(cc.Host, strconv.Itoa(cc.Port))
}

func resolveCacheTLSFiles(sslDir string, cc config.CacheConfig) (cacheTLSFiles, error) {
	ca, err := resolveCacheTLSFile(sslDir, cc.TLSCA)
	if err != nil {
		return cacheTLSFiles{}, fmt.Errorf("invalid TLS CA file configuration: %w", err)
	}
	cert, err := resolveCacheTLSFile(sslDir, cc.TLSCert)
	if err != nil {
		return cacheTLSFiles{}, fmt.Errorf("invalid TLS client certificate configuration: %w", err)
	}
	key, err := resolveCacheTLSFile(sslDir, cc.TLSKey)
	if err != nil {
		return cacheTLSFiles{}, fmt.Errorf("invalid TLS client key configuration: %w", err)
	}
	return cacheTLSFiles{ca: ca, cert: cert, key: key}, nil
}

type cacheTLSFiles struct{ ca, cert, key string }

func cacheBackendConfig(cc config.CacheConfig, addr string, tlsFiles cacheTLSFiles) cache.CacheConfig {
	ttl, err := time.ParseDuration(cc.TTL)
	if err != nil || ttl <= 0 {
		ttl = time.Hour
	}
	timeout, err := time.ParseDuration(cc.Timeout)
	if err != nil || timeout <= 0 {
		timeout = 5 * time.Second
	}
	return cache.CacheConfig{
		Type: cache.CacheType(cc.Type), TTL: ttl, Timeout: timeout, URL: cc.URL, Addr: addr,
		Username: cc.Username, Password: cc.Password, DB: cc.DB, Prefix: cc.Prefix,
		TLS: cc.TLS, TLSSkipVerify: cc.TLSSkipVerify, TLSCA: tlsFiles.ca,
		TLSCert: tlsFiles.cert, TLSKey: tlsFiles.key, PoolSize: cc.PoolSize, MinIdle: cc.MinIdle,
	}
}

func memorySearchFallback(cc config.CacheConfig) cache.SearchResultCache {
	ttl, err := time.ParseDuration(cc.TTL)
	if err != nil || ttl <= 0 {
		ttl = time.Hour
	}
	return cache.NewSearchCache(ttl, 1000)
}

func resolveCacheTLSFile(sslDir, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("TLS file path contains a null byte")
	}
	root, err := filepath.Abs(sslDir)
	if err != nil {
		return "", fmt.Errorf("resolve TLS directory: %w", err)
	}
	resolved, err := resolveContainedTLSPath(root, name)
	if err != nil {
		return "", err
	}
	if err := secureCacheTLSFile(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func resolveContainedTLSPath(root, name string) (string, error) {
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve TLS file: %w", err)
	}
	if !pathWithinDirectory(root, path) {
		return "", fmt.Errorf("TLS file path escapes {config_dir}/ssl")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve TLS file: %w", err)
	}
	if !pathWithinDirectory(root, resolved) {
		return "", fmt.Errorf("TLS file resolves outside {config_dir}/ssl")
	}
	return resolved, nil
}

func pathWithinDirectory(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func secureCacheTLSFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("inspect TLS file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("TLS file must be a regular file")
	}
	if info.Mode().Perm() == 0600 {
		return nil
	}
	if err := os.Chmod(path, 0600); err != nil {
		return fmt.Errorf("secure TLS file: %w", err)
	}
	info, err = os.Stat(path)
	if err != nil {
		return fmt.Errorf("verify TLS file permissions: %w", err)
	}
	if info.Mode().Perm() != 0600 {
		return fmt.Errorf("TLS file must have mode 0600")
	}
	return nil
}

// WarmCache stores the safe dataset summaries in a cache backend that supports
// cross-process cache warming.
func (h *SearchHandler) WarmCache(ctx context.Context, data cache.WarmCacheData) error {
	if h == nil || h.searchCache == nil {
		return nil
	}
	warmable, ok := h.searchCache.(cache.WarmableCache)
	if !ok {
		return nil
	}
	return warmable.Warm(ctx, data)
}

// SetDataDir sets the data directory (used for thumbnail disk cache)
func (h *SearchHandler) SetDataDir(dir string) {
	h.dataDir = dir
	h.refreshCLIVersions(true)
	h.RefreshHealthSnapshot()
}

func (h *SearchHandler) brandingAssetURL(source, asset string) string {
	if (source == "" && !strings.HasPrefix(asset, "og-")) || h.dataDir == "" {
		return ""
	}
	if info, err := os.Stat(filepath.Join(h.dataDir, "branding", asset)); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return "/branding/" + asset
}

// SetConfigDir sets the configuration directory (used to serve the PGP public key)
func (h *SearchHandler) SetConfigDir(dir string) {
	h.configDir = dir
}

// SetMetrics sets the metrics collector for statistics display
func (h *SearchHandler) SetMetrics(m *ServerMetrics) {
	h.metrics = m
	h.registerProjectHealthStats()
}

// SetTorService sets the Tor service for healthz display
func (h *SearchHandler) SetTorService(t TorStatusChecker) {
	h.torSvc = t
	h.RefreshHealthSnapshot()
}

// SetI2PService wires the optional eepsite status provider.
func (h *SearchHandler) SetI2PService(service I2PStatusChecker) {
	h.i2pSvc = service
	h.RefreshHealthSnapshot()
}

func (h *SearchHandler) i2pHealthStatus(check string) string {
	if h.i2pSvc == nil || !h.i2pSvc.Enabled() {
		return "disabled"
	}
	switch h.i2pState() {
	case "starting", "building":
		return "starting"
	case "running":
		if check == "ok" && h.i2pSvc.IsRunning() {
			return "healthy"
		}
		return "unavailable"
	default:
		return "unavailable"
	}
}

func (h *SearchHandler) i2pIsHealthy(check string) bool {
	return h.i2pHealthStatus(check) == "healthy"
}

func (h *SearchHandler) i2pHealthHostname(check string) string {
	if !h.i2pIsHealthy(check) {
		return ""
	}
	return h.i2pAddress()
}

func (h *SearchHandler) i2pState() string {
	if h.i2pSvc == nil {
		return "disabled"
	}
	return h.i2pSvc.State()
}

func (h *SearchHandler) i2pAddress() string {
	if h.i2pSvc == nil || h.appConfig == nil || !h.appConfig.Server.I2P.Expose {
		return ""
	}
	return h.i2pSvc.Address()
}

func (h *SearchHandler) i2pProvider() string {
	if h.i2pSvc == nil {
		return "none"
	}
	return h.i2pSvc.Provider()
}

// SetGeoIPService sets the GeoIP service for content restriction checks
func (h *SearchHandler) SetGeoIPService(g GeoIPChecker) {
	h.geoipSvc = g
}

// SetDatabase wires the shared store used by request handlers and health checks.
func (h *SearchHandler) SetDatabase(db *database.AppDatabase) {
	h.store = db
	h.RefreshHealthSnapshot()
}

// SetHealthRegistry wires cached dataset and dependency health checks.
func (h *SearchHandler) SetHealthRegistry(registry *health.Registry) {
	h.healthRegistry = registry
	if registry != nil {
		checks := []struct {
			key   string
			check health.CheckFunc
		}{
			{"database", func() string { return h.checkDatabase(context.Background()) }},
			{"cache", h.probeCache},
			{"disk", h.checkDisk},
			{"scheduler", h.checkScheduler},
		}
		for _, item := range checks {
			if err := registry.Register(item.key, true, item.check); err != nil {
				log.Printf("health: failed to register %s check: %v", item.key, err)
			}
		}
		registry.SetRefreshHook("public_health_snapshot", func() { h.RefreshHealthSnapshot() })
	}
	h.registerProjectHealthStats()
}

func (h *SearchHandler) registerProjectHealthStats() {
	if h.healthRegistry == nil {
		return
	}
	if h.metrics == nil {
		h.healthRegistry.Refresh()
		return
	}
	if err := h.healthRegistry.RegisterStat("searches_total", h.metrics.GetSearchesTotal); err != nil {
		log.Printf("health: failed to register searches_total: %v", err)
		return
	}
	h.healthRegistry.Refresh()
}

func (h *SearchHandler) registeredHealthStats() []health.StatResult {
	if h.healthRegistry == nil {
		return nil
	}
	return h.healthRegistry.Stats()
}

func (h *SearchHandler) probeCache() string {
	rateLimitFallback := h.rateLimitFallback != nil && h.rateLimitFallback()
	if h.cacheDegraded || rateLimitFallback {
		return health.StatusError
	}
	if h.searchCache == nil {
		return health.StatusOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := h.searchCache.Check(ctx); err != nil {
		return health.StatusError
	}
	return health.StatusOK
}

func (h *SearchHandler) cacheFallback() bool {
	return h.cacheDegraded || (h.rateLimitFallback != nil && h.rateLimitFallback())
}

// SetRateLimitCacheFallback wires the live rate-limit backend fallback state
// into cache health and the public feature flag.
func (h *SearchHandler) SetRateLimitCacheFallback(fallback func() bool) {
	h.rateLimitFallback = fallback
	h.RefreshHealthSnapshot()
}

// SetOwnerTokenManager wires anonymous resource ownership to API tokens.
func (h *SearchHandler) SetOwnerTokenManager(manager *apitoken.Manager) {
	h.tokenManager = manager
}

// SetOwnerTokenDelivery wires one-use browser token delivery to the server's
// token reveal middleware.
func (h *SearchHandler) SetOwnerTokenDelivery(deliver func(http.ResponseWriter, *http.Request, string)) {
	h.ownerTokenDelivery = deliver
}

// SetOwnerTokenImportDelivery wires one-use browser token delivery after an
// import creates a new anonymous owner.
func (h *SearchHandler) SetOwnerTokenImportDelivery(deliver func(http.ResponseWriter, *http.Request, string)) {
	h.ownerTokenImportDelivery = deliver
}

// SetScheduler wires the scheduler used by the /server/healthz scheduler check
// per AI.md PART 13.
func (h *SearchHandler) SetScheduler(s SchedulerHealth) {
	h.sched = s
	h.RefreshHealthSnapshot()
}

// getProxyClient fetches caller-supplied proxy URLs directly. PART 31 prohibits
// routing inbound-request destinations through the app's outbound Tor client.
func (h *SearchHandler) getProxyClient(timeout time.Duration) *http.Client {
	// Direct connection with dial-time SSRF protection to close the
	// DNS-rebinding TOCTOU window left open by the pre-flight host check.
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return err
				}
				if isPrivateIP(net.ParseIP(host)) {
					return fmt.Errorf("dial to private address %q blocked", host)
				}
				return nil
			},
		}).DialContext,
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: proxyCheckRedirect,
	}
}

// proxyHostSuffixes lists the engine source domains and CDN hosts used by the
// built-in search engines. Proxy endpoints accept only these app-owned sources.
var proxyHostSuffixes = []string{
	"3movs.com", "4tube.com", "alphaporno.com", "anyporn.com", "bkcdn.net", "c1.ttcache.com", "cdnanp.com",
	"dl.xnxx.com", "drtst.com", "drtuber.com", "empflix.com", "eporner.com", "flyflv.com",
	"freshxcdn.com", "fux.com", "gotporn.com", "hellporno.com", "hqporner.com", "lovehomeporn.com",
	"motherless.com", "nonktube.com", "nvdst.com", "nubiles-porn.com", "nuvid.com", "pornbox.com",
	"pornerbros.com", "pornflip.com", "pornhat.com", "pornhd.com", "pornhub.com",
	"pornmd.com", "pornone.com", "porntop.com", "porntrex.com", "porntube.com", "rdtcdn.com",
	"redtube.com", "sunporno.com", "tnaflix.com", "tube8.com", "tubegalore.com",
	"txxx.com", "vjav.com", "xbabe.com", "xhcdn.com", "xhamster.com", "xnxx-cdn.com", "xnxx.com",
	"xvideos-cdn.com", "xvideos.com", "ypncdn.com", "phncdn.com",
	"xxxymovies.com", "youjizz.com", "youporn.com",
}

func isAllowedProxyHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, suffix := range proxyHostSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// proxyCheckRedirect blocks redirects outside the app-owned source allowlist,
// private/internal targets, and redirect chains longer than five hops.
func proxyCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return fmt.Errorf("stopped after %d redirects", len(via))
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return fmt.Errorf("redirect to unsupported scheme %q blocked", req.URL.Scheme)
	}
	if isPrivateHost(req.URL.Hostname()) {
		return fmt.Errorf("redirect to private host %q blocked", req.URL.Hostname())
	}
	if !isAllowedProxyHost(req.URL.Hostname()) {
		return fmt.Errorf("redirect to unapproved host %q blocked", req.URL.Hostname())
	}
	return nil
}

// getSearchCount returns total searches from metrics
func (h *SearchHandler) getSearchCount() uint64 {
	if h.metrics != nil {
		return h.metrics.GetSearchesTotal()
	}
	return 0
}

// getTorStatus returns Tor status string per PART 13
func (h *SearchHandler) getTorStatus() string {
	if h.torSvc == nil || !h.torSvc.IsEnabled() {
		return "disabled"
	}
	if h.torSvc.IsRunning() {
		return "healthy"
	}
	if h.torSvc.IsStarting() {
		return "starting"
	}
	if h.torSvc.IsEnabled() {
		return "unavailable"
	}
	return "disabled"
}

func (h *SearchHandler) torHealthInfo() TorInfo {
	if h.torSvc == nil {
		return TorInfo{Status: "disabled", State: "disabled"}
	}
	info := TorInfo{Enabled: h.torSvc.IsEnabled()}
	if !info.Enabled {
		info.Status, info.State = "disabled", "disabled"
		return info
	}
	if h.torSvc.IsRunning() {
		info.Running, info.Status, info.State = true, "healthy", "running"
		info.Hostname = h.getTorHostname()
		return info
	}
	if h.torSvc.IsStarting() {
		info.Status, info.State = "starting", "starting"
		return info
	}
	info.Status, info.State = "unavailable", "error"
	return info
}

func torHealthCheck(status string) string {
	switch status {
	case "starting", "healthy":
		return "ok"
	case "unavailable":
		return "degraded"
	default:
		return ""
	}
}

// getTorHostname returns Tor .onion address per PART 31
func (h *SearchHandler) getTorHostname() string {
	if h.torSvc == nil || h.appConfig == nil || !h.appConfig.Server.Tor.Expose {
		return ""
	}
	info := h.torSvc.GetInfo()
	if hostname, ok := info["hostname"].(string); ok {
		return hostname
	}
	if address, ok := info["onion_address"].(string); ok {
		return address
	}
	return ""
}

// getRequestsTotal returns total HTTP requests from metrics
func (h *SearchHandler) getRequestsTotal() uint64 {
	if h.metrics != nil {
		return h.metrics.GetRequestsTotal()
	}
	return 0
}

// getRequests24h returns HTTP requests in last 24 hours per AI.md PART 13
func (h *SearchHandler) getRequests24h() uint64 {
	if h.metrics != nil {
		return h.metrics.GetRequests24h()
	}
	return 0
}

// getActiveConnections returns current active connections
func (h *SearchHandler) getActiveConnections() int64 {
	if h.metrics != nil {
		return h.metrics.GetActiveConnections()
	}
	return 0
}

// WriteJSON writes a JSON response with 2-space indentation and trailing newline
// Per AI.md PART 14: ALL JSON responses MUST be indented
// Package-level function so all handler types can use it
func WriteJSON(w http.ResponseWriter, statusCode int, data interface{}) {
	jsonData, err := marshalPublicJSON(data)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"ok":false,"error":"SERVER_ERROR","message":"Failed to encode response","details":{}}` + "\n"))
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_, _ = w.Write(jsonData)
	// Single trailing newline (NON-NEGOTIABLE)
	_, _ = w.Write([]byte("\n"))
}

// writeHealthJSON preserves the canonical health field order. HealthResponse
// contains only public-safe fields and its dataset keys are validated by the
// health registry before they are serialized.
func writeHealthJSON(w http.ResponseWriter, statusCode int, response HealthResponse) {
	data, err := json.MarshalIndent(response, "", "  ")
	if err != nil {
		WriteJSON(w, http.StatusInternalServerError, APIResponse{OK: false, Error: CodeServerError, Message: "Failed to encode response"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_, _ = w.Write(data)
	_, _ = w.Write([]byte("\n"))
}

// MaintenanceModeMiddleware checks if maintenance mode is enabled
func (h *SearchHandler) MaintenanceModeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if maintenanceExemptPath(r.URL.Path, h.appConfig.APIBasePath()) {
			next.ServeHTTP(w, r)
			return
		}
		status, active := h.currentMaintenanceStatus()
		if active && maintenanceRejectsRequest(h, r, status) {
			writeMaintenanceResponse(h, w, r, status)
			return
		}
		if active && h.serveMaintenanceCachedRead(w, r, next, status) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

func maintenanceExemptPath(path, apiBase string) bool {
	return path == "/healthz" || path == "/server/healthz" || path == "/server/healthz.txt" ||
		path == apiBase+"/server/healthz" || path == "/api/healthz" || path == "/version" || path == apiBase+"/version" ||
		strings.HasPrefix(path, "/static/") || strings.HasPrefix(path, "/branding/") || path == "/sw.js" || path == "/manifest.json"
}

func maintenanceRejectsRequest(h *SearchHandler, r *http.Request, status *maintenance.MaintenanceStatus) bool {
	path := r.URL.Path
	stateChanging := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
	independentCookiePost := r.Method == http.MethodPost && (path == "/server/consent" || path == "/server/ccpa" || path == "/server/announcements/dismiss")
	databaseUnavailable := status.Reason == "database_connection" && isMaintenanceReadMethod(r.Method) &&
		(h.store == nil || !h.store.ReadCacheAvailable())
	return stateChanging && !independentCookiePost || maintenanceSecretRead(h, r, status) || databaseUnavailable
}

func maintenanceSecretRead(h *SearchHandler, r *http.Request, status *maintenance.MaintenanceStatus) bool {
	if status.Reason != "database_connection" {
		return false
	}
	path := strings.TrimSuffix(r.URL.Path, ".json")
	if !strings.HasSuffix(r.URL.Path, "/.well-known/security.txt") {
		path = strings.TrimSuffix(path, ".txt")
	}
	return strings.HasSuffix(path, "/server/contact") || strings.HasSuffix(path, "/contact") ||
		strings.HasSuffix(path, "/server/preferences/tokens") || h.appConfig.Server.Pages.Contact.Enabled &&
		(strings.HasSuffix(path, "/.well-known/security.txt") || strings.HasSuffix(path, "/server/security") || strings.HasSuffix(path, "/security"))
}

func isMaintenanceReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func (h *SearchHandler) serveMaintenanceCachedRead(w http.ResponseWriter, r *http.Request, next http.Handler, status *maintenance.MaintenanceStatus) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	proxyResponse := strings.HasSuffix(path, "/proxy/videos") || strings.HasSuffix(path, "/proxy/thumbnails")
	if proxyResponse || status.Reason != "database_connection" || h.store == nil || !h.store.ReadCacheAvailable() || !isMaintenanceReadMethod(r.Method) {
		return false
	}
	ctx, cacheState := dbstore.WithCacheState(r.Context())
	buffered := httptest.NewRecorder()
	next.ServeHTTP(buffered, r.WithContext(ctx))
	if cacheState.IsUnavailable() {
		writeMaintenanceResponse(h, w, r, status)
		return true
	}
	copyRecordedResponse(w, buffered)
	return true
}

func copyRecordedResponse(w http.ResponseWriter, response *httptest.ResponseRecorder) {
	for key, values := range response.Header() {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(response.Code)
	_, _ = w.Write(response.Body.Bytes())
}

func writeMaintenanceResponse(h *SearchHandler, w http.ResponseWriter, r *http.Request, status *maintenance.MaintenanceStatus) {
	setMaintenanceHeaders(h, w, status)
	if !maintenanceResponseWantsHTML(r) {
		writeMaintenanceJSON(w, status)
		return
	}
	writeMaintenanceHTML(h, w, r, status)
}

func maintenanceResponseWantsHTML(r *http.Request) bool {
	return !strings.HasPrefix(r.URL.Path, "/api/") && detectResponseFormat(r) == "text/html"
}

func setMaintenanceHeaders(h *SearchHandler, w http.ResponseWriter, status *maintenance.MaintenanceStatus) {
	w.Header().Set("Retry-After", strconv.Itoa(h.maintenanceRetryAfterSeconds()))
	w.Header().Set("X-Maintenance-Mode", "true")
	w.Header().Set("X-Maintenance-Reason", status.Reason)
}

func writeMaintenanceJSON(w http.ResponseWriter, status *maintenance.MaintenanceStatus) {
	WriteJSON(w, http.StatusServiceUnavailable, map[string]interface{}{
		"ok": false, "error": CodeMaintenance, "message": MsgMaintenance,
		"details": map[string]interface{}{
			"reason": status.Reason, "self_healing": status.SelfHealing.Enabled,
			"exhausted": status.SelfHealing.Exhausted,
		},
	})
}

func writeMaintenanceHTML(h *SearchHandler, w http.ResponseWriter, r *http.Request, status *maintenance.MaintenanceStatus) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	lang := resolveLocale(r)
	label := func(key string) string { return template.HTMLEscapeString(i18n.Translate(lang, key)) }
	attemptMessage := maintenanceAttemptMessage(h, status, lang, label)
	writeMaintenanceHTMLBody(w, h.appConfig.Server.Branding.Title, lang, i18n.Direction(lang),
		label("healthz.status_maintenance"), template.HTMLEscapeString(localizedMaintenanceMessage(lang, status)),
		attemptMessage, label("healthz.maintenance_operator_help"))
}

func maintenanceAttemptMessage(h *SearchHandler, status *maintenance.MaintenanceStatus, lang string, label func(string) string) string {
	if status.SelfHealing.Exhausted {
		return template.HTMLEscapeString(i18n.TranslateFormat(lang, "healthz.maintenance_attempts_exhausted", "attempts", status.SelfHealing.Attempts))
	}
	return fmt.Sprintf("%s: %d. %s %d%s.", label("healthz.maintenance_attempts"), status.SelfHealing.Attempts,
		label("healthz.maintenance_retry_after"), h.maintenanceRetryAfterSeconds(), label("healthz.seconds_suffix"))
}

func writeMaintenanceHTMLBody(w http.ResponseWriter, title, lang, dir, statusLabel, message, attemptMessage, operatorHelp string) {
	if _, err := fmt.Fprintf(w, `<!DOCTYPE html>
<html lang="%s" dir="%s">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <meta name="robots" content="noindex,nofollow">
    <title>%s - %s</title>
    <link rel="stylesheet" href="/static/css/common.css">
</head>
<body class="maintenance-page">
    <div class="maintenance">
        <h1 class="maintenance-title">%s</h1>
        <p class="maintenance-message">%s</p>
        <p class="maintenance-message">%s</p>
        <p class="maintenance-message">%s</p>
    </div>
</body>
</html>`, template.HTMLEscapeString(lang), template.HTMLEscapeString(dir), statusLabel,
		template.HTMLEscapeString(title), statusLabel, message, attemptMessage, operatorHelp); err != nil {
		return
	}
}

// AgeVerifyMiddleware checks for age verification cookie
func (h *SearchHandler) AgeVerifyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip age check for static files, health checks, and age verification endpoints
		path := r.URL.Path
		if strings.HasPrefix(path, "/static/") || strings.HasPrefix(path, "/branding/") ||
			strings.HasPrefix(path, "/api/") ||
			path == "/sw.js" || path == "/manifest.json" ||
			path == "/healthz" ||
			path == "/robots.txt" ||
			path == "/llms.txt" ||
			path == "/.well-known/llms.txt" ||
			path == "/age-verify" {
			next.ServeHTTP(w, r)
			return
		}

		// Check for age verification cookie
		cookie, err := r.Cookie(ageVerifyCookieName)
		if err != nil || cookie.Value != "1" {
			// Redirect to age verification page. The target path+query must be
			// percent-encoded before being embedded as the "redirect" query
			// value — an unescaped "?" (e.g. "/search?q=Test") produces a
			// malformed Location header with an ambiguous nested query string
			// that Chrome rejects outright as net::ERR_FAILED, even though
			// lenient clients like curl still follow it.
			redirect := r.URL.Path
			if r.URL.RawQuery != "" {
				redirect += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, "/age-verify?redirect="+url.QueryEscape(redirect), http.StatusFound)
			return
		}

		// Renew cookie on each visit
		h.setAgeVerifyCookie(w, r)

		next.ServeHTTP(w, r)
	})
}

// AgeVerifyPage shows the age verification gate
func (h *SearchHandler) AgeVerifyPage(w http.ResponseWriter, r *http.Request) {
	// If already verified, redirect to home or specified redirect
	cookie, err := r.Cookie(ageVerifyCookieName)
	if err == nil && cookie.Value == "1" {
		redirect := httputil.QueryTextValue(r, "redirect")
		redirect = safeLocalRedirect(redirect)
		http.Redirect(w, r, redirect, http.StatusFound)
		return
	}

	redirect := safeLocalRedirect(httputil.QueryTextValue(r, "redirect"))

	h.renderResponse(w, r, "age-verify", map[string]interface{}{
		"Title":    "Age Verification - " + h.appConfig.Server.Branding.Title,
		"Theme":    h.getRequestTheme(r),
		"Redirect": redirect,
	})
}

// AgeVerifySubmit handles the age verification form submission
func (h *SearchHandler) AgeVerifySubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Redirect(w, r, "/age-verify", http.StatusFound)
		return
	}

	// Set the age verification cookie
	h.setAgeVerifyCookie(w, r)

	// Redirect to the original destination
	redirect := httputil.FormTextValue(r, "redirect")
	redirect = safeLocalRedirect(redirect)

	http.Redirect(w, r, redirect, http.StatusFound)
}

// AnnouncementDismiss handles POST /server/announcements/dismiss per AI.md PART 16
// "Site Banner" — the zero-JS dismissal flow. Appends the submitted id to the
// dismissed_announcements cookie (comma-separated, JS-readable so the
// progressive-enhancement handler in app.js can update it client-side too)
// and redirects back to return_to (same-site relative paths only, as with
// /server/consent). CSRF is enforced globally by newCSRFMiddleware.
func (h *SearchHandler) AnnouncementDismiss(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		if IsRequestBodyTooLarge(err) {
			h.RequestBodyTooLarge(w, r)
			return
		}
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		return
	}

	id := strings.TrimSpace(httputil.PostFormTextValue(r, "id"))
	if id != "" && !GPCOptOut(r) {
		dismissed := dismissedAnnouncementIDs(r)
		if dismissed == nil {
			dismissed = make(map[string]bool)
		}
		dismissed[id] = true

		ids := make([]string, 0, len(dismissed))
		for existing := range dismissed {
			ids = append(ids, existing)
		}
		sort.Strings(ids)

		secure := urlvar.SecureCookieRequest(r)
		http.SetCookie(w, &http.Cookie{
			Name:     "dismissed_announcements",
			Value:    url.QueryEscape(strings.Join(ids, ",")),
			Path:     "/",
			MaxAge:   31536000,
			Secure:   secure,
			SameSite: http.SameSiteLaxMode,
		})
	}

	target := safeReturnPath(httputil.PostFormTextValue(r, "return_to"), r)
	if target == "" {
		target = "/"
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// setAgeVerifyCookie sets/renews the age verification cookie per AI.md PART 11
func (h *SearchHandler) setAgeVerifyCookie(w http.ResponseWriter, r *http.Request) {
	// 30 days, with Secure flag per AI.md PART 11
	http.SetCookie(w, newSecureCookie(
		ageVerifyCookieName,
		"1",
		"/",
		ageVerifyCookieDays*24*60*60,
		urlvar.SecureCookieRequest(r),
	))
}

// BuildDateTime returns the build time formatted per AI.md PART 16
// Format: "January 2, 2006 at 15:04:05" (December 4, 2025 at 13:05:13)
func BuildDateTime() string {
	raw := version.BuildTime
	if raw == "" || raw == "unknown" {
		return "unknown"
	}

	// Try to parse common build time formats.
	// Handles both Makefile (ISO 8601 UTC) and CI (human-readable) formats.
	formats := []string{
		time.RFC3339,
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
		// CI/CD format from AI.md PART 28: "Mon Jan 02, 2006 at 15:04:05 MST"
		"Mon Jan 02, 2006 at 15:04:05 MST",
		"Mon Jan _2, 2006 at 15:04:05 MST",
		"Jan 2 2006 15:04:05",
		"Mon Jan 2 15:04:05 2006",
	}

	for _, format := range formats {
		if t, err := time.Parse(format, raw); err == nil {
			// Format per AI.md PART 16: %B %-d, %Y at %H:%M:%S
			return t.Format("January 2, 2006 at 15:04:05")
		}
	}

	// If parsing fails, return raw value
	return raw
}

// HomePage renders the main search page
// HomePage renders the home page with content negotiation per AI.md PART 16
func (h *SearchHandler) HomePage(w http.ResponseWriter, r *http.Request) {
	format := detectResponseFormat(r)

	homepage, err := homepageContent(r)
	if err != nil {
		WriteJSON(w, http.StatusInternalServerError, APIResponse{OK: false, Error: CodeServerError, Message: "Homepage content is invalid"})
		return
	}

	switch format {
	case "application/json":
		WriteJSON(w, http.StatusOK, APIResponse{OK: true, Data: homepage})

	default:
		// HTML/text response — renderResponse() applies full content negotiation
		// per AI.md PART 14: text/plain → HTML2TextConverter, browser → HTML+JS
		h.renderResponse(w, r, "home", map[string]interface{}{
			"JavaScriptComponents": []string{"search-preferences", "search-autocomplete", "recent-searches"},
			"Title":                homepage.Title,
			"Description":          homepage.Description,
			"Badge":                homepage.Badge,
			"LeadComponent":        homepage.LeadComponent,
			"Actions":              homepage.Actions,
			"Stats":                homepage.Stats,
			"Sections":             homepage.Sections,
			"Theme":                h.getRequestTheme(r),
			"BuildDateTime":        BuildDateTime(),
		})
	}
}

// SearchPage renders search results with content negotiation per AI.md PART 16
type searchPageRequest struct {
	requestStart           time.Time
	query                  string
	searchQuery            string
	parsed                 engine.ParsedQuery
	engineNames            []string
	format                 string
	page                   int
	resultsPerPageOverride int
	infiniteScroll         bool
	previewFirst           bool
}

func (h *SearchHandler) searchPageRequest(w http.ResponseWriter, r *http.Request) (searchPageRequest, bool) {
	state := searchPageRequest{requestStart: time.Now(), page: 1}
	state.query = strings.TrimSpace(httputil.QueryTextValue(r, "q"))
	if state.query == "" {
		http.Redirect(w, r, "/", http.StatusFound)
		return state, false
	}
	state.parsed = h.engineMgr.ParseBangs(state.query)
	state.searchQuery = strings.TrimSpace(state.parsed.Query)
	if state.searchQuery == "" {
		http.Redirect(w, r, "/", http.StatusFound)
		return state, false
	}
	if !httputil.IsHeadRequest(r) {
		h.recordRecentSearch(state.query)
	}
	state.engineNames = requestEngineNames(r, state.parsed.Engines, h.engineMgr.ListEngines())
	state.format = detectResponseFormat(r)
	if page := httputil.QueryTextValue(r, "page"); page != "" {
		if parsed, err := strconv.Atoi(page); err == nil && parsed > 0 {
			state.page = parsed
		}
	}
	if count, err := strconv.Atoi(h.getRequestResultsPerPage(r)); err == nil {
		if count == 0 {
			state.infiniteScroll = true
		} else {
			state.resultsPerPageOverride = count
		}
	}
	state.previewFirst = h.getRequestPreviewFirst(w, r)
	return state, true
}

func (h *SearchHandler) SearchPage(w http.ResponseWriter, r *http.Request) {
	state, ok := h.searchPageRequest(w, r)
	if !ok {
		return
	}
	if state.format == "text/html" {
		h.renderHTMLSearchPage(w, r, state)
		return
	}
	h.renderNonBrowserSearchPage(w, r, state)
}

type htmlSearchView struct {
	results            *model.SearchResponse
	pageResults        []model.VideoResult
	resultCountFormats []string
	favoriteURLs       map[string]bool
	relatedSearches    []string
	spellSuggestion    string
	enginesParam       string
	sessionID          string
	filterOpts         engine.ResultFilterOptions
	engineSelectionSet bool
	hasMore            bool
	nextPage           int
}

func (h *SearchHandler) htmlSearchTemplateData(r *http.Request, state searchPageRequest, view htmlSearchView) map[string]interface{} {
	locale := resolveLocale(r)
	filterDuration := effectiveFilterValue(r, "duration", "vidveil_pref_default_duration", "")
	filterSort := effectiveFilterValue(r, "sort", "vidveil_pref_default_sort", "")
	return map[string]interface{}{
		"JavaScriptComponents": []string{"search-preferences", "search-autocomplete", "recent-searches", "search-results", "search-fallback", "search-stream", "video-previews"},
		"JavaScriptPages":      []string{"search"},
		"Title":                state.query + " - " + h.appConfig.Server.Branding.Title, "Query": state.query, "SearchQuery": state.searchQuery,
		"Results": view.pageResults, "TotalResults": view.results.Pagination.Total,
		"FavoriteURLs": view.favoriteURLs,
		"CurrentPath":  r.URL.RequestURI(), "EnginesUsed": view.results.Data.EnginesUsed,
		"SearchTime":         humanformat.Duration(time.Duration(view.results.Data.SearchTimeMS)*time.Millisecond, locale),
		"ResultCountFormats": view.resultCountFormats, "Theme": h.getRequestTheme(r),
		"HasBang": state.parsed.HasBang, "BangEngines": state.parsed.Engines,
		"RelatedSearches": view.relatedSearches, "SpellSuggestion": view.spellSuggestion, "EnginesParam": view.enginesParam,
		"FilterDuration": filterDuration, "FilterQuality": httputil.QueryTextValue(r, "quality"), "FilterSort": filterSort,
		"Duration": filterDuration, "Sort": filterSort,
		"GridDensity":     preferenceCookieValue(r, "vidveil_pref_grid_density", "default"),
		"ThumbnailSize":   preferenceCookieValue(r, "vidveil_pref_thumbnail_size", "medium"),
		"AutoplayPreview": preferenceCookieValue(r, "vidveil_pref_autoplay_preview", "1") == "1",
		"PreviewDelay":    preferenceCookieValue(r, "vidveil_pref_preview_delay", "0"), "ShowAIContent": requestShowAIContent(r),
		"MinQuality": view.filterOpts.MinQuality, "MinDuration": view.filterOpts.UserMinDuration,
		"SelectedEngines": state.engineNames, "EngineSelectionSet": view.engineSelectionSet,
		"PreviewFirst": state.previewFirst, "OpenNewTab": h.getRequestOpenNewTab(r),
		"Page": state.page, "PrevPage": state.page - 1, "NextPage": view.nextPage,
		"PrevURL": searchPaginationURL(r, state.page-1), "PageURL": searchPaginationURL(r, state.page), "NextURL": searchPaginationURL(r, view.nextPage),
		"HasMore": view.hasMore, "InfiniteScroll": state.infiniteScroll, "SearchSessionID": view.sessionID,
		"Version": version.GetVersion(), "BuildDateTime": BuildDateTime(),
	}
}

func (h *SearchHandler) renderHTMLSearchPage(w http.ResponseWriter, r *http.Request, state searchPageRequest) {
	related := h.engineMgr.GetValidatedRelatedSearches(state.searchQuery, 8)
	spellSuggestion := h.engineMgr.SpellCorrect(state.searchQuery)
	enginesParam := selectedEngineParam(r, state.parsed.Engines, state.engineNames)
	sessionID := newSearchSessionID()
	filterOpts := parseResultFilterOptions(r)
	searchCtx, cancel := searchPageContext(h.searchContext(r, withRequestSearchPreferences(r.Context(), r)))
	results := h.engineMgr.SearchWithOperators(searchCtx, state.searchQuery, state.page, state.engineNames, state.parsed.ExactPhrases,
		state.parsed.Exclusions, state.parsed.RequiredTerms, state.previewFirst, sessionID, state.resultsPerPageOverride, filterOpts)
	cancel()
	results.Data.SearchTimeMS = time.Since(state.requestStart).Milliseconds()
	results.Data.InvalidBang = state.parsed.InvalidBang
	h.recordSearchMetrics(results)
	if isSearchOverloaded(results) {
		h.renderSearchOverloadPage(w, r, state.query, state.searchQuery, state.page)
		return
	}
	pageResults := results.Data.Results
	resultCountFormats := formatResultCountFormats(maxInt(1000, results.Pagination.Total), resolveLocale(r))
	hasMore := results.Pagination.Limit > 0 && len(pageResults) >= results.Pagination.Limit
	nextPage := state.page + 1
	favoriteURLs := h.searchFavorites(w, r)
	_, engineSelectionSet := requestEngineSelection(r, h.engineMgr.ListEngines())
	if _, explicit := r.URL.Query()["engines"]; explicit || len(state.parsed.Engines) > 0 {
		engineSelectionSet = true
	}
	view := htmlSearchView{
		results: results, pageResults: pageResults, resultCountFormats: resultCountFormats,
		favoriteURLs:    favoriteURLs,
		relatedSearches: related, spellSuggestion: spellSuggestion, enginesParam: enginesParam,
		sessionID: sessionID, filterOpts: filterOpts, engineSelectionSet: engineSelectionSet,
		hasMore: hasMore, nextPage: nextPage,
	}
	h.renderResponse(w, r, "search", h.htmlSearchTemplateData(r, state, view))
}

func selectedEngineParam(r *http.Request, parsedEngines, engineNames []string) string {
	if len(parsedEngines) > 0 {
		return strings.Join(parsedEngines, ",")
	}
	if _, present := r.URL.Query()["engines"]; !present {
		return ""
	}
	if len(engineNames) == 0 {
		return "__all__"
	}
	return strings.Join(engineNames, ",")
}

func (h *SearchHandler) recordSearchMetrics(results *model.SearchResponse) {
	if h.metrics == nil {
		return
	}
	h.metrics.IncrementSearches()
	h.metrics.RecordSearchResult(time.Duration(results.Data.SearchTimeMS)*time.Millisecond, len(results.Data.Results))
}

func (h *SearchHandler) searchFavorites(w http.ResponseWriter, r *http.Request) map[string]bool {
	favoriteURLs := make(map[string]bool)
	ownerID, _ := h.ownerID(w, r, false, false)
	if ownerID == "" {
		return favoriteURLs
	}
	stored, err := h.listFavorites(ownerID)
	if err != nil {
		return favoriteURLs
	}
	for _, favorite := range stored {
		favoriteURLs[favorite.URL] = true
	}
	return favoriteURLs
}

func (h *SearchHandler) renderNonBrowserSearchPage(w http.ResponseWriter, r *http.Request, state searchPageRequest) {
	searchCtx := h.searchContext(r, withRequestSearchPreferences(r.Context(), r))
	results := h.engineMgr.SearchWithOperators(searchCtx, state.searchQuery, state.page, state.engineNames, state.parsed.ExactPhrases,
		state.parsed.Exclusions, state.parsed.RequiredTerms, state.previewFirst, "", state.resultsPerPageOverride, parseResultFilterOptions(r))
	results.Data.SearchTimeMS = time.Since(state.requestStart).Milliseconds()
	results.Data.InvalidBang = state.parsed.InvalidBang
	h.recordSearchMetrics(results)
	if isSearchOverloaded(results) {
		if state.format == "application/json" {
			h.writeSearchOverloadJSON(w)
		} else {
			h.renderSearchOverloadPage(w, r, state.query, state.searchQuery, state.page)
		}
		return
	}
	if state.format == "application/json" {
		WriteJSON(w, http.StatusOK, map[string]interface{}{
			"query": state.query, "search_query": state.searchQuery, "results": results.Data.Results,
			"engines_used": results.Data.EnginesUsed, "search_time": results.Data.SearchTimeMS,
			"has_bang": state.parsed.HasBang, "invalid_bang": state.parsed.InvalidBang,
		})
		return
	}
	h.renderTextSearchPage(w, r, state, results)
}

func (h *SearchHandler) renderTextSearchPage(w http.ResponseWriter, r *http.Request, state searchPageRequest, results *model.SearchResponse) {
	related := h.engineMgr.GetValidatedRelatedSearches(state.searchQuery, 8)
	spellSuggestion := h.engineMgr.SpellCorrect(state.searchQuery)
	sources, allSourcesSelected := searchSourceOptions(r, state.parsed.Engines, h.engineMgr.ListEngines())
	_, engineSelectionSet := requestEngineSelection(r, h.engineMgr.ListEngines())
	if _, explicit := r.URL.Query()["engines"]; explicit || len(state.parsed.Engines) > 0 {
		engineSelectionSet = true
	}
	filterOpts := parseResultFilterOptions(r)
	locale := resolveLocale(r)
	filterDuration := effectiveFilterValue(r, "duration", "vidveil_pref_default_duration", "")
	filterSort := effectiveFilterValue(r, "sort", "vidveil_pref_default_sort", "")
	h.renderResponse(w, r, "search", map[string]interface{}{
		"JavaScriptComponents": []string{"search-preferences", "search-autocomplete", "recent-searches", "search-results", "search-fallback", "search-stream", "video-previews"},
		"JavaScriptPages":      []string{"search"},
		"Title":                state.query + " - " + h.appConfig.Server.Branding.Title, "Query": state.query, "SearchQuery": state.searchQuery,
		"TotalResults": results.Pagination.Total, "EnginesUsed": results.Data.EnginesUsed,
		"SearchTime":         humanformat.Duration(time.Duration(results.Data.SearchTimeMS)*time.Millisecond, locale),
		"ResultCountFormats": formatResultCountFormats(maxInt(1000, results.Pagination.Total), locale),
		"Theme":              h.getRequestTheme(r), "HasBang": state.parsed.HasBang, "BangEngines": state.parsed.Engines,
		"RelatedSearches": related, "SpellSuggestion": spellSuggestion,
		"EnginesParam": httputil.QueryTextValue(r, "engines"), "Sources": sources, "AllSourcesSelected": allSourcesSelected,
		"FilterDuration": filterDuration, "FilterQuality": httputil.QueryTextValue(r, "quality"), "FilterSort": filterSort,
		"Duration": filterDuration, "Sort": filterSort,
		"GridDensity":     preferenceCookieValue(r, "vidveil_pref_grid_density", "default"),
		"ThumbnailSize":   preferenceCookieValue(r, "vidveil_pref_thumbnail_size", "medium"),
		"AutoplayPreview": preferenceCookieValue(r, "vidveil_pref_autoplay_preview", "1") == "1",
		"PreviewDelay":    preferenceCookieValue(r, "vidveil_pref_preview_delay", "0"), "ShowAIContent": requestShowAIContent(r),
		"MinQuality": filterOpts.MinQuality, "MinDuration": filterOpts.UserMinDuration,
		"SelectedEngines":    requestEngineNames(r, state.parsed.Engines, h.engineMgr.ListEngines()),
		"EngineSelectionSet": engineSelectionSet, "PreviewFirst": state.previewFirst,
		"OpenNewTab": h.getRequestOpenNewTab(r), "InfiniteScroll": state.infiniteScroll,
		"Version": version.GetVersion(), "BuildDateTime": BuildDateTime(),
	})
}

// PreferencesPage renders user preferences with content negotiation per AI.md PART 16
func (h *SearchHandler) PreferencesPage(w http.ResponseWriter, r *http.Request) {
	format := detectResponseFormat(r)
	if httputil.QueryTextValue(r, "consent_required") == "1" {
		w.Header().Set("X-Preference-Consent-Required", "1")
	}

	engines := h.engineMgr.ListEngines()

	switch format {
	case "application/json":
		// JSON response for API clients
		WriteJSON(w, http.StatusOK, map[string]interface{}{
			"title":   "Preferences",
			"engines": engines,
			"theme":   h.getRequestTheme(r),
		})

	default:
		data := h.preferencePageData(w, r)
		h.renderResponse(w, r, "preferences", data)
	}
}

func (h *SearchHandler) renderPreferenceSyncPage(w http.ResponseWriter, r *http.Request) {
	query := h.exportablePreferenceQuery(r)
	importURL := ""
	importURL = urlvar.BuildPageURL(r, "/server/preferences/sync/import") + "?" + query
	data := h.preferencePageData(w, r)
	data["PreferenceExportURL"] = importURL
	data["PreferenceExportCode"] = base64.RawURLEncoding.EncodeToString([]byte(query))
	h.renderResponse(w, r, "preferences-sync", data)
}

func (h *SearchHandler) preferencePageData(w http.ResponseWriter, r *http.Request) map[string]interface{} {
	languages := enabledPreferenceLanguages(h.appConfig.Server.I18N.AvailableLanguages)
	engines := h.preferenceEngines(r)
	favCount := h.preferenceFavoritesCount(w, r)
	return map[string]interface{}{
		"Title":                 "Preferences - " + h.appConfig.Server.Branding.Title,
		"Theme":                 h.getRequestTheme(r),
		"Lang":                  h.effectivePreferences(r).Lang,
		"PreferenceLang":        explicitPreferenceLanguage(r),
		"DetectedLocaleName":    preferenceLocaleName(h.effectivePreferences(r).Lang),
		"Languages":             languages,
		"Prefs":                 h.effectivePreferences(r).Prefs,
		"CCPAOptedOut":          hasCCPAOptOut(r),
		"ConsentGiven":          hasConsentCookie(r),
		"ConsentPreferences":    consentPreferencesEnabled(r, false),
		"ConsentRequiredNotice": httputil.QueryTextValue(r, "consent_required") == "1",
		"AnalyticsConsent":      consentAnalyticsEnabled(r),
		"DataSold":              h.appConfig.Server.Privacy.Data.Sold,
		"Engines":               engines,
		"ResultsPerPage":        h.getRequestResultsPerPage(r),
		"OpenNewTab":            h.getRequestOpenNewTab(r),
		"FavoritesCount":        favCount,
		"CSRFToken":             cSRFTokenFromRequest(r),
		"PreferencePages":       pagesForHub("preferences", h.appConfig),
		"BuildDateTime":         BuildDateTime(),
		"ReturnTo":              safeReturnPath(r.Referer(), r),
		"CancelURL":             preferenceRedirect(r),
		"ActiveNav":             "preferences",
	}
}

func enabledPreferenceLanguages(enabledLanguages []string) []i18n.LocaleInfo {
	languages := make([]i18n.LocaleInfo, 0, len(enabledLanguages))
	for _, locale := range i18n.SupportedLanguageRegistry {
		for _, enabled := range enabledLanguages {
			if locale.Code == enabled {
				languages = append(languages, locale)
				break
			}
		}
	}
	if len(languages) == 0 {
		languages = append(languages, i18n.SupportedLanguageRegistry...)
	}
	return languages
}

func (h *SearchHandler) preferenceEngines(r *http.Request) []model.EngineInfo {
	var engines []model.EngineInfo
	if h.engineMgr != nil {
		engines = h.engineMgr.ListEngines()
	}
	if selected, configured := requestEngineSelection(r, engines); configured {
		for i := range engines {
			_, engines[i].Enabled = selected[engines[i].Name]
		}
	} else {
		for i := range engines {
			engines[i].Enabled = true
		}
	}
	return engines
}

func (h *SearchHandler) preferenceFavoritesCount(w http.ResponseWriter, r *http.Request) int {
	// Favorites count is server-authoritative (server.db, see favorites.go)
	// per AI.md PART 16/32 — never derived from client-side localStorage.
	ownerID, _ := h.ownerID(w, r, false, false)
	favs, err := h.listFavorites(ownerID)
	if err != nil {
		return 0
	}
	return len(favs)
}

func explicitPreferenceLanguage(r *http.Request) string {
	if value := strings.TrimSpace(httputil.QueryTextValue(r, "lang")); value != "" {
		if locale, ok := canonicalPreferenceLang(value); ok {
			return locale
		}
		return "auto"
	}
	if locale, ok := canonicalPreferenceLang(preferenceCookieValue(r, "lang", "")); ok {
		return locale
	}
	return "auto"
}

func preferenceLocaleName(code string) string {
	if locale, ok := i18n.LocaleInfoFor(code); ok {
		return locale.NativeName
	}
	return "English"
}

func requestEngineSelection(r *http.Request, engines []model.EngineInfo) (map[string]bool, bool) {
	c, err := r.Cookie(engineSelectionCookieName)
	if err != nil || c.Value != "1" {
		return nil, false
	}
	selected := make(map[string]bool, len(engines))
	if packed, err := r.Cookie(engineSelectionValueCookieName); err == nil {
		if packed.Value == "none" {
			return selected, true
		}
		if compactEngineSelectionPattern.MatchString(packed.Value) {
			decoded, ok := decodeEngineSelection(packed.Value, engines)
			if ok {
				return decoded, true
			}
			return nil, false
		}
		if packed.Value != "" {
			allowed := make(map[string]struct{}, len(engines))
			for _, info := range engines {
				allowed[info.Name] = struct{}{}
			}
			for _, name := range strings.Split(packed.Value, ".") {
				if _, ok := allowed[name]; ok {
					selected[name] = true
				}
			}
			return selected, true
		}
	}
	// Read the per-engine cookies written by earlier versions until the
	// browser next saves preferences in the compact format.
	for _, info := range engines {
		if preferenceCookieValue(r, "vidveil_pref_engine_"+info.Name, "0") == "1" {
			selected[info.Name] = true
		}
	}
	if len(selected) == 0 {
		return nil, false
	}
	return selected, true
}

func encodeEngineSelection(selected map[string]struct{}, engines []model.EngineInfo) string {
	if len(selected) == 0 {
		return "none"
	}
	ordered := append([]model.EngineInfo(nil), engines...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })
	bits := make([]byte, (len(ordered)+7)/8)
	for i, engine := range ordered {
		if _, ok := selected[engine.Name]; ok {
			bits[i/8] |= 1 << uint(i%8)
		}
	}
	digest := sha256.Sum256([]byte(strings.Join(engineNames(ordered), "\n")))
	return "b" + hex.EncodeToString(digest[:4]) + hex.EncodeToString(bits)
}

func decodeEngineSelection(packed string, engines []model.EngineInfo) (map[string]bool, bool) {
	if !compactEngineSelectionPattern.MatchString(packed) || len(packed)%2 != 1 {
		return nil, false
	}
	ordered := append([]model.EngineInfo(nil), engines...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })
	digest := sha256.Sum256([]byte(strings.Join(engineNames(ordered), "\n")))
	if strings.TrimPrefix(packed, "b")[:8] != hex.EncodeToString(digest[:4]) {
		return nil, false
	}
	bits, err := hex.DecodeString(strings.TrimPrefix(packed, "b")[8:])
	if err != nil || len(bits) != (len(engines)+7)/8 {
		return nil, false
	}
	selected := make(map[string]bool)
	for i, engine := range ordered {
		if bits[i/8]&(1<<uint(i%8)) != 0 {
			selected[engine.Name] = true
		}
	}
	return selected, true
}

func engineNames(engines []model.EngineInfo) []string {
	names := make([]string, len(engines))
	for i, engine := range engines {
		names[i] = engine.Name
	}
	return names
}

func engineNamesFromSelection(selected map[string]bool) []string {
	names := make([]string, 0, len(selected))
	for name, enabled := range selected {
		if enabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func requestEngineNames(r *http.Request, bangEngines []string, engines []model.EngineInfo) []string {
	if len(bangEngines) > 0 {
		return bangEngines
	}
	if values, present := httputil.QueryTextParameter(r, "engines"); present {
		return explicitRequestEngineNames(values, engines)
	}
	if selected, configured := requestEngineSelection(r, engines); configured {
		return configuredEngineNames(selected)
	}
	return nil
}

func explicitRequestEngineNames(values []string, engines []model.EngineInfo) []string {
	names, hasAll := parseRequestedEngineNames(values)
	if hasAll && requestsAllEnabledEngines(names, engines) {
		return nil
	}
	if len(names) == 0 {
		return nil
	}
	if len(names) > 1 {
		return filterExplicitEngineNames(names)
	}
	return names
}

func parseRequestedEngineNames(values []string) ([]string, bool) {
	var names []string
	hasAll := false
	for _, value := range values {
		for _, name := range strings.Split(value, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			if name == "__all__" {
				hasAll = true
				continue
			}
			names = append(names, name)
		}
	}
	return names, hasAll
}

func requestsAllEnabledEngines(names []string, engines []model.EngineInfo) bool {
	requested := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name != "__none__" {
			requested[name] = struct{}{}
		}
	}
	available := 0
	for _, item := range engines {
		if !item.Enabled || !item.Available {
			continue
		}
		available++
		if _, ok := requested[item.Name]; !ok {
			return false
		}
	}
	return len(requested) == available
}

func filterExplicitEngineNames(names []string) []string {
	filtered := make([]string, 0, len(names))
	for _, name := range names {
		if name != "__none__" {
			filtered = append(filtered, name)
		}
	}
	if len(filtered) == 0 {
		return []string{"__none__"}
	}
	return filtered
}

func configuredEngineNames(selected map[string]bool) []string {
	var names []string
	for name, enabled := range selected {
		if enabled {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return []string{"__none__"}
	}
	return names
}

type searchSourceOption struct {
	Name        string
	DisplayName string
	Selected    bool
}

func searchSourceOptions(r *http.Request, bangEngines []string, engines []model.EngineInfo) ([]searchSourceOption, bool) {
	selectedNames := requestEngineNames(r, bangEngines, engines)
	selected := make(map[string]struct{}, len(selectedNames))
	maxTier := 0
	for _, name := range selectedNames {
		switch name {
		case "tier1":
			if maxTier == 0 || maxTier > 1 {
				maxTier = 1
			}
		case "tier12":
			if maxTier == 0 || maxTier > 2 {
				maxTier = 2
			}
		case "__none__":
		default:
			selected[name] = struct{}{}
		}
	}
	explicitSelection := len(selectedNames) > 0
	allSourcesSelected := true
	options := make([]searchSourceOption, 0, len(engines))
	for _, engine := range engines {
		if !engine.Enabled || !engine.Available {
			continue
		}
		isSelected := !explicitSelection
		if explicitSelection {
			switch {
			case maxTier > 0:
				isSelected = engine.Tier <= maxTier
			case len(selected) == 0:
				isSelected = false
			default:
				_, isSelected = selected[engine.Name]
			}
		}
		allSourcesSelected = allSourcesSelected && isSelected
		options = append(options, searchSourceOption{Name: engine.Name, DisplayName: engine.DisplayName, Selected: isSelected})
	}
	sort.Slice(options, func(i, j int) bool {
		if options[i].DisplayName == options[j].DisplayName {
			return options[i].Name < options[j].Name
		}
		return options[i].DisplayName < options[j].DisplayName
	})
	return options, allSourcesSelected
}

// getRequestResultsPerPage returns the user's results-per-page preference from
// their cookie — server-authoritative per IDEA.md "Search Settings" (the
// server, not client-side JS, decides how many results to send). "0" means
// "Infinite scroll" and is the default. Set by PreferencesSave for
// no-JS clients and mirrored into the cookie by the JS preferences form too.
func (h *SearchHandler) getRequestResultsPerPage(r *http.Request) string {
	if c, err := r.Cookie(resultsPerPageCookieName); err == nil {
		switch c.Value {
		case "0", "20", "50", "100":
			return c.Value
		}
	}
	return "0"
}

// getRequestOpenNewTab returns the user's open-links-in-new-tab preference
// from their cookie (set by PreferencesSave for no-JS clients), falling back
// to the JavaScript UI default of true (see components/search-preferences.js).
func (h *SearchHandler) getRequestOpenNewTab(r *http.Request) bool {
	if c, err := r.Cookie(openNewTabCookieName); err == nil {
		return c.Value == "1"
	}
	return true
}

// getRequestPreviewFirst returns the user's "preview first" result-ordering
// preference for the no-JS/text-browser SearchPage render path. An explicit
// `preview_first` query param (submitted by the filters.tmpl checkbox+hidden
// fallback pair — "1" checked, "0" unchecked) always wins and is persisted
// back into previewFirstCookieName so the choice survives navigating to a
// fresh search with no query param at all; otherwise falls back to the
// existing cookie, defaulting to false.
func (h *SearchHandler) getRequestPreviewFirst(w http.ResponseWriter, r *http.Request) bool {
	if v := httputil.QueryTextValue(r, "preview_first"); v == "0" || v == "1" {
		previewFirst := v == "1"
		if !GPCOptOut(r) {
			http.SetCookie(w, newSecureCookie(previewFirstCookieName, v, "/", 365*24*60*60, urlvar.SecureCookieRequest(r)))
		}
		return previewFirst
	}
	return requestPreviewFirst(r)
}

func requestPreviewFirst(r *http.Request) bool {
	if value := httputil.QueryTextValue(r, "preview_first"); value == "0" || value == "1" {
		return value == "1"
	}
	if c, err := r.Cookie(previewFirstCookieName); err == nil {
		if c.Value == "1" || c.Value == "0" {
			return c.Value == "1"
		}
	}
	return preferenceCookieValue(r, previewFirstCookieName, "1") == "1"
}

func requestShowAIContent(r *http.Request) bool {
	if values, ok := httputil.QueryTextParameter(r, "show_ai"); ok && len(values) > 0 {
		return values[len(values)-1] == "1"
	}
	return preferenceCookieValue(r, "vidveil_pref_show_ai_content", "0") == "1"
}

func withRequestSearchPreferences(ctx context.Context, r *http.Request) context.Context {
	return engine.WithShowAIContent(ctx, requestShowAIContent(r))
}

func preferenceCookieValue(r *http.Request, name, fallback string) string {
	cookie, err := r.Cookie(name)
	if err != nil {
		return fallback
	}
	value, valid := validatePreference(name, cookie.Value)
	if !valid {
		return fallback
	}
	return value
}

func effectiveFilterValue(r *http.Request, queryName, cookieName, fallback string) string {
	if values, ok := httputil.QueryTextParameter(r, queryName); ok && len(values) > 0 {
		return values[len(values)-1]
	}
	value := preferenceCookieValue(r, cookieName, fallback)
	if value == "any" {
		return ""
	}
	return value
}

// safeLocalRedirect returns target only when it is a same-site, absolute-path
// redirect target, and "/" otherwise. A bare strings.HasPrefix(target, "/")
// check is not enough: "//evil.com" and "/\evil.com" are both protocol-relative
// (browsers normalize the backslash) and would send the visitor off-site, so
// any target starting with "/", "//", or "/\" is rejected. Also rejects
// control characters, which can truncate the Location header in intermediaries.
// Used for every user-supplied ?redirect=/redirect form field (age verify and
// age-verification flows).
func safeLocalRedirect(target string) string {
	if target == "" || !strings.HasPrefix(target, "/") {
		return "/"
	}
	if strings.HasPrefix(target, "//") || strings.HasPrefix(target, "/\\") {
		return "/"
	}
	if strings.ContainsAny(target, "\r\n\t\x00") {
		return "/"
	}
	return target
}

// safeReturnPath validates a redirect target taken from either a Referer
// header (full URL) or a same-origin form/query field (bare path), and
// returns "" if the target is missing, points at a different host, isn't
// rooted at "/", or is protocol-relative ("//evil.com") — the standard
// open-redirect guards. Also rejects bouncing back into the preferences
// page/save/export/import endpoints themselves, which would defeat the point
// of remembering where the user came from. Used by PreferencesPage (capture)
// and PreferencesSave/PreferencesImport (use) so saving/closing preferences
// returns the user to their prior page for both JS and no-JS clients.
func safeReturnPath(target string, r *http.Request) string {
	if target == "" {
		return ""
	}
	u, err := url.Parse(target)
	if err != nil {
		return ""
	}
	if u.Host != "" && !strings.EqualFold(u.Host, urlvar.RequestHost(r)) {
		return ""
	}
	path := u.Path
	if path == "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return ""
	}
	switch path {
	case "/server/preferences", "/server/preferences/sync", "/server/preferences/sync/import":
		return ""
	}
	if u.RawQuery != "" {
		return path + "?" + u.RawQuery
	}
	return path
}

// PreferencesSave handles the nojs/preferences.tmpl form submission, persisting
// preferences as cookies for JavaScript and no-JavaScript clients.
func (h *SearchHandler) PreferencesSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	if err := parsePreferenceForm(r); err != nil {
		if IsRequestBodyTooLarge(err) {
			h.RequestBodyTooLarge(w, r)
			return
		}
		SendLocalizedError(w, r, CodeBadRequest, "error.invalid_input")
		return
	}
	if r.PostForm.Get("action") == "reset" {
		resetPreferenceCookies(w, r)
		writePreferenceRedirect(w, r)
		return
	}
	values := requestedPreferenceValues(r.PostForm)
	result := h.applyPreferences(w, r, values)
	h.applyWebConsent(w, r, r.PostForm)
	if !h.applyEngineSelectionPreferences(w, r, values, &result) {
		return
	}
	h.writePreferenceSaveResult(w, r, result)
}

func parsePreferenceForm(r *http.Request) error {
	if err := r.ParseForm(); err != nil {
		return err
	}
	httputil.NormalizeFormValues(r.PostForm)
	return nil
}

func requestedPreferenceValues(form url.Values) url.Values {
	values := url.Values{}
	for name, value := range form {
		if name == "theme" || name == "lang" || strings.HasPrefix(name, "vidveil_pref_") || name == "consent_form" || name == "consent_preferences" || name == "consent_analytics" {
			values[name] = value
		}
	}
	return values
}

func (h *SearchHandler) applyEngineSelectionPreferences(w http.ResponseWriter, r *http.Request, values url.Values, result *preferenceResult) bool {
	if r.PostForm.Get("engines_selection_set") != "1" {
		return true
	}
	if GPCOptOut(r) || !preferencesConsentForWrite(r, r.PostForm) {
		result.ConsentRequired = true
		result.Ignored = append(result.Ignored, "engines")
		return true
	}
	if h.engineMgr == nil {
		writePreferenceRedirect(w, r)
		return false
	}
	h.saveEngineSelection(w, r, values)
	return true
}

func (h *SearchHandler) saveEngineSelection(w http.ResponseWriter, r *http.Request, values url.Values) {
	selected := make(map[string]struct{}, len(r.PostForm["engines"]))
	allowed := make(map[string]struct{})
	engines := h.engineMgr.ListEngines()
	for _, info := range engines {
		allowed[info.Name] = struct{}{}
	}
	engineNames := r.PostForm["engines"]
	if packed := values.Get(engineSelectionValueCookieName); packed != "" {
		engineNames = h.unpackEngineSelection(packed, engineNames, engines)
	}
	for _, name := range engineNames {
		if _, ok := allowed[name]; ok {
			selected[name] = struct{}{}
		}
	}
	h.writeEngineSelectionCookies(w, r, selected, engines)
}

func (h *SearchHandler) unpackEngineSelection(packed string, current []string, engines []model.EngineInfo) []string {
	value, ok := validatePreference(engineSelectionValueCookieName, packed)
	if !ok {
		return current
	}
	if value == "none" {
		return nil
	}
	if compactEngineSelectionPattern.MatchString(value) {
		decoded, valid := decodeEngineSelection(value, engines)
		if valid {
			return engineNamesFromSelection(decoded)
		}
		return current
	}
	return strings.Split(value, ".")
}

func (h *SearchHandler) writeEngineSelectionCookies(w http.ResponseWriter, r *http.Request, selected map[string]struct{}, engines []model.EngineInfo) {
	secure := urlvar.SecureCookieRequest(r)
	options := func(name, value string) *http.Cookie {
		return &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: 31536000, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode}
	}
	http.SetCookie(w, options(engineSelectionCookieName, "1"))
	http.SetCookie(w, options(engineSelectionValueCookieName, encodeEngineSelection(selected, engines)))
}

func (h *SearchHandler) writePreferenceSaveResult(w http.ResponseWriter, r *http.Request, result preferenceResult) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if len(result.Applied) == 0 && !result.ConsentRequired && r.PostForm.Get("consent_form") != "1" {
			SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
			return
		}
		SendOK(w, result)
		return
	}
	writePreferenceRedirectForConsent(w, r, result.ConsentRequired)
}

// exportablePreferenceQuery builds the canonical query string for the current
// request's effective theme/language and valid app preferences, per AI.md's
// "Cross-device preference sync" spec. Consent and build-stamp cookies are
// never included.
func (h *SearchHandler) exportablePreferenceQuery(r *http.Request) string {
	v := url.Values{}
	effective := h.effectivePreferences(r)
	v.Set("theme", effective.Theme)
	v.Set("lang", effective.Lang)
	for _, cookie := range r.Cookies() {
		if preferenceKeyPattern.MatchString(cookie.Name) {
			if value, ok := validatePreference(cookie.Name, cookie.Value); ok {
				v.Set(cookie.Name, value)
			}
		}
	}
	return v.Encode()
}

// PreferencesExport renders the current theme, language, and app preferences
// as a shareable full URL and short base64url code. The code/URL contains the
// preference values; nothing is stored server-side.
func (h *SearchHandler) PreferencesExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	query := h.exportablePreferenceQuery(r)
	importURL := ""
	importURL = urlvar.BuildPageURL(r, "/server/preferences/sync/import") + "?" + query
	code := base64.RawURLEncoding.EncodeToString([]byte(query))

	format := detectResponseFormat(r)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		format = "application/json"
	}
	switch format {
	case "application/json":
		data := h.effectivePreferences(r)
		SendOK(w, map[string]interface{}{"theme": data.Theme, "lang": data.Lang, "prefs": data.Prefs, "url": importURL, "code": code})
	case "text/plain":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("URL: " + importURL + "\nCode: " + code + "\n"))
	default:
		h.renderPreferenceSyncPage(w, r)
	}
}

// PreferencesSyncSave applies an imported preference code from the sync form.
func (h *SearchHandler) PreferencesSyncSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.NotFoundHandler(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		if IsRequestBodyTooLarge(err) {
			h.RequestBodyTooLarge(w, r)
			return
		}
		SendLocalizedError(w, r, CodeBadRequest, "error.invalid_input")
		return
	}
	values := importPreferenceValues(httputil.PostFormTextValue(r, "code"), httputil.QueryTextParameters(r), nil)
	result := h.applyPreferences(w, r, values)
	writePreferenceRedirectForConsent(w, r, result.ConsentRequired)
}

func importPreferenceValues(code string, query url.Values, form url.Values) url.Values {
	values := make(url.Values)
	if decoded, ok := decodePreferenceCode(code); ok {
		if parsed, err := url.ParseQuery(decoded); err == nil {
			values = parsed
		}
	}
	for _, direct := range []url.Values{form, query} {
		for key, items := range direct {
			if key == "code" || key == "redirect" || key == "csrf_token" || key == "action" {
				continue
			}
			values[key] = items
		}
	}
	return values
}

// decodePreferenceCode decodes a short sync code back into a preference query
// string. It also tolerates a pasted full import URL per AI.md's paste-a-code
// UX note.
func decodePreferenceCode(code string) (string, bool) {
	code = strings.TrimSpace(code)
	if len(code) > 2048 {
		return "", false
	}
	if idx := strings.Index(code, "?"); idx != -1 {
		code = code[idx+1:]
	}
	if code == "" {
		return "", false
	}
	if strings.Contains(code, "=") {
		padding := len(code) - len(strings.TrimRight(code, "="))
		if padding == 0 || padding > 2 {
			return code, true
		}
		decoded, err := base64.URLEncoding.DecodeString(code)
		if err != nil || !strings.Contains(string(decoded), "=") {
			return code, true
		}
		return string(decoded), true
	}
	decoded, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(code)
	}
	if err != nil {
		return "", false
	}
	return string(decoded), true
}

// PreferencesImport validates and applies guest preferences supplied either
// directly as query params or as a short base64url code. It then redirects so
// imported values do not linger in the visible URL or browser history. Values
// outside the theme/language rules or app-preference key/value rules are
// silently dropped per AI.md's "Cross-device preference sync" spec. Nothing
// is written or looked up server-side.
func (h *SearchHandler) PreferencesImport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q := importPreferenceValues(httputil.QueryTextValue(r, "code"), httputil.QueryTextParameters(r), nil)
	result := h.applyPreferences(w, r, q)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		SendOK(w, result)
		return
	}
	writePreferenceRedirectForConsent(w, r, result.ConsentRequired)
}

func preferenceRedirect(r *http.Request) string {
	if redirect := safeRelativePreferenceRedirect(httputil.FormTextValue(r, "redirect"), r); redirect != "" {
		return redirect
	}
	if referer := safeRefererPreferenceRedirect(r.Referer(), r); referer != "" {
		return referer
	}
	if r.URL.Path == "/server/preferences/sync" {
		return "/server/preferences/sync"
	}
	return "/"
}

func writePreferenceRedirect(w http.ResponseWriter, r *http.Request) {
	writePreferenceRedirectForConsent(w, r, false)
}

func writePreferenceRedirectForConsent(w http.ResponseWriter, r *http.Request, consentRequired bool) {
	w.Header().Set("Cache-Control", "no-store")
	target := preferenceRedirect(r)
	if consentRequired {
		parsed, err := url.Parse("/server/preferences")
		if err == nil {
			query := parsed.Query()
			query.Set("consent_required", "1")
			parsed.RawQuery = query.Encode()
			target = parsed.String()
		}
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}

func safeRelativePreferenceRedirect(target string, r *http.Request) string {
	if strings.ContainsAny(target, "\r\n") || strings.HasPrefix(target, "//") || strings.HasPrefix(target, "/\\") || !strings.HasPrefix(target, "/") {
		return ""
	}
	return safeReturnPath(target, r)
}

func safeRefererPreferenceRedirect(target string, r *http.Request) string {
	if strings.ContainsAny(target, "\r\n") {
		return ""
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return ""
	}
	if parsed.IsAbs() {
		proto, _, _ := urlvar.GetURLVars(r)
		if !strings.EqualFold(parsed.Scheme, proto) || !strings.EqualFold(parsed.Host, urlvar.RequestHost(r)) || parsed.User != nil {
			return ""
		}
		target = parsed.RequestURI()
	}
	return safeRelativePreferenceRedirect(target, r)
}

// FavoritesPage, FavoritesSave, FavoritesExport, FavoritesImport, and the
// FavoritesAPI* handlers live in favorites.go — server-side favorites
// storage per AI.md PART 16/32 (see that file's header comment).

// AboutPage renders the about page with content negotiation per AI.md PART 16
func (h *SearchHandler) AboutPage(w http.ResponseWriter, r *http.Request) {
	format := detectResponseFormat(r)

	ver := version.GetVersion()

	switch format {
	case "application/json":
		// JSON response for API clients
		WriteJSON(w, http.StatusOK, map[string]interface{}{
			"title":       h.appConfig.Server.Branding.Title,
			"version":     ver,
			"build_date":  BuildDateTime(),
			"description": h.appConfig.Server.Branding.Description,
		})

	default:
		// HTML/text response — renderResponse() applies full content negotiation
		// per AI.md PART 14: text/plain → HTML2TextConverter, browser → HTML+JS
		h.renderResponse(w, r, "about", map[string]interface{}{
			"Title":         "About - " + h.appConfig.Server.Branding.Title,
			"Theme":         h.getRequestTheme(r),
			"Version":       ver,
			"BuildDateTime": BuildDateTime(),
		})
	}
}

// PrivacyPage renders the privacy policy page with content negotiation per AI.md PART 16
func (h *SearchHandler) PrivacyPage(w http.ResponseWriter, r *http.Request) {
	format := detectResponseFormat(r)

	ver := version.GetVersion()

	// Echo the honored Global Privacy Control signal back on the privacy page
	// per AI.md PART 11 "Privacy Signal Headers" point 4.
	gpcHonored := GPCOptOut(r)

	switch format {
	case "application/json":
		// JSON response for API clients
		WriteJSON(w, http.StatusOK, map[string]interface{}{
			"title":       "Privacy Policy",
			"version":     ver,
			"gpc_honored": gpcHonored,
		})

	default:
		// HTML/text response — renderResponse() applies full content negotiation
		// per AI.md PART 14: text/plain → HTML2TextConverter, browser → HTML+JS
		h.renderResponse(w, r, "privacy", map[string]interface{}{
			"Title":         "Privacy Policy - " + h.appConfig.Server.Branding.Title,
			"Theme":         h.getRequestTheme(r),
			"Version":       ver,
			"BuildDateTime": BuildDateTime(),
			"GPCHonored":    gpcHonored,
		})
	}
}

// parseResultFilterOptions builds a server-authoritative engine.ResultFilterOptions
// from the search-results filter panel's GET query params (filters.tmpl:
// "duration", "quality", "sort"), per AI.md PART 16 "JavaScript enhances, it
// does not enable" — the filter panel is a plain GET form so this parsing (and
// the resulting filtering/sorting) is identical whether JS is enabled or not.
// The legacy numeric "min_quality"/"min_duration" query params (used by the
// SSE endpoint and the visitor's separate Preferences "minimum duration"
// setting) are also honored and merged in — the higher/stricter value wins.
func parseResultFilterOptions(r *http.Request) engine.ResultFilterOptions {
	opts := engine.ResultFilterOptions{
		SortBy: effectiveFilterValue(r, "sort", "vidveil_pref_default_sort", ""),
	}

	minQualityValue := preferenceCookieValue(r, "vidveil_pref_min_quality", "360")
	if values, ok := httputil.QueryTextParameter(r, "min_quality"); ok && len(values) > 0 {
		minQualityValue = values[len(values)-1]
	}
	if mq := minQualityValue; mq != "" {
		if qv, err := strconv.Atoi(mq); err == nil && qv > 0 {
			opts.MinQuality = qv
		}
	}
	switch httputil.QueryTextValue(r, "quality") {
	case "4k":
		opts.MinQuality = maxInt(opts.MinQuality, engine.Quality4K)
	case "1080":
		opts.MinQuality = maxInt(opts.MinQuality, engine.Quality1080p)
	case "720":
		opts.MinQuality = maxInt(opts.MinQuality, engine.Quality720p)
	}

	minDurationValue := preferenceCookieValue(r, "vidveil_pref_min_duration", "600")
	if values, ok := httputil.QueryTextParameter(r, "min_duration"); ok && len(values) > 0 {
		minDurationValue = values[len(values)-1]
	}
	if md := minDurationValue; md != "" {
		if mv, err := strconv.Atoi(md); err == nil && mv > 0 {
			opts.UserMinDuration = mv
		}
	}
	duration := effectiveFilterValue(r, "duration", "vidveil_pref_default_duration", "")
	switch duration {
	case "short":
		opts.MaxDuration = 599
	case "medium":
		opts.UserMinDuration = maxInt(opts.UserMinDuration, 600)
		opts.MaxDuration = 1799
	case "long":
		opts.UserMinDuration = maxInt(opts.UserMinDuration, 1800)
	}

	return opts
}

// maxInt returns the larger of two ints.
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// searchPaginationURL preserves the active search and filters while changing
// the page. Session tokens are intentionally omitted so a native link back to
// an earlier page can return the same results.
func searchPaginationURL(r *http.Request, page int) string {
	query := httputil.QueryTextParameters(r)
	query.Set("page", strconv.Itoa(page))
	query.Del("session")
	return "/search?" + query.Encode()
}

func formatResultCountFormats(maximum int, locale string) []string {
	formats := make([]string, maximum+1)
	for count := range formats {
		formats[count] = humanformat.Count(int64(count), locale)
	}
	return formats
}

// detectResponseFormat determines response format per AI.md PART 14 (Content Negotiation)
func detectResponseFormat(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if acceptsExplicit(r.Header.Get("Accept"), "text/event-stream") {
			return "text/event-stream"
		}
		if getAPIResponseFormat(r) == "text" {
			return "text/plain"
		}
		return "application/json"
	}
	if format := responseFormatFromPath(r); format != "" {
		return format
	}
	if format := responseFormatFromQuery(r); format != "" {
		return format
	}
	if format := responseFormatFromAccept(r.Header.Get("Accept")); format != "" {
		return format
	}
	if isOurCliClient(r) && isImplicitAcceptHeader(r.Header.Get("Accept")) {
		return "application/json"
	}
	if isTextBrowser(r) {
		return "text/html"
	}
	if isHttpTool(r) {
		return "text/plain"
	}
	return "text/html"
}

func responseFormatFromPath(r *http.Request) string {
	path := r.URL.Path
	if original, ok := r.Context().Value(OriginalPathKey).(string); ok {
		path = original
	}
	switch {
	case strings.HasSuffix(path, ".json"):
		return "application/json"
	case strings.HasSuffix(path, ".txt"):
		return "text/plain"
	case strings.HasSuffix(path, ".rss"):
		return "application/rss+xml"
	case strings.HasSuffix(path, ".atom"):
		return "application/atom+xml"
	case strings.HasSuffix(path, ".csv"):
		return "text/csv"
	default:
		return ""
	}
}

func responseFormatFromQuery(r *http.Request) string {
	switch httputil.QueryTextValue(r, "format") {
	case "rss":
		return "application/rss+xml"
	case "atom":
		return "application/atom+xml"
	case "csv":
		return "text/csv"
	case "json":
		return "application/json"
	case "text", "txt":
		return "text/plain"
	default:
		return ""
	}
}

func responseFormatFromAccept(accept string) string {
	for _, mediaType := range []string{"application/json", "text/html", "text/plain", "text/event-stream", "application/rss+xml", "application/atom+xml"} {
		if acceptsExplicit(accept, mediaType) {
			return mediaType
		}
	}
	return ""
}

func acceptsExplicit(accept, mediaType string) bool {
	for _, item := range strings.Split(accept, ",") {
		parsedType, params, err := mime.ParseMediaType(strings.TrimSpace(item))
		if err != nil || !strings.EqualFold(parsedType, mediaType) {
			continue
		}
		if rawQuality, ok := params["q"]; ok {
			quality, err := strconv.ParseFloat(rawQuality, 64)
			if err != nil || quality <= 0 || quality > 1 {
				continue
			}
		}
		return true
	}
	return false
}

// getAPIResponseFormat determines format for /api/** routes per AI.md PART 14
// Returns "text" or "json" (raw strings, not MIME types)
// Priority: .txt extension > Accept header > CLI detection > default JSON
func getAPIResponseFormat(r *http.Request) string {
	// 1. Check .txt extension FIRST (highest priority).
	// extensionStripMiddleware removes the suffix from r.URL.Path before routing,
	// so read the original pre-strip path stored in the request context.
	path := r.URL.Path
	if origPath, ok := r.Context().Value(OriginalPathKey).(string); ok {
		path = origPath
	}
	if strings.HasSuffix(path, ".txt") {
		return "text"
	}

	// 2. Check Accept header (explicit preference - overrides UA detection)
	accept := r.Header.Get("Accept")
	if acceptsExplicit(accept, "application/json") {
		return "json"
	}
	if acceptsExplicit(accept, "text/plain") {
		return "text"
	}

	// 3. HTTP tools need preformatted text; text browsers get the no-JS text variant.
	if isHttpTool(r) || isTextBrowser(r) {
		return "text"
	}

	// 4. Default to JSON for API routes (browsers, API clients)
	return "json"
}

// HealthCheck returns health status with content negotiation
// Per AI.md PART 16: Supports HTML (default), JSON (Accept: application/json), and Text
// HealthResponse is the canonical JSON body for /server/healthz and
// /api/{api_version}/server/healthz per AI.md PART 13 ("Field Order &
// Structure"). Field order here is significant: encoding/json preserves
// struct field order on output, whereas map[string]interface{} is always
// emitted in alphabetical key order regardless of insertion order — using
// a map here would silently violate the spec's mandated field order.
type HealthResponse struct {
	Project ProjectInfo `json:"project"`

	Status          string                 `json:"status"`
	PendingRestart  bool                   `json:"pending_restart,omitempty"`
	RestartReason   []string               `json:"restart_reason,omitempty"`
	DegradedReasons []string               `json:"degraded_reasons,omitempty"`
	Maintenance     *HealthMaintenanceInfo `json:"maintenance,omitempty"`

	Version   string    `json:"version"`
	GoVersion string    `json:"go_version"`
	Build     BuildInfo `json:"build"`

	Uptime     string `json:"uptime"`
	Mode       string `json:"mode"`
	DBType     string `json:"db_type"`
	DBLocality string `json:"db_locality"`
	Timestamp  string `json:"timestamp"`

	Features FeaturesInfo `json:"features"`
	Checks   ChecksInfo   `json:"checks"`
	Stats    StatsInfo    `json:"stats"`
}

type healthResponseSnapshot struct {
	response        HealthResponse
	checks          map[string]string
	httpStatus      int
	refreshedAt     time.Time
	uptime          time.Duration
	maintenanceInfo *maintenance.MaintenanceStatus
}

// RefreshHealthSnapshot captures every public health field together with the cached checks.
func (h *SearchHandler) RefreshHealthSnapshot() {
	if h == nil {
		return
	}
	h.refreshHealthSnapshotAt(time.Now().UTC())
}

func (h *SearchHandler) refreshHealthSnapshotAt(now time.Time) {
	h.healthSnapshotMu.Lock()
	h.healthSnapshot = h.buildHealthSnapshot(now.UTC())
	h.healthSnapshotMu.Unlock()
}

type healthCheckSnapshotData struct {
	checks          map[string]string
	datasetChecks   []health.CheckResult
	datasetKeys     map[string]bool
	criticalDataset map[string]bool
	tor             TorInfo
}

func (h *SearchHandler) buildHealthSnapshot(now time.Time) *healthResponseSnapshot {
	checks := h.collectHealthCheckSnapshot()
	status, httpStatus, degraded, maintenanceInfo := h.healthSnapshotStatus(checks)
	response := h.healthSnapshotResponse(now, checks, status, degraded, maintenanceInfo)
	return &healthResponseSnapshot{
		response: response, checks: checks.checks, httpStatus: httpStatus,
		refreshedAt: now.UTC(), uptime: now.Sub(serverStartTime),
		maintenanceInfo: cloneMaintenanceStatus(maintenanceInfo),
	}
}

func (h *SearchHandler) collectHealthCheckSnapshot() healthCheckSnapshotData {
	data := healthCheckSnapshotData{
		checks:          make(map[string]string),
		datasetChecks:   make([]health.CheckResult, 0),
		datasetKeys:     make(map[string]bool),
		criticalDataset: make(map[string]bool),
	}
	if h.healthRegistry != nil {
		for _, item := range h.healthRegistry.Snapshot() {
			data.checks[item.Key] = item.Status
			if isCoreHealthCheck(item.Key) {
				continue
			}
			data.datasetChecks = append(data.datasetChecks, item)
			data.datasetKeys[item.Key] = true
			data.criticalDataset[item.Key] = item.Critical
		}
	}
	h.fillCoreHealthChecks(data.checks)
	data.tor = h.torHealthInfo()
	if check := torHealthCheck(data.tor.Status); check != "" {
		data.checks["tor"] = check
	}
	if check := h.checkI2P(context.Background()); check != "" {
		data.checks["i2p"] = check
	}
	return data
}

func isCoreHealthCheck(key string) bool {
	switch key {
	case "database", "cache", "disk", "scheduler":
		return true
	default:
		return false
	}
}

func (h *SearchHandler) fillCoreHealthChecks(checks map[string]string) {
	core := []struct {
		key   string
		check func() string
	}{
		{"database", func() string { return h.checkDatabase(context.Background()) }},
		{"cache", h.checkCache}, {"disk", h.checkDisk}, {"scheduler", h.checkScheduler},
	}
	for _, item := range core {
		if checks[item.key] == "" {
			checks[item.key] = item.check()
		}
	}
}

func (h *SearchHandler) healthSnapshotStatus(data healthCheckSnapshotData) (string, int, []string, *maintenance.MaintenanceStatus) {
	status, httpStatus := healthStatusFromChecksWithDatasets(data.checks, data.datasetKeys, data.criticalDataset)
	degraded := h.healthDegradedReasons()
	if status == "healthy" && len(degraded) > 0 {
		status = "degraded"
	}
	maintenanceInfo, inMaintenance := h.currentMaintenanceStatus()
	if inMaintenance {
		status, httpStatus = "maintenance", http.StatusServiceUnavailable
	}
	if status == "healthy" && h.appConfig != nil && h.appConfig.PendingRestart {
		status = "restart_required"
	}
	if signalstate.IsShuttingDown() {
		status, httpStatus = "shutting_down", http.StatusServiceUnavailable
	}
	if status != "degraded" {
		degraded = nil
	}
	return status, httpStatus, degraded, maintenanceInfo
}

func (h *SearchHandler) healthSnapshotResponse(now time.Time, checks healthCheckSnapshotData, status string, degraded []string, maintenanceInfo *maintenance.MaintenanceStatus) HealthResponse {
	project := h.healthSnapshotProject()
	i2p := h.healthSnapshotI2P(checks.checks["i2p"])
	response := HealthResponse{
		Project: project, Status: status, Version: version.GetVersion(), GoVersion: runtime.Version(),
		DegradedReasons: degraded, Build: BuildInfo{Commit: version.CommitID, Date: version.BuildTime},
		Uptime: formatHealthUptime(now.Sub(serverStartTime)), Mode: h.healthSnapshotMode(),
		DBType: h.databaseType(), DBLocality: h.databaseLocality(),
		Timestamp:   now.UTC().Truncate(time.Second).Format(time.RFC3339),
		Maintenance: publicHealthMaintenance(maintenanceInfo),
		Features:    FeaturesInfo{Tor: checks.tor, I2P: i2p, GeoIP: "active", Cache: CacheInfo{Fallback: h.cacheFallback()}, Database: h.databaseFallbackInfo()},
		Checks:      ChecksInfo{Database: checks.checks["database"], Cache: checks.checks["cache"], Disk: checks.checks["disk"], Scheduler: checks.checks["scheduler"], Tor: checks.checks["tor"], I2P: checks.checks["i2p"], Datasets: checks.datasetChecks},
		Stats:       StatsInfo{RequestsTotal: h.getRequestsTotal(), Requests24h: h.getRequests24h(), ActiveConnections: h.getActiveConnections(), Registered: h.registeredHealthStats()},
	}
	if h.appConfig != nil && h.appConfig.PendingRestart {
		response.PendingRestart = true
		response.RestartReason = append([]string(nil), h.appConfig.RestartReasons...)
	}
	return response
}

func (h *SearchHandler) healthSnapshotProject() ProjectInfo {
	project := ProjectInfo{Name: "VidVeil", Tagline: "Privacy-first video search", Description: "Privacy-respecting adult video meta search"}
	if h.appConfig == nil {
		return project
	}
	if h.appConfig.Server.Branding.Title != "" {
		project.Name = h.appConfig.Server.Branding.Title
	}
	if h.appConfig.Server.Branding.Tagline != "" {
		project.Tagline = h.appConfig.Server.Branding.Tagline
	}
	if h.appConfig.Server.Branding.Description != "" {
		project.Description = h.appConfig.Server.Branding.Description
	}
	return project
}

func (h *SearchHandler) healthSnapshotMode() string {
	if h.appConfig == nil {
		return "production"
	}
	return config.NormalizeMode(h.appConfig.Server.Mode)
}

func (h *SearchHandler) healthSnapshotI2P(check string) I2PInfo {
	status := h.i2pHealthStatus(check)
	info := I2PInfo{Enabled: h.i2pSvc != nil && h.i2pSvc.Enabled(), Running: status == "healthy", State: h.i2pState(), Status: status, Provider: h.i2pProvider()}
	if info.Running && info.Status == "healthy" {
		info.Hostname = h.i2pAddress()
	}
	return info
}

func (h *SearchHandler) healthDegradedReasons() []string {
	if h == nil || h.appConfig == nil {
		return nil
	}
	reasons := make([]string, 0, 3)
	if h.appConfig.Server.Token != "" && !config.IsValidOperatorToken(h.appConfig.Server.Token) {
		reasons = append(reasons, "server_token_invalid")
	}
	if h.appConfig.SecretsUnreadable {
		reasons = append(reasons, "secrets_unreadable")
	}
	return reasons
}

func (h *SearchHandler) currentHealthSnapshot() *healthResponseSnapshot {
	h.healthSnapshotMu.RLock()
	snapshot := h.healthSnapshot
	h.healthSnapshotMu.RUnlock()
	if snapshot == nil {
		return h.buildHealthSnapshot(time.Now().UTC())
	}
	copy := *snapshot
	copy.response.RestartReason = append([]string(nil), snapshot.response.RestartReason...)
	copy.response.DegradedReasons = append([]string(nil), snapshot.response.DegradedReasons...)
	copy.response.Checks.Datasets = append([]health.CheckResult(nil), snapshot.response.Checks.Datasets...)
	copy.response.Stats.Registered = append([]health.StatResult(nil), snapshot.response.Stats.Registered...)
	copy.checks = make(map[string]string, len(snapshot.checks))
	for key, value := range snapshot.checks {
		copy.checks[key] = value
	}
	if snapshot.maintenanceInfo != nil {
		copy.maintenanceInfo = cloneMaintenanceStatus(snapshot.maintenanceInfo)
	}
	if snapshot.response.Maintenance != nil {
		maintenanceCopy := *snapshot.response.Maintenance
		maintenanceCopy.SelfHealing.LastAttempt = cloneTimePointer(snapshot.response.Maintenance.SelfHealing.LastAttempt)
		maintenanceCopy.SelfHealing.NextAttempt = cloneTimePointer(snapshot.response.Maintenance.SelfHealing.NextAttempt)
		copy.response.Maintenance = &maintenanceCopy
	}
	if signalstate.IsShuttingDown() {
		copy.response.Status = "shutting_down"
		copy.response.DegradedReasons = nil
		copy.httpStatus = http.StatusServiceUnavailable
	}
	return &copy
}

func cloneTimePointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneMaintenanceStatus(status *maintenance.MaintenanceStatus) *maintenance.MaintenanceStatus {
	if status == nil {
		return nil
	}
	cloned := *status
	cloned.SelfHealing.LastAttempt = cloneTimePointer(status.SelfHealing.LastAttempt)
	cloned.SelfHealing.NextAttempt = cloneTimePointer(status.SelfHealing.NextAttempt)
	return &cloned
}

func (h *SearchHandler) cachedHealthSnapshot() *healthResponseSnapshot {
	h.healthSnapshotMu.RLock()
	ready := h.healthSnapshot != nil
	h.healthSnapshotMu.RUnlock()
	if !ready {
		return nil
	}
	return h.currentHealthSnapshot()
}

// HealthMaintenanceInfo is the public-safe maintenance shape. Diagnostics
// remain available to local operator state but are never exposed by health.
type HealthMaintenanceInfo struct {
	Reason      string                        `json:"reason"`
	Message     string                        `json:"message"`
	Since       time.Time                     `json:"since"`
	SelfHealing maintenance.SelfHealingStatus `json:"self_healing"`
}

func publicHealthMaintenance(status *maintenance.MaintenanceStatus) *HealthMaintenanceInfo {
	if status == nil {
		return nil
	}
	return &HealthMaintenanceInfo{
		Reason: status.Reason, Message: status.Message,
		Since: status.Since.UTC(), SelfHealing: maintenance.SelfHealingStatus{
			Enabled: status.SelfHealing.Enabled, Exhausted: status.SelfHealing.Exhausted, Attempts: status.SelfHealing.Attempts,
			LastAttempt: cloneTimePointer(status.SelfHealing.LastAttempt), NextAttempt: cloneTimePointer(status.SelfHealing.NextAttempt),
		},
	}
}

// ProjectInfo is the project-identification block of HealthResponse,
// sourced from branding config per AI.md PART 16.
type ProjectInfo struct {
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	Description string `json:"description"`
}

// BuildInfo is the build-metadata block of HealthResponse per AI.md PART 7.
type BuildInfo struct {
	Commit string `json:"commit"`
	Date   string `json:"date"`
}

// FeaturesInfo lists PUBLIC-safe feature flags only per AI.md PART 13.
// /metrics is internal-only (PART 20) and must NOT appear here.
type FeaturesInfo struct {
	Tor      TorInfo              `json:"tor"`
	I2P      I2PInfo              `json:"i2p"`
	GeoIP    string               `json:"geoip"`
	Cache    CacheInfo            `json:"cache"`
	Database *DatabaseFeatureInfo `json:"database,omitempty"`
}

type CacheInfo struct {
	Fallback bool `json:"fallback"`
}

type DatabaseFeatureInfo struct {
	Fallback bool `json:"fallback"`
}

// TorInfo is the Tor hidden-service block of FeaturesInfo per AI.md PART 31.
type TorInfo struct {
	Enabled  bool   `json:"enabled"`
	Running  bool   `json:"running"`
	State    string `json:"state"`
	Status   string `json:"status"`
	Hostname string `json:"hostname"`
}

// I2PInfo is the I2P eepsite block of FeaturesInfo per AI.md PART 31.2.
// I2P's default depends on the runtime; the configured enabled state is shown.
type I2PInfo struct {
	Enabled  bool   `json:"enabled"`
	Running  bool   `json:"running"`
	State    string `json:"state"`
	Status   string `json:"status"`
	Hostname string `json:"hostname"`
	Provider string `json:"provider"`
}

// ChecksInfo holds component health checks — "ok"/"error" only, no details,
// per AI.md PART 13's public-safe-only requirement.
type ChecksInfo struct {
	Database  string               `json:"database"`
	Cache     string               `json:"cache"`
	Disk      string               `json:"disk"`
	Scheduler string               `json:"scheduler"`
	Tor       string               `json:"tor,omitempty"`
	I2P       string               `json:"i2p,omitempty"`
	Datasets  []health.CheckResult `json:"-"`
}

func (c ChecksInfo) MarshalJSON() ([]byte, error) {
	core := struct {
		Database  string `json:"database"`
		Cache     string `json:"cache"`
		Disk      string `json:"disk"`
		Scheduler string `json:"scheduler"`
		Tor       string `json:"tor,omitempty"`
		I2P       string `json:"i2p,omitempty"`
	}{c.Database, c.Cache, c.Disk, c.Scheduler, c.Tor, c.I2P}
	encoded, err := json.Marshal(core)
	if err != nil || len(c.Datasets) == 0 {
		return encoded, err
	}
	encoded = encoded[:len(encoded)-1]
	for _, item := range c.Datasets {
		key, err := json.Marshal(item.Key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(item.Status)
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, ',')
		encoded = append(encoded, key...)
		encoded = append(encoded, ':')
		encoded = append(encoded, value...)
	}
	return append(encoded, '}'), nil
}

// StatsInfo holds public-safe aggregate statistics per AI.md PART 13.
type StatsInfo struct {
	RequestsTotal     uint64              `json:"requests_total"`
	Requests24h       uint64              `json:"requests_24h"`
	ActiveConnections int64               `json:"active_connections"`
	Registered        []health.StatResult `json:"-"`
}

func (s StatsInfo) MarshalJSON() ([]byte, error) {
	core := struct {
		RequestsTotal     uint64 `json:"requests_total"`
		Requests24h       uint64 `json:"requests_24h"`
		ActiveConnections int64  `json:"active_connections"`
	}{s.RequestsTotal, s.Requests24h, s.ActiveConnections}
	encoded, err := json.Marshal(core)
	if err != nil || len(s.Registered) == 0 {
		return encoded, err
	}
	encoded = encoded[:len(encoded)-1]
	for _, item := range s.Registered {
		key, err := json.Marshal(item.Key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(item.Value)
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, ',')
		encoded = append(encoded, key...)
		encoded = append(encoded, ':')
		encoded = append(encoded, value...)
	}
	return append(encoded, '}'), nil
}

// checkDatabase probes both database handles per AI.md PART 13. A nil handle
// reports "ok" since there is no database configured.
func (h *SearchHandler) checkDatabase(ctx context.Context) string {
	if h.store == nil {
		return "ok"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := h.store.PingContext(ctx); err != nil {
		if h.remoteFallbackActive() {
			return "degraded"
		}
		return "error"
	}
	if h.remoteFallbackActive() {
		return "degraded"
	}
	return "ok"
}

func (h *SearchHandler) databaseFallbackInfo() *DatabaseFeatureInfo {
	if h == nil || h.store == nil || !h.store.ReadCacheAvailable() {
		return nil
	}
	return &DatabaseFeatureInfo{Fallback: h.remoteFallbackActive()}
}

func (h *SearchHandler) remoteFallbackActive() bool {
	if h == nil || h.store == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return h.store.RemoteFallbackActive(ctx)
}

// checkCache reports the in-memory search cache health per AI.md PART 13. The
// cache is process-local (no external backend) and cannot fail while allocated;
// a nil cache means caching is simply not wired. Either way there is nothing
// that can report unhealthy, so this is always "ok" — the meaningful failure
// probes are database, disk, and scheduler.
func (h *SearchHandler) checkCache() string {
	return h.probeCache()
}

// checkDisk verifies the data directory's filesystem is reachable and not
// critically full per AI.md PART 13. It reports "error" when the path cannot
// be stat'd or when usage is at or above 99%; unsupported platforms (statfs
// returns an error) degrade to "ok" rather than a false failure.
func (h *SearchHandler) checkDisk() string {
	path := h.dataDir
	if path == "" {
		return health.StatusError
	}
	probe, err := os.CreateTemp(path, ".vidveil-health-probe-*")
	if err != nil {
		return health.StatusError
	}
	probePath := probe.Name()
	closeErr := probe.Close()
	removeErr := os.Remove(probePath)
	if closeErr != nil || removeErr != nil {
		return health.StatusError
	}
	total, free, err := maintenance.DiskSpace(path)
	if err != nil {
		return health.StatusError
	}
	if total <= 0 || free < 64*1024*1024 {
		return health.StatusError
	}
	return health.StatusOK
}

func (h *SearchHandler) cachedCoreCheck(key string, fallback func() string) string {
	if h.healthRegistry != nil {
		for _, item := range h.healthRegistry.Snapshot() {
			if item.Key == key {
				return item.Status
			}
		}
	}
	return fallback()
}

// checkScheduler reports whether the background scheduler loop is active per
// AI.md PART 13/18. A nil scheduler (not wired, e.g. in tests) reports "ok".
func (h *SearchHandler) checkScheduler() string {
	if h.sched == nil {
		return health.StatusError
	}
	if h.sched.HeartbeatFresh() {
		return "ok"
	}
	return "error"
}

// checkI2P probes the enabled I2P provider and exposes only its health state.
func (h *SearchHandler) checkI2P(ctx context.Context) string {
	if h.i2pSvc == nil || !h.i2pSvc.Enabled() {
		return ""
	}
	switch h.i2pState() {
	case "starting", "building":
		return "ok"
	case "error":
		return "degraded"
	case "running":
		if h.i2pSvc.CheckHealth(ctx) != nil {
			return "degraded"
		}
		return "ok"
	default:
		if h.i2pSvc.CheckHealth(ctx) != nil {
			return "degraded"
		}
		return "ok"
	}
}

func healthStatusFromChecksWithDatasets(checks map[string]string, datasets, critical map[string]bool) (string, int) {
	status := "healthy"
	for key, check := range checks {
		if check == "degraded" {
			status = "degraded"
		} else if check != "ok" {
			if key == "cache" {
				status = "degraded"
				continue
			}
			if datasets[key] && !critical[key] {
				status = "degraded"
				continue
			}
			return "unhealthy", http.StatusServiceUnavailable
		}
	}
	return status, http.StatusOK
}

func (h *SearchHandler) cachedDatasetChecks() ([]health.CheckResult, map[string]bool, map[string]bool) {
	datasets := make([]health.CheckResult, 0)
	keys := make(map[string]bool)
	critical := make(map[string]bool)
	if h.healthRegistry == nil {
		return datasets, keys, critical
	}
	for _, item := range h.healthRegistry.Snapshot() {
		if item.Key == "database" || item.Key == "cache" || item.Key == "disk" || item.Key == "scheduler" {
			continue
		}
		datasets = append(datasets, item)
		keys[item.Key] = true
		critical[item.Key] = item.Critical
	}
	return datasets, keys, critical
}

func frontendHealthTimestamp(value string, r *http.Request, locale string) string {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return i18n.Translate(locale, "cli.service.value_unknown")
	}
	zone := strings.TrimSpace(os.Getenv("TZ"))
	if zone == "" {
		zone = "America/New_York"
	}
	if r != nil && urlvar.IsTorRequest(r) {
		zone = "UTC"
	}
	return i18n.FormatTimeInZone(parsed, locale, zone)
}

func frontendHealthCheckStatus(status, locale string) string {
	switch status {
	case "ok":
		return i18n.Translate(locale, "healthz.check_ok")
	case "degraded":
		return i18n.Translate(locale, "healthz.status_degraded")
	default:
		return i18n.Translate(locale, "healthz.check_error")
	}
}

func localizedMaintenanceMessage(locale string, status *maintenance.MaintenanceStatus) string {
	if status == nil {
		return ""
	}
	if status.SelfHealing.Exhausted {
		return i18n.Translate(locale, "healthz.maintenance_exhausted")
	}
	key := "healthz.maintenance_manual"
	switch status.Reason {
	case "database_connection":
		key = "healthz.maintenance_database"
	case "file_write":
		key = "healthz.maintenance_file_write"
	}
	return i18n.Translate(locale, key)
}

func healthDegradedReasonLabels(reasons []string, locale string) []HealthDegradedReason {
	labels := make([]HealthDegradedReason, 0, len(reasons))
	for _, reason := range reasons {
		key := "health.degraded_reasons." + reason
		labels = append(labels, HealthDegradedReason{Label: i18n.Translate(locale, key)})
	}
	return labels
}

type frontendHealthTextData struct {
	locale            string
	projectName       string
	tagline           string
	status            string
	pendingRestart    bool
	restartReasons    []string
	degradedReasons   []string
	version           string
	commit            string
	buildDate         string
	goVersion         string
	uptime            string
	mode              string
	databaseType      string
	databaseLocality  string
	timestamp         string
	maintenanceInfo   *maintenance.MaintenanceStatus
	checks            map[string]string
	tor               TorInfo
	i2pStatus         string
	i2pHostname       string
	datasets          []health.CheckResult
	requestsTotal     uint64
	requests24h       uint64
	activeConnections int64
	registeredStats   []health.StatResult
	databaseFallback  *DatabaseFeatureInfo
	cacheFallback     bool
}

func (h *SearchHandler) writeFrontendHealthText(w http.ResponseWriter, r *http.Request, httpStatus int, locale, projectName, tagline, status string, checks map[string]string, maintenanceInfo *maintenance.MaintenanceStatus, pendingRestart bool, restartReasons []string, snapshot *healthResponseSnapshot) {
	data := h.frontendHealthTextData(locale, projectName, tagline, status, checks, maintenanceInfo, pendingRestart, restartReasons, snapshot)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(httpStatus)
	writeFrontendHealthTextStatus(w, data)
	writeFrontendHealthTextRuntime(w, r, data)
	writeFrontendHealthTextFeatures(w, data)
	writeFrontendHealthTextChecks(w, data)
	writeFrontendHealthTextStats(w, data)
}

func (h *SearchHandler) frontendHealthTextData(locale, projectName, tagline, status string, checks map[string]string, maintenanceInfo *maintenance.MaintenanceStatus, pendingRestart bool, restartReasons []string, snapshot *healthResponseSnapshot) frontendHealthTextData {
	data := frontendHealthTextData{
		locale: locale, projectName: projectName, tagline: tagline, status: status,
		pendingRestart: pendingRestart, restartReasons: restartReasons, checks: checks,
		version: version.GetVersion(), commit: version.CommitID, buildDate: version.BuildTime,
		goVersion: runtime.Version(), uptime: humanformat.Duration(time.Since(serverStartTime), locale),
		mode: "production", databaseType: h.databaseType(), databaseLocality: h.databaseLocality(),
		timestamp: time.Now().UTC().Format(time.RFC3339), maintenanceInfo: maintenanceInfo,
		tor: h.torHealthInfo(), i2pStatus: h.i2pHealthStatus(checks["i2p"]), i2pHostname: h.i2pAddress(),
		requestsTotal: h.getRequestsTotal(), requests24h: h.getRequests24h(), activeConnections: h.getActiveConnections(),
		registeredStats:  h.registeredHealthStats(),
		databaseFallback: h.databaseFallbackInfo(), cacheFallback: h.cacheFallback(),
	}
	if h.appConfig != nil {
		data.mode = config.NormalizeMode(h.appConfig.Server.Mode)
	}
	if snapshot != nil {
		response := snapshot.response
		data.projectName, data.tagline, data.status = response.Project.Name, response.Project.Tagline, response.Status
		data.pendingRestart, data.restartReasons = response.PendingRestart, response.RestartReason
		data.degradedReasons = response.DegradedReasons
		data.version, data.commit, data.buildDate, data.goVersion = response.Version, response.Build.Commit, response.Build.Date, response.GoVersion
		data.uptime = humanformat.Duration(snapshot.uptime, locale)
		data.mode, data.databaseType, data.databaseLocality, data.timestamp = response.Mode, response.DBType, response.DBLocality, response.Timestamp
		data.maintenanceInfo, data.checks = snapshot.maintenanceInfo, snapshot.checks
		data.tor, data.i2pStatus, data.i2pHostname = response.Features.Tor, response.Features.I2P.Status, response.Features.I2P.Hostname
		data.databaseFallback = response.Features.Database
		data.cacheFallback = response.Features.Cache.Fallback
		data.datasets = response.Checks.Datasets
		data.requestsTotal, data.requests24h = response.Stats.RequestsTotal, response.Stats.Requests24h
		data.activeConnections, data.registeredStats = response.Stats.ActiveConnections, response.Stats.Registered
	} else {
		if status == "degraded" {
			data.degradedReasons = h.healthDegradedReasons()
		}
		if h.healthRegistry != nil {
			data.datasets = h.healthRegistry.Snapshot()
		}
	}
	return data
}

func writeFrontendHealthTextStatus(w http.ResponseWriter, data frontendHealthTextData) {
	label := func(key string) string { return i18n.Translate(data.locale, key) }
	if _, err := fmt.Fprintf(w, "%s - %s\n\n", data.projectName, data.tagline); err != nil {
		return
	}
	statusLabel := frontendHealthStatusLabel(data.status, label)
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.status_header")+":", statusLabel); err != nil {
		return
	}
	if data.pendingRestart {
		if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.restart_label")+":", label("healthz.restart_required")); err != nil {
			return
		}
		for _, reason := range data.restartReasons {
			if _, err := fmt.Fprintf(w, "%-10s %s\n", "Reason:", reason); err != nil {
				return
			}
		}
	}
	if len(data.degradedReasons) > 0 {
		if _, err := fmt.Fprintf(w, "degraded_reasons: %s\n", strings.Join(data.degradedReasons, ", ")); err != nil {
			return
		}
	}
}

func frontendHealthStatusLabel(status string, label func(string) string) string {
	switch status {
	case "healthy":
		return label("healthz.status_healthy")
	case "degraded":
		return label("healthz.status_degraded")
	case "unhealthy":
		return label("healthz.status_unhealthy")
	case "maintenance":
		return label("healthz.status_maintenance")
	case "restart_required":
		return label("healthz.restart_label") + " " + label("healthz.restart_required")
	case "shutting_down":
		return label("healthz.status_shutting_down")
	default:
		return status
	}
}

func writeFrontendHealthTextRuntime(w http.ResponseWriter, r *http.Request, data frontendHealthTextData) {
	label := func(key string) string { return i18n.Translate(data.locale, key) }
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.version_label")+":", data.version); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.build_label")+":", data.commit+" ("+frontendHealthTimestamp(data.buildDate, r, data.locale)+")"); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.go_version_label")+":", data.goVersion); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.uptime_label")+":", data.uptime); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.mode_label")+":", data.mode); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "%-10s %s (%s)\n", label("healthz.database_label")+":", data.databaseType, data.databaseLocality); err != nil {
		return
	}
	writeFrontendHealthTextMaintenance(w, r, data)
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.last_checked"), frontendHealthTimestamp(data.timestamp, r, data.locale)); err != nil {
		return
	}
}

func writeFrontendHealthTextMaintenance(w http.ResponseWriter, r *http.Request, data frontendHealthTextData) {
	info := data.maintenanceInfo
	if info == nil {
		return
	}
	label := func(key string) string { return i18n.Translate(data.locale, key) }
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.maintenance_reason")+":", info.Reason); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "%-10s %s\n", label("healthz.maintenance_recovery")+":", localizedMaintenanceMessage(data.locale, info)); err != nil {
		return
	}
	if info.SelfHealing.Enabled {
		nextAttempt := ""
		if info.SelfHealing.NextAttempt != nil {
			nextAttempt = frontendHealthTimestamp(info.SelfHealing.NextAttempt.Format(time.RFC3339), r, data.locale)
		}
		if _, err := fmt.Fprintf(w, "%-10s %d (next %s)\n", label("healthz.maintenance_attempts")+":", info.SelfHealing.Attempts, nextAttempt); err != nil {
			return
		}
	} else if info.SelfHealing.Exhausted {
		if _, err := fmt.Fprintf(w, "%s\n", i18n.TranslateFormat(data.locale, "healthz.maintenance_attempts_exhausted", "attempts", info.SelfHealing.Attempts)); err != nil {
			return
		}
	}
}

func writeFrontendHealthTextFeatures(w http.ResponseWriter, data frontendHealthTextData) {
	label := func(key string) string { return i18n.Translate(data.locale, key) }
	if _, err := fmt.Fprintf(w, "\n%s\n", label("healthz.features_title")); err != nil {
		return
	}
	writeFrontendHealthFeature(w, strings.TrimSuffix(label("healthz.tor_label"), ":"), data.tor.Status, data.tor.Hostname)
	writeFrontendHealthFeature(w, strings.TrimSuffix(label("healthz.i2p_label"), ":"), data.i2pStatus, data.i2pHostname)
	if _, err := fmt.Fprintf(w, "  %s: %s\n", strings.TrimSuffix(label("healthz.geoip_label"), ":"), label("healthz.always_active")); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.cache.fallback: %t\n", data.cacheFallback); err != nil {
		return
	}
	if data.databaseFallback != nil {
		if _, err := fmt.Fprintf(w, "features.database.fallback: %t\n", data.databaseFallback.Fallback); err != nil {
			return
		}
	}
}

func writeFrontendHealthFeature(w http.ResponseWriter, name, status, hostname string) {
	line := "  " + name + ": " + status
	if status == "healthy" && hostname != "" {
		line += " - " + hostname
	}
	if _, err := fmt.Fprintln(w, line); err != nil {
		return
	}
}

func writeFrontendHealthTextChecks(w http.ResponseWriter, data frontendHealthTextData) {
	label := func(key string) string { return i18n.Translate(data.locale, key) }
	if _, err := fmt.Fprintf(w, "\n%s\n", label("healthz.component_status_title")); err != nil {
		return
	}
	core := []struct{ key, label string }{{"database", "healthz.database_label"}, {"cache", "healthz.cache_label"}, {"disk", "healthz.disk_label"}, {"scheduler", "healthz.scheduler_label"}}
	for _, item := range core {
		if _, err := fmt.Fprintf(w, "  %-20s %s\n", label(item.label)+":", frontendHealthCheckStatus(data.checks[item.key], data.locale)); err != nil {
			return
		}
	}
	for _, key := range []string{"tor", "i2p"} {
		if value, exists := data.checks[key]; exists {
			if _, err := fmt.Fprintf(w, "  %-20s %s\n", strings.ToUpper(key[:1])+key[1:]+":", frontendHealthCheckStatus(value, data.locale)); err != nil {
				return
			}
		}
	}
	writeFrontendHealthDatasetChecks(w, data)
}

func writeFrontendHealthDatasetChecks(w http.ResponseWriter, data frontendHealthTextData) {
	for _, item := range data.datasets {
		if _, err := fmt.Fprintf(w, "  %-20s %s\n", healthCheckLabel(data.locale, item.Key)+":", frontendHealthCheckStatus(item.Status, data.locale)); err != nil {
			return
		}
	}
}

func writeFrontendHealthTextStats(w http.ResponseWriter, data frontendHealthTextData) {
	label := func(key string) string { return i18n.Translate(data.locale, key) }
	if _, err := fmt.Fprintf(w, "\n%s\n", label("healthz.statistics_title")); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "  %-24s %s\n", label("healthz.requests_total_label")+":", humanformat.Count(int64(data.requestsTotal), data.locale)); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "  %-24s %s\n", label("healthz.requests_24h_label")+":", humanformat.Count(int64(data.requests24h), data.locale)); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "  %-24s %s\n", label("healthz.active_connections_label")+":", humanformat.Count(data.activeConnections, data.locale)); err != nil {
		return
	}
	for _, item := range data.registeredStats {
		if _, err := fmt.Fprintf(w, "  %-24s %s\n", healthStatLabel(data.locale, item.Key)+":", humanformat.Count(int64(item.Value), data.locale)); err != nil {
			return
		}
	}
}

func (h *SearchHandler) writeCachedHealthResponse(w http.ResponseWriter, r *http.Request, format string, snapshot *healthResponseSnapshot, api bool) {
	response := snapshot.response
	if api {
		if format == "text" {
			h.writeAPIHealthText(w, snapshot)
			return
		}
		writeHealthJSON(w, snapshot.httpStatus, response)
		return
	}
	switch format {
	case "application/json":
		writeHealthJSON(w, snapshot.httpStatus, response)
	case "text/plain":
		h.writeFrontendHealthText(w, r, snapshot.httpStatus, resolveLocale(r), response.Project.Name, response.Project.Tagline, response.Status, snapshot.checks, snapshot.maintenanceInfo, response.PendingRestart, response.RestartReason, snapshot)
	default:
		h.renderHealthzHTML(w, r, response.Status, snapshot.httpStatus, response.Mode, response.Uptime, response.Timestamp, snapshot.checks, snapshot)
	}
}

func (h *SearchHandler) writeAPIHealthText(w http.ResponseWriter, snapshot *healthResponseSnapshot) {
	response := snapshot.response
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(snapshot.httpStatus)
	writeAPIHealthSnapshotProject(w, response)
	writeAPIHealthSnapshotRuntime(w, response, snapshot.maintenanceInfo)
	writeAPIHealthSnapshotFeatures(w, response)
	writeAPIHealthSnapshotChecks(w, response)
	writeAPIHealthSnapshotStats(w, response)
}

func writeAPIHealthSnapshotProject(w http.ResponseWriter, response HealthResponse) {
	if _, err := fmt.Fprintf(w, "project.name: %s\n", response.Project.Name); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "project.tagline: %s\n", response.Project.Tagline); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "project.description: %s\n", response.Project.Description); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "status: %s\n", response.Status); err != nil {
		return
	}
	if response.PendingRestart {
		if _, err := fmt.Fprintln(w, "pending_restart: true"); err != nil {
			return
		}
		for _, reason := range response.RestartReason {
			if _, err := fmt.Fprintf(w, "restart_reason: %s\n", reason); err != nil {
				return
			}
		}
	}
	if len(response.DegradedReasons) > 0 {
		if _, err := fmt.Fprintf(w, "degraded_reasons: %s\n", strings.Join(response.DegradedReasons, ", ")); err != nil {
			return
		}
	}
}

func writeAPIHealthSnapshotRuntime(w http.ResponseWriter, response HealthResponse, maintenanceInfo *maintenance.MaintenanceStatus) {
	if _, err := fmt.Fprintf(w, "version: %s\n", response.Version); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "go_version: %s\n", response.GoVersion); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "build.commit: %s\n", response.Build.Commit); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "build.date: %s\n", response.Build.Date); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "uptime: %s\n", response.Uptime); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "mode: %s\n", response.Mode); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "db_type: %s\n", response.DBType); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "db_locality: %s\n", response.DBLocality); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "timestamp: %s\n", response.Timestamp); err != nil {
		return
	}
	writeAPIHealthSnapshotMaintenance(w, maintenanceInfo)
}

func writeAPIHealthSnapshotMaintenance(w http.ResponseWriter, status *maintenance.MaintenanceStatus) {
	if status == nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.reason: %s\n", status.Reason); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.message: %s\n", status.Message); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.since: %s\n", status.Since.UTC().Format(time.RFC3339)); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.self_healing.enabled: %t\n", status.SelfHealing.Enabled); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.self_healing.attempts: %d\n", status.SelfHealing.Attempts); err != nil {
		return
	}
	if status.SelfHealing.NextAttempt != nil {
		if _, err := fmt.Fprintf(w, "maintenance.self_healing.next_attempt: %s\n", status.SelfHealing.NextAttempt.UTC().Format(time.RFC3339)); err != nil {
			return
		}
	}
}

func writeAPIHealthSnapshotFeatures(w http.ResponseWriter, response HealthResponse) {
	tor, i2p := response.Features.Tor, response.Features.I2P
	if _, err := fmt.Fprintf(w, "features.tor.enabled: %t\n", tor.Enabled); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.tor.running: %t\n", tor.Running); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.tor.status: %s\n", tor.Status); err != nil {
		return
	}
	if tor.Hostname != "" {
		if _, err := fmt.Fprintf(w, "features.tor.hostname: %s\n", tor.Hostname); err != nil {
			return
		}
	}
	if _, err := fmt.Fprintf(w, "features.i2p.enabled: %t\n", i2p.Enabled); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.i2p.running: %t\n", i2p.Running); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.i2p.status: %s\n", i2p.Status); err != nil {
		return
	}
	if i2p.Hostname != "" {
		if _, err := fmt.Fprintf(w, "features.i2p.hostname: %s\n", i2p.Hostname); err != nil {
			return
		}
	}
	if _, err := fmt.Fprintf(w, "features.i2p.provider: %s\n", i2p.Provider); err != nil {
		return
	}
	if _, err := fmt.Fprintln(w, "features.geoip: active"); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.cache.fallback: %t\n", response.Features.Cache.Fallback); err != nil {
		return
	}
	if response.Features.Database != nil {
		_, _ = fmt.Fprintf(w, "features.database.fallback: %t\n", response.Features.Database.Fallback)
	}
}

func writeAPIHealthSnapshotChecks(w http.ResponseWriter, response HealthResponse) {
	if _, err := fmt.Fprintf(w, "checks.database: %s\n", response.Checks.Database); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "checks.cache: %s\n", response.Checks.Cache); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "checks.disk: %s\n", response.Checks.Disk); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "checks.scheduler: %s\n", response.Checks.Scheduler); err != nil {
		return
	}
	if response.Checks.Tor != "" {
		if _, err := fmt.Fprintf(w, "checks.tor: %s\n", response.Checks.Tor); err != nil {
			return
		}
	}
	if response.Checks.I2P != "" {
		if _, err := fmt.Fprintf(w, "checks.i2p: %s\n", response.Checks.I2P); err != nil {
			return
		}
	}
	for _, item := range response.Checks.Datasets {
		if _, err := fmt.Fprintf(w, "checks.%s: %s\n", item.Key, item.Status); err != nil {
			return
		}
	}
}

func writeAPIHealthSnapshotStats(w http.ResponseWriter, response HealthResponse) {
	if _, err := fmt.Fprintf(w, "stats.requests_total: %d\n", response.Stats.RequestsTotal); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "stats.requests_24h: %d\n", response.Stats.Requests24h); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "stats.active_connections: %d\n", response.Stats.ActiveConnections); err != nil {
		return
	}
	for _, item := range response.Stats.Registered {
		if _, err := fmt.Fprintf(w, "stats.%s: %d\n", item.Key, item.Value); err != nil {
			return
		}
	}
}

// HealthCheck handles /healthz endpoint with content negotiation
// Per AI.md PART 13
type uncachedHealthData struct {
	checks          map[string]string
	datasets        []health.CheckResult
	tor             TorInfo
	status          string
	httpStatus      int
	degraded        []string
	maintenanceInfo *maintenance.MaintenanceStatus
	project         ProjectInfo
	uptime          string
	timestamp       string
	mode            string
}

func (h *SearchHandler) HealthCheck(w http.ResponseWriter, r *http.Request) {
	r = withOperatorConfig(r, h.appConfig)
	format := detectResponseFormat(r)
	if snapshot := h.cachedHealthSnapshot(); snapshot != nil {
		h.writeCachedHealthResponse(w, r, format, snapshot, false)
		return
	}
	data := h.buildUncachedHealthData(r)
	switch format {
	case "application/json":
		writeHealthJSON(w, data.httpStatus, h.uncachedHealthResponse(data))
	case "text/plain":
		h.writeFrontendHealthText(w, r, data.httpStatus, resolveLocale(r), data.project.Name, data.project.Tagline, data.status, data.checks, data.maintenanceInfo, h.pendingRestart(), h.restartReasons(), nil)
	default:
		h.renderHealthzHTML(w, r, data.status, data.httpStatus, data.mode, data.uptime, data.timestamp, data.checks, nil)
	}
}

func (h *SearchHandler) buildUncachedHealthData(r *http.Request) uncachedHealthData {
	data := uncachedHealthData{
		checks: map[string]string{
			"database":  h.cachedCoreCheck("database", func() string { return h.checkDatabase(r.Context()) }),
			"cache":     h.cachedCoreCheck("cache", h.checkCache),
			"disk":      h.cachedCoreCheck("disk", h.checkDisk),
			"scheduler": h.cachedCoreCheck("scheduler", h.checkScheduler),
		},
		uptime: getUptime(), timestamp: time.Now().UTC().Format(time.RFC3339),
		mode: h.healthSnapshotMode(), project: h.healthSnapshotProject(),
	}
	data.tor = h.torHealthInfo()
	if check := torHealthCheck(data.tor.Status); check != "" {
		data.checks["tor"] = check
	}
	if check := h.checkI2P(r.Context()); check != "" {
		data.checks["i2p"] = check
	}
	datasetChecks, datasetKeys, criticalDatasets := h.cachedDatasetChecks()
	data.datasets = datasetChecks
	for _, item := range datasetChecks {
		data.checks[item.Key] = item.Status
	}
	data.status, data.httpStatus = healthStatusFromChecksWithDatasets(data.checks, datasetKeys, criticalDatasets)
	data.degraded = h.healthDegradedReasons()
	if data.status == "healthy" && len(data.degraded) > 0 {
		data.status = "degraded"
	}
	var inMaintenance bool
	data.maintenanceInfo, inMaintenance = h.currentMaintenanceStatus()
	if inMaintenance {
		data.status, data.httpStatus = "maintenance", http.StatusServiceUnavailable
	}
	h.applyUncachedHealthOverrides(&data)
	return data
}

func (h *SearchHandler) applyUncachedHealthOverrides(data *uncachedHealthData) {
	if data.status == "healthy" && h.pendingRestart() {
		data.status = "restart_required"
	}
	if signalstate.IsShuttingDown() {
		data.status, data.httpStatus = "shutting_down", http.StatusServiceUnavailable
	}
	if data.status != "degraded" {
		data.degraded = nil
	}
}

func (h *SearchHandler) pendingRestart() bool {
	return h.appConfig != nil && h.appConfig.PendingRestart
}

func (h *SearchHandler) restartReasons() []string {
	if h.appConfig == nil {
		return nil
	}
	return h.appConfig.RestartReasons
}

func (h *SearchHandler) uncachedHealthResponse(data uncachedHealthData) HealthResponse {
	response := HealthResponse{
		Project: data.project, Status: data.status, DegradedReasons: data.degraded,
		Version: version.GetVersion(), GoVersion: runtime.Version(),
		Build:  BuildInfo{Commit: version.CommitID, Date: version.BuildTime},
		Uptime: data.uptime, Mode: data.mode, DBType: h.databaseType(), DBLocality: h.databaseLocality(), Timestamp: data.timestamp,
		Maintenance: publicHealthMaintenance(data.maintenanceInfo),
		Features: FeaturesInfo{Tor: data.tor, I2P: I2PInfo{
			Enabled: h.i2pSvc != nil && h.i2pSvc.Enabled(), Running: h.i2pIsHealthy(data.checks["i2p"]),
			Status: h.i2pHealthStatus(data.checks["i2p"]), State: h.i2pState(),
			Hostname: h.i2pHealthHostname(data.checks["i2p"]), Provider: h.i2pProvider(),
		}, Cache: CacheInfo{Fallback: h.cacheFallback()}, Database: h.databaseFallbackInfo(), GeoIP: "active"},
		Checks: ChecksInfo{Database: data.checks["database"], Cache: data.checks["cache"], Disk: data.checks["disk"], Scheduler: data.checks["scheduler"], Tor: data.checks["tor"], I2P: data.checks["i2p"], Datasets: data.datasets},
		Stats:  StatsInfo{RequestsTotal: h.getRequestsTotal(), Requests24h: h.getRequests24h(), ActiveConnections: h.getActiveConnections(), Registered: h.registeredHealthStats()},
	}
	if h.pendingRestart() {
		response.PendingRestart, response.RestartReason = true, h.restartReasons()
	}
	return response
}

func (h *SearchHandler) databaseType() string {
	if h != nil && h.store != nil {
		return h.store.Type()
	}
	return "sqlite"
}

func (h *SearchHandler) databaseLocality() string {
	if h != nil && h.store != nil {
		return h.store.Locality()
	}
	return "local"
}

// HealthzHTMLData holds all data for healthz template per AI.md PART 13
type HealthzHTMLData struct {
	Title                string
	Theme                string
	JavaScriptComponents []string
	JavaScriptPages      []string
	OfflineVariant       string
	APIBase              string
	Version              string
	BuildDateTime        string

	// AI.md PART 30: locale + direction for <html lang dir>
	Lang         string
	Dir          string
	LanguageName string

	// Nav template compatibility
	ActiveNav       string
	Query           string
	HideThemeToggle bool
	HideConsentBanner bool

	// Shared partial compatibility (head.tmpl / footer.tmpl per AI.md PART 16) —
	// these are flat top-level fields the shared head/footer partials read
	// directly; renderTemplate() injects them for every other page, but healthz
	// renders via a dedicated struct+ParseFS path (not renderTemplate), so they
	// must be populated here too or html/template hard-errors on the missing
	// field at ExecuteTemplate (unlike a map, a struct has no "zero value" for
	// an absent field — it's a template execution error, not silent omission).
	TorEnabled           bool
	TorRunning           bool
	OnionAddress         string
	I2PEnabled           bool
	I2PRunning           bool
	I2PAddress           string
	ThemeColor           string
	NextTheme            string
	Robots               string
	CanonicalURL         string
	SEOKeywords          string
	SEOAuthor            string
	SEOOGImage           string
	SEOTwitterHandle     string
	TitleSeparator       string
	SEOOpenGraphEnabled  bool
	SEOOpenGraphType     string
	SEOOpenGraphSiteName string
	SEOTwitterEnabled    bool
	SEOTwitterCard       string
	SEOTwitterCreator    string
	SEOMetaTags          map[string]string
	SEOVerification      config.SEOVerificationConfig
	BrandingDescription  string
	BrandingTagline      string
	// Operator-configured logo/favicon per AI.md PART 16 "Image Sources" —
	// a local path or remote URL; empty falls back to the embedded default.
	BrandingLogo    string
	BrandingFavicon string
	AppURL          string
	// Consent banner gating (AI.md PART 12) — footer.tmpl renders the banner
	// only when no valid cookie_consent cookie exists
	HasConsentCookie bool
	TorRequest       bool
	// CSRF token for the consent banner forms in footer.tmpl (AI.md PART 16)
	CSRFToken string
	// CurrentPath backs the return_to hidden field on the zero-JS
	// consent/theme/announcement-dismiss forms (AI.md PART 12 / PART 16).
	CurrentPath string
	// Announcements per AI.md PART 16 "Site Banner" / PART 25 "Announcements" —
	// active, undismissed site-wide banners to render immediately inside <body>.
	Announcements []BannerAnnouncement
	// Consent banner text/links per AI.md PART 12 "Cookie Consent Banner ->
	// Implementation" (server.privacy.consent.*, server.privacy.data.sold)
	ConsentMessage         string
	ConsentPolicyURL       string
	ConsentPolicyText      string
	ConsentDeclineText     string
	ConsentAcceptText      string
	ConsentPreferencesText string
	ConsentShowPreferences bool
	ConsentDataSold        bool

	// Project info (PART 16 branding)
	ProjectName        string
	ProjectTagline     string
	ProjectDescription string

	// Status
	StatusClass     string
	StatusIcon      string
	StatusText      string
	DegradedReasons []HealthDegradedReason

	// Version info
	GoVersion          string
	BuildCommit        string
	BuildDate          string
	Uptime             string
	Mode               string
	ModeDisplay        string
	DBType             string
	DBLocality         string
	Maintenance        *maintenance.MaintenanceStatus
	MaintenanceMessage string
	PendingRestart     bool
	RestartReasons     []string

	// Features
	Features FeaturesData

	// Checks
	Checks ChecksData

	// Stats (VidVeil-specific per IDEA.md)
	Stats StatsData

	// Timestamp
	Timestamp        string
	TimestampDisplay string
}

type HealthDegradedReason struct {
	Label string
}

// FeaturesData holds public-safe feature flags per AI.md PART 13.
// /metrics is internal-only (PART 20) and must NOT appear here.
type FeaturesData struct {
	TorEnabled  bool
	TorStarting bool
	// TorStatus follows the normalized overlay state contract.
	TorStatus                 string
	TorOnionAddr              string
	I2PEnabled                bool
	I2PRunning                bool
	I2PStatus                 string
	I2PAddress                string
	I2PProvider               string
	GeoIP                     string
	DatabaseFallbackAvailable bool
	DatabaseFallback          bool
}

type ChecksData struct {
	Database      string
	DatabaseText  string
	Cache         string
	CacheText     string
	Disk          string
	DiskText      string
	Scheduler     string
	SchedulerText string
	Tor           string
	TorText       string
	I2P           string
	I2PText       string
	Datasets      []HealthCheckDisplay
}

type HealthCheckDisplay struct {
	Label      string
	Status     string
	StatusText string
}

func healthCheckLabel(locale, key string) string {
	translationKey := "health.check." + key
	if translated := i18n.Translate(locale, translationKey); translated != translationKey {
		return translated
	}
	if kind, id, ok := strings.Cut(key, "_"); ok && kind != "" && id != "" {
		kindKey := "health.check_kind." + kind
		if translated := i18n.Translate(locale, kindKey); translated != kindKey {
			return i18n.TranslateFormat(locale, kindKey, "id", id)
		}
	}
	return i18n.TranslateFormat(locale, "health.check.unknown", "key", key)
}

func healthStatLabel(locale, key string) string {
	translationKey := "health.stat." + key
	if translated := i18n.Translate(locale, translationKey); translated != translationKey {
		return translated
	}
	return i18n.TranslateFormat(locale, "health.stat.unknown", "key", key)
}

func datasetHealthDisplay(registry *health.Registry, locale string) []HealthCheckDisplay {
	if registry == nil {
		return nil
	}
	results := registry.Snapshot()
	display := make([]HealthCheckDisplay, 0, len(results))
	for _, item := range results {
		display = append(display, HealthCheckDisplay{Label: healthCheckLabel(locale, item.Key), Status: item.Status, StatusText: frontendHealthCheckStatus(item.Status, locale)})
	}
	return display
}

func datasetHealthDisplayFromResults(results []health.CheckResult, locale string) []HealthCheckDisplay {
	display := make([]HealthCheckDisplay, 0, len(results))
	for _, item := range results {
		display = append(display, HealthCheckDisplay{Label: healthCheckLabel(locale, item.Key), Status: item.Status, StatusText: frontendHealthCheckStatus(item.Status, locale)})
	}
	return display
}

// StatsData holds statistics for healthz display per AI.md PART 13
type StatsData struct {
	RequestsTotal     uint64
	Requests24h       uint64
	ActiveConnections int64
	Registered        []HealthStatDisplay
}

type HealthStatDisplay struct {
	Label string
	Value uint64
}

// renderHealthzHTML renders the healthz HTML template per AI.md PART 13
func applyHealthzStatusMode(data *HealthzHTMLData, status, appMode, lang string) {
	// Status display
	switch status {
	case "healthy":
		data.StatusClass = "ok"
		data.StatusIcon = "✅"
		data.StatusText = i18n.Translate(lang, "healthz.status_healthy")
	case "unhealthy":
		data.StatusClass = "error"
		data.StatusIcon = "❌"
		data.StatusText = i18n.Translate(lang, "healthz.status_unhealthy")
	case "maintenance":
		data.StatusClass = "error"
		data.StatusIcon = "🚧"
		data.StatusText = i18n.Translate(lang, "healthz.status_maintenance")
	case "restart_required":
		data.StatusClass = "warning"
		data.StatusIcon = "🔄"
		data.StatusText = i18n.Translate(lang, "healthz.restart_label") + " " + i18n.Translate(lang, "healthz.restart_required")
	case "shutting_down":
		data.StatusClass = "error"
		data.StatusIcon = "🛑"
		data.StatusText = i18n.Translate(lang, "healthz.status_shutting_down")
	default:
		data.StatusClass = "warning"
		data.StatusIcon = "⚠️"
		data.StatusText = i18n.Translate(lang, "healthz.status_degraded")
	}

	// Mode display
	switch appMode {
	case "production":
		data.ModeDisplay = "Production"
	case "debug":
		data.ModeDisplay = "Debug"
	default:
		data.ModeDisplay = "Development"
	}

}

func (h *SearchHandler) parseHealthzTemplate(lang string, r *http.Request) (*template.Template, error) {
	return template.New("healthz.tmpl").Funcs(h.pageTemplateFuncMap(r, lang)).ParseFS(
		templatesFS,
		"template/page/healthz.tmpl",
		"template/nojs/healthz.tmpl",
		"template/partial/public/seo-head.tmpl",
		"template/partial/public/head.tmpl",
		"template/partial/public/header.tmpl",
		"template/partial/public/nav.tmpl",
		"template/partial/public/site-banner.tmpl",
		"template/partial/public/footer.tmpl",
		"template/partial/public/scripts.tmpl",
	)
}

func writeHealthzTemplate(w http.ResponseWriter, r *http.Request, httpStatus int, tmpl *template.Template, data HealthzHTMLData) {
	if sanitized, ok := sanitizePublicTemplateData(data).(HealthzHTMLData); ok {
		data = sanitized
	}
	// Buffer template output to prevent proxy truncation issues
	var buf bytes.Buffer
	healthTemplate := "healthz"
	if isTextBrowser(r) {
		healthTemplate = "healthz-nojs"
		data.JavaScriptComponents = nil
		data.JavaScriptPages = nil
	}
	started := time.Now()
	err := tmpl.ExecuteTemplate(&buf, healthTemplate, data)
	servertiming.AddRender(r.Context(), time.Since(started))
	if err != nil {
		log.Printf("healthz template execute: %v", err)
		writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
		return
	}

	// Set headers and write buffered response
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "text/plain") && !strings.Contains(accept, "text/html") ||
		isHttpTool(r) && !strings.Contains(accept, "text/html") {
		text := convertHTMLToText(buf.String(), 80) + "\n"
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(text)))
		w.WriteHeader(httpStatus)
		_, _ = w.Write([]byte(text))
		return
	}
	w.WriteHeader(httpStatus)
	_, _ = w.Write(buf.Bytes())
}

func (h *SearchHandler) applyHealthzSEOData(data *HealthzHTMLData, r *http.Request) {
	// Shared partial data (head.tmpl / footer.tmpl per AI.md PART 16) — same
	// injection renderTemplate() performs for every other page (handlers.go
	// renderTemplate, ~line 2835 "Footer onion-address row" / "SEO and branding").
	if h.appConfig != nil {
		data.TitleSeparator = h.appConfig.Server.SEO.TitleSeparator
		data.SEOOpenGraphEnabled = h.appConfig.Server.SEO.OpenGraph.Enabled
		data.SEOOpenGraphType = h.appConfig.Server.SEO.OpenGraph.Type
		data.SEOOpenGraphSiteName = h.appConfig.Server.SEO.OpenGraph.SiteName
		if data.SEOOpenGraphSiteName == "" {
			data.SEOOpenGraphSiteName = h.appConfig.Server.Branding.Title
		}
		data.SEOTwitterEnabled = h.appConfig.Server.SEO.Twitter.Enabled
		data.SEOTwitterCard = h.appConfig.Server.SEO.Twitter.Card
		data.SEOTwitterCreator = h.appConfig.Server.SEO.Twitter.Creator
		data.SEOMetaTags = h.appConfig.Server.SEO.MetaTags
		if h.appConfig.Server.SEO.NoIndex {
			data.Robots = "noindex,nofollow"
		}
		data.SEOKeywords = strings.Join(h.appConfig.Server.SEO.Keywords, ", ")
		data.SEOAuthor = h.appConfig.Server.SEO.Author
		if ogPath := h.brandingAssetURL(h.appConfig.Server.SEO.OGImage, "og-1200x630.png"); ogPath != "" {
			data.SEOOGImage = urlvar.BuildURL(r, ogPath)
		}
		data.SEOTwitterHandle = h.appConfig.Server.SEO.TwitterHandle
		data.SEOVerification = h.appConfig.Server.SEO.Verification
		data.BrandingDescription = h.appConfig.Server.Branding.Description
		data.BrandingTagline = h.appConfig.Server.Branding.Tagline
		data.BrandingLogo = h.brandingAssetURL(h.appConfig.Server.Branding.Logo, "logo-200.png")
		data.BrandingFavicon = h.brandingAssetURL(h.appConfig.Server.Branding.Favicon, "favicon-32.png")
		// Resolved per request via BuildURL (AI.md PART 12) — never frozen at
		// startup/config, so the URL matches the Host/proto the client
		// actually used, including behind a reverse proxy.
		data.AppURL = urlvar.BuildPageURL(r, "")
	}
}

func (h *SearchHandler) applyHealthzBranding(data *HealthzHTMLData, r *http.Request) {
	// Branding from config (override defaults set above)
	if h.appConfig != nil {
		if h.appConfig.Server.Branding.Title != "" {
			data.ProjectName = h.appConfig.Server.Branding.Title
		}
		if h.appConfig.Server.Branding.Tagline != "" {
			data.ProjectTagline = h.appConfig.Server.Branding.Tagline
		}
		if h.appConfig.Server.Branding.Description != "" {
			data.ProjectDescription = h.appConfig.Server.Branding.Description
		}
	}

	// Browser-chrome theme color uses the shared Go palette, as in renderTemplate().
	data.ThemeColor = getThemeColor(data.Theme)
	data.NextTheme = nextTheme(data.Theme)
	data.Robots = robotsDirective(r)
	data.CanonicalURL = urlvar.BuildPageURL(r, r.URL.Path)

	h.applyHealthzSEOData(data, r)
}

func (h *SearchHandler) applyHealthzFeatures(data *HealthzHTMLData, checks map[string]string, lang string, torInfo TorInfo, snapshot *healthResponseSnapshot) {
	// Features — public-safe only; /metrics is internal (PART 20)
	if h.appConfig != nil {
		data.Features.GeoIP = "active"
	}
	if fallback := h.databaseFallbackInfo(); fallback != nil {
		data.Features.DatabaseFallbackAvailable = true
		data.Features.DatabaseFallback = fallback.Fallback
	}
	data.Features.TorEnabled = torInfo.Enabled
	data.Features.TorStarting = torInfo.Status == "starting"
	data.Features.TorStatus = torInfo.Status
	data.Features.TorOnionAddr = torInfo.Hostname
	if h.i2pSvc != nil {
		data.Features.I2PEnabled = h.i2pSvc.Enabled()
		data.Features.I2PStatus = h.i2pHealthStatus(checks["i2p"])
		data.Features.I2PRunning = data.Features.I2PStatus == "healthy"
		if data.Features.I2PRunning {
			data.Features.I2PAddress = h.i2pAddress()
		}
		data.Features.I2PProvider = h.i2pProvider()
	}
	if snapshot != nil {
		response := snapshot.response
		data.ProjectName, data.ProjectTagline, data.ProjectDescription = response.Project.Name, response.Project.Tagline, response.Project.Description
		data.Version, data.GoVersion, data.BuildCommit, data.BuildDate = response.Version, response.GoVersion, response.Build.Commit, response.Build.Date
		data.Uptime = humanformat.Duration(snapshot.uptime, lang)
		data.Mode, data.DBType, data.DBLocality = response.Mode, response.DBType, response.DBLocality
		data.Features = FeaturesData{TorEnabled: response.Features.Tor.Enabled, TorStarting: response.Features.Tor.Status == "starting", TorStatus: response.Features.Tor.Status, TorOnionAddr: response.Features.Tor.Hostname, I2PEnabled: response.Features.I2P.Enabled, I2PRunning: response.Features.I2P.Running, I2PStatus: response.Features.I2P.Status, I2PAddress: response.Features.I2P.Hostname, I2PProvider: response.Features.I2P.Provider, GeoIP: response.Features.GeoIP, DatabaseFallbackAvailable: response.Features.Database != nil, DatabaseFallback: response.Features.Database != nil && response.Features.Database.Fallback}
		data.TorEnabled, data.TorRunning, data.OnionAddress = response.Features.Tor.Enabled, response.Features.Tor.Running, response.Features.Tor.Hostname
		data.I2PEnabled, data.I2PRunning, data.I2PAddress = response.Features.I2P.Enabled, response.Features.I2P.Running, response.Features.I2P.Hostname
		data.PendingRestart, data.RestartReasons = response.PendingRestart, append([]string(nil), response.RestartReason...)
	}

}

func (h *SearchHandler) buildHealthzHTMLData(r *http.Request, appMode, timestamp string, checks map[string]string, lang string) HealthzHTMLData {
	data := HealthzHTMLData{}
	h.fillHealthzPageMetadata(&data, r, lang)
	h.fillHealthzConsentData(&data, r)
	h.fillHealthzProjectInfo(&data)
	h.fillHealthzRuntimeInfo(&data, r, appMode)
	h.fillHealthzChecks(&data, checks, lang)
	h.fillHealthzStats(&data, lang)
	data.Timestamp = timestamp
	data.TimestampDisplay = frontendHealthTimestamp(timestamp, r, lang)
	return data
}

func (h *SearchHandler) fillHealthzPageMetadata(data *HealthzHTMLData, r *http.Request, lang string) {
	data.Title = "Vidveil - Health Status"
	data.JavaScriptComponents = []string{"healthz-auto-refresh"}
	data.Theme = h.getRequestTheme(r)
	data.OfflineVariant = offlineVariant(data.Theme, lang, r)
	data.APIBase = h.appConfig.APIBasePath()
	data.Version = version.GetVersion()
	data.BuildDateTime = version.BuildTime
	data.Lang = lang
	data.Dir = i18n.Direction(lang)
	data.LanguageName = "English"
	if locale, ok := i18n.LocaleInfoFor(lang); ok {
		data.LanguageName = locale.NativeName
	}
	data.ActiveNav = "healthz"
}

func (h *SearchHandler) fillHealthzConsentData(data *HealthzHTMLData, r *http.Request) {
	consent := h.appConfig.Server.Privacy.GetConsentBanner(resolveLocale(r))
	data.HasConsentCookie = hasConsentCookie(r)
	data.TorRequest = urlvar.IsTorRequest(r)
	data.CSRFToken = cSRFTokenFromRequest(r)
	data.CurrentPath = r.URL.RequestURI()
	data.Announcements = activeAnnouncements(h.appConfig, r)
	data.ConsentMessage = consent.Message
	data.ConsentPolicyURL = consent.PolicyURL
	data.ConsentPolicyText = consent.PolicyText
	data.ConsentDeclineText = consent.DeclineText
	data.ConsentAcceptText = consent.AcceptText
	data.ConsentPreferencesText = consent.PreferencesText
	data.ConsentShowPreferences = consent.ShowPreferences
	data.ConsentDataSold = h.appConfig.Server.Privacy.Data.Sold
}

func (h *SearchHandler) fillHealthzProjectInfo(data *HealthzHTMLData) {
	data.ProjectName = "Vidveil"
	data.ProjectTagline = "Privacy-first video search"
	data.ProjectDescription = "Privacy-respecting adult video meta search"
}

func (h *SearchHandler) fillHealthzRuntimeInfo(data *HealthzHTMLData, r *http.Request, appMode string) {
	data.GoVersion = runtime.Version()
	data.BuildCommit = version.CommitID
	data.BuildDate = frontendHealthTimestamp(version.BuildTime, r, data.Lang)
	data.Uptime = humanformat.Duration(time.Since(serverStartTime), data.Lang)
	data.Mode = appMode
	data.DBType = h.databaseType()
	data.DBLocality = h.databaseLocality()
	data.Maintenance, _ = h.currentMaintenanceStatus()
	if h.appConfig != nil {
		data.PendingRestart = h.appConfig.PendingRestart
		data.RestartReasons = append([]string(nil), h.appConfig.RestartReasons...)
	}
}

func (h *SearchHandler) fillHealthzChecks(data *HealthzHTMLData, checks map[string]string, lang string) {
	data.Checks = ChecksData{
		Database: checks["database"], DatabaseText: frontendHealthCheckStatus(checks["database"], lang),
		Cache: checks["cache"], CacheText: frontendHealthCheckStatus(checks["cache"], lang),
		Disk: checks["disk"], DiskText: frontendHealthCheckStatus(checks["disk"], lang),
		Scheduler: checks["scheduler"], SchedulerText: frontendHealthCheckStatus(checks["scheduler"], lang),
		Tor: checks["tor"], TorText: frontendHealthCheckStatus(checks["tor"], lang),
		I2P: checks["i2p"], I2PText: frontendHealthCheckStatus(checks["i2p"], lang),
		Datasets: datasetHealthDisplay(h.healthRegistry, lang),
	}
}

func (h *SearchHandler) fillHealthzStats(data *HealthzHTMLData, lang string) {
	var stats StatsData
	if h.metrics != nil {
		stats.RequestsTotal = h.metrics.GetRequestsTotal()
		stats.Requests24h = h.metrics.GetRequests24h()
		stats.ActiveConnections = h.metrics.GetActiveConnections()
	}
	stats.Registered = healthStatDisplay(h.registeredHealthStats(), lang)
	data.Stats = stats
}

func (h *SearchHandler) applyHealthzSnapshotData(data *HealthzHTMLData, snapshot *healthResponseSnapshot, r *http.Request, lang string, torInfo TorInfo) TorInfo {
	data.MaintenanceMessage = localizedMaintenanceMessage(lang, data.Maintenance)
	data.DegradedReasons = healthDegradedReasonLabels(h.healthDegradedReasons(), lang)
	if snapshot != nil {
		response := snapshot.response
		torInfo = response.Features.Tor
		data.ProjectName, data.ProjectTagline, data.ProjectDescription = response.Project.Name, response.Project.Tagline, response.Project.Description
		data.Version, data.GoVersion, data.BuildCommit = response.Version, response.GoVersion, response.Build.Commit
		data.BuildDate = frontendHealthTimestamp(response.Build.Date, r, lang)
		data.Uptime = humanformat.Duration(snapshot.uptime, lang)
		data.Mode, data.DBType, data.DBLocality = response.Mode, response.DBType, response.DBLocality
		data.Maintenance = snapshot.maintenanceInfo
		data.MaintenanceMessage = localizedMaintenanceMessage(lang, data.Maintenance)
		data.PendingRestart, data.RestartReasons = response.PendingRestart, append([]string(nil), response.RestartReason...)
		data.DegradedReasons = healthDegradedReasonLabels(response.DegradedReasons, lang)
		data.Timestamp, data.TimestampDisplay = response.Timestamp, frontendHealthTimestamp(response.Timestamp, r, lang)
		data.Checks = ChecksData{
			Database: response.Checks.Database, DatabaseText: frontendHealthCheckStatus(response.Checks.Database, lang),
			Cache: response.Checks.Cache, CacheText: frontendHealthCheckStatus(response.Checks.Cache, lang),
			Disk: response.Checks.Disk, DiskText: frontendHealthCheckStatus(response.Checks.Disk, lang),
			Scheduler: response.Checks.Scheduler, SchedulerText: frontendHealthCheckStatus(response.Checks.Scheduler, lang),
			Tor: response.Checks.Tor, TorText: frontendHealthCheckStatus(response.Checks.Tor, lang),
			I2P: response.Checks.I2P, I2PText: frontendHealthCheckStatus(response.Checks.I2P, lang),
			Datasets: datasetHealthDisplayFromResults(response.Checks.Datasets, lang),
		}
		data.Stats = StatsData{RequestsTotal: response.Stats.RequestsTotal, Requests24h: response.Stats.Requests24h, ActiveConnections: response.Stats.ActiveConnections, Registered: healthStatDisplay(response.Stats.Registered, lang)}
		data.Features = FeaturesData{
			TorEnabled: response.Features.Tor.Enabled, TorStarting: response.Features.Tor.Status == "starting", TorStatus: response.Features.Tor.Status, TorOnionAddr: response.Features.Tor.Hostname,
			I2PEnabled: response.Features.I2P.Enabled, I2PRunning: response.Features.I2P.Running, I2PStatus: response.Features.I2P.Status, I2PAddress: response.Features.I2P.Hostname, I2PProvider: response.Features.I2P.Provider, GeoIP: response.Features.GeoIP,
		}
		data.TorEnabled, data.TorRunning, data.OnionAddress = torInfo.Enabled, torInfo.Running, torInfo.Hostname
		data.I2PEnabled, data.I2PRunning, data.I2PAddress = response.Features.I2P.Enabled, response.Features.I2P.Running, response.Features.I2P.Hostname
	}

	return torInfo
}

func (h *SearchHandler) prepareHealthzTemplateData(r *http.Request, status, appMode, timestamp string, checks map[string]string, snapshot *healthResponseSnapshot) (HealthzHTMLData, *http.Request, string) {
	torInfo := h.torHealthInfo()
	// Build template data per AI.md PART 13
	lang := resolveLocale(r)
	data := h.buildHealthzHTMLData(r, appMode, timestamp, checks, lang)
	torInfo = h.applyHealthzSnapshotData(&data, snapshot, r, lang, torInfo)

	applyHealthzStatusMode(&data, status, appMode, lang)

	h.applyHealthzBranding(&data, r)
	// Footer onion-address row — dropped entirely unless Tor is both enabled
	// and actually running (matches renderTemplate's identical gate).
	if torInfo.Enabled && torInfo.Running {
		data.TorEnabled = true
		data.TorRunning = true
		data.OnionAddress = torInfo.Hostname
	}
	if h.i2pIsHealthy(checks["i2p"]) {
		data.I2PEnabled = true
		data.I2PRunning = true
		data.I2PAddress = h.i2pAddress()
	}
	operatorData := map[string]interface{}{"OnionAddress": data.OnionAddress, "I2PAddress": data.I2PAddress}
	r = withOperatorVariables(r, operatorData)

	h.applyHealthzFeatures(&data, checks, lang, torInfo, snapshot)
	return data, r, lang
}

func (h *SearchHandler) renderHealthzHTML(w http.ResponseWriter, r *http.Request, status string, httpStatus int, appMode, uptime, timestamp string, checks map[string]string, snapshot *healthResponseSnapshot) {
	data, r, lang := h.prepareHealthzTemplateData(r, status, appMode, timestamp, checks, snapshot)

	// Guard against uninitialized template filesystem
	if templatesFS == nil {
		log.Printf("healthz template: templates filesystem not initialized")
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
		return
	}

	tmpl, err := h.parseHealthzTemplate(lang, r)

	if err != nil {
		log.Printf("healthz template parse: %v", err)
		writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
		return
	}

	writeHealthzTemplate(w, r, httpStatus, tmpl, data)
}

func healthStatDisplay(stats []health.StatResult, locale string) []HealthStatDisplay {
	display := make([]HealthStatDisplay, 0, len(stats))
	for _, stat := range stats {
		display = append(display, HealthStatDisplay{Label: healthStatLabel(locale, stat.Key), Value: stat.Value})
	}
	return display
}

// publicIndexablePaths lists the routes explicitly marked public for the
// robots meta directive (AI.md PART 16 "Robots Directive"). Every other route
// falls through to noindex,nofollow.
var publicIndexablePaths = map[string]bool{
	"/":                       true,
	"/about":                  true,
	"/privacy":                true,
	"/terms":                  true,
	"/help":                   true,
	"/server/about":           true,
	"/server/help":            true,
	"/server/privacy":         true,
	"/server/dpo":             true,
	"/server/terms":           true,
	"/server/contact":         true,
	"/server/security":        true,
	"/server/security/policy": true,
	"/server/docs/swagger":    true,
	"/server/docs/graphql":    true,
}

// robotsDirective computes the per-route robots meta value server-side per
// AI.md PART 16. Only explicitly public routes are indexable; everything else
// (API, health, debug, search result pages) fails closed.
func robotsDirective(r *http.Request) string {
	if r == nil {
		return "noindex,nofollow"
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if isRegisteredHubPage(path, nil) {
		return "noindex,nofollow"
	}
	if path == "" {
		path = "/"
	}
	if publicIndexablePaths[strings.ToLower(path)] {
		return "index,follow"
	}
	return "noindex,nofollow"
}

// RobotsTxt returns robots.txt from the shared wildcard policy per AI.md PART 11.
func (h *SearchHandler) RobotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain")

	robots := h.appConfig.Web.Robots

	deny := robots.Deny

	var b strings.Builder
	b.WriteString("User-agent: *\n")
	for _, path := range deny {
		if path == "" {
			continue
		}
		b.WriteString("Disallow: " + path + "\n")
	}
	allow := robots.Allow
	if len(allow) == 0 {
		allow = []string{"/"}
	}
	for _, path := range allow {
		if path == "" {
			continue
		}
		b.WriteString("Allow: " + path + "\n")
	}

	// Resolved per request via BuildURL (AI.md PART 12) — never frozen at
	// startup, so the advertised sitemap URL matches the Host/proto the
	// client actually used, including behind a reverse proxy.
	if sitemapURL, ok := urlvar.BuildAbsoluteURL(r, "/sitemap.xml"); ok {
		b.WriteString("\nSitemap: " + sitemapURL + "\n")
	}

	_, _ = w.Write([]byte(b.String()))
}

// SecurityTxt returns security.txt per RFC 9116 (AI.md PART 11 "Security
// Reports"). Contact: lines are emitted in preference order: (1) the
// repo-level vulnerability-reporting URL (web.security.report_url, e.g.
// GitHub private vulnerability reporting), (2) the rotating {security_id}
// coordinated-disclosure contact mode, (3) the mailto CC address.
func (h *SearchHandler) SecurityTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	isTor := urlvar.IsTorRequest(r)
	if !isTor {
		if body, ok := h.wellKnownOverride("security.txt"); ok {
			_, _ = w.Write(body)
			return
		}
	}
	contacts, isTor := h.securityTxtContacts(r)
	var body strings.Builder
	writeSecurityTxtContacts(&body, contacts)
	writeSecurityTxtMetadata(&body, r, isTor, h.securityTxtExpiry(), h.appConfig.Server.I18N.DefaultLanguage, h.appConfig.Server.I18N.AvailableLanguages)
	if keyURL, _, available := publicPGPKeyDetails(h.store, h.configDir, r); available {
		fmt.Fprintf(&body, "Encryption: %s\n", keyURL)
	}
	_, _ = w.Write([]byte(body.String()))
}

func (h *SearchHandler) wellKnownOverride(name string) ([]byte, bool) {
	dataDir := h.dataDir
	if dataDir == "" && h.appConfig != nil {
		dataDir = h.appConfig.Runtime.DataDir
	}
	if dataDir == "" || (name != "security.txt" && name != "llms.txt") {
		return nil, false
	}
	path := filepath.Join(dataDir, "web", ".well-known", name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	body, err := os.ReadFile(path)
	return body, err == nil
}

func (h *SearchHandler) securityTxtContacts(r *http.Request) ([]string, bool) {
	contacts := make([]string, 0, 3)
	isTor := urlvar.IsTorRequest(r)
	if reportURL := h.appConfig.Web.Security.ReportURL; reportURL != "" && !isTor {
		contacts = append(contacts, reportURL)
	}
	if h.appConfig.Server.Pages.Contact.Enabled && h.secretsMgr != nil {
		if secret, err := h.secretsMgr.GetInstallationSecret(r.Context()); err == nil {
			id := secreport.GenerateSecurityID(secret, time.Now())
			contacts = append(contacts, urlvar.BuildPageURL(r, "/server/contact")+"?security_id="+id)
		}
	}
	if isTor {
		if torMail := normalizedTorSecurityMail(h.appConfig.Server.Tor.ContactEmail); torMail != "" {
			contacts = append(contacts, torMail)
		}
	} else if mailto := normalizedSecurityMail(h.appConfig.Server.Contact.Security.Email, h.appConfig.Server.Contact.Admin.Email); mailto != "" {
		contacts = append(contacts, mailto)
	}
	return contacts, isTor
}

func normalizedTorSecurityMail(mail string) string {
	if mail == "" {
		return ""
	}
	if !strings.HasPrefix(mail, "mailto:") {
		return "mailto:" + mail
	}
	return mail
}

func normalizedSecurityMail(securityMail, adminMail string) string {
	mailto := strings.TrimSpace(securityMail)
	if mailto == "" {
		mailto = strings.TrimSpace(adminMail)
	}
	mailto = strings.TrimPrefix(mailto, "mailto:")
	if mailto != "" && !strings.HasPrefix(mailto, "mailto:") {
		return "mailto:" + mailto
	}
	return mailto
}

func writeSecurityTxtContacts(body *strings.Builder, contacts []string) {
	for _, contact := range contacts {
		fmt.Fprintf(body, "Contact: %s\n", contact)
	}
}

func (h *SearchHandler) securityTxtExpiry() string {
	expires := h.appConfig.Web.Security.Expires
	if expires == "" {
		return time.Now().AddDate(1, 0, 0).Format(time.RFC3339)
	}
	return expires
}

func writeSecurityTxtMetadata(body *strings.Builder, r *http.Request, isTor bool, expires, defaultLanguage string, availableLanguages []string) {
	fmt.Fprintf(body, "Policy: %s\n", urlvar.BuildURL(r, "/server/security/policy"))
	fmt.Fprintf(body, "Expires: %s\n", expires)
	if isTor || urlvar.IsI2PRequest(r) {
		return
	}
	languages := securityTxtLanguages(defaultLanguage, availableLanguages)
	if len(languages) > 1 {
		fmt.Fprintf(body, "Preferred-Languages: %s\n", strings.Join(languages, ", "))
	}
}

func securityTxtLanguages(defaultLanguage string, availableLanguages []string) []string {
	defaultLanguage = strings.TrimSpace(defaultLanguage)
	languages := make([]string, 0, len(availableLanguages))
	seen := make(map[string]struct{}, len(availableLanguages))
	appendLanguage := func(language string) {
		language = strings.TrimSpace(language)
		if language == "" {
			return
		}
		key := strings.ToLower(language)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		languages = append(languages, language)
	}
	appendLanguage(defaultLanguage)
	for _, language := range availableLanguages {
		appendLanguage(language)
	}
	return languages
}

// PGPKeyAsc serves /.well-known/pgp-key.asc per AI.md PART 12 "GPG Keypair
// Management". The public key lives at {config_dir}/security/pgp.pub.asc (written
// by "--maintenance pgp generate"). Returns 404 when no keypair exists.
func (h *SearchHandler) PGPKeyAsc(w http.ResponseWriter, r *http.Request) {
	if _, _, available := publicPGPKeyDetails(h.store, h.configDir, r); !available {
		http.NotFound(w, r)
		return
	}
	pgpPath := filepath.Join(h.configDir, "security", "pgp.pub.asc")
	data, err := os.ReadFile(pgpPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/pgp-keys")
	_, _ = w.Write(data)
}

// HumansTxt returns humans.txt per humanstxt.org standard (PART 16)
func (h *SearchHandler) HumansTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")

	// Get app info from config
	appName := h.appConfig.Server.Branding.Title
	if appName == "" {
		appName = "Vidveil"
	}

	// Resolved per request via BuildURL (AI.md PART 12) — never frozen at
	// startup, so the advertised URL matches the Host/proto the client
	// actually used, including behind a reverse proxy.
	appURL := urlvar.BuildPageURL(r, "")

	_, _ = fmt.Fprintf(w, `/* TEAM */
Name: %s Team
Site: %s
Location: Earth

/* THANKS */
Go: https://go.dev
Chi Router: https://github.com/go-chi/chi
Dracula Theme: https://draculatheme.com

/* SITE */
Last update: %s
Language: English
Doctype: HTML5
Standards: WCAG 2.1 AA, RFC 9116
Components: Go, SQLite, Valkey/Redis
`, appName, appURL, time.Now().Format("2006-01-02"))
}

// LlmsTxt serves the AI-agent discovery file per AI.md PART 14 "llms.txt (AI
// Discovery)". ALL projects MUST serve it; it is registered at both
// /.well-known/llms.txt and /llms.txt. Every URL is resolved per request via
// urlvar.BuildURL (reverse-proxy aware) so the advertised base URL always
// matches the Host/proto the client actually used. The metrics endpoint is
// deliberately never advertised (operational/internal only).
func (h *SearchHandler) LlmsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !urlvar.IsTorRequest(r) {
		if body, ok := h.wellKnownOverride("llms.txt"); ok {
			_, _ = w.Write(body)
			return
		}
	}
	var b strings.Builder
	writeLLMSTitle(&b, h.appConfig)
	writeLLMSAPIInfo(&b, r, h.appConfig)
	if h.appConfig.Web.LLMS.IncludeEndpoints {
		writeLLMSEndpoints(&b, h.appConfig)
	}
	writeLLMSCapabilities(&b)
	writeLLMSContacts(&b, h.appConfig)
	writeLLMSCustomSections(&b, h.appConfig)
	_, _ = w.Write([]byte(b.String()))
}

func writeLLMSTitle(b *strings.Builder, appConfig *config.AppConfig) {
	name := appConfig.Server.Branding.Title
	if name == "" {
		name = "Vidveil"
	}
	description := appConfig.Server.Branding.Description
	if description == "" {
		description = "Privacy-respecting adult video search"
	}
	fmt.Fprintf(b, "# %s\n> %s\n\n", name, description)
}

func writeLLMSAPIInfo(b *strings.Builder, r *http.Request, appConfig *config.AppConfig) {
	apiPath := appConfig.APIBasePath()
	apiBase := urlvar.BuildPageURL(r, apiPath)
	perMinute := appConfig.Server.RateLimit.Read.Requests
	window := appConfig.Server.RateLimit.Read.Window
	if window > 0 && window != 60 {
		perMinute = perMinute * 60 / window
	}
	fmt.Fprintln(b, "## API")
	fmt.Fprintf(b, "Base URL: %s\n", apiBase)
	fmt.Fprintln(b, "Authentication: Bearer token for protected endpoints")
	fmt.Fprintf(b, "Rate limit: %d requests/minute\n", perMinute)
	fmt.Fprintf(b, "MCP: %s (Streamable HTTP; same Bearer token as the API)\n\n", urlvar.BuildPageURL(r, "/mcp"))
}

func writeLLMSEndpoints(b *strings.Builder, appConfig *config.AppConfig) {
	fmt.Fprintln(b, "## Endpoints")
	for _, definition := range apiroute.Definitions() {
		if !definition.Listed || !llmsRouteEnabled(definition.Condition, appConfig) {
			continue
		}
		path := strings.ReplaceAll(definition.Path, "/api/{api_version}", appConfig.APIBasePath())
		label := "public"
		if definition.Auth != "none" {
			label = "Bearer token required"
		}
		fmt.Fprintf(b, "- %s %s - %s (%s)\n", definition.Method, path, definition.Summary, label)
		if appConfig.Web.LLMS.IncludeSchemas {
			writeLLMSEndpointSchema(b, definition)
		}
	}
	fmt.Fprintln(b, "- GET /server/healthz - Health check (public)")
	fmt.Fprintln(b)
}

func writeLLMSEndpointSchema(b *strings.Builder, definition apiroute.Definition) {
	metadata := map[string]any{
		"operationId": definition.OperationID, "request": definition.Request,
		"response": definition.Response, "primary": definition.Primary,
		"message": definition.Message, "binary": definition.Binary,
	}
	if encoded, err := json.Marshal(metadata); err == nil {
		fmt.Fprintf(b, "  Schema: `%s`\n", encoded)
	}
}

func writeLLMSCapabilities(b *strings.Builder) {
	fmt.Fprintln(b, "## Capabilities")
	fmt.Fprintln(b, "- Privacy-respecting metasearch across multiple video engines")
	fmt.Fprintln(b, "- Server-rendered search and favorites with no JavaScript required")
	fmt.Fprintln(b, "- JSON, SSE streaming, and plain-text result formats via content negotiation")
	fmt.Fprintln(b, "- Bang shortcuts for direct engine queries")
	fmt.Fprintln(b)
}

func writeLLMSContacts(b *strings.Builder, appConfig *config.AppConfig) {
	fmt.Fprintln(b, "## Contact")
	apiContact := appConfig.Server.Contact.General.Email
	securityContact := appConfig.Server.Contact.Security.Email
	if apiContact != "" {
		fmt.Fprintf(b, "API issues: %s\n", strings.TrimPrefix(apiContact, "mailto:"))
	}
	if securityContact != "" {
		fmt.Fprintf(b, "Security: %s\n", strings.TrimPrefix(securityContact, "mailto:"))
	}
}

func writeLLMSCustomSections(b *strings.Builder, appConfig *config.AppConfig) {
	for _, section := range appConfig.Web.LLMS.CustomSections {
		fmt.Fprintf(b, "\n## %s\n%s\n", html.EscapeString(section.Title), html.EscapeString(section.Content))
	}
}

func llmsRouteEnabled(condition string, appConfig *config.AppConfig) bool {
	switch condition {
	case "":
		return true
	case "debug":
		return false
	case "server.metrics.enabled":
		return appConfig != nil && appConfig.Server.Metrics.Enabled
	case "server.metrics.root.enabled":
		return appConfig != nil && appConfig.Server.Metrics.Enabled && appConfig.Server.Metrics.Root.Enabled
	default:
		return false
	}
}

type sitemapPage struct {
	path       string
	changefreq string
	priority   string
}

type sitemapImage struct {
	Loc string `xml:"image:loc"`
}
type sitemapURLEntry struct {
	Loc        string         `xml:"loc"`
	LastMod    string         `xml:"lastmod,omitempty"`
	ChangeFreq string         `xml:"changefreq"`
	Priority   string         `xml:"priority"`
	Images     []sitemapImage `xml:"image:image,omitempty"`
}
type sitemapXMLDocument struct {
	XMLName  xml.Name          `xml:"urlset"`
	XMLNS    string            `xml:"xmlns,attr"`
	ImageNS  string            `xml:"xmlns:image,attr,omitempty"`
	URLItems []sitemapURLEntry `xml:"url"`
}

type sitemapIndexEntry struct {
	Loc string `xml:"loc"`
}

type sitemapIndexDocument struct {
	XMLName xml.Name            `xml:"sitemapindex"`
	XMLNS   string              `xml:"xmlns,attr"`
	Entries []sitemapIndexEntry `xml:"sitemap"`
}

// SitemapXML returns sitemap.xml per AI.md PART 16.
func (h *SearchHandler) SitemapXML(w http.ResponseWriter, r *http.Request) {
	appConfig := h.appConfig
	if appConfig == nil {
		appConfig = config.DefaultAppConfig()
	}
	sitemapConfig := appConfig.Server.SEO.Sitemap
	if sitemapConfig.MaxURLs < 1 || sitemapConfig.MaxURLs > 50000 {
		sitemapConfig.MaxURLs = 50000
	}
	pages := sitemapPages(appConfig)
	if len(pages) > sitemapConfig.MaxURLs {
		doc := sitemapIndexDocument{XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9"}
		for start, index := 0, 1; start < len(pages); start, index = start+sitemapConfig.MaxURLs, index+1 {
			location, ok := urlvar.BuildAbsoluteURL(r, fmt.Sprintf("/sitemap-%d.xml", index))
			if ok {
				doc.Entries = append(doc.Entries, sitemapIndexEntry{Loc: location})
			}
		}
		data, err := xml.Marshal(sanitizePublicTemplateData(doc))
		if err != nil {
			http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
			return
		}
		h.writeSitemapXML(w, data)
		return
	}
	doc := h.buildSitemapDocument(r, appConfig, sitemapConfig, pages)
	data, err := xml.Marshal(sanitizePublicTemplateData(doc))
	if err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
		return
	}
	h.writeSitemapXML(w, data)
}

// SitemapChildXML returns 404 until the public sitemap exceeds its configured limit.
func (h *SearchHandler) SitemapChildXML(w http.ResponseWriter, r *http.Request) {
	appConfig := h.appConfig
	if appConfig == nil {
		appConfig = config.DefaultAppConfig()
	}
	sitemapConfig := appConfig.Server.SEO.Sitemap
	if sitemapConfig.MaxURLs < 1 || sitemapConfig.MaxURLs > 50000 {
		sitemapConfig.MaxURLs = 50000
	}
	pageNumber, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/sitemap-"), ".xml"))
	pages := sitemapPages(appConfig)
	if err != nil || pageNumber < 1 || len(pages) <= sitemapConfig.MaxURLs {
		http.NotFound(w, r)
		return
	}
	pageCount := len(pages) / sitemapConfig.MaxURLs
	if len(pages)%sitemapConfig.MaxURLs != 0 {
		pageCount++
	}
	if pageNumber > pageCount {
		http.NotFound(w, r)
		return
	}
	start := (pageNumber - 1) * sitemapConfig.MaxURLs
	pageSize := len(pages) - start
	if pageSize > sitemapConfig.MaxURLs {
		pageSize = sitemapConfig.MaxURLs
	}
	doc := h.buildSitemapDocument(r, appConfig, sitemapConfig, pages[start:start+pageSize])
	data, err := xml.Marshal(sanitizePublicTemplateData(doc))
	if err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
		return
	}
	h.writeSitemapXML(w, data)
}

func sitemapPages(appConfig *config.AppConfig) []sitemapPage {
	pages := []sitemapPage{
		{path: "/", changefreq: "daily", priority: "1.0"},
		{path: "/server/about", changefreq: "weekly", priority: "0.8"},
		{path: "/server/privacy", changefreq: "weekly", priority: "0.8"},
		{path: "/server/dpo", changefreq: "weekly", priority: "0.8"},
		{path: "/server/help", changefreq: "weekly", priority: "0.8"},
		{path: "/server/help/mcp", changefreq: "weekly", priority: "0.8"},
		{path: "/server/terms", changefreq: "weekly", priority: "0.8"},
		{path: "/server/security", changefreq: "weekly", priority: "0.8"},
		{path: "/server/security/policy", changefreq: "weekly", priority: "0.8"},
		{path: "/server/security/thanks", changefreq: "weekly", priority: "0.8"},
		{path: "/server/docs/swagger", changefreq: "weekly", priority: "0.7"},
		{path: "/server/docs/graphql", changefreq: "weekly", priority: "0.7"},
	}
	allowed := pages[:0]
	for _, page := range pages {
		if !isPersonalizedHubPage(page.path, appConfig) && robotsAllowsPath(page.path, appConfig.Web.Robots) {
			allowed = append(allowed, page)
		}
	}
	return allowed
}

func (h *SearchHandler) buildSitemapDocument(r *http.Request, appConfig *config.AppConfig, sitemapConfig config.SEOSitemapConfig, pages []sitemapPage) sitemapXMLDocument {
	doc := sitemapXMLDocument{XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9"}
	if sitemapConfig.IncludeImages {
		doc.ImageNS = "http://www.google.com/schemas/sitemap-image/1.1"
	}
	if _, ok := urlvar.BuildAbsoluteURL(r, ""); !ok {
		return doc
	}
	for _, page := range pages {
		location, ok := urlvar.BuildAbsoluteURL(r, page.path)
		if !ok {
			continue
		}
		entry := sitemapURLEntry{Loc: location, ChangeFreq: page.changefreq, Priority: page.priority}
		if sitemapConfig.IncludeImages {
			imagePath := h.brandingAssetURL(appConfig.Server.SEO.OGImage, "og-1200x630.png")
			if imagePath == "" {
				imagePath = "/static/icons/icon-512.png"
			}
			if imageURL, resolved := urlvar.BuildAbsoluteURL(r, imagePath); resolved {
				entry.Images = append(entry.Images, sitemapImage{Loc: imageURL})
			}
		}
		doc.URLItems = append(doc.URLItems, entry)
	}
	return doc
}

func (h *SearchHandler) writeSitemapXML(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	if _, err := w.Write([]byte(xml.Header)); err != nil {
		log.Printf("failed to write sitemap response")
		return
	}
	if _, err := w.Write(data); err != nil {
		log.Printf("failed to write sitemap response")
	}
}

func robotsAllowsPath(path string, robots config.RobotsConfig) bool {
	allowed := len(robots.Allow) == 0
	for _, rule := range robots.Allow {
		if rule != "" && strings.HasPrefix(path, strings.TrimSuffix(rule, "*")) {
			allowed = true
		}
	}
	for _, rule := range robots.Deny {
		if rule != "" && strings.HasPrefix(path, strings.TrimSuffix(rule, "*")) {
			return false
		}
	}
	return allowed
}

// Favicon serves favicon.ico - redirects to embedded ICO file
// Per AI.md PART 16: /favicon.ico served (embedded default or custom)
func (h *SearchHandler) Favicon(w http.ResponseWriter, r *http.Request) {
	if h.appConfig != nil && h.brandingAssetURL(h.appConfig.Server.Branding.Favicon, "favicon-32.png") != "" {
		http.Redirect(w, r, "/branding/favicon-32.png", http.StatusMovedPermanently)
		return
	}
	http.Redirect(w, r, "/static/images/favicon.ico", http.StatusMovedPermanently)
}

// AppleTouchIcon serves apple-touch-icon.png - redirects to embedded PNG icon
// Per AI.md PART 16: Browsers request this at root level
func (h *SearchHandler) AppleTouchIcon(w http.ResponseWriter, r *http.Request) {
	if h.appConfig != nil && h.brandingAssetURL(h.appConfig.Server.Branding.Favicon, "favicon-180.png") != "" {
		f, err := os.Open(filepath.Join(h.dataDir, "branding", "favicon-180.png"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		http.ServeContent(w, r, "apple-touch-icon.png", info.ModTime(), f)
		return
	}
	data, err := fs.ReadFile(templatesFS, "static/icons/icon-180.png")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(data)
}

// APISearch handles search API requests with content negotiation
// Supports: JSON (default), SSE streaming (Accept: text/event-stream), plain text
type apiSearchRequest struct {
	requestStart   time.Time
	format         string
	query          string
	searchQuery    string
	parsed         engine.ParsedQuery
	page           int
	engineNames    []string
	showAI         bool
	previewFirst   bool
	filterOpts     engine.ResultFilterOptions
	sessionID      string
	resultsPerPage int
}

func (h *SearchHandler) parseAPISearchRequest(w http.ResponseWriter, r *http.Request) (apiSearchRequest, bool) {
	state := apiSearchRequest{requestStart: time.Now(), format: detectResponseFormat(r), page: 1}
	state.query = httputil.QueryTextValue(r, "q")
	if state.query == "" {
		h.jsonError(w, "Query parameter 'q' is required", CodeValidation, http.StatusBadRequest)
		return state, false
	}
	state.parsed = h.engineMgr.ParseBangs(state.query)
	state.searchQuery = state.parsed.Query
	if state.searchQuery == "" {
		h.jsonError(w, "Query cannot be empty after bang parsing", CodeValidation, http.StatusBadRequest)
		return state, false
	}
	if page := httputil.QueryTextValue(r, "page"); page != "" {
		if parsed, err := strconv.Atoi(page); err == nil && parsed > 0 {
			state.page = parsed
		}
	}
	state.engineNames = requestEngineNames(r, state.parsed.Engines, h.engineMgr.ListEngines())
	if unknown := h.engineMgr.UnknownEngineNames(state.engineNames); len(unknown) > 0 {
		h.jsonErrorDetails(w, "Unknown engine(s): "+strings.Join(unknown, ", "), CodeValidation, http.StatusBadRequest, map[string]interface{}{"unknown_engines": unknown})
		return state, false
	}
	if !httputil.IsHeadRequest(r) {
		h.recordRecentSearch(state.query)
	}
	state.showAI = requestShowAIContent(r)
	state.previewFirst = requestPreviewFirst(r)
	state.filterOpts = parseResultFilterOptions(r)
	state.sessionID = httputil.QueryTextValue(r, "session")
	if count, err := strconv.Atoi(h.getRequestResultsPerPage(r)); err == nil {
		state.resultsPerPage = count
	}
	if values, present := r.URL.Query()["limit"]; present {
		if len(values) != 1 {
			h.jsonErrorDetails(w, "Limit must be an integer from 1 through 250", CodeValidation, http.StatusBadRequest, map[string]interface{}{"field": "limit", "rule": "range"})
			return state, false
		}
		limit, err := strconv.Atoi(values[0])
		if err != nil || limit < 1 || limit > 250 {
			h.jsonErrorDetails(w, "Limit must be an integer from 1 through 250", CodeValidation, http.StatusBadRequest, map[string]interface{}{"field": "limit", "rule": "range"})
			return state, false
		}
		state.resultsPerPage = limit
	}
	return state, true
}

func (h *SearchHandler) APISearch(w http.ResponseWriter, r *http.Request) {
	state, ok := h.parseAPISearchRequest(w, r)
	if !ok {
		return
	}
	if state.format == "text/event-stream" {
		h.handleSearchSSE(w, r, state)
		return
	}
	policyIDs := []string(nil)
	if h.geoipSvc != nil {
		policyIDs = h.geoipSvc.RestrictedContentIDs(getClientIP(r), h.isTorRequest(r))
	}
	skipCache := httputil.QueryTextValue(r, "nocache") == "1" || len(policyIDs) > 0
	cacheKey := apiSearchCacheKey(state)
	results, ok := h.apiSearchResults(w, r, state, policyIDs, cacheKey, skipCache)
	if !ok {
		return
	}
	h.writeAPISearchResponse(w, r, state, cacheKey, results)
}

func apiSearchCacheKey(state apiSearchRequest) string {
	key := cache.CacheKey(state.searchQuery, state.page, state.engineNames)
	filters := state.filterOpts
	key += fmt.Sprintf("|filters:%d:%d:%d:%s|ai:%t|preview:%t|results:%d", filters.MinQuality, filters.UserMinDuration, filters.MaxDuration, filters.SortBy, state.showAI, state.previewFirst, state.resultsPerPage)
	if len(state.parsed.Exclusions) > 0 {
		values := append([]string(nil), state.parsed.Exclusions...)
		sort.Strings(values)
		key += "|x:" + strings.Join(values, ",")
	}
	if len(state.parsed.ExactPhrases) > 0 {
		values := append([]string(nil), state.parsed.ExactPhrases...)
		sort.Strings(values)
		key += "|p:" + strings.Join(values, "\x1f")
	}
	if state.sessionID != "" {
		key += "|s:" + state.sessionID
	}
	if state.previewFirst {
		key += "|pf:1"
	}
	if state.resultsPerPage > 0 {
		key += "|n:" + strconv.Itoa(state.resultsPerPage)
	}
	return key
}

func (h *SearchHandler) apiSearchResults(w http.ResponseWriter, r *http.Request, state apiSearchRequest, policyIDs []string, key string, skipCache bool) (*model.SearchResponse, bool) {
	var results *model.SearchResponse
	if !skipCache && h.searchCache != nil {
		if cached, ok := h.searchCache.Get(key); ok {
			results = cached
			results.Data.Cached = true
			if h.metrics != nil {
				h.metrics.IncrementCacheHits()
			}
		}
	}
	if results != nil {
		return results, true
	}
	ctx := r.Context()
	ctx = engine.WithRestrictedContentIDs(withRequestSearchPreferences(ctx, r), policyIDs)
	filters := state.filterOpts
	results = h.engineMgr.SearchWithOperators(ctx, state.searchQuery, state.page, state.engineNames,
		state.parsed.ExactPhrases, state.parsed.Exclusions, state.parsed.RequiredTerms, state.previewFirst,
		state.sessionID, state.resultsPerPage, filters)
	results.Data.Cached = false
	if isSearchOverloaded(results) {
		h.writeSearchOverloadJSON(w)
		return nil, false
	}
	if h.searchCache != nil {
		h.searchCache.Set(key, results)
	}
	h.recordSearchMetrics(results)
	return results, true
}

func (h *SearchHandler) writeAPISearchResponse(w http.ResponseWriter, r *http.Request, state apiSearchRequest, cacheKey string, results *model.SearchResponse) {
	results.Data.Query = state.query
	results.Data.SearchQuery = state.searchQuery
	results.Data.HasBang = state.parsed.HasBang
	results.Data.BangEngines = state.parsed.Engines
	results.Data.InvalidBang = state.parsed.InvalidBang
	results.Data.RelatedSearches = h.engineMgr.GetValidatedRelatedSearches(state.searchQuery, 8)
	etagHash := sha256.Sum256([]byte(cacheKey + strconv.Itoa(len(results.Data.Results))))
	etag := `"` + hex.EncodeToString(etagHash[:16]) + `"`
	w.Header().Set("Vary", "Accept")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if suggestion := h.engineMgr.SpellCorrect(state.searchQuery); suggestion != "" {
		results.Data.SpellSuggestion = suggestion
	}
	if h.writeAPISearchAlternateFormat(w, r, state.format, results) {
		return
	}
	results.Data.SearchTimeMS = time.Since(state.requestStart).Milliseconds()
	if httputil.QueryTextValue(r, "display") == "human" {
		response := *results
		response.Data = results.Data
		response.Data.Display = &model.SearchDisplay{
			SearchTime:  humanformat.Duration(time.Duration(results.Data.SearchTimeMS)*time.Millisecond, resolveLocale(r)),
			ResultCount: results.Pagination.Total, ResultCountText: humanformat.Count(int64(results.Pagination.Total), resolveLocale(r)),
			ResultCountFormats: formatResultCountFormats(results.Pagination.Total, resolveLocale(r)),
		}
		h.jsonResponse(w, &response)
		return
	}
	h.jsonResponse(w, results)
}

func (h *SearchHandler) writeAPISearchAlternateFormat(w http.ResponseWriter, r *http.Request, format string, results *model.SearchResponse) bool {
	switch format {
	case "application/rss+xml":
		renderSearchRSS(w, r, results, h.appConfig)
	case "application/atom+xml":
		renderSearchAtom(w, r, results, h.appConfig)
	case "text/csv":
		renderSearchCSV(w, results)
	case "text/plain":
		writePlainSearchResponse(w, results)
	default:
		return false
	}
	return true
}

func writePlainSearchResponse(w http.ResponseWriter, results *model.SearchResponse) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, "query: %s\n", results.Data.Query)
	if results.Data.SpellSuggestion != "" {
		_, _ = fmt.Fprintf(w, "did_you_mean: %s\n", results.Data.SpellSuggestion)
	}
	_, _ = fmt.Fprintf(w, "results: %d\n---\n", results.Pagination.Total)
	for i, result := range results.Data.Results {
		_, _ = fmt.Fprintf(w, "%d. %s\n   url: %s\n   source: %s\n", i+1, result.Title, result.URL, result.Source)
		if result.Duration != "" {
			_, _ = fmt.Fprintf(w, "   duration: %s\n", result.Duration)
		}
		if result.Views != "" {
			_, _ = fmt.Fprintf(w, "   views: %s\n", result.Views)
		}
		_, _ = fmt.Fprintln(w)
	}
}

// handleSearchSSE handles SSE streaming for search results
type searchSSEStreamSummary struct {
	enginesWithResults int
	resultCount        int
}

func (h *SearchHandler) handleSearchSSE(w http.ResponseWriter, r *http.Request, request apiSearchRequest) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	rc := http.NewResponseController(w)
	if h.metrics != nil {
		h.metrics.IncrementSearches()
	}
	ctx := r.Context()
	ctx = h.searchContext(r, withRequestSearchPreferences(ctx, r))
	enginesTotal := h.engineMgr.EnginesToUseCount(request.engineNames)
	results := h.engineMgr.SearchStreamWithOperators(ctx, request.searchQuery, request.page, request.engineNames,
		request.parsed.ExactPhrases, request.parsed.Exclusions, request.parsed.RequiredTerms, nil, request.showAI,
		request.filterOpts.MinQuality, request.previewFirst, request.filterOpts.UserMinDuration,
		request.filterOpts.MaxDuration, request.resultsPerPage, request.sessionID)
	summary, overloaded := h.writeSearchSSEEvents(w, r, rc, results)
	if !overloaded {
		h.writeSearchSSEDone(w, r, rc, request.requestStart, enginesTotal, summary)
	}
}

func (h *SearchHandler) writeSearchSSEEvents(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, results <-chan engine.StreamResult) (searchSSEStreamSummary, bool) {
	engines := make(map[string]struct{})
	offset := parseDisplayCountOffset(r)
	displayCount, resultCount := offset, 0
	for result := range results {
		if result.Overloaded {
			if _, err := fmt.Fprintf(w, "event: error\ndata: {\"ok\":false,\"error\":\"%s\",\"message\":\"%s\"}\n\n", CodeRateLimited, MsgRateLimited); err != nil {
				return searchSSEStreamSummary{}, true
			}
			if err := rc.Flush(); err != nil {
				return searchSSEStreamSummary{}, true
			}
			return searchSSEStreamSummary{}, true
		}
		if result.Engine != "" && result.Engine != "all" && result.Error == "" {
			engines[result.Engine] = struct{}{}
		}
		if result.Result.Title != "" {
			resultCount++
			if displayCount < int(^uint(0)>>1) {
				displayCount++
			}
			result.DisplayCount = displayCount
			result.DisplayCountText = humanformat.Count(int64(displayCount), resolveLocale(r))
		}
		data, err := json.Marshal(result)
		if err != nil {
			log.Printf("search stream: encode result event: %v", err)
			continue
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return searchSSEStreamSummary{}, true
		}
		if err := rc.Flush(); err != nil {
			return searchSSEStreamSummary{}, true
		}
	}
	return searchSSEStreamSummary{enginesWithResults: len(engines), resultCount: resultCount}, false
}

func (h *SearchHandler) writeSearchSSEDone(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, started time.Time, enginesTotal int, summary searchSSEStreamSummary) {
	elapsedMS := time.Since(started).Milliseconds()
	if h.metrics != nil {
		h.metrics.RecordSearchResult(time.Duration(elapsedMS)*time.Millisecond, summary.resultCount)
	}
	doneEvent, err := json.Marshal(map[string]interface{}{
		"done": true, "engine": "all", "elapsed_ms": elapsedMS,
		"elapsed_display": humanformat.Duration(time.Duration(elapsedMS)*time.Millisecond, resolveLocale(r)),
		"engines_total":   enginesTotal, "engines_with_results": summary.enginesWithResults,
	})
	if err != nil {
		log.Printf("search stream: encode completion event: %v", err)
		return
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", doneEvent); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		log.Printf("search stream: flush completion event: %v", err)
	}
}

func parseDisplayCountOffset(r *http.Request) int {
	offset, err := strconv.Atoi(httputil.QueryTextValue(r, "display_offset"))
	if err != nil || offset < 0 {
		return 0
	}
	return offset
}

// APIBangs returns list of available bang shortcuts
func (h *SearchHandler) APIBangs(w http.ResponseWriter, r *http.Request) {
	// Detect response format per AI.md PART 14
	format := detectResponseFormat(r)

	bangs := h.engineMgr.ListBangs()

	// Plain text format
	if format == "text/plain" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "bangs: %d\n---\n", len(bangs))
		for _, b := range bangs {
			// b.Bang already has ! prefix per bangs.go line 287
			_, _ = fmt.Fprintf(w, "%s - %s\n", b.Bang, b.EngineName)
		}
		return
	}

	h.jsonResponse(w, map[string]interface{}{
		"ok":    true,
		"data":  bangs,
		"count": len(bangs),
	})
}

// APIAutocomplete returns search, performer, and bang autocomplete suggestions.
func (h *SearchHandler) APIAutocomplete(w http.ResponseWriter, r *http.Request) {
	format := detectResponseFormat(r)
	query := httputil.QueryTextValue(r, "q")
	if query == "" {
		h.writePopularAutocomplete(w, format)
		return
	}
	if h.writeBangAutocomplete(w, r, format, query) || h.writePerformerAutocomplete(w, r, format, query) {
		return
	}
	h.writeSearchAutocomplete(w, format, query)
}

func (h *SearchHandler) writeAutocompleteJSON(w http.ResponseWriter, data apiroute.AutocompleteData) {
	h.jsonResponse(w, apiroute.AutocompleteResponse{OK: true, Data: data})
}

func writeAutocompletePlain(w http.ResponseWriter, kind, replace string, suggestions []string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, "type: %s\n", kind)
	if replace != "" {
		_, _ = fmt.Fprintf(w, "replace: %s\n", replace)
	}
	_, _ = fmt.Fprintf(w, "suggestions: %d\n---\n", len(suggestions))
	for _, suggestion := range suggestions {
		_, _ = fmt.Fprintln(w, suggestion)
	}
}

func (h *SearchHandler) writePopularAutocomplete(w http.ResponseWriter, format string) {
	popular := engine.GetPopularSearches(10)
	if format == "text/plain" {
		writeAutocompletePlain(w, "popular", "", popular)
		return
	}
	suggestions := make([]apiroute.AutocompleteSuggestion, 0, len(popular))
	for _, term := range popular {
		suggestions = append(suggestions, apiroute.AutocompleteSuggestion{Term: term, Type: "popular"})
	}
	h.writeAutocompleteJSON(w, apiroute.AutocompleteData{Suggestions: suggestions, Type: "popular"})
}

func (h *SearchHandler) writeBangAutocomplete(w http.ResponseWriter, r *http.Request, format, query string) bool {
	if strings.HasPrefix(query, "!") && len(query) > 1 {
		suggestions := h.engineMgr.AutocompleteBangs(query[1:])
		h.writeBangSuggestions(w, format, "bang", "", suggestions)
		return true
	}
	if strings.HasSuffix(query, " !") {
		bangs := h.engineMgr.ListBangs()
		if len(bangs) > 10 {
			bangs = bangs[:10]
		}
		suggestions := make([]engine.AutocompleteSuggestion, 0, len(bangs))
		for _, bang := range bangs {
			suggestions = append(suggestions, engine.AutocompleteSuggestion{Bang: bang.Bang, EngineName: bang.EngineName})
		}
		h.writeBangSuggestions(w, format, "bang_start", "", suggestions)
		return true
	}
	words := strings.Fields(query)
	if len(words) == 0 {
		return false
	}
	last := words[len(words)-1]
	if !strings.HasPrefix(last, "!") || len(last) == 1 {
		return false
	}
	h.writeBangSuggestions(w, format, "bang", last, h.engineMgr.AutocompleteBangs(last[1:]))
	return true
}

func (h *SearchHandler) writeBangSuggestions(w http.ResponseWriter, format, kind, replace string, suggestions []engine.AutocompleteSuggestion) {
	if format != "text/plain" {
		items := make([]apiroute.AutocompleteSuggestion, 0, len(suggestions))
		for _, suggestion := range suggestions {
			items = append(items, apiroute.AutocompleteSuggestion{Term: suggestion.Bang, Type: kind, Bang: suggestion.Bang, EngineName: suggestion.EngineName, DisplayName: suggestion.DisplayName, ShortCode: suggestion.ShortCode})
		}
		h.writeAutocompleteJSON(w, apiroute.AutocompleteData{Suggestions: items, Type: kind, Replace: replace})
		return
	}
	lines := make([]string, 0, len(suggestions))
	for _, suggestion := range suggestions {
		lines = append(lines, suggestion.Bang+" - "+suggestion.EngineName)
	}
	writeAutocompletePlain(w, kind, replace, lines)
}

func (h *SearchHandler) writePerformerAutocomplete(w http.ResponseWriter, r *http.Request, format, query string) bool {
	words := strings.Fields(query)
	atIndex := trailingPerformerIndex(words)
	if atIndex < 0 {
		return false
	}
	replace := strings.Join(words[atIndex:], " ")
	performers := engine.AutocompletePerformers(strings.TrimPrefix(replace, "@"), 12)
	suggestions := make([]apiroute.AutocompleteSuggestion, 0, len(performers))
	lines := make([]string, 0, len(performers))
	for _, performer := range performers {
		term := "@" + performer.Name
		suggestions = append(suggestions, apiroute.AutocompleteSuggestion{Term: term, Type: "performer"})
		lines = append(lines, term)
	}
	if len(suggestions) == 0 && atIndex != len(words)-1 {
		return false
	}
	if format == "text/plain" {
		writeAutocompletePlain(w, "performer", replace, lines)
		return true
	}
	h.writeAutocompleteJSON(w, apiroute.AutocompleteData{Suggestions: suggestions, Type: "performer", Replace: replace})
	return true
}

func trailingPerformerIndex(words []string) int {
	for i := len(words) - 1; i >= 0; i-- {
		if strings.HasPrefix(words[i], "!") {
			return -1
		}
		if strings.HasPrefix(words[i], "@") {
			return i
		}
	}
	return -1
}

func (h *SearchHandler) writeSearchAutocomplete(w http.ResponseWriter, format, query string) {
	words := strings.Fields(query)
	prefix := query
	if len(words) > 0 {
		prefix = strings.ToLower(words[len(words)-1])
	}
	suggestions := engine.AutocompleteSuggestions(prefix, 12)
	if format == "text/plain" {
		lines := make([]string, 0, len(suggestions))
		for _, suggestion := range suggestions {
			lines = append(lines, suggestion.Term+" [search]")
		}
		writeAutocompletePlain(w, "search", "", lines)
		return
	}
	items := make([]apiroute.AutocompleteSuggestion, 0, len(suggestions))
	for _, suggestion := range suggestions {
		items = append(items, apiroute.AutocompleteSuggestion{Term: suggestion.Term, Type: "search"})
	}
	h.writeAutocompleteJSON(w, apiroute.AutocompleteData{Suggestions: items, Type: "search"})
}

// APIEngines returns list of available engines
func (h *SearchHandler) APIEngines(w http.ResponseWriter, r *http.Request) {
	// Detect response format per AI.md PART 14
	format := detectResponseFormat(r)

	engines := h.engineMgr.ListEngines()
	for index := range engines {
		if h.healthRegistry != nil {
			engines[index].CheckStatus, _ = h.healthRegistry.Status(engine.EngineHealthCheckKey(engines[index].Name))
		}
	}

	// Plain text format
	if format == "text/plain" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "engines: %d\n---\n", len(engines))
		for _, e := range engines {
			status := "enabled"
			if !e.Enabled {
				status = "disabled"
			}
			_, _ = fmt.Fprintf(w, "%s (%s) - tier %d [%s] [health: %s]\n", e.Name, e.DisplayName, e.Tier, status, e.CheckStatus)
		}
		return
	}

	h.jsonResponse(w, model.EnginesResponse{
		Ok:   true,
		Data: engines,
	})
}

// APIEngineDetails returns details for a specific engine
func (h *SearchHandler) APIEngineDetails(w http.ResponseWriter, r *http.Request) {
	// Detect response format per AI.md PART 14
	format := detectResponseFormat(r)

	name := httputil.PathTextValue(chi.URLParam(r, "name"))
	eng, ok := h.engineMgr.GetEngine(name)
	if !ok {
		h.jsonError(w, "Engine not found", CodeNotFound, http.StatusNotFound)
		return
	}

	caps := eng.Capabilities()
	checkStatus := ""
	if h.healthRegistry != nil {
		checkStatus, _ = h.healthRegistry.Status(engine.EngineHealthCheckKey(eng.Name()))
	}

	// Plain text format
	if format == "text/plain" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "name: %s\n", eng.Name())
		_, _ = fmt.Fprintf(w, "display_name: %s\n", eng.DisplayName())
		_, _ = fmt.Fprintf(w, "tier: %d\n", eng.Tier())
		_, _ = fmt.Fprintf(w, "enabled: %t\n", eng.IsAvailable())
		_, _ = fmt.Fprintf(w, "check_status: %s\n", checkStatus)
		_, _ = fmt.Fprintf(w, "has_preview: %t\n", caps.HasPreview)
		_, _ = fmt.Fprintf(w, "has_download: %t\n", caps.HasDownload)
		return
	}

	h.jsonResponse(w, map[string]interface{}{
		"ok": true,
		"data": model.EngineInfo{
			Name:        eng.Name(),
			DisplayName: eng.DisplayName(),
			Enabled:     eng.IsAvailable(),
			Available:   eng.IsAvailable(),
			CheckStatus: checkStatus,
			Tier:        eng.Tier(),
			Capabilities: &model.EngineCapabilities{
				HasPreview:  caps.HasPreview,
				HasDownload: caps.HasDownload,
			},
		},
	})
}

// APIEngineHealth returns health stats for all engines (circuit breaker state, latency, uptime).
func (h *SearchHandler) APIEngineHealth(w http.ResponseWriter, r *http.Request) {
	engines := h.engineMgr.ListEnginesWithHealth()
	for index := range engines {
		if h.healthRegistry != nil {
			engines[index].CheckStatus, _ = h.healthRegistry.Status(engine.EngineHealthCheckKey(engines[index].Name))
		}
	}

	// Plain text format per AI.md PART 14 content negotiation
	if detectResponseFormat(r) == "text/plain" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		for _, e := range engines {
			_, _ = fmt.Fprintf(w, "name: %s\n", e.Name)
			_, _ = fmt.Fprintf(w, "circuit_state: %s\n", e.Health.CircuitState)
			_, _ = fmt.Fprintf(w, "uptime_pct: %.2f\n", e.Health.UptimePct)
			_, _ = fmt.Fprintf(w, "avg_latency_ms: %d\n", e.Health.AvgLatencyMs)
			_, _ = fmt.Fprintf(w, "total_successes: %d\n", e.Health.TotalSuccesses)
			_, _ = fmt.Fprintf(w, "total_failures: %d\n", e.Health.TotalFailures)
			_, _ = fmt.Fprintln(w)
		}
		return
	}

	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"ok":   true,
		"data": engines,
	})
}

// APIStats returns public statistics
func (h *SearchHandler) APIStats(w http.ResponseWriter, r *http.Request) {
	// Detect response format per AI.md PART 14
	format := detectResponseFormat(r)

	enabled := h.engineMgr.EnabledCount()
	total := len(h.engineMgr.ListEngines())

	// Plain text format
	if format == "text/plain" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "engines_enabled: %d\n", enabled)
		_, _ = fmt.Fprintf(w, "engines_total: %d\n", total)
		return
	}

	h.jsonResponse(w, map[string]interface{}{
		"ok": true,
		"data": map[string]interface{}{
			"engines_enabled": enabled,
			"engines_total":   total,
		},
	})
}

// APIVersion returns server version info
// Per AI.md PART 13: {api_version}/version returns version, commit, build_date, official_site.
func (h *SearchHandler) APIVersion(w http.ResponseWriter, r *http.Request) {
	h.jsonResponse(w, map[string]interface{}{
		"ok": true,
		"data": map[string]interface{}{
			"version":       version.GetVersion(),
			"commit":        version.CommitID,
			"build_date":    version.BuildTime,
			"official_site": version.OfficialSite,
		},
	})
}

// APIHealthCheck handles /api/{api_version}/server/healthz with the shared
// health response and API formatting rules from AI.md PARTS 13 and 14.
func (h *SearchHandler) APIHealthCheck(w http.ResponseWriter, r *http.Request) {
	// API routes default to JSON but support text output per AI.md PART 14
	// Format detection: .txt extension > Accept header > client type > default JSON
	if snapshot := h.cachedHealthSnapshot(); snapshot != nil {
		h.writeCachedHealthResponse(w, r, getAPIResponseFormat(r), snapshot, true)
		return
	}

	format := getAPIResponseFormat(r)
	state := h.buildAPIHealthCheckState(r)
	uptime := getUptime()
	timestamp := time.Now().UTC().Format(time.RFC3339)
	appMode := h.healthSnapshotMode()

	// Text output for CLI tools per AI.md PART 13 canonical field order
	if format == "text" {
		h.writeAPIHealthCheckText(w, apiHealthCheckTextData{
			handler: h, httpStatus: state.httpStatus, projectName: state.project.Name,
			tagline: state.project.Tagline, description: state.project.Description, status: state.status,
			degradedReasons: state.degraded, uptime: uptime, appMode: appMode,
			timestamp: timestamp, maintenanceInfo: state.maintenanceInfo, tor: state.tor,
			checks: state.checks, datasetChecks: state.datasetChecks,
		})
		return
	}

	// JSON response (default) uses the same canonical field shape as /healthz.
	data := apiHealthResponseData{
		project: state.project,
		status:  state.status, degradedReasons: state.degraded, uptime: uptime, mode: appMode,
		timestamp: timestamp, maintenanceInfo: state.maintenanceInfo, tor: state.tor,
		checks: state.checks, datasetChecks: state.datasetChecks,
	}
	writeHealthJSON(w, state.httpStatus, h.buildAPIHealthResponse(data))
}

type apiHealthCheckState struct {
	checks           map[string]string
	datasetChecks    []health.CheckResult
	datasetKeys      map[string]bool
	criticalDatasets map[string]bool
	tor              TorInfo
	status           string
	httpStatus       int
	degraded         []string
	maintenanceInfo  *maintenance.MaintenanceStatus
	project          ProjectInfo
}

func (h *SearchHandler) buildAPIHealthCheckState(r *http.Request) apiHealthCheckState {
	state := h.collectAPIHealthChecks(r)
	state.status, state.httpStatus = healthStatusFromChecksWithDatasets(state.checks, state.datasetKeys, state.criticalDatasets)
	state.degraded = h.healthDegradedReasons()
	if state.status == "healthy" && len(state.degraded) > 0 {
		state.status = "degraded"
	}
	var inMaintenance bool
	state.maintenanceInfo, inMaintenance = h.currentMaintenanceStatus()
	if inMaintenance {
		state.status, state.httpStatus = "maintenance", http.StatusServiceUnavailable
	}
	if state.status == "healthy" && h.pendingRestart() {
		state.status = "restart_required"
	}
	if signalstate.IsShuttingDown() {
		state.status, state.httpStatus = "shutting_down", http.StatusServiceUnavailable
	}
	if state.status != "degraded" {
		state.degraded = nil
	}
	state.project = h.healthSnapshotProject()
	return state
}

func (h *SearchHandler) collectAPIHealthChecks(r *http.Request) apiHealthCheckState {
	state := apiHealthCheckState{checks: map[string]string{
		"database": h.cachedCoreCheck("database", func() string { return h.checkDatabase(r.Context()) }),
		"cache":    h.cachedCoreCheck("cache", h.checkCache), "disk": h.cachedCoreCheck("disk", h.checkDisk),
		"scheduler": h.cachedCoreCheck("scheduler", h.checkScheduler),
	}}
	state.tor = h.torHealthInfo()
	if check := torHealthCheck(state.tor.Status); check != "" {
		state.checks["tor"] = check
	}
	if check := h.checkI2P(r.Context()); check != "" {
		state.checks["i2p"] = check
	}
	state.datasetChecks, state.datasetKeys, state.criticalDatasets = h.cachedDatasetChecks()
	for _, item := range state.datasetChecks {
		state.checks[item.Key] = item.Status
	}
	return state
}

type apiHealthCheckTextData struct {
	handler         *SearchHandler
	httpStatus      int
	projectName     string
	tagline         string
	description     string
	status          string
	degradedReasons []string
	uptime          string
	appMode         string
	timestamp       string
	maintenanceInfo *maintenance.MaintenanceStatus
	tor             TorInfo
	checks          map[string]string
	datasetChecks   []health.CheckResult
}

func (h *SearchHandler) writeAPIHealthCheckText(w http.ResponseWriter, data apiHealthCheckTextData) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(data.httpStatus)
	writeAPIHealthProjectAndStatus(w, data)
	writeAPIHealthBuildAndRuntime(w, data)
	writeAPIHealthFeatures(w, data)
	writeAPIHealthChecks(w, data)
	writeAPIHealthStats(w, data.handler)
}

func writeAPIHealthProjectAndStatus(w http.ResponseWriter, data apiHealthCheckTextData) {
	if _, err := fmt.Fprintf(w, "project.name: %s\n", data.projectName); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "project.tagline: %s\n", data.tagline); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "project.description: %s\n", data.description); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "status: %s\n", data.status); err != nil {
		return
	}
	if len(data.degradedReasons) > 0 {
		if _, err := fmt.Fprintf(w, "degraded_reasons: %s\n", strings.Join(data.degradedReasons, ", ")); err != nil {
			return
		}
	}
	if data.handler.appConfig != nil && data.handler.appConfig.PendingRestart {
		if _, err := fmt.Fprintln(w, "pending_restart: true"); err != nil {
			return
		}
		for _, reason := range data.handler.appConfig.RestartReasons {
			if _, err := fmt.Fprintf(w, "restart_reason: %s\n", reason); err != nil {
				return
			}
		}
	}
}

func writeAPIHealthBuildAndRuntime(w http.ResponseWriter, data apiHealthCheckTextData) {
	if _, err := fmt.Fprintf(w, "version: %s\n", version.GetVersion()); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "go_version: %s\n", version.GoVersion); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "build.commit: %s\n", version.CommitID); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "build.date: %s\n", version.BuildTime); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "uptime: %s\n", data.uptime); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "mode: %s\n", data.appMode); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "timestamp: %s\n", data.timestamp); err != nil {
		return
	}
	writeAPIHealthMaintenance(w, data.maintenanceInfo)
}

func writeAPIHealthMaintenance(w http.ResponseWriter, info *maintenance.MaintenanceStatus) {
	if info == nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.reason: %s\n", info.Reason); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.message: %s\n", info.Message); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.since: %s\n", info.Since.Format(time.RFC3339)); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.self_healing.enabled: %t\n", info.SelfHealing.Enabled); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "maintenance.self_healing.attempts: %d\n", info.SelfHealing.Attempts); err != nil {
		return
	}
	if info.SelfHealing.NextAttempt != nil {
		if _, err := fmt.Fprintf(w, "maintenance.self_healing.next_attempt: %s\n", info.SelfHealing.NextAttempt.Format(time.RFC3339)); err != nil {
			return
		}
	}
}

func writeAPIHealthFeatures(w http.ResponseWriter, data apiHealthCheckTextData) {
	if _, err := fmt.Fprintf(w, "features.tor.enabled: %v\n", data.tor.Enabled); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.tor.running: %v\n", data.tor.Running); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.tor.status: %s\n", data.tor.Status); err != nil {
		return
	}
	if data.tor.Running {
		if _, err := fmt.Fprintf(w, "features.tor.hostname: %s\n", data.tor.Hostname); err != nil {
			return
		}
	}
	writeAPIHealthI2PFeatures(w, data.handler, data.checks["i2p"])
	if _, err := fmt.Fprintln(w, "features.geoip: active"); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.cache.fallback: %t\n", data.handler.cacheFallback()); err != nil {
		return
	}
	if fallback := data.handler.databaseFallbackInfo(); fallback != nil {
		_, _ = fmt.Fprintf(w, "features.database.fallback: %t\n", fallback.Fallback)
	}
}

func writeAPIHealthI2PFeatures(w http.ResponseWriter, h *SearchHandler, status string) {
	running := h.i2pIsHealthy(status)
	if _, err := fmt.Fprintf(w, "features.i2p.enabled: %v\n", h.i2pSvc != nil && h.i2pSvc.Enabled()); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.i2p.running: %v\n", running); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "features.i2p.status: %s\n", h.i2pHealthStatus(status)); err != nil {
		return
	}
	if running {
		if _, err := fmt.Fprintf(w, "features.i2p.hostname: %s\n", h.i2pAddress()); err != nil {
			return
		}
	}
	if _, err := fmt.Fprintf(w, "features.i2p.provider: %s\n", h.i2pProvider()); err != nil {
		return
	}
}

func writeAPIHealthChecks(w http.ResponseWriter, data apiHealthCheckTextData) {
	for _, key := range []string{"database", "cache", "disk", "scheduler"} {
		if _, err := fmt.Fprintf(w, "checks.%s: %s\n", key, data.checks[key]); err != nil {
			return
		}
	}
	for _, key := range []string{"tor", "i2p"} {
		if status, ok := data.checks[key]; ok {
			if _, err := fmt.Fprintf(w, "checks.%s: %s\n", key, status); err != nil {
				return
			}
		}
	}
	for _, item := range data.datasetChecks {
		if _, err := fmt.Fprintf(w, "checks.%s: %s\n", item.Key, item.Status); err != nil {
			return
		}
	}
}

func writeAPIHealthStats(w http.ResponseWriter, h *SearchHandler) {
	if _, err := fmt.Fprintf(w, "stats.requests_total: %d\n", h.getRequestsTotal()); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "stats.requests_24h: %d\n", h.getRequests24h()); err != nil {
		return
	}
	if _, err := fmt.Fprintf(w, "stats.active_connections: %d\n", h.getActiveConnections()); err != nil {
		return
	}
	for _, item := range h.registeredHealthStats() {
		if _, err := fmt.Fprintf(w, "stats.%s: %d\n", item.Key, item.Value); err != nil {
			return
		}
	}
}

type apiHealthResponseData struct {
	project         ProjectInfo
	status          string
	degradedReasons []string
	uptime          string
	mode            string
	timestamp       string
	maintenanceInfo *maintenance.MaintenanceStatus
	tor             TorInfo
	checks          map[string]string
	datasetChecks   []health.CheckResult
}

func (h *SearchHandler) buildAPIHealthResponse(data apiHealthResponseData) HealthResponse {
	response := HealthResponse{
		Project: data.project, Status: data.status, DegradedReasons: data.degradedReasons,
		Version: version.GetVersion(), GoVersion: runtime.Version(),
		Build:  BuildInfo{Commit: version.CommitID, Date: version.BuildTime},
		Uptime: data.uptime, Mode: data.mode, DBType: h.databaseType(), DBLocality: h.databaseLocality(),
		Timestamp: data.timestamp, Maintenance: publicHealthMaintenance(data.maintenanceInfo),
		Features: FeaturesInfo{Tor: data.tor, I2P: I2PInfo{
			Enabled: h.i2pSvc != nil && h.i2pSvc.Enabled(), Running: h.i2pIsHealthy(data.checks["i2p"]),
			Status: h.i2pHealthStatus(data.checks["i2p"]), State: h.i2pState(),
			Hostname: h.i2pHealthHostname(data.checks["i2p"]), Provider: h.i2pProvider(),
		}, Cache: CacheInfo{Fallback: h.cacheFallback()}, Database: h.databaseFallbackInfo(), GeoIP: "active"},
		Checks: ChecksInfo{Database: data.checks["database"], Cache: data.checks["cache"], Disk: data.checks["disk"], Scheduler: data.checks["scheduler"], Tor: data.checks["tor"], I2P: data.checks["i2p"], Datasets: data.datasetChecks},
		Stats:  StatsInfo{RequestsTotal: h.getRequestsTotal(), Requests24h: h.getRequests24h(), ActiveConnections: h.getActiveConnections(), Registered: h.registeredHealthStats()},
	}
	if h.pendingRestart() {
		response.PendingRestart, response.RestartReason = true, h.restartReasons()
	}
	return response
}

// serverStartTime is set when the server starts
var serverStartTime = time.Now()

// getUptime returns the compact machine-surface uptime required by PART 13.
func getUptime() string {
	return formatHealthUptime(time.Since(serverStartTime))
}

func formatHealthUptime(uptime time.Duration) string {
	seconds := int64(uptime / time.Second)
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	hours := minutes / 60
	if hours < 24 {
		return fmt.Sprintf("%dh %dm", hours, minutes%60)
	}
	days := hours / 24
	return fmt.Sprintf("%dd %dh %dm", days, hours%24, minutes%60)
}

// Helper methods

// jsonResponse writes a 200 JSON response.
func (h *SearchHandler) jsonResponse(w http.ResponseWriter, data interface{}) {
	WriteJSON(w, http.StatusOK, data)
}

func (h *SearchHandler) jsonError(w http.ResponseWriter, message, code string, status int) {
	// Per AI.md PART 14: Error response format
	// - ok: false
	// - error: ERROR_CODE (machine-readable)
	// - message: Human readable message
	WriteJSON(w, status, map[string]interface{}{
		"ok":      false,
		"error":   code,
		"message": message,
	})
}

// jsonErrorDetails is jsonError plus the optional "details" field from the
// canonical error envelope ({"ok":false,"error":"CODE","message":"...",
// "details":{}}) per AI.md PART 9/14, for errors where the machine-readable
// cause (e.g. which engine name was unrecognized) is useful to API clients.
func (h *SearchHandler) jsonErrorDetails(w http.ResponseWriter, message, code string, status int, details map[string]interface{}) {
	WriteJSON(w, status, map[string]interface{}{
		"ok":      false,
		"error":   code,
		"message": message,
		"details": details,
	})
}

// searchOverloadRetryAfterSeconds is the Retry-After hint (seconds) sent when
// SearchWithOperators returns the RATE_LIMITED overload envelope. Kept short
// (matches engine.searchQueueTimeout) since the condition is a transient
// concurrency-slot wait, not a per-minute counter — a client retrying a
// couple seconds later is expected to succeed.
const searchOverloadRetryAfterSeconds = 2

// isSearchOverloaded reports whether results is the RATE_LIMITED envelope
// EngineManager.SearchWithOperators returns when its searchSem concurrency
// guard could not be acquired within its queue timeout (AI.md PART 12 "Rate
// Limiting" — "primary abuse defense"; PART 9 canonical error envelope). Every
// caller of SearchWithOperators must check this before treating a result as a
// normal (possibly zero-result) search response, so an overloaded server
// answers fast with a retryable 429 instead of the connection silently
// stalling until net/http's WriteTimeout resets it.
func isSearchOverloaded(results *model.SearchResponse) bool {
	return results != nil && !results.Ok && results.Error == CodeRateLimited
}

// renderSearchOverloadPage renders a complete, localized search model for HTML
// clients when search capacity is saturated. The normal search templates expect
// pagination and result fields even when the result set is empty.
func (h *SearchHandler) renderSearchOverloadPage(w http.ResponseWriter, r *http.Request, query, searchQuery string, page int) {
	w.Header().Set("Retry-After", strconv.Itoa(searchOverloadRetryAfterSeconds))
	sources, allSourcesSelected := searchSourceOptions(r, nil, h.engineMgr.ListEngines())
	h.renderResponseStatus(w, r, "search", map[string]interface{}{
		"Title":              query + " - " + h.appConfig.Server.Branding.Title,
		"Query":              query,
		"SearchQuery":        searchQuery,
		"Results":            []model.VideoResult{},
		"TotalResults":       0,
		"FavoriteURLs":       map[string]bool{},
		"CurrentPath":        r.URL.RequestURI(),
		"SearchTime":         int64(0),
		"Theme":              h.getRequestTheme(r),
		"ErrorCode":          CodeRateLimited,
		"Page":               page,
		"PrevPage":           page - 1,
		"NextPage":           page + 1,
		"HasMore":            false,
		"InfiniteScroll":     false,
		"EnginesParam":       httputil.QueryTextValue(r, "engines"),
		"Sources":            sources,
		"AllSourcesSelected": allSourcesSelected,
		"FilterDuration":     httputil.QueryTextValue(r, "duration"),
		"FilterQuality":      httputil.QueryTextValue(r, "quality"),
		"FilterSort":         httputil.QueryTextValue(r, "sort"),
		"PreviewFirst":       h.getRequestPreviewFirst(w, r),
		"OpenNewTab":         h.getRequestOpenNewTab(r),
		"Version":            version.GetVersion(),
		"BuildDateTime":      BuildDateTime(),
	}, http.StatusTooManyRequests)
}

// writeSearchOverloadJSON writes the canonical RATE_LIMITED error envelope
// (AI.md PART 9/14) with a 429 status and Retry-After header for JSON/API
// callers (APISearch, SearchPage's application/json branch, BatchSearch).
func (h *SearchHandler) writeSearchOverloadJSON(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(searchOverloadRetryAfterSeconds))
	h.jsonError(w, MsgRateLimited, CodeRateLimited, http.StatusTooManyRequests)
}

// RenderErrorPage renders a custom error page per AI.md PART 30
func (h *SearchHandler) RenderErrorPage(w http.ResponseWriter, r *http.Request, code int, title, message string) {
	siteTitle := "VidVeil"
	if h.appConfig != nil && h.appConfig.Server.Branding.Title != "" {
		siteTitle = h.appConfig.Server.Branding.Title
	}
	data := map[string]interface{}{
		"Code":              code,
		"Title":             title,
		"Message":           message,
		"SiteTitle":         siteTitle,
		"Theme":             h.getRequestTheme(r),
		"HideConsentBanner": true,
		"Announcements":     []BannerAnnouncement{},
	}
	if message == "CSRF token validation failed" {
		data["CSRFRetry"] = true
		data["BackURL"] = csrfErrorBackURL(r)
	}
	h.renderResponseStatus(w, r, "error", data, code)
}

func csrfErrorBackURL(r *http.Request) string {
	if r == nil {
		return "/"
	}
	fallback := safeLocalRedirect(r.URL.RequestURI())
	referer, err := url.Parse(r.Referer())
	if err != nil || referer.User != nil || referer.Host == "" {
		return fallback
	}
	proto, _, _ := urlvar.GetURLVars(r)
	requestOrigin, err := url.Parse(proto + "://" + urlvar.RequestHost(r))
	if err != nil || !sameHTTPOrigin(referer, requestOrigin) {
		return fallback
	}
	return safeLocalRedirect(referer.RequestURI())
}

func sameHTTPOrigin(left, right *url.URL) bool {
	if left == nil || right == nil || !strings.EqualFold(left.Scheme, right.Scheme) ||
		!strings.EqualFold(strings.TrimSuffix(left.Hostname(), "."), strings.TrimSuffix(right.Hostname(), ".")) {
		return false
	}
	effectivePort := func(value *url.URL) string {
		if value.Port() != "" {
			return value.Port()
		}
		if strings.EqualFold(value.Scheme, "https") {
			return "443"
		}
		if strings.EqualFold(value.Scheme, "http") {
			return "80"
		}
		return ""
	}
	return effectivePort(left) != "" && effectivePort(left) == effectivePort(right)
}

// NotFoundHandler handles 404 errors per AI.md PART 30
// Per AI.md PART 14, /api/** routes must honor content negotiation (including
// the not-found case) instead of falling through to the HTML frontend page.
func (h *SearchHandler) NotFoundHandler(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if getAPIResponseFormat(r) == "text" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(MsgNotFound + "\n"))
			return
		}
		SendLocalizedError(w, r, CodeNotFound, "error.not_found")
		return
	}
	h.RenderErrorPage(w, r, http.StatusNotFound, "Page Not Found",
		"The page you're looking for doesn't exist or has been moved.")
}

// InternalErrorHandler handles 500 errors per AI.md PART 30
func (h *SearchHandler) InternalErrorHandler(w http.ResponseWriter, r *http.Request) {
	h.RenderErrorPage(w, r, http.StatusInternalServerError, "Server Error",
		"Something went wrong on our end. Please try again later.")
}

func pageTemplatePaths(name string) (string, string, bool) {
	templateFiles := map[string]string{
		"home": "template/page/index.tmpl", "error": "template/page/error.tmpl", "search": "template/page/search.tmpl",
		"preferences": "template/page/preferences.tmpl", "preferences-sync": "template/page/preferences-sync.tmpl",
		"owner-tokens": "template/page/owner-tokens.tmpl", "favorites": "template/page/favorites.tmpl",
		"favorites-import": "template/page/favorites-import.tmpl", "about": "template/page/about.tmpl",
		"age-verify": "template/page/age-verify.tmpl", "privacy": "template/page/privacy.tmpl",
		"nojs/home": "template/nojs/home.tmpl", "nojs/search": "template/nojs/search.tmpl",
		"nojs/preferences": "template/nojs/preferences.tmpl", "nojs/preferences-sync": "template/nojs/preferences-sync.tmpl",
		"nojs/owner-tokens": "template/nojs/owner-tokens.tmpl", "nojs/about": "template/nojs/about.tmpl",
		"nojs/age-verify": "template/nojs/age-verify.tmpl", "nojs/privacy": "template/nojs/privacy.tmpl",
		"nojs/favorites": "template/nojs/favorites.tmpl", "nojs/favorites-import": "template/nojs/favorites-import.tmpl",
		"nojs/error": "template/nojs/error.tmpl",
	}
	file, ok := templateFiles[name]
	return file, name, ok
}

func parsePageTemplate(tmpl *template.Template, templateFile string) error {
	partialFiles := []string{
		"template/component/video-previews.tmpl",
		"template/partial/public/seo-head.tmpl",
		"template/partial/public/head.tmpl", "template/partial/public/header.tmpl",
		"template/partial/public/nav.tmpl", "template/partial/public/site-banner.tmpl",
		"template/partial/public/footer.tmpl", "template/partial/public/filters.tmpl",
		"template/partial/public/scripts.tmpl",
	}
	for _, file := range partialFiles {
		content, err := fs.ReadFile(templatesFS, file)
		if err != nil {
			continue
		}
		if _, err := tmpl.Parse(string(content)); err != nil {
			return fmt.Errorf("parse %s: %w", file, err)
		}
	}
	content, err := fs.ReadFile(templatesFS, templateFile)
	if err != nil {
		return fmt.Errorf("read %s: %w", templateFile, err)
	}
	if _, err := tmpl.Parse(string(content)); err != nil {
		return fmt.Errorf("parse %s: %w", templateFile, err)
	}
	return nil
}

func mergeTemplateFuncMaps(groups ...template.FuncMap) template.FuncMap {
	merged := make(template.FuncMap)
	for _, group := range groups {
		for name, function := range group {
			merged[name] = function
		}
	}
	return merged
}

func pageTemplateCoreFuncs(locale string) template.FuncMap {
	return template.FuncMap{
		"csrfField": csrfField,
		"dict": func(values ...interface{}) map[string]interface{} {
			result := make(map[string]interface{})
			for i := 0; i+1 < len(values); i += 2 {
				if key, ok := values[i].(string); ok {
					result[key] = values[i+1]
				}
			}
			return result
		},
		"eq":    func(a, b interface{}) bool { return a == b },
		"t":     func(key string) string { return i18n.Translate(locale, key) },
		"count": func(value int) string { return humanformat.Count(int64(value), locale) },
		"tf":    func(key string, args ...interface{}) string { return i18n.TranslateFormat(locale, key, args...) },
	}
}

func csrfField(value interface{}) template.HTML {
	token, ok := value.(string)
	if !ok || token == "" {
		return ""
	}
	return template.HTML(`<input type="hidden" name="csrf_token" value="` + template.HTMLEscapeString(token) + `">`)
}

func (h *SearchHandler) pageTemplateRequestFuncs(r *http.Request) template.FuncMap {
	return template.FuncMap{
		"overlayRequest":            func() bool { return urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r) },
		"path":                      func(value string) string { return templatePath(r, value) },
		"docsStylesheets":           func() []string { return serverDocsStylesheets(r) },
		"runtimeStylesheet":         func() string { return runtimeStylesheetURL(r, h.appConfig) },
		"toastDataAttrs":            func() template.HTMLAttr { return toastDataAttributes(h.appConfig) },
		"operatorHTML":              func(name string) template.HTML { return operatorHTML(r, name) },
		"operatorContentConfigured": func(name string) bool { return operatorContentConfigured(r, name) },
	}
}

func pageTemplateContentFuncs(r *http.Request) template.FuncMap {
	return template.FuncMap{
		"safeHTML": func(source string) template.HTML { return sanitize.HTML(source) },
		"markdownToHTML": func(source string) template.HTML {
			rendered := markdown.ToHTML(source)
			if urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r) {
				return template.HTML(stripExternalAnchorLinks(string(rendered)))
			}
			return rendered
		},
	}
}

func (h *SearchHandler) pageTemplateAssetFuncs(r *http.Request) template.FuncMap {
	return template.FuncMap{
		"asset": func(path string) string { return templatePath(r, path) + "?v=" + version.AssetStamp() },
		"toJSON": func(value interface{}) (template.JS, error) {
			encoded, err := json.Marshal(value)
			if err != nil {
				return "", err
			}
			return template.JS(encoded), nil
		},
		"trackingScript": func() template.HTML {
			return trackingScriptMarkup(h.appConfig.Tracking, r)
		},
		"trackingNoScript": func() template.HTML {
			return trackingNoScriptMarkup(h.appConfig.Tracking, r)
		},
	}
}

func (h *SearchHandler) pageTemplateFuncMap(r *http.Request, locale string) template.FuncMap {
	return mergeTemplateFuncMaps(
		pageTemplateCoreFuncs(locale),
		h.pageTemplateRequestFuncs(r),
		pageTemplateContentFuncs(r),
		h.pageTemplateAssetFuncs(r),
	)
}

func (h *SearchHandler) preparePageBaseData(w http.ResponseWriter, r *http.Request, data map[string]interface{}) {
	// Inject version for cache busting in all templates
	if data["Version"] == nil {
		data["Version"] = version.GetVersion()
	}
	if data["BuildDateTime"] == nil {
		data["BuildDateTime"] = BuildDateTime()
	}
	if data["APIBase"] == nil {
		data["APIBase"] = h.appConfig.APIBasePath()
	}
	if data["Theme"] == nil && r != nil {
		data["Theme"] = h.getRequestTheme(r)
	}
	if data["Lang"] == nil && r != nil {
		data["Lang"] = resolveLocale(r)
	}
	if r != nil {
		themeName, _ := data["Theme"].(string)
		locale, _ := data["Lang"].(string)
		variant := offlineVariant(themeName, locale, r)
		data["OfflineVariant"] = variant
		if w.Header().Get("X-Offline-Cache") == "public" {
			w.Header().Set("X-Offline-Variant", variant)
		}
	}

}

func (h *SearchHandler) preparePageOperatorData(r *http.Request, data map[string]interface{}) {
	// Footer onion-address row per AI.md PART 16 — dropped entirely unless
	// Tor is both enabled and actually running.
	if h.torSvc != nil && h.torSvc.IsEnabled() && h.torSvc.IsRunning() {
		data["TorEnabled"] = true
		data["TorRunning"] = true
		data["OnionAddress"] = h.getTorHostname()
	}
	if h.i2pSvc != nil && h.i2pSvc.Enabled() && h.i2pState() == "running" && h.i2pSvc.IsRunning() {
		data["I2PEnabled"] = true
		data["I2PRunning"] = true
		data["I2PAddress"] = h.i2pAddress()
	}

}

func (h *SearchHandler) preparePageThemeData(r *http.Request, data map[string]interface{}) {
	// Browser-chrome theme color uses the shared Go palette, never a hardcoded hex.
	if data["ThemeColor"] == nil {
		themeName, _ := data["Theme"].(string)
		data["ThemeColor"] = getThemeColor(themeName)
	}

	// Per-route robots directive and canonical URL per AI.md PART 16 —
	// computed server-side, fail-closed to noindex,nofollow.
	if data["Robots"] == nil {
		data["Robots"] = robotsDirective(r)
	}
	if data["CanonicalURL"] == nil && r != nil {
		data["CanonicalURL"] = urlvar.BuildPageURL(r, r.URL.Path)
	}
}

func (h *SearchHandler) preparePageSEOData(r *http.Request, data map[string]interface{}) {
	// Inject SEO and branding data per AI.md PART 16
	if data["SEOKeywords"] == nil {
		data["SEOKeywords"] = strings.Join(h.appConfig.Server.SEO.Keywords, ", ")
	}
	if data["SEOAuthor"] == nil {
		data["SEOAuthor"] = h.appConfig.Server.SEO.Author
	}
	if data["SEOOGImage"] == nil {
		ogPath := h.brandingAssetURL(h.appConfig.Server.SEO.OGImage, "og-1200x630.png")
		if ogPath != "" {
			data["SEOOGImage"] = urlvar.BuildURL(r, ogPath)
		} else {
			data["SEOOGImage"] = ""
		}
	}
	if data["SEOTwitterHandle"] == nil {
		data["SEOTwitterHandle"] = h.appConfig.Server.SEO.TwitterHandle
	}
	if data["SEOVerification"] == nil {
		data["SEOVerification"] = h.appConfig.Server.SEO.Verification
	}
	if data["BrandingDescription"] == nil {
		data["BrandingDescription"] = h.appConfig.Server.Branding.Description
	}
	if data["BrandingTagline"] == nil {
		data["BrandingTagline"] = h.appConfig.Server.Branding.Tagline
	}
}

func (h *SearchHandler) preparePageBrandingData(r *http.Request, data map[string]interface{}) {
	// Operator-configured logo/favicon per AI.md PART 16 "Image Sources"
	if data["BrandingLogo"] == nil {
		data["BrandingLogo"] = h.brandingAssetURL(h.appConfig.Server.Branding.Logo, "logo-200.png")
	}
	if data["BrandingFavicon"] == nil {
		data["BrandingFavicon"] = h.brandingAssetURL(h.appConfig.Server.Branding.Favicon, "favicon-32.png")
	}
	if data["AppURL"] == nil {
		// Request-aware rendering sets AppURL earlier; direct rendering uses
		// the same detected-host resolver without inventing an origin.
		data["AppURL"] = h.appConfig.GetPublicURL()
	}
}

func (h *SearchHandler) renderTemplate(w http.ResponseWriter, r *http.Request, name string, data map[string]interface{}) {
	if !strings.Contains(strings.ToLower(w.Header().Get("Cache-Control")), "no-store") {
		w.Header().Set("Cache-Control", "no-store")
	}
	r = withOperatorConfig(r, h.appConfig)
	if data == nil {
		data = make(map[string]interface{})
	}
	fallbackStatus := http.StatusInternalServerError
	if name == "error" {
		if status, ok := data["Code"].(int); ok && status >= 400 && status <= 599 {
			fallbackStatus = status
		}
	}
	writeFallback := func() {
		title, _ := data["Title"].(string)
		message, _ := data["Message"].(string)
		writeGuaranteedErrorPage(w, r, fallbackStatus, title, message)
	}
	r, templateFile, templateName, locale, known := h.preparePageRenderData(w, r, name, data)
	if !known {
		writeFallback()
		return
	}
	buf, err := h.executePageTemplate(r, templateFile, templateName, locale, data)
	if err != nil {
		log.Printf("page template: %v", err)
		writeFallback()
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

func (h *SearchHandler) preparePageRenderData(w http.ResponseWriter, r *http.Request, name string, data map[string]interface{}) (*http.Request, string, string, string, bool) {
	data["HideThemeToggle"] = name == "preferences" ||
		((name == "error" || name == "nojs/error") && data["CSRFRetry"] == true)
	// Ensure required fields for nav.tmpl
	if data["ActiveNav"] == nil {
		data["ActiveNav"] = name
	}
	if data["Query"] == nil {
		data["Query"] = ""
	}

	templateFile, templateName, knownTemplate := pageTemplatePaths(name)
	if !knownTemplate {
		return r, "", "", "", false
	}

	// Guard against uninitialized template filesystem
	if templatesFS == nil {
		log.Printf("page template: templates filesystem not initialized")
		return r, "", "", "", false
	}

	h.preparePageBaseData(w, r, data)
	h.preparePageOperatorData(r, data)
	h.preparePageThemeData(r, data)
	h.preparePageSEOData(r, data)
	h.preparePageBrandingData(r, data)
	r = withOperatorVariables(r, data)
	injectSEOData(r, h.appConfig, data)

	// Resolve the request locale so templates can translate via {{ t "key" }}
	locale := i18n.DefaultLocale
	if l, ok := data["Lang"].(string); ok && l != "" {
		locale = l
	}

	return r, templateFile, templateName, locale, true
}

func (h *SearchHandler) executePageTemplate(r *http.Request, templateFile, templateName, locale string, data map[string]interface{}) (*bytes.Buffer, error) {
	data, _ = sanitizePublicTemplateData(data).(map[string]interface{})
	tmpl := template.New(templateName).Funcs(h.pageTemplateFuncMap(r, locale))
	if err := parsePageTemplate(tmpl, templateFile); err != nil {
		return nil, fmt.Errorf("parse %s: %w", templateName, err)
	}
	var buf bytes.Buffer
	started := time.Now()
	err := tmpl.ExecuteTemplate(&buf, templateName, data)
	servertiming.AddRender(r.Context(), time.Since(started))
	if err != nil {
		return nil, fmt.Errorf("execute %s: %w", templateName, err)
	}
	return &buf, nil
}

func offlineVariant(themeName, locale string, r *http.Request) string {
	if themeName != "dark" && themeName != "light" && themeName != "auto" {
		themeName = "auto"
	}
	if locale == "" {
		locale = i18n.DefaultLocale
	}
	consent := ""
	if r != nil {
		for _, name := range []string{"cookie_consent", "ccpa_opt_out"} {
			if cookie, err := r.Cookie(name); err == nil {
				consent += name + "=" + cookie.Value + "\x00"
			}
		}
	}
	hash := sha256.Sum256([]byte(consent))
	return themeName + "." + locale + "." + hex.EncodeToString(hash[:])
}

// privateCIDRs lists every range the SSRF guard treats as off-limits:
// private, loopback, link-local, carrier-grade NAT, and unique-local.
var privateCIDRs = func() []*net.IPNet {
	ranges := []string{
		"0.0.0.0/8",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"127.0.0.0/8",
		"169.254.0.0/16",
		"100.64.0.0/10",
		"::/128",
		"::1/128",
		"fc00::/7",
		"fe80::/10",
	}
	nets := make([]*net.IPNet, 0, len(ranges))
	for _, cidr := range ranges {
		if _, network, err := net.ParseCIDR(cidr); err == nil {
			nets = append(nets, network)
		}
	}
	return nets
}()

// isPrivateIP reports whether the concrete IP falls in any blocked range.
func isPrivateIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	for _, network := range privateCIDRs {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// proxyHostLookup is replaceable in tests so proxy DNS checks stay deterministic offline.
var proxyHostLookup = net.LookupHost

// isPrivateHost resolves hostname and returns true if any resolved address
// falls in a private, loopback, link-local, or unique-local range.
// Used as a pre-flight SSRF check on the proxy endpoints; the dial-time
// Control hook in getProxyClient closes the DNS-rebinding TOCTOU window.
func isPrivateHost(hostname string) bool {
	if ip := net.ParseIP(hostname); ip != nil {
		return isPrivateIP(ip)
	}
	addrs, err := proxyHostLookup(hostname)
	if err != nil {
		// Unresolvable host — treat as private to be safe
		return true
	}
	for _, addr := range addrs {
		if isPrivateIP(net.ParseIP(addr)) {
			return true
		}
	}
	return false
}

// ProxyThumbnail proxies external thumbnails to prevent tracking
// Per IDEA.md: Privacy proxy for thumbnails
func (h *SearchHandler) ProxyThumbnail(w http.ResponseWriter, r *http.Request) {
	thumbURL, parsedURL, ok := h.thumbnailRequestURL(w, r)
	if !ok {
		return
	}
	etag := thumbnailETag(thumbURL)
	cacheEnabled, cacheDir, cacheFile, ttl := h.thumbnailCachePaths(thumbURL, etag)
	if cacheEnabled && serveCachedThumbnail(w, cacheFile, etag, ttl, r.Header.Get("If-None-Match")) {
		return
	}
	body, contentType, ok := h.fetchThumbnail(w, r, thumbURL, parsedURL, etag)
	if !ok {
		return
	}
	output, outputType := encodeThumbnail(body, contentType)
	if cacheEnabled {
		if err := cacheThumbnail(cacheDir, cacheFile, output); err != nil {
			log.Printf("thumbnail cache: %v", err)
		}
	}
	writeThumbnailResponse(w, etag, outputType, output)
}

func (h *SearchHandler) thumbnailRequestURL(w http.ResponseWriter, r *http.Request) (string, *url.URL, bool) {
	thumbURL := httputil.QueryTextValue(r, "url")
	if thumbURL == "" {
		h.sendNegotiatedLocalizedError(w, r, CodeBadRequest, "error.proxy_missing_url")
		return "", nil, false
	}
	parsedURL, err := url.Parse(thumbURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") {
		h.sendNegotiatedLocalizedError(w, r, CodeBadRequest, "error.proxy_invalid_url")
		return "", nil, false
	}
	if isPrivateHost(parsedURL.Hostname()) || !isAllowedProxyHost(parsedURL.Hostname()) {
		h.sendNegotiatedLocalizedError(w, r, CodeBadRequest, "error.proxy_invalid_url")
		return "", nil, false
	}
	return thumbURL, parsedURL, true
}

func thumbnailETag(rawURL string) string {
	hash := sha256.Sum256([]byte(rawURL))
	return `"` + hex.EncodeToString(hash[:16]) + `"`
}

func (h *SearchHandler) thumbnailCachePaths(rawURL, etag string) (bool, string, string, time.Duration) {
	ttlMinutes := h.appConfig.Search.ThumbnailCacheTTL
	if ttlMinutes == 0 {
		ttlMinutes = 1440
	}
	cacheDir := filepath.Join(h.dataDir, "thumbnails")
	hash := sha256.Sum256([]byte(rawURL))
	cacheFile := filepath.Join(cacheDir, hex.EncodeToString(hash[:]))
	return ttlMinutes > 0 && h.dataDir != "", cacheDir, cacheFile, time.Duration(ttlMinutes) * time.Minute
}

func serveCachedThumbnail(w http.ResponseWriter, cacheFile, etag string, ttl time.Duration, ifNoneMatch string) bool {
	info, err := os.Stat(cacheFile)
	if err != nil || time.Since(info.ModTime()) >= ttl {
		return false
	}
	body, err := os.ReadFile(cacheFile)
	if err != nil || !isImagePayload(body) {
		return false
	}
	if ifNoneMatch == etag {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	writeThumbnailResponse(w, etag, http.DetectContentType(body), body)
	return true
}

func (h *SearchHandler) fetchThumbnail(w http.ResponseWriter, r *http.Request, rawURL string, parsedURL *url.URL, etag string) ([]byte, string, bool) {
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		h.sendNegotiatedLocalizedError(w, r, CodeServerError, "error.proxy_fetch_failed")
		return nil, "", false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	req.Header.Set("Referer", thumbnailReferer(parsedURL))
	resp, err := h.getProxyClient(10 * time.Second).Do(req)
	if err != nil {
		writeThumbnailFallback(w, etag)
		return nil, "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		writeThumbnailFallback(w, etag)
		return nil, "", false
	}
	const maxThumbBytes = 16 * 1024 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxThumbBytes))
	if err != nil || !isImagePayload(body) {
		writeThumbnailFallback(w, etag)
		return nil, "", false
	}
	return body, http.DetectContentType(body), true
}

func thumbnailReferer(parsedURL *url.URL) string {
	host := strings.TrimSuffix(strings.ToLower(parsedURL.Hostname()), ".")
	switch {
	case host == "youporn.com", strings.HasSuffix(host, ".youporn.com"), host == "ypncdn.com", strings.HasSuffix(host, ".ypncdn.com"):
		return "https://www.youporn.com/"
	case host == "pornhub.com", strings.HasSuffix(host, ".pornhub.com"), host == "phncdn.com", strings.HasSuffix(host, ".phncdn.com"):
		return "https://www.pornhub.com/"
	case host == "xhamster.com", strings.HasSuffix(host, ".xhamster.com"), host == "xhcdn.com", strings.HasSuffix(host, ".xhcdn.com"):
		return "https://xhamster.com/"
	default:
		return parsedURL.Scheme + "://" + parsedURL.Host + "/"
	}
}

func encodeThumbnail(body []byte, contentType string) ([]byte, string) {
	if !strings.HasPrefix(contentType, "image/jpeg") && !strings.HasPrefix(contentType, "image/png") {
		return body, contentType
	}
	img, _, err := image.Decode(bytes.NewReader(body))
	if err != nil {
		return body, contentType
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: 75}); err != nil {
		return body, contentType
	}
	return encoded.Bytes(), "image/jpeg"
}

func cacheThumbnail(cacheDir, cacheFile string, body []byte) error {
	if err := os.MkdirAll(cacheDir, 0o750); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}
	tmpFile := cacheFile + ".tmp"
	if err := os.WriteFile(tmpFile, body, 0o640); err != nil {
		return fmt.Errorf("write temporary cache file: %w", err)
	}
	if err := os.Rename(tmpFile, cacheFile); err != nil {
		if removeErr := os.Remove(tmpFile); removeErr != nil && !os.IsNotExist(removeErr) {
			return fmt.Errorf("replace cache file: %v; remove temporary file: %w", err, removeErr)
		}
		return fmt.Errorf("replace cache file: %w", err)
	}
	return nil
}

func writeThumbnailResponse(w http.ResponseWriter, etag, contentType string, body []byte) {
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	// The response is committed; a disconnected client cannot be recovered here.
	//nolint:errcheck
	w.Write(body)
}

func isImagePayload(body []byte) bool {
	return len(body) > 0 && strings.HasPrefix(http.DetectContentType(body), "image/")
}

// writeThumbnailFallback serves the same embedded placeholder used by the
// client when an upstream thumbnail is missing or unavailable.
func writeThumbnailFallback(w http.ResponseWriter, etag string) {
	const fallback = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 180" fill="none"><rect width="320" height="180" fill="#44475a"/><path d="M128 70L192 110L128 150V70Z" fill="#6272a4"/><text x="160" y="165" text-anchor="middle" fill="#6272a4" font-family="sans-serif" font-size="12">No thumbnail</text></svg>`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, fallback)
}

// ProxyVideo proxies external video previews to prevent tracking and avoid CORS
// Per IDEA.md: Privacy proxy for video previews
func (h *SearchHandler) ProxyVideo(w http.ResponseWriter, r *http.Request) {
	videoURL, parsedURL, ok := h.proxyVideoURL(w, r)
	if !ok {
		return
	}
	req, ok := h.proxyVideoRequest(w, r, videoURL, parsedURL)
	if !ok {
		return
	}
	resp, err := h.getProxyClient(30 * time.Second).Do(req)
	if err != nil {
		h.sendNegotiatedLocalizedError(w, r, CodeServerError, "error.proxy_fetch_failed")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	h.writeProxyVideoResponse(w, r, resp)
}

func (h *SearchHandler) proxyVideoURL(w http.ResponseWriter, r *http.Request) (string, *url.URL, bool) {
	videoURL := httputil.QueryTextValue(r, "url")
	if videoURL == "" {
		h.sendNegotiatedLocalizedError(w, r, CodeBadRequest, "error.proxy_missing_url")
		return "", nil, false
	}
	parsedURL, err := url.Parse(videoURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") ||
		isPrivateHost(parsedURL.Hostname()) || !isAllowedProxyHost(parsedURL.Hostname()) {
		h.sendNegotiatedLocalizedError(w, r, CodeBadRequest, "error.proxy_invalid_url")
		return "", nil, false
	}
	return videoURL, parsedURL, true
}

func (h *SearchHandler) proxyVideoRequest(w http.ResponseWriter, r *http.Request, videoURL string, parsedURL *url.URL) (*http.Request, bool) {
	req, err := http.NewRequest("GET", videoURL, nil)
	if err != nil {
		h.sendNegotiatedLocalizedError(w, r, CodeServerError, "error.proxy_fetch_failed")
		return nil, false
	}
	if rangeHeader := r.Header.Get("Range"); rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")
	req.Header.Set("Referer", parsedURL.Scheme+"://"+parsedURL.Host+"/")
	return req, true
}

func (h *SearchHandler) writeProxyVideoResponse(w http.ResponseWriter, r *http.Request, resp *http.Response) {
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		h.sendNegotiatedLocalizedError(w, r, CodeNotFound, "error.proxy_not_found")
		return
	}
	copyProxyVideoHeaders(w, resp)
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func copyProxyVideoHeaders(w http.ResponseWriter, resp *http.Response) {
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "video/mp4"
	}
	w.Header().Set("Content-Type", contentType)
	for _, header := range []string{"Content-Length", "Content-Range", "Accept-Ranges"} {
		if value := resp.Header.Get(header); value != "" {
			w.Header().Set(header, value)
		}
	}
}

// Autodiscover returns server connection settings for CLI/agent auto-configuration
// Per AI.md PART 14: /api/autodiscover (NON-NEGOTIABLE)
// This endpoint is NOT versioned because clients need it BEFORE they know the API version
func (h *SearchHandler) Autodiscover(w http.ResponseWriter, r *http.Request) {
	urls := autodiscoverURLs(r)
	response := map[string]interface{}{
		"name": paths.ProjectName, "version": version.GetVersion(),
		"api":             map[string]string{"current_version": h.appConfig.Server.APIVersion},
		"urls":            urls,
		"cli_min_version": h.appConfig.Server.Update.CLIMinVersion,
		"cli_versions":    h.cliVersions(),
	}
	if h.appConfig.Server.Tor.Expose && h.appConfig.Server.Tor.OnionAddress != "" {
		response["onion"] = h.appConfig.Server.Tor.OnionAddress
	}
	if h.appConfig.Server.I2P.Enabled && h.appConfig.Server.I2P.Expose && h.appConfig.Server.I2P.Address != "" {
		response["i2p"] = h.appConfig.Server.I2P.Address
	}
	// NEVER include secrets, internal IPs, or sensitive data.

	WriteJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": response})
}

func autodiscoverURLs(r *http.Request) []string {
	return autodiscoverURLsWithLearnedOrigins(r, urlvar.GetLearnedOrigins())
}

func autodiscoverURLsWithLearnedOrigins(r *http.Request, learnedOrigins []string) []string {
	if urlvar.IsTorRequest(r) || urlvar.IsI2PRequest(r) {
		return []string{}
	}
	origin := func(raw string) string {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return ""
		}
		host := strings.ToLower(parsed.Hostname())
		if strings.HasSuffix(host, ".onion") || strings.HasSuffix(host, ".b32.i2p") {
			return ""
		}
		return parsed.Scheme + "://" + parsed.Host
	}
	seen := make(map[string]struct{})
	configuredDomains := urlvar.GetAllDomains()
	result := make([]string, 0, 1+len(configuredDomains)+len(learnedOrigins))
	add := func(value string) {
		if value == "" {
			return
		}
		if _, exists := seen[value]; exists {
			return
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	add(origin(urlvar.BuildURL(r, "")))
	proto, _, _ := urlvar.GetURLVars(r)
	for _, domain := range configuredDomains {
		add(origin(proto + "://" + domain))
	}
	for _, learnedOrigin := range learnedOrigins {
		add(origin(learnedOrigin))
	}
	return result
}

// ---- RSS / Atom / CSV helpers ----

// rssChannel is the XML structure for an RSS 2.0 feed.
type rssChannel struct {
	XMLName xml.Name `xml:"rss"`
	Version string   `xml:"version,attr"`
	Channel rssBody  `xml:"channel"`
}

type rssBody struct {
	Title       string    `xml:"title"`
	Link        string    `xml:"link"`
	Description string    `xml:"description"`
	PubDate     string    `xml:"pubDate"`
	Items       []rssItem `xml:"item"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	Description string `xml:"description"`
	Source      string `xml:"source,omitempty"`
	Duration    string `xml:"itunes:duration,omitempty"`
}

// renderSearchRSS writes an RSS 2.0 feed for the given search results.
func renderSearchRSS(w http.ResponseWriter, r *http.Request, results *model.SearchResponse, cfg *config.AppConfig) {
	items := make([]rssItem, 0, len(results.Data.Results))
	for _, res := range results.Data.Results {
		desc := res.Description
		if desc == "" && res.Thumbnail != "" {
			desc = `<img src="` + res.Thumbnail + `" alt="thumbnail"/>`
		}
		items = append(items, rssItem{
			Title:       res.Title,
			Link:        res.URL,
			Description: desc,
			Source:      res.Source,
			Duration:    res.Duration,
		})
	}

	feed := rssChannel{
		Version: "2.0",
		Channel: rssBody{
			Title:       cfg.Server.Branding.Title + " – " + results.Data.Query,
			Link:        urlvar.BuildURL(r, "/search") + "?q=" + url.QueryEscape(results.Data.Query),
			Description: "Search results for: " + results.Data.Query,
			PubDate:     time.Now().UTC().Format(time.RFC1123Z),
			Items:       items,
		},
	}

	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, xml.Header)
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	// The response is committed; an encoding error cannot produce a different status.
	//nolint:errcheck
	enc.Encode(feed)
}

// atomFeed is the XML structure for an Atom 1.0 feed.
type atomFeed struct {
	XMLName xml.Name    `xml:"feed"`
	XMLNS   string      `xml:"xmlns,attr"`
	Title   string      `xml:"title"`
	ID      string      `xml:"id"`
	Updated string      `xml:"updated,omitempty"`
	Link    atomLink    `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
}

type atomEntry struct {
	Title     string   `xml:"title"`
	ID        string   `xml:"id"`
	Published string   `xml:"published,omitempty"`
	Updated   string   `xml:"updated"`
	Link      atomLink `xml:"link"`
	Summary   string   `xml:"summary,omitempty"`
	Source    string   `xml:"source>title,omitempty"`
}

// renderSearchAtom writes an Atom 1.0 feed for the given search results.
func renderSearchAtom(w http.ResponseWriter, r *http.Request, results *model.SearchResponse, cfg *config.AppConfig) {
	now := time.Now().UTC().Format(time.RFC3339)
	entries := make([]atomEntry, 0, len(results.Data.Results))
	for _, res := range results.Data.Results {
		entries = append(entries, atomEntry{
			Title:   res.Title,
			ID:      res.URL,
			Updated: now,
			Link:    atomLink{Href: res.URL},
			Summary: res.Description,
			Source:  res.Source,
		})
	}

	feed := atomFeed{
		XMLNS:   "http://www.w3.org/2005/Atom",
		Title:   cfg.Server.Branding.Title + " – " + results.Data.Query,
		ID:      urlvar.BuildURL(r, "/search") + "?q=" + url.QueryEscape(results.Data.Query),
		Updated: now,
		Link:    atomLink{Href: urlvar.BuildURL(r, "/search") + "?q=" + url.QueryEscape(results.Data.Query)},
		Entries: entries,
	}

	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, xml.Header)
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	// The response is committed; an encoding error cannot produce a different status.
	//nolint:errcheck
	enc.Encode(feed)
}

// renderSearchCSV writes search results as CSV (RFC 4180).
func renderSearchCSV(w http.ResponseWriter, results *model.SearchResponse) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="vidveil-results.csv"`)
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintln(w, "title,url,source,duration,views,description")
	for _, res := range results.Data.Results {
		_, _ = fmt.Fprintf(w, "%s,%s,%s,%s,%s,%s\n",
			csvEscape(res.Title),
			csvEscape(res.URL),
			csvEscape(res.Source),
			csvEscape(res.Duration),
			csvEscape(res.Views),
			csvEscape(res.Description),
		)
	}
}

// csvEscape wraps a field value in double quotes and escapes embedded quotes.
func csvEscape(s string) string {
	s = strings.ReplaceAll(s, `"`, `""`)
	return `"` + s + `"`
}

// SearchRSSFeed serves the versioned API RSS feed.
func (h *SearchHandler) SearchRSSFeed(w http.ResponseWriter, r *http.Request) {
	query := httputil.QueryTextValue(r, "q")
	if query == "" {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.missing_query"), http.StatusBadRequest)
		return
	}
	if !httputil.IsHeadRequest(r) {
		h.recordRecentSearch(query)
	}
	page := 1
	if p := httputil.QueryTextValue(r, "page"); p != "" {
		if pn, err := strconv.Atoi(p); err == nil && pn > 0 {
			page = pn
		}
	}
	parsed := h.engineMgr.ParseBangs(query)
	engineNames := requestEngineNames(r, parsed.Engines, h.engineMgr.ListEngines())
	results := h.engineMgr.SearchWithOperators(h.searchContext(r, r.Context()), parsed.Query, page, engineNames, parsed.ExactPhrases, parsed.Exclusions, parsed.RequiredTerms, false, "", 0, engine.ResultFilterOptions{})
	if isSearchOverloaded(results) {
		h.writeSearchOverloadJSON(w)
		return
	}
	results.Data.Query = query
	results.Data.InvalidBang = parsed.InvalidBang
	renderSearchRSS(w, r, results, h.appConfig)
}

// SearchAtomFeed serves the versioned API Atom feed.
func (h *SearchHandler) SearchAtomFeed(w http.ResponseWriter, r *http.Request) {
	query := httputil.QueryTextValue(r, "q")
	if query == "" {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.missing_query"), http.StatusBadRequest)
		return
	}
	if !httputil.IsHeadRequest(r) {
		h.recordRecentSearch(query)
	}
	page := 1
	if p := httputil.QueryTextValue(r, "page"); p != "" {
		if pn, err := strconv.Atoi(p); err == nil && pn > 0 {
			page = pn
		}
	}
	parsed := h.engineMgr.ParseBangs(query)
	engineNames := requestEngineNames(r, parsed.Engines, h.engineMgr.ListEngines())
	results := h.engineMgr.SearchWithOperators(h.searchContext(r, r.Context()), parsed.Query, page, engineNames, parsed.ExactPhrases, parsed.Exclusions, parsed.RequiredTerms, false, "", 0, engine.ResultFilterOptions{})
	if isSearchOverloaded(results) {
		h.writeSearchOverloadJSON(w)
		return
	}
	results.Data.Query = query
	results.Data.InvalidBang = parsed.InvalidBang
	renderSearchAtom(w, r, results, h.appConfig)
}

// BatchSearchRequest is the JSON body for POST {api_version}/search/batch
type BatchSearchRequest struct {
	Queries []BatchQuery `json:"queries"`
}

// BatchQuery is a single query in a batch request
type BatchQuery struct {
	Q       string `json:"q"`
	Page    int    `json:"page"`
	Engines string `json:"engines,omitempty"`
}

// BatchSearch handles POST {api_version}/search/batch
// Runs up to 5 queries concurrently and returns an array of SearchResponse objects.
type batchSearchResult struct {
	idx      int
	response *model.SearchResponse
}

func (h *SearchHandler) BatchSearch(w http.ResponseWriter, r *http.Request) {
	queries, ok := h.parseBatchSearchRequest(w, r)
	if !ok {
		return
	}
	for _, query := range queries {
		h.recordRecentSearch(query.Q)
	}
	responses := h.runBatchSearch(r, queries)
	WriteJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "data": responses})
}

func (h *SearchHandler) parseBatchSearchRequest(w http.ResponseWriter, r *http.Request) ([]BatchQuery, bool) {
	if r.Method != http.MethodPost {
		h.jsonError(w, "Method not allowed", CodeMethodNotAllowed, http.StatusMethodNotAllowed)
		return nil, false
	}
	var request BatchSearchRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || httputil.NormalizeTextFields(&request) != nil {
		h.jsonError(w, "Invalid JSON body", CodeBadRequest, http.StatusBadRequest)
		return nil, false
	}
	if len(request.Queries) == 0 {
		h.jsonError(w, "queries array must not be empty", CodeValidation, http.StatusBadRequest)
		return nil, false
	}
	if len(request.Queries) > 5 {
		h.jsonError(w, "batch limit is 5 queries", CodeValidation, http.StatusBadRequest)
		return nil, false
	}
	return request.Queries, true
}

func (h *SearchHandler) runBatchSearch(r *http.Request, queries []BatchQuery) []*model.SearchResponse {
	results := make(chan batchSearchResult, len(queries))
	for index, query := range queries {
		go h.runBatchSearchQuery(r, index, query, results)
	}
	responses := make([]*model.SearchResponse, len(queries))
	for range queries {
		result := <-results
		responses[result.idx] = result.response
	}
	return responses
}

func (h *SearchHandler) runBatchSearchQuery(r *http.Request, index int, query BatchQuery, results chan<- batchSearchResult) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("[batch] panic processing query %q: %v", query.Q, recovered)
			results <- batchSearchResult{idx: index, response: &model.SearchResponse{}}
		}
	}()
	parsed := h.engineMgr.ParseBangs(query.Q)
	page := query.Page
	if page < 1 {
		page = 1
	}
	engines := batchSearchEngines(query.Engines, parsed.Engines)
	response := h.engineMgr.SearchWithOperators(h.searchContext(r, r.Context()), parsed.Query, page,
		engines, parsed.ExactPhrases, parsed.Exclusions, parsed.RequiredTerms, false, "", 0, engine.ResultFilterOptions{})
	response.Data.Query, response.Data.InvalidBang = query.Q, parsed.InvalidBang
	results <- batchSearchResult{idx: index, response: response}
}

func batchSearchEngines(configured string, parsed []string) []string {
	if configured != "" {
		return strings.Split(configured, ",")
	}
	return parsed
}
