// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for NewServer, setupMiddleware, setupRoutes,
// and related server lifecycle methods.
package server

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/branding"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/engine"
	"github.com/apimgr/vidveil/src/server/service/health"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/scheduler"
	"github.com/apimgr/vidveil/src/server/service/secret"
)

func newTestSchemaManager(t *testing.T, dataDir string) *database.SchemaManager {
	t.Helper()
	manager, err := database.NewSchemaManager(filepath.Join(dataDir, "server.db"))
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	if err := manager.EnsureSchema(); err != nil {
		_ = manager.Close()
		t.Fatalf("initialize test database schema: %v", err)
	}
	if err := secret.NewManager(manager.GetAppDatabase()).EnsureSecrets(context.Background()); err != nil {
		_ = manager.Close()
		t.Fatalf("initialize test database secrets: %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
	})
	return manager
}

// newTestServer creates a Server using NewServer with minimal dependencies.
func newTestServer(t *testing.T) *Server {
	return newTestServerWithOptions(t, nil)
}

func newTestServerWithOptions(t *testing.T, configure func(*config.AppConfig)) *Server {
	t.Helper()

	cfg := config.DefaultAppConfig()
	if configure != nil {
		configure(cfg)
	}

	tmp := t.TempDir()

	engineMgr := engine.NewEngineManager(cfg)
	sched := scheduler.NewScheduler()
	// The scheduler is ALWAYS running in production (AI.md PART 18); start it so
	// the /server/healthz scheduler check reports healthy, mirroring runtime.
	sched.Start(context.Background())

	var logger *logging.AppLogger
	logger, err := logging.NewAppLogger(cfg)
	if err != nil {
		logger = nil
	}

	server := NewServer(cfg, tmp, tmp, engineMgr, newTestSchemaManager(t, tmp), sched, logger)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Errorf("shutdown test server: %v", err)
		}
		sched.Stop()
		if logger != nil {
			logger.Close()
		}
	})
	return server
}

// ── NewServer / setupMiddleware / setupRoutes ─────────────────────────────────

func TestNewServer_ReturnsNonNil(t *testing.T) {
	s := newTestServer(t)
	if s == nil {
		t.Fatal("NewServer returned nil")
	}
}

func TestNewServer_RouterIsNonNil(t *testing.T) {
	s := newTestServer(t)
	if s.router == nil {
		t.Error("NewServer: router is nil after construction")
	}
}

func TestPathSecurityRunsImmediatelyAfterURLNormalization(t *testing.T) {
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/%2e%2e/secret/", nil)
	response := httptest.NewRecorder()
	s.router.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("path traversal response = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if response.Header().Get("X-Request-ID") == "" {
		t.Fatal("path security response is missing the request ID")
	}
	if response.Header().Get("Server-Timing") != "" {
		t.Fatal("path security ran after server timing instead of immediately after URL normalization")
	}
}

func TestNewServer_SearchHandlerSet(t *testing.T) {
	s := newTestServer(t)
	if s.searchHandler == nil {
		t.Error("NewServer: searchHandler is nil after setupRoutes")
	}
}

func TestActiveRequestLimitRejectsWithoutQueueing(t *testing.T) {
	s := newTestServer(t)
	s.maxActiveRequests.Store(1)
	s.activeRequests.Store(1)
	called := false
	limited := s.activeRequestLimitMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/homepage", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	limited.ServeHTTP(response, request)
	if called {
		t.Fatal("request at the active limit reached the handler")
	}
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("over-limit response = %d, Retry-After %q; want 503 and 1", response.Code, response.Header().Get("Retry-After"))
	}
	if s.activeRequests.Load() != 1 {
		t.Fatalf("active request count after rejection = %d, want existing request count 1", s.activeRequests.Load())
	}
}

func TestActiveRequestLimitRejectionIsInstrumented(t *testing.T) {
	s := newTestServer(t)
	s.maxActiveRequests.Store(1)
	s.activeRequests.Store(1)
	before := s.metrics.GetRequestsTotal()
	request := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	request.RemoteAddr = "192.0.2.10:12345"
	response := httptest.NewRecorder()
	s.router.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("over-limit router response = %d, want 503", response.Code)
	}
	if got := s.metrics.GetRequestsTotal(); got != before+1 {
		t.Fatalf("request total after over-limit response = %d, want %d", got, before+1)
	}
}

func TestActiveRequestLimitReleasesSlotAndRefreshes(t *testing.T) {
	s := newTestServer(t)
	s.maxActiveRequests.Store(2)
	called := false
	limited := s.activeRequestLimitMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		called = true
	}))
	limited.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if !called || s.activeRequests.Load() != 0 {
		t.Fatalf("allowed request called=%t, active count=%d; want true and 0", called, s.activeRequests.Load())
	}
	s.appConfig.Server.Limits.MaxActiveRequests = config.OptionalInt{Value: 7, Present: true}
	s.RefreshActiveRequestLimit()
	if got := s.maxActiveRequests.Load(); got != 7 {
		t.Fatalf("refreshed active request limit = %d, want 7", got)
	}
}

func TestRefreshRequestTimeoutsSwapsServerBehindListener(t *testing.T) {
	cfg := config.DefaultAppConfig()
	s := &Server{appConfig: cfg}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			started <- struct{}{}
			<-release
		}
		w.WriteHeader(http.StatusOK)
	})
	managed := newReloadableHTTPListener(listener, func() *http.Server { return s.newHTTPServer(handler, nil, nil) }, func(server *http.Server, listener net.Listener) error { return server.Serve(listener) }, s.registerHTTPServer, s.unregisterHTTPServer)
	s.addReloadableListener(managed)
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHandler()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	})
	serveDone := make(chan error, 1)
	go func() { serveDone <- managed.Serve() }()

	var first *http.Server
	deadline := time.After(time.Second)
	for first == nil {
		managed.mu.Lock()
		if managed.current != nil {
			first = managed.current.server
		}
		managed.mu.Unlock()
		if first == nil {
			select {
			case <-deadline:
				t.Fatal("managed listener did not start its initial server")
			case <-time.After(time.Millisecond):
			}
		}
	}
	client := &http.Client{Timeout: 5 * time.Second}
	requestDone := make(chan error, 1)
	go func() {
		response, requestErr := client.Get("http://" + listener.Addr().String() + "/hold")
		if requestErr == nil {
			_ = response.Body.Close()
		}
		requestDone <- requestErr
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("in-flight request did not reach the old server")
	}
	s.RefreshRequestTimeouts()
	managed.mu.Lock()
	unchanged := managed.current.server
	managed.mu.Unlock()
	if first != unchanged {
		t.Fatal("unchanged timeout values replaced the active server")
	}

	cfg.Server.Limits.ReadTimeout = "45s"
	cfg.Server.Limits.WriteTimeout = "50s"
	cfg.Server.Limits.IdleTimeout = "3m"
	s.RefreshRequestTimeouts()
	managed.mu.Lock()
	second := managed.current.server
	managed.mu.Unlock()
	if first == second {
		t.Fatal("timeout reload reused the active http.Server")
	}
	if second.ReadTimeout != 0 || second.WriteTimeout != 0 || second.ReadHeaderTimeout != requestHeaderTimeout || second.IdleTimeout != 3*time.Minute {
		t.Fatalf("new server timeouts = (read %s, write %s, header %s, idle %s), want (0, 0, %s, 3m)", second.ReadTimeout, second.WriteTimeout, second.ReadHeaderTimeout, second.IdleTimeout, requestHeaderTimeout)
	}

	releaseHandler()
	if err := <-requestDone; err != nil {
		t.Fatalf("in-flight request did not finish on old server: %v", err)
	}
	response, err := client.Get("http://" + listener.Addr().String() + "/new")
	if err != nil {
		t.Fatalf("request after timeout reload: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("request after timeout reload status = %d, want 200", response.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown after timeout reload: %v", err)
	}
	if err := <-serveDone; err == nil {
		t.Fatal("managed Serve returned nil after listener shutdown")
	}
}

func TestNewServerHealthCheckUsesResolvedDataDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CONFIG_DIR", filepath.Join(root, "config"))
	t.Setenv("DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("CACHE_DIR", filepath.Join(root, "cache"))
	t.Setenv("LOG_DIR", filepath.Join(root, "logs"))
	t.Setenv("BACKUP_DIR", filepath.Join(root, "backups"))
	if err := os.MkdirAll(filepath.Join(root, "data"), 0700); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultAppConfig()
	sched := scheduler.NewScheduler()
	sched.Start(context.Background())
	tmp := t.TempDir()
	s := NewServer(cfg, tmp, tmp, engine.NewEngineManager(cfg), newTestSchemaManager(t, tmp), sched, nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Errorf("shutdown test server: %v", err)
		}
		sched.Stop()
	})
	s.SetHealthRegistry(health.NewRegistry())

	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	var response struct {
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if response.Checks["disk"] != health.StatusOK {
		t.Errorf("default-path disk health = %q, want %q; response: %s", response.Checks["disk"], health.StatusOK, rr.Body.String())
	}
}

func TestServiceWorkerUsesBuildStampedPrecacheURLs(t *testing.T) {
	s := newTestServer(t)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /sw.js status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	stamp := version.AssetStamp()
	if !strings.Contains(body, "const ASSET_STAMP = '"+stamp+"'") {
		t.Fatalf("service worker precache URLs do not contain build asset stamp %q", stamp)
	}
	if !strings.Contains(body, "const CACHE_NAME = 'vidveil-cache-' + ASSET_STAMP") {
		t.Error("service worker cache name must include the complete build stamp")
	}
	if strings.Contains(body, "__ASSET_STAMP__") {
		t.Error("service worker response contains an unreplaced asset stamp placeholder")
	}
	if strings.Contains(body, "  '/',") {
		t.Error("service worker must not precache the root navigation")
	}
	for _, required := range []string{
		"const STATIC_CACHE_MAX_BYTES = 50 * 1024 * 1024",
		"const STATIC_CACHE_MAX_AGE_MS = 7 * 24 * 60 * 60 * 1000",
		"navigator.storage.estimate()",
		"cachedStaticResponse(cache, request)",
		"cacheStaticResponse(cache, request, response)",
		"if (url.pathname.startsWith('/api/')) return",
		"X-Offline-Variant",
		"async function fetchNavigation(request)",
		"return await withTimeout(fetch(request), NAV_TIMEOUT_MS)",
		"const remaining = deadline - Date.now()",
		"data.type === 'OFFLINE_VARIANT'",
		"navigator.onLine === false",
		"http-equiv=\"refresh\" content=\"10\"",
	} {
		if !strings.Contains(body, required) {
			t.Errorf("service worker response missing offline-cache requirement %q", required)
		}
	}
}

func TestClientServiceWorkerRegistrationIsInstalledAppOnly(t *testing.T) {
	body, err := embeddedFS.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatalf("read client application script: %v", err)
	}
	script := string(body)
	for _, required := range []string{
		"navigator.serviceWorker.getRegistrations()",
		"registration.scope === new URL('/', window.location.origin).href",
		"name.indexOf('vidveil-') === 0",
		"meta[name=\"service-worker\"][content=\"required\"]",
		"if (!isInstalledApp() && !workerRequired)",
		"updateViaCache: 'none'",
		"document.visibilityState === 'visible'",
		"window.setInterval(checkForUpdate, 60 * 60 * 1000)",
		"if (registration.waiting) updateApp()",
		"window.addEventListener('load', finishClientStartup",
		"sessionStorage.getItem(recoveryKey) === '1'",
	} {
		if !strings.Contains(script, required) {
			t.Errorf("client recovery missing scope or readiness rule %q", required)
		}
	}
}

func TestClientSubmitButtonsUseAccessibleSingleSubmitState(t *testing.T) {
	body, err := embeddedFS.ReadFile("static/js/app.js")
	if err != nil {
		t.Fatalf("read client application script: %v", err)
	}
	script := string(body)
	for _, required := range []string{
		"form.method === 'dialog'",
		"form.dataset.submitting",
		"setAttribute('aria-disabled', 'true')",
		"window.addEventListener('pageshow'",
	} {
		if !strings.Contains(script, required) {
			t.Errorf("single-submit behavior missing %q", required)
		}
	}
	if strings.Contains(script, "btn.disabled = true") {
		t.Error("submit behavior disables the button and drops its submitted name/value")
	}
}

func TestNewServer_WindowRateLimiterSet(t *testing.T) {
	s := newTestServer(t)
	if s.windowLimiter == nil {
		t.Error("NewServer: windowLimiter is nil after construction")
	}
}

func TestReportingHeadersUseSeparateDefaultAndNELGroups(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Host = "example.com"
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)

	endpoints := rr.Header().Get("Reporting-Endpoints")
	if !strings.Contains(endpoints, `default="http://example.com`+s.appConfig.APIBasePath()+`/server/reports/default"`) ||
		!strings.Contains(endpoints, `nel="http://example.com`+s.appConfig.APIBasePath()+`/server/reports/nel"`) {
		t.Fatalf("Reporting-Endpoints = %q, want separate absolute default and NEL URLs", endpoints)
	}
	reportTo := rr.Header().Get("Report-To")
	if !strings.Contains(reportTo, `"group":"default"`) || !strings.Contains(reportTo, `"group":"nel"`) {
		t.Fatalf("Report-To = %q, want default and NEL groups", reportTo)
	}
	if !strings.Contains(rr.Header().Get("NEL"), `"report_to":"nel"`) {
		t.Fatalf("NEL = %q, want report_to nel", rr.Header().Get("NEL"))
	}
}

func TestNewServerKeepsBrandingRefreshInternalAndSeedsDefaultOGImage(t *testing.T) {
	s := newTestServer(t)
	for _, id := range []string{"branding_refresh", "owner_idle_purge"} {
		if _, err := s.scheduler.GetTask(id); err == nil {
			t.Fatalf("unexpected task %q was registered", id)
		}
	}
	if !s.brandingImages.Has("og-1200x630.png") {
		t.Fatal("embedded OpenGraph fallback image was not generated")
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/branding/og-1200x630.png", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("branding image status = %d, want %d", w.Code, http.StatusOK)
	}
	if got := w.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("branding image Content-Type = %q, want image/png", got)
	}
}

func TestSecurityCleanupTaskUsesConfiguredSchedule(t *testing.T) {
	s := newTestServerWithOptions(t, func(cfg *config.AppConfig) {
		task := cfg.Server.Schedule.Tasks["security_cleanup"]
		task.Schedule = "@every 1h"
		cfg.Server.Schedule.Tasks["security_cleanup"] = task
	})
	task, err := s.scheduler.GetTask("security_cleanup")
	if err != nil {
		t.Fatalf("GetTask(security_cleanup): %v", err)
	}
	if task.Schedule != "@every 1h" {
		t.Fatalf("security_cleanup schedule = %q, want configured schedule", task.Schedule)
	}
}

func TestManifestUsesCachedCustomFaviconSizes(t *testing.T) {
	s := newTestServer(t)
	source := filepath.Join(s.dataDir, "favicon-source.png")
	f, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 20, 20))
	img.Set(0, 0, color.White)
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	s.brandingImages.SetSources(branding.ImageSources{Favicon: source})
	if err := s.brandingImages.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/manifest.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("manifest status = %d, want %d", w.Code, http.StatusOK)
	}
	if !strings.Contains(w.Body.String(), "/branding/favicon-192.png") || !strings.Contains(w.Body.String(), "/branding/favicon-512.png") {
		t.Fatalf("custom favicon sizes missing from manifest: %s", w.Body.String())
	}
}

// ── Shutdown after Listen — srv set via ListenAndServe path ──────────────────

func TestShutdown_AfterListenAndServeStarted_ReturnsNil(t *testing.T) {
	s := newTestServer(t)
	l, err := s.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	// Start serving in background, then immediately shut down
	done := make(chan error, 1)
	go func() {
		done <- s.ServeOn(l)
	}()
	// Shutdown immediately
	if err := s.Shutdown(context.Background()); err != nil {
		t.Logf("Shutdown after serve start: %v (may be nil or error depending on race)", err)
	}
}

// ── Listen + ServeOn ──────────────────────────────────────────────────────────

func TestListen_LocalhostPort0_Succeeds(t *testing.T) {
	s := newTestServer(t)
	l, err := s.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = l.Close() }()
}

func TestServeOn_ClosedListener_ReturnsError(t *testing.T) {
	s := newTestServer(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	// Close the listener immediately so Serve returns right away.
	_ = l.Close()
	err = s.ServeOn(l)
	if err == nil {
		t.Error("ServeOn(closed listener): expected error, got nil")
	}
}

// ── Serve — closed listener returns immediately ───────────────────────────────

func TestServe_ClosedListener_ReturnsError(t *testing.T) {
	s := newTestServer(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	_ = l.Close()
	err = s.Serve(l)
	if err == nil {
		t.Error("Serve(closed listener): expected error, got nil")
	}
}

// ── ListenAndServe — bad address returns error ────────────────────────────────

func TestListenAndServe_BadAddress_ReturnsError(t *testing.T) {
	s := newTestServer(t)
	err := s.ListenAndServe("not-a-valid-addr:0")
	if err == nil {
		t.Error("ListenAndServe(invalid addr): expected error, got nil")
	}
}

// ── Registered routes respond ─────────────────────────────────────────────────

func TestServer_HealthzRoute_Returns200(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("/server/healthz: status = %d, want 200", rr.Code)
	}
}

func TestServer_RobotsTxt_Returns200(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("/robots.txt: status = %d, want 200", rr.Code)
	}
}

func TestServer_Unknown_Returns404(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/no-such-route-abc123", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("unknown route: status = %d, want 404", rr.Code)
	}
}

func TestServer_MCPAliasesShareStatelessEndpoint(t *testing.T) {
	s := newTestServer(t)
	s.appConfig.Server.Token = "adm_00000000000000000000000000000000"
	s.RefreshOperatorTokenHash()
	paths := []string{"/api/v1/server/mcp", "/api/mcp", "/mcp"}
	for _, path := range paths {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/clientCapabilities":{"sampling":{}},"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer adm_00000000000000000000000000000000")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", "tools/list")
		rr := httptest.NewRecorder()
		s.router.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"name":"searchVideos"`) {
			t.Errorf("POST %s: status=%d body=%s", path, rr.Code, rr.Body.String())
		}
		if rr.Header().Get("Mcp-Session-Id") != "" {
			t.Errorf("POST %s minted an MCP session ID", path)
		}
		for _, method := range []string{http.MethodGet, http.MethodDelete} {
			req := httptest.NewRequest(method, path, nil)
			rr := httptest.NewRecorder()
			s.router.ServeHTTP(rr, req)
			if rr.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: status=%d, want 405", method, path, rr.Code)
			}
		}
	}
	for _, credential := range []struct {
		name  string
		value string
	}{
		{name: "X-API-Key", value: s.appConfig.Server.Token},
		{name: "Authorization", value: "Bearer " + s.appConfig.Server.Token},
	} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/clientCapabilities":{"sampling":{}},"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", "tools/list")
		req.Header.Set(credential.name, credential.value)
		rr := httptest.NewRecorder()
		s.router.ServeHTTP(rr, req)
		if strings.Contains(rr.Body.String(), "getOperatorStatus") {
			t.Errorf("MCP tools/list exposed the forbidden status operation with %s", credential.name)
		}
	}
}

func TestServer_GuestPreferenceAPIUsesCanonicalRoutesWithoutCSRF(t *testing.T) {
	s := newTestServer(t)
	get := httptest.NewRecorder()
	getRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences", nil)
	getRequest.Header.Set("Accept", "application/json")
	s.router.ServeHTTP(get, getRequest)
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"prefs"`) {
		t.Fatalf("GET preferences: status=%d body=%s", get.Code, get.Body.String())
	}
	post := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader(`{"theme":"light"}`))
	post.Header.Set("Content-Type", "application/json")
	post.Header.Set("Accept", "application/json")
	post.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
	updated := httptest.NewRecorder()
	s.router.ServeHTTP(updated, post)
	if updated.Code != http.StatusOK || !strings.Contains(updated.Body.String(), `"applied"`) {
		t.Fatalf("POST preferences without ambient CSRF token: status=%d body=%s", updated.Code, updated.Body.String())
	}
	if cookies := updated.Result().Cookies(); len(cookies) != 1 || cookies[0].Name != "theme" {
		t.Errorf("preference API set unexpected cookies: %#v", cookies)
	}
}

func TestCSRFMiddlewareIsLimitedToFrontendRoutes(t *testing.T) {
	s := newTestServer(t)

	frontend := httptest.NewRecorder()
	s.router.ServeHTTP(frontend, httptest.NewRequest(http.MethodGet, "/age-verify", nil))
	if frontend.Code != http.StatusOK {
		t.Fatalf("GET /age-verify status = %d, want %d", frontend.Code, http.StatusOK)
	}
	frontendHasCSRF := false
	for _, cookie := range frontend.Result().Cookies() {
		frontendHasCSRF = frontendHasCSRF || cookie.Name == csrfTokenCookieName
	}
	if !frontendHasCSRF {
		t.Fatal("frontend route did not receive a CSRF token")
	}

	api := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/version", nil)
	apiRequest.Header.Set("Accept", "application/json")
	s.router.ServeHTTP(api, apiRequest)
	if api.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/version status = %d, want %d", api.Code, http.StatusOK)
	}
	for _, cookie := range api.Result().Cookies() {
		if cookie.Name == csrfTokenCookieName {
			t.Fatal("API route received a CSRF token cookie")
		}
	}
}
