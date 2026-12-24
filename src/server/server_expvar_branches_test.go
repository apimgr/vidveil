// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for expvar callbacks, Cache-Control middleware branches,
// SSL HSTS header, Healthz.Root routes, and onionLocationMiddleware skip paths.
package server

import (
	"context"
	"expvar"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/servertiming"
	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/engine"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/scheduler"
)

// ── mock tor service with onion address ───────────────────────────────────────

type mockTorWithOnion struct {
	addr string
}

func (m *mockTorWithOnion) IsEnabled() bool                   { return true }
func (m *mockTorWithOnion) IsRunning() bool                   { return true }
func (m *mockTorWithOnion) IsStarting() bool                  { return false }
func (m *mockTorWithOnion) UseNetworkEnabled() bool           { return false }
func (m *mockTorWithOnion) OutboundEnabled() bool             { return false }
func (m *mockTorWithOnion) GetHTTPClient(_ bool) *http.Client { return &http.Client{} }
func (m *mockTorWithOnion) GetInfo() map[string]interface{} {
	if m.addr == "" {
		return map[string]interface{}{}
	}
	return map[string]interface{}{"onion_address": m.addr}
}

// ── helper: server with custom config modifications ───────────────────────────

func newTestServerWithCfg(t *testing.T, modify func(cfg *config.AppConfig)) *Server {
	t.Helper()
	cfg := config.DefaultAppConfig()
	if modify != nil {
		modify(cfg)
	}
	tmp := t.TempDir()
	engineMgr := engine.NewEngineManager(cfg)
	sched := scheduler.NewScheduler()
	// The scheduler is ALWAYS running in production (AI.md PART 18); start it so
	// the /server/healthz scheduler check reports healthy, mirroring runtime.
	sched.Start(context.Background())
	t.Cleanup(sched.Stop)
	var logger *logging.AppLogger
	logger, err := logging.NewAppLogger(cfg)
	if err != nil {
		logger = nil
	}
	return NewServer(cfg, tmp, tmp, engineMgr, newTestMigrationManager(t, tmp), sched, logger)
}

// ── expvar callback coverage ──────────────────────────────────────────────────

func TestExpvar_UptimeSecondsCallback(t *testing.T) {
	v := expvar.Get("uptime_seconds")
	if v == nil {
		t.Fatal("expvar 'uptime_seconds' not registered")
	}
	fn, ok := v.(expvar.Func)
	if !ok {
		t.Fatal("uptime_seconds is not expvar.Func")
	}
	result := fn.Value()
	if _, ok := result.(float64); !ok {
		t.Errorf("uptime_seconds: want float64, got %T", result)
	}
}

func TestExpvar_GoroutinesCallback(t *testing.T) {
	v := expvar.Get("goroutines")
	if v == nil {
		t.Fatal("expvar 'goroutines' not registered")
	}
	fn, ok := v.(expvar.Func)
	if !ok {
		t.Fatal("goroutines is not expvar.Func")
	}
	result := fn.Value()
	if _, ok := result.(int); !ok {
		t.Errorf("goroutines: want int, got %T", result)
	}
}

func TestExpvar_MemoryCallback(t *testing.T) {
	v := expvar.Get("memory")
	if v == nil {
		t.Fatal("expvar 'memory' not registered")
	}
	fn, ok := v.(expvar.Func)
	if !ok {
		t.Fatal("memory is not expvar.Func")
	}
	result := fn.Value()
	m, ok := result.(map[string]uint64)
	if !ok {
		t.Fatalf("memory: want map[string]uint64, got %T", result)
	}
	for _, key := range []string{"alloc", "total_alloc", "sys", "heap_alloc", "heap_sys"} {
		if _, found := m[key]; !found {
			t.Errorf("memory map missing key %q", key)
		}
	}
}

// ── Cache-Control middleware branches ─────────────────────────────────────────

func TestMiddleware_CacheControl_StaticPath(t *testing.T) {
	s := newTestServer(t)
	// Use manifest.json which exists in the embedded static FS (a 404 would clear
	// Cache-Control in Go 1.22+ via http.Error header cleanup).
	// AI.md PART 9: immutable ONLY with a matching ?v= build stamp.
	req := httptest.NewRequest(http.MethodGet, "/static/manifest.json?v="+version.AssetStamp(), nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	cc := rr.Header().Get("Cache-Control")
	if !strings.Contains(cc, "max-age=31536000") {
		t.Errorf("Cache-Control for stamped /static/ want immutable long cache, got %q", cc)
	}
}

func TestMiddleware_CacheControl_StaticPathUnstamped(t *testing.T) {
	s := newTestServer(t)
	// AI.md PART 9: missing/mismatched ?v= stamp → no-cache + build-stamp ETag.
	req := httptest.NewRequest(http.MethodGet, "/static/manifest.json", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	cc := rr.Header().Get("Cache-Control")
	if !strings.Contains(cc, "no-cache") {
		t.Errorf("Cache-Control for unstamped /static/ want no-cache, got %q", cc)
	}
	if rr.Header().Get("ETag") == "" {
		t.Error("unstamped /static/ response missing ETag")
	}
}

func TestMiddleware_CacheControl_APIPath(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	cc := rr.Header().Get("Cache-Control")
	if cc != "private, no-store" {
		t.Errorf("Cache-Control for API response = %q, want private, no-store", cc)
	}
}

func TestMiddleware_CacheControl_PublicAPIRoutes(t *testing.T) {
	s := newTestServer(t)
	paths := []string{"/version", "/bangs", "/bangs/autocomplete?q=!a", "/engines", "/stats"}
	for _, path := range paths {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+" "+path, func(t *testing.T) {
				req := httptest.NewRequest(method, s.appConfig.APIBasePath()+path, nil)
				rr := httptest.NewRecorder()
				s.router.ServeHTTP(rr, req)
				if rr.Code != http.StatusOK {
					t.Fatalf("%s %s status = %d, want 200; body=%s", method, path, rr.Code, rr.Body.String())
				}
				if got := rr.Header().Get("Cache-Control"); got != "public, max-age=30" {
					t.Fatalf("%s %s Cache-Control = %q, want public, max-age=30", method, path, got)
				}
				vary := strings.Join(rr.Header().Values("Vary"), ",")
				if !strings.Contains(vary, "Accept") || !strings.Contains(vary, "Accept-Language") || !strings.Contains(vary, "User-Agent") {
					t.Fatalf("%s %s Vary = %q, want Accept, Accept-Language, and User-Agent", method, path, vary)
				}
			})
		}
	}
}

func TestMiddleware_CacheControl_GraphQLPublicAndMixedFields(t *testing.T) {
	s := newTestServer(t)
	for _, tc := range []struct {
		name   string
		path   string
		query  string
		cookie string
		want   string
	}{
		{name: "version", path: "/api/v1/server/graphql", query: `{ serverVersion { version } }`, want: "public, max-age=30"},
		{name: "version alias", path: "/api/graphql", query: `{ serverVersion { version } }`, want: "public, max-age=30"},
		{name: "health", path: "/api/v1/server/graphql", query: `{ health { uptime } }`, want: "private, no-store"},
		{name: "mixed fields", path: "/api/v1/server/graphql", query: `{ serverVersion { version } health { uptime } }`, want: "private, no-store"},
		{name: "cookie", path: "/api/v1/server/graphql", query: `{ serverVersion { version } }`, cookie: "lang=es", want: "private, no-store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			request.URL.RawQuery = url.Values{"query": {tc.query}}.Encode()
			if tc.cookie != "" {
				request.Header.Set("Cookie", tc.cookie)
			}
			response := httptest.NewRecorder()
			s.router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GraphQL response status = %d, want 200: %s", response.Code, response.Body.String())
			}
			if got := response.Header().Get("Cache-Control"); got != tc.want {
				t.Fatalf("Cache-Control = %q, want %q", got, tc.want)
			}
			if tc.want == "public, max-age=30" {
				vary := strings.Join(response.Header().Values("Vary"), ",")
				if !strings.Contains(vary, "Accept-Language") {
					t.Fatalf("Vary = %q, want Accept-Language", vary)
				}
			}
		})
	}
}

func TestMiddleware_CacheControl_APIScope(t *testing.T) {
	s := newTestServer(t)
	for _, tc := range []struct {
		name         string
		path         string
		method       string
		cookie       bool
		session      bool
		auth         bool
		status       int
		set          bool
		contentType  string
		cacheControl string
		want         string
	}{
		{name: "health is dynamic", path: "/api/v1/server/healthz", method: http.MethodGet, status: http.StatusOK, contentType: "application/json", want: "private, no-store"},
		{name: "eligible public read", path: "/api/v1/version", method: http.MethodGet, status: http.StatusOK, contentType: "application/json", want: "public, max-age=30"},
		{name: "public autocomplete", path: "/api/v1/bangs/autocomplete?q=!a", method: http.MethodGet, status: http.StatusOK, contentType: "application/json", want: "public, max-age=30"},
		{name: "public engine stats", path: "/api/v1/stats", method: http.MethodGet, status: http.StatusOK, contentType: "application/json", want: "public, max-age=30"},
		{name: "public engine details", path: "/api/v1/engines/alpha", method: http.MethodGet, status: http.StatusOK, contentType: "application/json", want: "public, max-age=30"},
		{name: "owner cookie", path: "/api/v1/version", method: http.MethodGet, cookie: true, status: http.StatusOK, contentType: "application/json", want: "private, no-store"},
		{name: "session cookie", path: "/api/v1/version", method: http.MethodGet, session: true, status: http.StatusOK, contentType: "application/json", want: "private, no-store"},
		{name: "authorization", path: "/api/v1/version", method: http.MethodGet, auth: true, status: http.StatusOK, contentType: "application/json", want: "private, no-store"},
		{name: "not found", path: "/api/v1/version", method: http.MethodGet, status: http.StatusNotFound, contentType: "application/json", want: "private, no-store"},
		{name: "sets cookie", path: "/api/v1/version", method: http.MethodGet, status: http.StatusOK, set: true, contentType: "application/json", want: "private, no-store"},
		{name: "html representation", path: "/api/v1/version", method: http.MethodGet, status: http.StatusOK, contentType: "text/html; charset=utf-8", want: "private, no-store"},
		{name: "write method", path: "/api/v1/version", method: http.MethodPost, status: http.StatusOK, contentType: "application/json", want: "private, no-store"},
		{name: "unapproved public header", path: "/api/v1/private-read", method: http.MethodGet, status: http.StatusOK, contentType: "application/json", cacheControl: "public, max-age=30", want: "private, no-store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.cookie {
				req.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: "present"})
			}
			if tc.session {
				req.AddCookie(&http.Cookie{Name: "session_id", Value: "present"})
			}
			if tc.auth {
				req.Header.Set("Authorization", "Bearer token")
			}
			rr := httptest.NewRecorder()
			w := s.responseCacheWriter(rr, req)
			if tc.contentType != "" {
				w.Header().Set("Content-Type", tc.contentType)
			}
			if tc.cacheControl != "" {
				w.Header().Set("Cache-Control", tc.cacheControl)
			}
			if tc.set {
				w.Header().Add("Set-Cookie", "owner=present; HttpOnly")
			}
			w.WriteHeader(tc.status)
			if got := rr.Header().Get("Cache-Control"); got != tc.want {
				t.Fatalf("Cache-Control = %q, want %q", got, tc.want)
			}
			if tc.name == "eligible public read" {
				vary := strings.Join(rr.Header().Values("Vary"), ",")
				if !strings.Contains(vary, "Accept") || !strings.Contains(vary, "Accept-Language") || !strings.Contains(vary, "User-Agent") {
					t.Fatalf("Vary = %q, want Accept, Accept-Language, and User-Agent", vary)
				}
			}
		})
	}
}

// ── SSL HSTS header ───────────────────────────────────────────────────────────

func TestMiddleware_HSTS_WhenSSLEnabled(t *testing.T) {
	s := newTestServerWithCfg(t, func(cfg *config.AppConfig) {
		cfg.Server.SSL.Enabled = true
		cfg.Web.HSTS.MaxAgeSeconds = 3600
		cfg.Web.HSTS.IncludeSubdomains = false
		cfg.Web.HSTS.Preload = false
	})
	req := httptest.NewRequest(http.MethodGet, "https://example.com/server/healthz", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	hsts := rr.Header().Get("Strict-Transport-Security")
	if hsts != "max-age=3600" {
		t.Errorf("HSTS header did not follow web.hsts settings: got %q", hsts)
	}
}

func TestMiddleware_HSTSForHTTPSOnlyPort(t *testing.T) {
	s := newTestServerWithCfg(t, func(cfg *config.AppConfig) {
		cfg.Server.Port = "443"
		cfg.Server.SSL.Enabled = false
		cfg.Web.HSTS.MaxAgeSeconds = 3600
		cfg.Web.HSTS.IncludeSubdomains = false
		cfg.Web.HSTS.Preload = false
	})
	req := httptest.NewRequest(http.MethodGet, "https://example.com/server/healthz", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if got := rr.Header().Get("Strict-Transport-Security"); got != "max-age=3600" {
		t.Fatalf("HSTS header = %q, want max-age=3600", got)
	}
}

func TestMiddleware_ConfigurableSecurityHeaders(t *testing.T) {
	s := newTestServerWithCfg(t, func(cfg *config.AppConfig) {
		cfg.Web.Headers.COOP = "same-origin"
		cfg.Web.Headers.COEP = "require-corp"
		cfg.Web.Headers.CORP = "same-site"
		cfg.Web.Headers.OriginAgentCluster = false
		cfg.Web.Headers.CrossDomainPolicies = "master-only"
		cfg.Web.Headers.DNSPrefetchControl = "off"
		cfg.Web.Headers.NELEnabled = false
	})
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	for header, want := range map[string]string{
		"Cross-Origin-Opener-Policy":        "same-origin",
		"Cross-Origin-Embedder-Policy":      "require-corp",
		"Cross-Origin-Resource-Policy":      "same-site",
		"X-Permitted-Cross-Domain-Policies": "master-only",
		"X-DNS-Prefetch-Control":            "off",
	} {
		if got := rr.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if got := rr.Header().Get("Origin-Agent-Cluster"); got != "" {
		t.Errorf("Origin-Agent-Cluster = %q, want omitted", got)
	}
	if got := rr.Header().Get("NEL"); got != "" {
		t.Errorf("NEL = %q, want omitted when disabled", got)
	}
}

func TestServerTimingOnlyAppearsUnderConfiguredDebugRules(t *testing.T) {
	cfg := config.DefaultAppConfig()
	if serverTimingAllowed(cfg, false) {
		t.Fatal("production emitted Server-Timing without debug mode")
	}
	if serverTimingAllowed(cfg, true) {
		t.Fatal("production emitted Server-Timing with debug enabled")
	}
	cfg.Server.Mode = "development"
	if !serverTimingAllowed(cfg, true) {
		t.Fatal("debug mode did not enable Server-Timing in development")
	}
	if serverTimingAllowed(cfg, false) {
		t.Fatal("debug-only Server-Timing was enabled outside debug mode")
	}
	cfg.Web.Headers.ServerTimingInDebugOnly = false
	if !serverTimingAllowed(cfg, false) {
		t.Fatal("development mode did not honor server_timing_in_debug_only=false")
	}
	cfg.Server.Mode = "production"
	if serverTimingAllowed(cfg, false) {
		t.Fatal("production emitted Server-Timing when debug-only mode was disabled")
	}
}

func TestServerTimingResponseWriterAddsSubsystemsAndTotalBeforeCommit(t *testing.T) {
	recorder := httptest.NewRecorder()
	ctx, timings := servertiming.WithTimings(context.Background())
	servertiming.AddDB(ctx, 12*time.Millisecond)
	servertiming.AddRender(ctx, 3*time.Millisecond)
	writer := &serverTimingResponseWriter{ResponseWriter: recorder, started: time.Now().Add(-5 * time.Millisecond), timings: timings}
	writer.WriteHeader(http.StatusNoContent)
	if got := recorder.Header().Get("Server-Timing"); !strings.Contains(got, "db;dur=12.0") || !strings.Contains(got, "render;dur=3.0") || !strings.Contains(got, "total;dur=") {
		t.Fatalf("Server-Timing = %q, want db, render, and total durations", got)
	}
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
}

// ── Healthz root routes ───────────────────────────────────────────────────────

func TestServer_HealthzRoot_Returns200_WhenEnabled(t *testing.T) {
	s := newTestServerWithCfg(t, func(cfg *config.AppConfig) {
		cfg.Server.Healthz.Root.Enabled = true
	})
	for _, path := range []string{"/healthz"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		s.router.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Errorf("%s with Healthz.Root.Enabled=true: status=%d want 200", path, rr.Code)
		}
	}
	for _, path := range []string{"/healthz.json", "/healthz.txt"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		s.router.ServeHTTP(rr, req)
		if rr.Code == http.StatusOK {
			t.Errorf("%s suffix alias returned 200, root alias has no suffix form", path)
		}
	}
}

func TestServer_HealthzJSONSuffixIsNotRegistered(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/healthz.json", nil)
	response := httptest.NewRecorder()
	s.router.ServeHTTP(response, req)
	if response.Code != http.StatusNotFound {
		t.Fatalf("/server/healthz.json returned %d, want 404", response.Code)
	}
}

func TestServer_HealthzRoot_Returns404_WhenDisabled(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("/healthz when disabled: status=%d want 404", rr.Code)
	}
}

// ── onionLocationMiddleware branches ─────────────────────────────────────────

func TestOnionMiddleware_APIPath_Skipped(t *testing.T) {
	s := newTestServer(t)
	s.SetTorService(&mockTorWithOnion{addr: "test.onion"})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/status", nil)
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Header().Get("Onion-Location") != "" {
		t.Error("Onion-Location must not be set on /api/ paths")
	}
}

func TestOnionMiddleware_SSEAccept_Skipped(t *testing.T) {
	s := newTestServer(t)
	s.SetTorService(&mockTorWithOnion{addr: "test.onion"})
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Header.Set("Accept", "text/event-stream")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Header().Get("Onion-Location") != "" {
		t.Error("Onion-Location must not be set on SSE (text/event-stream) requests")
	}
}

func TestOnionMiddleware_NonHTMLAccept_Skipped(t *testing.T) {
	s := newTestServer(t)
	s.SetTorService(&mockTorWithOnion{addr: "test.onion"})
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Header().Get("Onion-Location") != "" {
		t.Error("Onion-Location must not be set on non-HTML Accept requests")
	}
}

func TestOnionMiddleware_NoOnionAddress_Skipped(t *testing.T) {
	s := newTestServer(t)
	s.SetTorService(&mockTorWithOnion{addr: ""})
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Header().Get("Onion-Location") != "" {
		t.Error("Onion-Location must not be set when GetInfo has no onion_address")
	}
}

func TestOnionMiddleware_HTMLRequest_SetsOnionLocation(t *testing.T) {
	s := newTestServer(t)
	s.SetTorService(&mockTorWithOnion{addr: "abcdef1234.onion"})
	// "/" redirects with Content-Type: text/html; charset=utf-8, which triggers
	// the onionLocationWriter to set the Onion-Location header.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html,*/*")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	loc := rr.Header().Get("Onion-Location")
	if !strings.Contains(loc, "abcdef1234.onion") {
		t.Errorf("Onion-Location not set on HTML response: got %q", loc)
	}
}

func TestOnionLocationWriter_SetsOnionLocation(t *testing.T) {
	// Test onionLocationWriter.WriteHeader directly — covers the text/html branch
	// that sets Onion-Location on the response writer.
	rr := httptest.NewRecorder()
	ow := &onionLocationWriter{ResponseWriter: rr, onionURL: "http://test.onion/path"}
	ow.Header().Set("Content-Type", "text/html; charset=utf-8")
	ow.WriteHeader(http.StatusOK)
	loc := rr.Header().Get("Onion-Location")
	if loc != "http://test.onion/path" {
		t.Errorf("Onion-Location: got %q, want http://test.onion/path", loc)
	}
}

func TestOnionLocationWriter_NonHTML_NoHeader(t *testing.T) {
	// When Content-Type is not text/html, Onion-Location must not be set.
	rr := httptest.NewRecorder()
	ow := &onionLocationWriter{ResponseWriter: rr, onionURL: "http://test.onion/path"}
	ow.Header().Set("Content-Type", "application/json")
	ow.WriteHeader(http.StatusOK)
	if loc := rr.Header().Get("Onion-Location"); loc != "" {
		t.Errorf("Onion-Location should not be set for non-HTML: got %q", loc)
	}
}

func TestOnionMiddleware_OnionHost_Skipped(t *testing.T) {
	s := newTestServer(t)
	s.appConfig.Server.Tor.OnionAddress = "abcdef1234.onion"
	s.SetTorService(&mockTorWithOnion{addr: "abcdef1234.onion"})
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Host = "abcdef1234.onion"
	req.Header.Set("Accept", "text/html,*/*")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Header().Get("Onion-Location") != "" {
		t.Error("Onion-Location must not be set when request host is .onion")
	}
}
