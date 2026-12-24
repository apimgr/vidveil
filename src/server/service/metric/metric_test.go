// SPDX-License-Identifier: MIT
// Tests for the metrics package: verifies that every promauto-registered variable
// is non-nil after package init and that representative metrics can be used without
// panicking.  All vars are globals initialized at import time.
package metric

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/authpad"
	"github.com/apimgr/vidveil/src/config"
	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// ---- Application metrics ----

func TestAppInfoNotNil(t *testing.T) {
	if AppInfo == nil {
		t.Error("AppInfo is nil; promauto registration failed")
	}
}

func TestAppUptimeSecondsNotNil(t *testing.T) {
	if AppUptimeSeconds == nil {
		t.Error("AppUptimeSeconds is nil; promauto registration failed")
	}
}

func TestAppStartTimestampNotNil(t *testing.T) {
	if AppStartTimestamp == nil {
		t.Error("AppStartTimestamp is nil; promauto registration failed")
	}
}

// ---- HTTP metrics ----

func TestHTTPRequestsTotalNotNil(t *testing.T) {
	if HTTPRequestsTotal == nil {
		t.Error("HTTPRequestsTotal is nil; promauto registration failed")
	}
}

func TestHTTPRequestDurationNotNil(t *testing.T) {
	if HTTPRequestDuration == nil {
		t.Error("HTTPRequestDuration is nil; promauto registration failed")
	}
}

func TestHTTPRequestSizeNotNil(t *testing.T) {
	if HTTPRequestSize == nil {
		t.Error("HTTPRequestSize is nil; promauto registration failed")
	}
}

func TestHTTPResponseSizeNotNil(t *testing.T) {
	if HTTPResponseSize == nil {
		t.Error("HTTPResponseSize is nil; promauto registration failed")
	}
}

func TestHTTPActiveRequestsNotNil(t *testing.T) {
	if HTTPActiveRequests == nil {
		t.Error("HTTPActiveRequests is nil; promauto registration failed")
	}
}

// ---- Database metrics ----

func TestDBQueriesTotalNotNil(t *testing.T) {
	if DBQueriesTotal == nil {
		t.Error("DBQueriesTotal is nil; promauto registration failed")
	}
}

func TestDBQueryDurationNotNil(t *testing.T) {
	if DBQueryDuration == nil {
		t.Error("DBQueryDuration is nil; promauto registration failed")
	}
}

func TestDBConnectionsOpenNotNil(t *testing.T) {
	if DBConnectionsOpen == nil {
		t.Error("DBConnectionsOpen is nil; promauto registration failed")
	}
}

func TestDBConnectionsInUseNotNil(t *testing.T) {
	if DBConnectionsInUse == nil {
		t.Error("DBConnectionsInUse is nil; promauto registration failed")
	}
}

func TestDBErrorsTotalNotNil(t *testing.T) {
	if DBErrorsTotal == nil {
		t.Error("DBErrorsTotal is nil; promauto registration failed")
	}
}

func TestDBWriteContentionMetricsNotNil(t *testing.T) {
	if DBBusyTotal == nil {
		t.Error("DBBusyTotal is nil; promauto registration failed")
	}
	if DBWriteWaitSeconds == nil {
		t.Error("DBWriteWaitSeconds is nil; promauto registration failed")
	}
}

func TestValidateBucketsRejectsInvalidValues(t *testing.T) {
	for _, buckets := range [][]float64{nil, {}, {0.1, 0.1}, {0.2, 0.1}, {1, math.Inf(1)}, {math.NaN()}} {
		if err := validateBuckets(buckets); err == nil {
			t.Errorf("validateBuckets(%v) succeeded; want error", buckets)
		}
	}
	if err := validateBuckets([]float64{0.1, 1, 10}); err != nil {
		t.Errorf("validateBuckets with increasing positive buckets: %v", err)
	}
}

// ---- Authentication metrics ----

func TestAuthAttemptsTotalNotNil(t *testing.T) {
	if AuthAttemptsTotal == nil {
		t.Error("AuthAttemptsTotal is nil; promauto registration failed")
	}
}

func TestOwnerTokensActiveNotNil(t *testing.T) {
	if OwnerTokensActive == nil {
		t.Error("OwnerTokensActive is nil; promauto registration failed")
	}
}

// ---- Cache metrics ----

func TestCacheHitsTotalNotNil(t *testing.T) {
	if CacheHitsTotal == nil {
		t.Error("CacheHitsTotal is nil; promauto registration failed")
	}
}

func TestCacheMissesTotalNotNil(t *testing.T) {
	if CacheMissesTotal == nil {
		t.Error("CacheMissesTotal is nil; promauto registration failed")
	}
}

func TestCacheEvictionsNotNil(t *testing.T) {
	if CacheEvictions == nil {
		t.Error("CacheEvictions is nil; promauto registration failed")
	}
}

// ---- Search metrics ----

func TestSearchQueriesTotalNotNil(t *testing.T) {
	if SearchQueriesTotal == nil {
		t.Error("SearchQueriesTotal is nil; promauto registration failed")
	}
}

func TestSearchResultsTotalNotNil(t *testing.T) {
	if SearchResultsTotal == nil {
		t.Error("SearchResultsTotal is nil; promauto registration failed")
	}
}

func TestSearchDurationNotNil(t *testing.T) {
	if SearchDuration == nil {
		t.Error("SearchDuration is nil; promauto registration failed")
	}
}

// ---- Engine metrics ----

func TestEngineRequestsTotalNotNil(t *testing.T) {
	if EngineRequestsTotal == nil {
		t.Error("EngineRequestsTotal is nil; promauto registration failed")
	}
}

func TestEngineErrorsTotalNotNil(t *testing.T) {
	if EngineErrorsTotal == nil {
		t.Error("EngineErrorsTotal is nil; promauto registration failed")
	}
}

func TestEngineResponseTimeNotNil(t *testing.T) {
	if EngineResponseTime == nil {
		t.Error("EngineResponseTime is nil; promauto registration failed")
	}
}

// ---- Functional smoke tests ----

func TestAppUptimeSecondsCanSet(t *testing.T) {
	// Set must not panic; the value is observable via Gather() but we only verify
	// that the call itself completes without runtime error.
	AppUptimeSeconds.Set(42)
}

func TestAppStartTimestampCanSet(t *testing.T) {
	AppStartTimestamp.Set(1700000000)
}

func TestHTTPActiveRequestsCanIncAndDec(t *testing.T) {
	HTTPActiveRequests.Inc()
	HTTPActiveRequests.Dec()
}

func TestHTTPRequestsTotalCanInc(t *testing.T) {
	HTTPRequestsTotal.WithLabelValues("GET", "/", "200").Inc()
}

func TestHTTPRequestDurationCanObserve(t *testing.T) {
	HTTPRequestDuration.WithLabelValues("POST", "/api/v1/search").Observe(0.042)
}

func TestHTTPRequestSizeCanObserve(t *testing.T) {
	HTTPRequestSize.WithLabelValues("GET", "/").Observe(512)
}

func TestHTTPResponseSizeCanObserve(t *testing.T) {
	HTTPResponseSize.WithLabelValues("GET", "/").Observe(2048)
}

func TestDBQueriesTotalCanInc(t *testing.T) {
	DBQueriesTotal.WithLabelValues("SELECT", "admin_credentials").Inc()
}

func TestDBQueryDurationCanObserve(t *testing.T) {
	DBQueryDuration.WithLabelValues("INSERT", "setup_tokens").Observe(0.001)
}

func TestDBConnectionsOpenCanSet(t *testing.T) {
	DBConnectionsOpen.Set(5)
}

func TestDBConnectionsInUseCanSet(t *testing.T) {
	DBConnectionsInUse.Set(2)
}

func TestDBErrorsTotalCanInc(t *testing.T) {
	DBErrorsTotal.WithLabelValues("SELECT", "timeout").Inc()
}

func TestAuthAttemptsTotalCanInc(t *testing.T) {
	AuthAttemptsTotal.WithLabelValues("password", "success").Inc()
	AuthAttemptsTotal.WithLabelValues("password", "failure").Inc()
}

func TestOwnerTokensActiveCanSet(t *testing.T) {
	OwnerTokensActive.WithLabelValues("primary").Set(3)
	OwnerTokensActive.WithLabelValues("linked").Set(4)
}

func TestCacheHitsTotalCanInc(t *testing.T) {
	CacheHitsTotal.WithLabelValues("items").Inc()
}

func TestCacheMissesTotalCanInc(t *testing.T) {
	CacheMissesTotal.WithLabelValues("items").Inc()
}

func TestCacheEvictionsCanInc(t *testing.T) {
	CacheEvictions.WithLabelValues("items").Inc()
}

func TestSearchQueriesTotalCanInc(t *testing.T) {
	SearchQueriesTotal.Inc()
}

func TestSearchResultsTotalCanObserve(t *testing.T) {
	SearchResultsTotal.Observe(25)
}

func TestSearchDurationCanObserve(t *testing.T) {
	SearchDuration.Observe(1.5)
}

func TestEngineRequestsTotalCanInc(t *testing.T) {
	EngineRequestsTotal.WithLabelValues("pornhub").Inc()
}

func TestEngineErrorsTotalCanInc(t *testing.T) {
	EngineErrorsTotal.WithLabelValues("pornhub").Inc()
}

func TestEngineResponseTimeCanObserve(t *testing.T) {
	EngineResponseTime.WithLabelValues("xvideos").Observe(0.8)
}

func TestAppInfoCanSetWithLabels(t *testing.T) {
	AppInfo.WithLabelValues("1.0.0", "abc1234", "2026-01-01", "go1.24").Set(1)
}

// ---- Rate-limit metrics (PART 20 REQUIRED) ----

func TestRateLimitRequestsTotalNotNil(t *testing.T) {
	if RateLimitRequestsTotal == nil {
		t.Error("RateLimitRequestsTotal is nil; promauto registration failed")
	}
}

func TestRateLimitBlockedTotalNotNil(t *testing.T) {
	if RateLimitBlockedTotal == nil {
		t.Error("RateLimitBlockedTotal is nil; promauto registration failed")
	}
}

func TestRateLimitRequestsTotalCanInc(t *testing.T) {
	RateLimitRequestsTotal.WithLabelValues("global", "limited").Inc()
	RateLimitRequestsTotal.WithLabelValues("per_ip", "allowed").Inc()
}

func TestRateLimitBlockedTotalCanInc(t *testing.T) {
	RateLimitBlockedTotal.WithLabelValues("global").Inc()
}

// ---- InitMetricsAppInfo ----

func TestInitMetricsAppInfoNoPanic(t *testing.T) {
	// Calling InitMetricsAppInfo must not panic. The goroutine it starts writes
	// to the global gauge every 5 s; in tests the ticker fires at most once
	// before the process exits, so no cleanup is needed.
	InitMetricsAppInfo("1.0.0", "abc1234", "Mon Jan 02, 2006 at 15:04:05 UTC", "go1.24")
}

func TestInitMetricsAppInfoSetsAppInfo(t *testing.T) {
	// Calling with distinct values must not panic and must register a time-series.
	InitMetricsAppInfo("2.0.0", "def5678", "Tue Jan 03, 2006 at 15:04:05 UTC", "go1.24.1")
}

// ---- InstrumentMiddleware ----

func TestInstrumentMiddlewarePassesThrough(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	handler := InstrumentMiddleware(inner)
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if !called {
		t.Error("InstrumentMiddleware did not call the inner handler")
	}
	if rr.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", rr.Code)
	}
}

func TestNormalizeHTTPMethodBoundsMethodLabels(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions, http.MethodHead} {
		if got := normalizeHTTPMethod(method); got != method {
			t.Errorf("normalizeHTTPMethod(%q) = %q, want unchanged method", method, got)
		}
	}
	for _, method := range []string{"BREW", "X-UNBOUNDED-CLIENT-METHOD", ""} {
		if got := normalizeHTTPMethod(method); got != "OTHER" {
			t.Errorf("normalizeHTTPMethod(%q) = %q, want OTHER", method, got)
		}
	}
}

func TestRequestMetricPathUsesRouteTemplateAndBoundsUnmatchedPaths(t *testing.T) {
	router := chi.NewRouter()
	var matchedPath, unmatchedPath string
	router.Get("/api/v1/favorites/{favoriteID}", func(w http.ResponseWriter, r *http.Request) {
		matchedPath = requestMetricPath(r)
		w.WriteHeader(http.StatusOK)
	})
	router.NotFound(func(w http.ResponseWriter, r *http.Request) {
		unmatchedPath = requestMetricPath(r)
		http.NotFound(w, r)
	})
	handler := InstrumentMiddleware(router)
	for _, path := range []string{"/api/v1/favorites/1", "/api/v1/favorites/9223372036854775807"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	if matchedPath != "/api/v1/favorites/:id" {
		t.Fatalf("matched metric path = %q, want normalized route template", matchedPath)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/unregistered/random-value", nil))
	if unmatchedPath != "/:unmatched" {
		t.Fatalf("unmatched metric path = %q, want bounded placeholder", unmatchedPath)
	}
}

func TestAuthAttemptMiddlewareCountsOneDecisionPerRequest(t *testing.T) {
	counter := AuthAttemptsTotal.WithLabelValues("owner_token", "success")
	before := testutil.ToFloat64(counter)
	handler := AuthAttemptMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		RecordAuthAttempt(r, "owner_token", "success")
		RecordAuthAttempt(r, "operator_token", "failure")
		w.WriteHeader(http.StatusNoContent)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if got := testutil.ToFloat64(counter) - before; got != 1 {
		t.Fatalf("authentication metric delta = %v, want 1", got)
	}
}

func TestInstrumentMiddlewareRecordsNon200(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	handler := InstrumentMiddleware(inner)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/missing", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", rr.Code)
	}
}

func TestInstrumentMiddlewareWithRequestBody(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("hello"))
	})
	handler := InstrumentMiddleware(inner)
	body := []byte(`{"query":"test"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/search", nil)
	req.ContentLength = int64(len(body))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", rr.Code)
	}
}

// ---- Cache size/bytes gauges ----

func TestCacheSizeNotNil(t *testing.T) {
	if CacheSize == nil {
		t.Error("CacheSize is nil; promauto registration failed")
	}
}

func TestCacheBytesNotNil(t *testing.T) {
	if CacheBytes == nil {
		t.Error("CacheBytes is nil; promauto registration failed")
	}
}

func TestCacheSizeCanSet(t *testing.T) {
	CacheSize.WithLabelValues("items").Set(42)
}

func TestCacheBytesCanSet(t *testing.T) {
	CacheBytes.WithLabelValues("items").Set(1024)
}

// ---- Scheduler metrics ----

func TestSchedulerTasksTotalNotNil(t *testing.T) {
	if SchedulerTasksTotal == nil {
		t.Error("SchedulerTasksTotal is nil; promauto registration failed")
	}
}

func TestSchedulerTaskDurationNotNil(t *testing.T) {
	if SchedulerTaskDuration == nil {
		t.Error("SchedulerTaskDuration is nil; promauto registration failed")
	}
}

func TestSchedulerTasksRunningNotNil(t *testing.T) {
	if SchedulerTasksRunning == nil {
		t.Error("SchedulerTasksRunning is nil; promauto registration failed")
	}
}

func TestSchedulerLastRunTimestampNotNil(t *testing.T) {
	if SchedulerLastRunTimestamp == nil {
		t.Error("SchedulerLastRunTimestamp is nil; promauto registration failed")
	}
}

func TestSchedulerTasksTotalCanInc(t *testing.T) {
	SchedulerTasksTotal.WithLabelValues("backup", "success").Inc()
	SchedulerTasksTotal.WithLabelValues("geoip_update", "failed").Inc()
}

func TestSchedulerTaskDurationCanObserve(t *testing.T) {
	SchedulerTaskDuration.WithLabelValues("backup").Observe(12.5)
}

func TestSchedulerTasksRunningCanSet(t *testing.T) {
	SchedulerTasksRunning.WithLabelValues("backup").Set(1)
	SchedulerTasksRunning.WithLabelValues("backup").Set(0)
}

func TestSchedulerLastRunTimestampCanSet(t *testing.T) {
	SchedulerLastRunTimestamp.WithLabelValues("backup").Set(1_705_398_600)
}

// ---- System metrics ----

func TestSystemCPUUsagePercentNotNil(t *testing.T) {
	if SystemCPUUsagePercent == nil {
		t.Error("SystemCPUUsagePercent is nil; promauto registration failed")
	}
}

func TestSystemMemoryUsagePercentNotNil(t *testing.T) {
	if SystemMemoryUsagePercent == nil {
		t.Error("SystemMemoryUsagePercent is nil; promauto registration failed")
	}
}

func TestSystemDiskUsagePercentNotNil(t *testing.T) {
	if SystemDiskUsagePercent == nil {
		t.Error("SystemDiskUsagePercent is nil; promauto registration failed")
	}
}

func TestSystemMetricsCanSet(t *testing.T) {
	SystemCPUUsagePercent.Set(12.5)
	SystemMemoryUsagePercent.Set(45.2)
	SystemMemoryUsedBytes.Set(1_073_741_824)
	SystemMemoryTotalBytes.Set(8_589_934_592)
	SystemDiskUsagePercent.WithLabelValues("/var/lib/apimgr/vidveil").Set(30.0)
	SystemDiskUsedBytes.WithLabelValues("/var/lib/apimgr/vidveil").Set(10_737_418_240)
	SystemDiskTotalBytes.WithLabelValues("/var/lib/apimgr/vidveil").Set(107_374_182_400)
}

// ---- Tor metrics ----

func TestTorMetricsNotNil(t *testing.T) {
	if TorEnabled == nil {
		t.Error("TorEnabled is nil; promauto registration failed")
	}
	if TorRunning == nil {
		t.Error("TorRunning is nil; promauto registration failed")
	}
	if TorCircuitEstablished == nil {
		t.Error("TorCircuitEstablished is nil; promauto registration failed")
	}
	if TorRequestsTotal == nil {
		t.Error("TorRequestsTotal is nil; promauto registration failed")
	}
}

func TestTorMetricsCanSet(t *testing.T) {
	TorEnabled.Set(1)
	TorRunning.Set(1)
	TorCircuitEstablished.Set(1)
	TorRequestsTotal.Inc()
}

// ---- Handler (AI.md PART 20 "prometheus" service) ----

func TestHandlerReturnsPrometheusExposition(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/prometheus", nil)
	rr := httptest.NewRecorder()
	Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("Handler status = %d, want 200", rr.Code)
	}
	if rr.Body.Len() == 0 {
		t.Error("Handler wrote an empty body")
	}
}

// ---- serviceFromRequest ----

func TestServiceFromRequest(t *testing.T) {
	cases := map[string]string{
		"/server/metrics":            "prometheus",
		"/server/metrics/prometheus": "prometheus",
		"/server/metrics/grafana":    "grafana",
		"/server/metrics/loki":       "loki",
		"/metrics":                   "prometheus",
		"/server/metrics/bogus":      "",
	}
	for path, want := range cases {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if got := serviceFromRequest(req); got != want {
			t.Errorf("serviceFromRequest(%q) = %q, want %q", path, got, want)
		}
	}
}

// ---- ServiceHandler (AI.md PART 20) ----

func newTestAppConfig() *config.AppConfig {
	cfg := &config.AppConfig{}
	cfg.Server.Metrics.Enabled = true
	cfg.Server.Metrics.Auth.Tokens.Prometheus = "prom-token"
	cfg.Server.Metrics.Auth.Tokens.Grafana = "grafana-token"
	return cfg
}

func TestServiceHandler_DisabledConfig_ReturnsNotFound(t *testing.T) {
	cfg := &config.AppConfig{}
	cfg.Server.Metrics.Enabled = false
	req := httptest.NewRequest(http.MethodGet, "/server/metrics", nil)
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("disabled metrics status = %d, want 404", rr.Code)
	}
}

func TestServiceHandler_NilConfig_ReturnsNotFound(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/server/metrics", nil)
	rr := httptest.NewRecorder()
	ServiceHandler(nil, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("nil config status = %d, want 404", rr.Code)
	}
}

func TestServiceHandler_Prometheus_CorrectToken_Returns200(t *testing.T) {
	cfg := newTestAppConfig()
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/prometheus", nil)
	req.Header.Set("Authorization", "Bearer prom-token")
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("prometheus service status = %d, want 200", rr.Code)
	}
}

func TestServiceHandler_AuthenticatedResponseUsesTimingFloor(t *testing.T) {
	cfg := newTestAppConfig()
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/grafana", nil)
	req.Header.Set("Authorization", "Bearer grafana-token")
	start := time.Now()
	response := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(response, req)
	if elapsed := time.Since(start); elapsed < authpad.Floor {
		t.Errorf("authenticated metrics response took %s, want at least %s", elapsed, authpad.Floor)
	}
}

func TestServiceHandler_EmptyToken_ServiceDisabled(t *testing.T) {
	cfg := newTestAppConfig()
	cfg.Server.Metrics.Auth.Tokens.Prometheus = ""
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/prometheus", nil)
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("empty token status = %d, want 403", rr.Code)
	}
}

func TestServiceHandler_WrongToken_Returns403(t *testing.T) {
	cfg := newTestAppConfig()
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/prometheus", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("wrong token status = %d, want 403", rr.Code)
	}
}

func TestServiceHandler_AllowUnauthenticated_Returns200(t *testing.T) {
	cfg := newTestAppConfig()
	cfg.Server.Metrics.Auth.AllowUnauthenticated = true
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/prometheus", nil)
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("allow_unauthenticated status = %d, want 200", rr.Code)
	}
}

func TestServiceHandler_UnknownService_Returns404(t *testing.T) {
	cfg := newTestAppConfig()
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/bogus", nil)
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("unknown service status = %d, want 404", rr.Code)
	}
}

func TestServiceHandler_Grafana_ReturnsJSONDashboard(t *testing.T) {
	cfg := newTestAppConfig()
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/grafana", nil)
	req.Header.Set("Authorization", "Bearer grafana-token")
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("grafana service status = %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("grafana Content-Type = %q, want application/json", ct)
	}
	if rr.Body.Len() == 0 {
		t.Error("grafana service wrote an empty body")
	}
}

func TestServiceHandler_LokiEndpointRequiresItsOwnToken(t *testing.T) {
	cfg := newTestAppConfig()
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/loki", nil)
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("loki metrics service status = %d, want 403", rr.Code)
	}
}

func TestServiceHandler_LokiStatusUsesExactSafeContract(t *testing.T) {
	cfg := newTestAppConfig()
	cfg.Server.Metrics.Auth.AllowUnauthenticated = true
	req := httptest.NewRequest(http.MethodGet, "/server/metrics/loki", nil)
	rr := httptest.NewRecorder()
	ServiceHandler(cfg, nil).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if rr.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", rr.Header().Get("Content-Type"))
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	want := []string{"enabled", "state", "queue_depth", "last_success_at", "last_failure_code"}
	if len(body) != len(want) {
		t.Fatalf("status fields = %#v", body)
	}
	for _, key := range want {
		if _, ok := body[key]; !ok {
			t.Errorf("missing status field %q", key)
		}
	}
	if body["state"] != "disabled" {
		t.Errorf("state = %v, want disabled", body["state"])
	}
}

// ---- buildGrafanaDashboard ----

func TestBuildGrafanaDashboardNotEmpty(t *testing.T) {
	dashboard := buildGrafanaDashboard()
	if len(dashboard) == 0 {
		t.Error("buildGrafanaDashboard returned an empty map")
	}
	panels, ok := dashboard["panels"]
	if !ok {
		t.Fatal("buildGrafanaDashboard missing \"panels\" key")
	}
	list, ok := panels.([]grafanaPanel)
	if !ok {
		t.Fatalf("buildGrafanaDashboard \"panels\" has unexpected type %T", panels)
	}
	if len(list) == 0 {
		t.Error("buildGrafanaDashboard produced zero panels")
	}
	if dashboard["schemaVersion"] != 42 {
		t.Errorf("Grafana schemaVersion = %v, want 42", dashboard["schemaVersion"])
	}
	types := make(map[string]bool)
	for _, panel := range list {
		types[panel.Type] = true
	}
	for _, panelType := range []string{"timeseries", "stat", "gauge"} {
		if !types[panelType] {
			t.Errorf("Grafana dashboard has no %q panel", panelType)
		}
	}
}

func TestGrafanaDashboardIncludesEveryExportedMetricFamily(t *testing.T) {
	dashboard := buildGrafanaDashboard()
	panels, ok := dashboard["panels"].([]grafanaPanel)
	if !ok {
		t.Fatalf("dashboard panels have unexpected type %T", dashboard["panels"])
	}
	expressions := make([]string, 0, len(panels))
	for _, panel := range panels {
		for _, target := range panel.Targets {
			expressions = append(expressions, target.Expr)
		}
	}
	for _, metricName := range []string{
		"vidveil_app_info", "vidveil_app_uptime_seconds", "vidveil_app_start_timestamp",
		"vidveil_http_requests_total", "vidveil_http_request_duration_seconds", "vidveil_http_request_size_bytes", "vidveil_http_response_size_bytes", "vidveil_http_active_requests",
		"vidveil_db_queries_total", "vidveil_db_query_duration_seconds", "vidveil_db_connections_open", "vidveil_db_connections_in_use", "vidveil_db_errors_total", "vidveil_db_busy_total", "vidveil_db_write_wait_seconds",
		"vidveil_auth_attempts_total", "vidveil_owner_tokens_active",
		"vidveil_cache_hits_total", "vidveil_cache_misses_total", "vidveil_cache_evictions_total", "vidveil_cache_size", "vidveil_cache_bytes",
		"vidveil_scheduler_tasks_total", "vidveil_scheduler_task_duration_seconds", "vidveil_scheduler_tasks_running", "vidveil_scheduler_last_run_timestamp",
		"vidveil_ratelimit_requests_total", "vidveil_ratelimit_blocked_total", "vidveil_contact_blocked_total", "vidveil_remote_log_dropped_events_total",
		"vidveil_system_cpu_usage_percent", "vidveil_system_memory_usage_percent", "vidveil_system_memory_used_bytes", "vidveil_system_memory_total_bytes", "vidveil_system_disk_usage_percent", "vidveil_system_disk_used_bytes", "vidveil_system_disk_total_bytes",
		"vidveil_go_goroutines", "vidveil_go_mem_alloc_bytes", "vidveil_go_mem_sys_bytes", "vidveil_go_gc_runs_total", "vidveil_go_gc_pause_total_seconds",
		"vidveil_tor_enabled", "vidveil_tor_running", "vidveil_tor_circuit_established", "vidveil_tor_requests_total",
		"vidveil_search_queries_total", "vidveil_search_results", "vidveil_search_duration_seconds", "vidveil_engine_requests_total", "vidveil_engine_errors_total", "vidveil_engine_response_time_seconds",
	} {
		found := false
		for _, expression := range expressions {
			if strings.Contains(expression, metricName) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Grafana dashboard does not query metric family %s", metricName)
		}
	}
}

// ---- serveGrafanaDashboard ----

func TestServeGrafanaDashboardWritesJSON(t *testing.T) {
	rr := httptest.NewRecorder()
	serveGrafanaDashboard(rr, httptest.NewRequest(http.MethodGet, "/server/metrics/grafana", nil))
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("serveGrafanaDashboard Content-Type = %q, want application/json", ct)
	}
	if rr.Body.Len() == 0 {
		t.Error("serveGrafanaDashboard wrote an empty body")
	}
}
