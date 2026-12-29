// SPDX-License-Identifier: MIT
package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/health"
	"github.com/apimgr/vidveil/src/server/service/maintenance"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

// fakeScheduler is a minimal SchedulerHealth for exercising the healthz
// scheduler check without spinning up the real scheduler.
type fakeScheduler struct{ fresh bool }

func (f fakeScheduler) HeartbeatFresh() bool { return f.fresh }

func newHealthyHealthHandler(t *testing.T) *SearchHandler {
	t.Helper()
	h := NewSearchHandler(nil, nil)
	h.SetDataDir(t.TempDir())
	h.SetScheduler(fakeScheduler{fresh: true})
	return h
}

func assertHealthCheckSet(t *testing.T, checks map[string]string, overlay, overlayStatus string) {
	t.Helper()
	for _, key := range []string{"database", "cache", "disk", "scheduler"} {
		if checks[key] != "ok" {
			t.Errorf("health check %s = %q, want ok", key, checks[key])
		}
	}
	for key, status := range checks {
		want := "ok"
		if key == overlay {
			want = overlayStatus
		}
		if status != want {
			t.Errorf("health check %s = %q, want %q", key, status, want)
		}
	}
	if overlayStatus == "" {
		if _, ok := checks[overlay]; ok {
			t.Errorf("disabled health check %s = %q, want omitted", overlay, checks[overlay])
		}
	}
}

func TestHealthCheckLabelsUseLocalizedDynamicKinds(t *testing.T) {
	for _, locale := range i18n.GlobalTranslator().AvailableLocales() {
		for _, item := range []struct {
			key         string
			translation string
			id          string
		}{
			{key: "blocklist_ads", translation: "health.check_kind.blocklist", id: "ads"},
			{key: "data_countries", translation: "health.check_kind.data", id: "countries"},
		} {
			got := healthCheckLabel(locale, item.key)
			want := i18n.TranslateFormat(locale, item.translation, "id", item.id)
			if got != want || strings.Contains(got, "health.check.unknown") {
				t.Errorf("healthCheckLabel(%q, %q) = %q, want %q", locale, item.key, got, want)
			}
		}

		key := "health.degraded_reasons.config_migration_failed"
		if got := i18n.Translate(locale, key); got == key {
			t.Errorf("locale %q lacks %s", locale, key)
		}
	}
}

func TestHealthFeatureFieldsFollowCanonicalOrder(t *testing.T) {
	encoded, err := json.Marshal(FeaturesInfo{
		Tor:      TorInfo{},
		I2P:      I2PInfo{},
		GeoIP:    "active",
		Cache:    CacheInfo{},
		Database: &DatabaseFeatureInfo{Fallback: true},
	})
	if err != nil {
		t.Fatalf("marshal health features: %v", err)
	}
	value := string(encoded)
	positions := []int{
		strings.Index(value, `"tor"`),
		strings.Index(value, `"i2p"`),
		strings.Index(value, `"geoip"`),
		strings.Index(value, `"cache"`),
		strings.Index(value, `"database"`),
	}
	for index, position := range positions {
		if position < 0 || (index > 0 && position <= positions[index-1]) {
			t.Fatalf("health feature JSON order = %s, want tor, i2p, geoip, cache, database", value)
		}
	}
	i2pPosition := strings.Index(value, `"i2p"`)
	i2pEnd := strings.Index(value[i2pPosition:], `},`)
	i2p := value[i2pPosition : i2pPosition+i2pEnd+1]
	i2pFields := []string{`"enabled"`, `"running"`, `"state"`, `"status"`, `"hostname"`, `"provider"`}
	last := -1
	for _, field := range i2pFields {
		position := strings.Index(i2p, field)
		if position <= last {
			t.Fatalf("I2P feature JSON = %s, field %s is out of canonical order", i2p, field)
		}
		last = position
	}
}

func TestDatabaseFallbackIsOmittedWithoutRemoteMirror(t *testing.T) {
	h := newHealthyHealthHandler(t)
	if info := h.databaseFallbackInfo(); info != nil {
		t.Fatalf("local database fallback info = %+v, want omitted", info)
	}
	encoded, err := json.Marshal(FeaturesInfo{Tor: TorInfo{}, I2P: I2PInfo{}, GeoIP: "active", Cache: CacheInfo{}})
	if err != nil {
		t.Fatal("marshal local database features:", err)
	}
	if strings.Contains(string(encoded), `"database"`) {
		t.Fatalf("local health features unexpectedly include remote database fallback: %s", encoded)
	}
}

func TestHealthTextReportsDatabaseFallback(t *testing.T) {
	output := httptest.NewRecorder()
	writeFrontendHealthTextFeatures(output, frontendHealthTextData{
		locale: "en", databaseFallback: &DatabaseFeatureInfo{Fallback: true},
	})
	if !strings.Contains(output.Body.String(), "features.cache.fallback: false") || !strings.Contains(output.Body.String(), "features.database.fallback: true") {
		t.Fatalf("health text omits database fallback: %s", output.Body.String())
	}
	apiOutput := httptest.NewRecorder()
	writeAPIHealthSnapshotFeatures(apiOutput, HealthResponse{
		Features: FeaturesInfo{Database: &DatabaseFeatureInfo{Fallback: true}},
	})
	if !strings.Contains(apiOutput.Body.String(), "features.cache.fallback: false") || !strings.Contains(apiOutput.Body.String(), "features.database.fallback: true") {
		t.Fatalf("API health text omits database fallback: %s", apiOutput.Body.String())
	}
	liveOutput := httptest.NewRecorder()
	writeAPIHealthFeatures(liveOutput, apiHealthCheckTextData{
		handler: newHealthyHealthHandler(t), checks: map[string]string{},
	})
	if !strings.Contains(liveOutput.Body.String(), "features.cache.fallback: false") {
		t.Fatalf("live API health text omits cache fallback: %s", liveOutput.Body.String())
	}
}

func TestAPIHealthRuntimeTextIncludesDatabaseIdentityInCanonicalOrder(t *testing.T) {
	output := httptest.NewRecorder()
	writeAPIHealthSnapshotRuntime(output, HealthResponse{
		Version: "1.2.3", GoVersion: "go1.24.0", Build: BuildInfo{Commit: "abc1234", Date: "2026-12-24T12:00:00Z"},
		Uptime: "2h 16m", Mode: "production", DBType: "sqlite", DBLocality: "local", Timestamp: "2026-12-24T12:00:00Z",
	}, nil)
	body := output.Body.String()
	want := []string{
		"version: 1.2.3", "go_version: go1.24.0", "build.commit: abc1234", "build.date: 2026-12-24T12:00:00Z",
		"uptime: 2h 16m", "mode: production", "db_type: sqlite", "db_locality: local", "timestamp: 2026-12-24T12:00:00Z",
	}
	previous := -1
	for _, field := range want {
		position := strings.Index(body, field+"\n")
		if position < 0 || position <= previous {
			t.Fatalf("API health runtime text %q is missing or out of order in %q", field, body)
		}
		previous = position
	}
}

func TestFormatHealthUptimeUsesCompactUnits(t *testing.T) {
	tests := []struct {
		name string
		age  time.Duration
		want string
	}{
		{name: "seconds", age: 45 * time.Second, want: "45s"},
		{name: "minutes", age: 24*time.Minute + 59*time.Second, want: "24m"},
		{name: "hours", age: 2*time.Hour + 16*time.Minute + 59*time.Second, want: "2h 16m"},
		{name: "days", age: 25*time.Hour + 4*time.Minute + 59*time.Second, want: "1d 1h 4m"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := formatHealthUptime(test.age); got != test.want {
				t.Errorf("formatHealthUptime(%s) = %q, want %q", test.age, got, test.want)
			}
		})
	}
}

func TestHealthRoutesShareCachedSnapshotBytes(t *testing.T) {
	originalStart := serverStartTime
	fixedNow := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	serverStartTime = fixedNow.Add(-2*time.Hour - 16*time.Minute - 59*time.Second)
	t.Cleanup(func() { serverStartTime = originalStart })

	h := newHealthyHealthHandler(t)
	h.SetHealthRegistry(health.NewRegistry())
	h.refreshHealthSnapshotAt(fixedNow)

	frontend := httptest.NewRecorder()
	frontendRequest := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	frontendRequest.Header.Set("Accept", "application/json")
	h.HealthCheck(frontend, frontendRequest)
	api := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	apiRequest.Header.Set("Accept", "application/json")
	h.APIHealthCheck(api, apiRequest)

	if frontend.Code != api.Code || frontend.Body.String() != api.Body.String() {
		t.Fatalf("health route snapshots differ: frontend=(%d) %s api=(%d) %s", frontend.Code, frontend.Body.String(), api.Code, api.Body.String())
	}
	var response HealthResponse
	if err := json.Unmarshal(frontend.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode shared health snapshot: %v", err)
	}
	if response.Timestamp != "2026-12-03T12:00:00Z" || response.Uptime != "2h 16m" {
		t.Fatalf("snapshot timestamp/uptime = %q/%q, want 2026-12-03T12:00:00Z/2h 16m", response.Timestamp, response.Uptime)
	}
}

func TestHealthReportsCredentialDegradationInEveryFormat(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.appConfig.Server.Token = "malformed-token"
	h.appConfig.SecretsUnreadable = true
	h.appConfig.ConfigConflict = true
	h.refreshHealthSnapshotAt(time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC))

	jsonResponse := httptest.NewRecorder()
	jsonRequest := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	jsonRequest.Header.Set("Accept", "application/json")
	h.HealthCheck(jsonResponse, jsonRequest)
	var body HealthResponse
	if err := json.Unmarshal(jsonResponse.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	want := []string{"server_token_invalid", "secrets_unreadable", "config_conflict"}
	if body.Status != "degraded" || !reflect.DeepEqual(body.DegradedReasons, want) {
		t.Fatalf("JSON status/reasons = %q/%v, want degraded/%v", body.Status, body.DegradedReasons, want)
	}

	for _, test := range []struct {
		name   string
		accept string
		path   string
	}{
		{name: "frontend text", accept: "text/plain", path: "/server/healthz"},
		{name: "API text", accept: "text/plain", path: "/api/v1/server/healthz"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Accept", test.accept)
			if strings.HasPrefix(test.path, "/api/") {
				h.APIHealthCheck(response, request)
			} else {
				h.HealthCheck(response, request)
			}
			if !strings.Contains(response.Body.String(), "degraded_reasons: "+strings.Join(want, ", ")) {
				t.Errorf("text response missing degraded reasons %v: %s", want, response.Body.String())
			}
		})
	}

	setRealTemplatesFS(t)
	h.refreshHealthSnapshotAt(time.Now().UTC())
	htmlResponse := httptest.NewRecorder()
	h.HealthCheck(htmlResponse, httptest.NewRequest(http.MethodGet, "/server/healthz", nil))
	for _, label := range []string{"Degraded reasons", "Invalid operator token", "Secrets file unreadable", "Conflicting legacy configuration aliases"} {
		if !strings.Contains(htmlResponse.Body.String(), label) {
			t.Errorf("HTML response missing reason label %q", label)
		}
	}
}

func TestHealthReportsUnspecifiedMigrationDegradationWithoutReason(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.appConfig.ConfigMigrationDegraded = true
	h.refreshHealthSnapshotAt(time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC))
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	h.HealthCheck(response, request)
	var body HealthResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "degraded" || len(body.DegradedReasons) != 0 {
		t.Fatalf("health status/reasons = %q/%v, want degraded with no invented reason", body.Status, body.DegradedReasons)
	}
}

func TestHealthSnapshotKeepsActiveConnectionsStableUntilRefresh(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.SetMetrics(NewMetrics(nil, nil))
	h.SetHealthRegistry(health.NewRegistry())
	refreshedAt := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	h.refreshHealthSnapshotAt(refreshedAt)

	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	first := httptest.NewRecorder()
	h.HealthCheck(first, request)
	h.metrics.IncrementActiveConnections()
	second := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	apiRequest.Header.Set("Accept", "application/json")
	h.APIHealthCheck(second, apiRequest)

	if !strings.Contains(first.Body.String(), `"active_connections": 0`) || first.Body.String() != second.Body.String() {
		t.Fatalf("health endpoints must return one shared snapshot before refresh: first=%s second=%s", first.Body.String(), second.Body.String())
	}

	h.refreshHealthSnapshotAt(refreshedAt.Add(time.Minute))
	refreshed := httptest.NewRecorder()
	h.HealthCheck(refreshed, request)
	if !strings.Contains(refreshed.Body.String(), `"active_connections": 1`) {
		t.Fatalf("refreshed active connection sample = %s, want 1", refreshed.Body.String())
	}
}

func TestHealthSnapshotHidesOverlayHostnamesUntilHealthy(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.appConfig.Server.I2P.Expose = true
	h.SetI2PService(fakeI2PChecker{enabled: true, state: "starting", address: "private-startup-address.b32.i2p", err: errors.New("private diagnostic")})
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	h.HealthCheck(response, request)
	var body HealthResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if body.Features.I2P.Status != "starting" || body.Features.I2P.Hostname != "" {
		t.Fatalf("starting I2P health = status %q hostname %q; want starting and empty", body.Features.I2P.Status, body.Features.I2P.Hostname)
	}
	if strings.Contains(response.Body.String(), "private diagnostic") || strings.Contains(response.Body.String(), "private-startup-address") {
		t.Fatalf("health response disclosed private overlay detail: %s", response.Body.String())
	}
}

type failedHealthWhileRunningI2PChecker struct{ fakeI2PChecker }

func (failedHealthWhileRunningI2PChecker) IsRunning() bool { return true }

func (failedHealthWhileRunningI2PChecker) CheckHealth(context.Context) error {
	return errors.New("provider health check failed")
}

func TestHealthOverlayRunningMeansHealthyService(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.SetI2PService(failedHealthWhileRunningI2PChecker{fakeI2PChecker{
		enabled: true, state: "running", address: "private.b32.i2p",
	}})
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	h.HealthCheck(response, request)
	var body HealthResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if body.Features.I2P.Running || body.Features.I2P.Status != "unavailable" || body.Checks.I2P != "degraded" {
		t.Fatalf("I2P failed health state = running:%t status:%q check:%q; want false/unavailable/degraded", body.Features.I2P.Running, body.Features.I2P.Status, body.Checks.I2P)
	}
}

func TestHealthTorIgnoresStaleConnectedStatusWithoutRunningService(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.SetTorService(&testTorChecker{
		enabled: true,
		info:    map[string]interface{}{"status": "connected", "hostname": "private.onion"},
	})
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	h.HealthCheck(response, request)
	var body HealthResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if body.Features.Tor.Running || body.Features.Tor.Status != "unavailable" || body.Checks.Tor != "degraded" || body.Features.Tor.Hostname != "" {
		t.Fatalf("Tor stale status = running:%t status:%q check:%q hostname:%q; want false/unavailable/degraded/empty", body.Features.Tor.Running, body.Features.Tor.Status, body.Checks.Tor, body.Features.Tor.Hostname)
	}
}

type changingTorChecker struct {
	*testTorChecker
	runningCalls int
}

func (checker *changingTorChecker) IsRunning() bool {
	checker.runningCalls++
	return checker.runningCalls == 2
}

func TestHealthTorFieldsRemainConsistentDuringStateChange(t *testing.T) {
	h := newHealthyHealthHandler(t)
	checker := &changingTorChecker{testTorChecker: &testTorChecker{enabled: true}}
	h.SetTorService(checker)
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	h.HealthCheck(response, request)

	var body HealthResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if body.Features.Tor.Running || body.Features.Tor.Status != "unavailable" || body.Checks.Tor != "degraded" {
		t.Fatalf("Tor state transition produced running:%t status:%q check:%q; want false/unavailable/degraded", body.Features.Tor.Running, body.Features.Tor.Status, body.Checks.Tor)
	}
	if checker.runningCalls != 1 {
		t.Fatalf("health response sampled Tor running state %d times, want once", checker.runningCalls)
	}
}

type fakeI2PChecker struct {
	enabled bool
	address string
	status  string
	state   string
	err     error
}

func (f fakeI2PChecker) Enabled() bool   { return f.enabled }
func (f fakeI2PChecker) IsRunning() bool { return f.enabled && f.err == nil }
func (f fakeI2PChecker) State() string {
	if f.state != "" {
		return f.state
	}
	if !f.enabled {
		return "disabled"
	}
	if f.err != nil {
		return "error"
	}
	return "running"
}
func (f fakeI2PChecker) Status() string                    { return f.status }
func (f fakeI2PChecker) Address() string                   { return f.address }
func (f fakeI2PChecker) Provider() string                  { return "sam" }
func (f fakeI2PChecker) CheckHealth(context.Context) error { return f.err }

// checkDatabase reports "ok" when no DB is wired (nothing to probe).
func TestCheckDatabase_NilHandle_OK(t *testing.T) {
	h := &SearchHandler{}
	if got := h.checkDatabase(context.Background()); got != "ok" {
		t.Errorf("checkDatabase(nil) = %q, want ok", got)
	}
}

// checkCache reports only the core check values allowed by PART 13.
func TestCheckCache_ReportsFallbackAsError(t *testing.T) {
	h := &SearchHandler{}
	if got := h.checkCache(); got != "ok" {
		t.Errorf("checkCache(nil) = %q, want ok", got)
	}
	h2 := NewSearchHandler(nil, nil)
	if got := h2.checkCache(); got != "ok" {
		t.Errorf("checkCache(initialized) = %q, want ok", got)
	}
	h2.cacheDegraded = true
	h2.SetRateLimitCacheFallback(func() bool { return true })
	if got := h2.checkCache(); got != health.StatusError {
		t.Errorf("checkCache(external backend fallback) = %q, want error", got)
	}
}

func TestHealthCheckReportsCacheFallbackAsDegraded(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.cacheDegraded = true
	h.SetRateLimitCacheFallback(func() bool { return true })
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	h.HealthCheck(response, request)
	var body struct {
		Status   string `json:"status"`
		Features struct {
			Cache CacheInfo `json:"cache"`
		} `json:"features"`
		Checks ChecksInfo `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if body.Status != "degraded" || body.Checks.Cache != health.StatusError || !body.Features.Cache.Fallback {
		t.Fatalf("health fallback status=%q cache=%q fallback=%t", body.Status, body.Checks.Cache, body.Features.Cache.Fallback)
	}
}

// checkScheduler reports an unavailable scheduler and stale heartbeats.
func TestCheckScheduler_ReflectsHeartbeatFreshness(t *testing.T) {
	h := &SearchHandler{}
	if got := h.checkScheduler(); got != "error" {
		t.Errorf("checkScheduler(nil) = %q, want error", got)
	}
	h.sched = fakeScheduler{fresh: true}
	if got := h.checkScheduler(); got != "ok" {
		t.Errorf("checkScheduler(fresh) = %q, want ok", got)
	}
	h.sched = fakeScheduler{fresh: false}
	if got := h.checkScheduler(); got != "error" {
		t.Errorf("checkScheduler(stale) = %q, want error", got)
	}
}

// checkDisk reports "ok" for a normal data directory.
func TestCheckDisk_TempDir_OK(t *testing.T) {
	h := &SearchHandler{dataDir: t.TempDir()}
	if got := h.checkDisk(); got != "ok" {
		t.Errorf("checkDisk(tempdir) = %q, want ok", got)
	}
}

// A stopped scheduler must drive the overall healthz status to unhealthy (503),
// proving the checks are no longer hardcoded to "ok".
func TestHealthCheck_StoppedScheduler_Unhealthy(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.SetScheduler(fakeScheduler{fresh: false})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	h.HealthCheck(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("HealthCheck(stopped scheduler): status = %d, want 503", rr.Code)
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("HealthCheck: invalid JSON: %v", err)
	}
	if resp["status"] != "unhealthy" {
		t.Errorf("HealthCheck: status = %v, want unhealthy", resp["status"])
	}
	checks, _ := resp["checks"].(map[string]interface{})
	if checks["scheduler"] != "error" {
		t.Errorf("HealthCheck: checks.scheduler = %v, want error", checks["scheduler"])
	}
	if !strings.Contains(rr.Body.String(), `"scheduler"`) {
		t.Errorf("HealthCheck: missing scheduler check in body")
	}
}

func TestHealthEndpoints_ReportMaintenanceStatus(t *testing.T) {
	for _, route := range []struct {
		name    string
		handler func(*SearchHandler, http.ResponseWriter, *http.Request)
		path    string
	}{{"frontend", (*SearchHandler).HealthCheck, "/server/healthz"}, {"api", (*SearchHandler).APIHealthCheck, "/api/v1/server/healthz"}} {
		t.Run(route.name, func(t *testing.T) {
			h := NewSearchHandler(nil, nil)
			now := time.Now().UTC()
			next := now.Add(maintenance.MaintenanceRetryInterval)
			h.SetMaintenanceStatus(&maintenance.MaintenanceStatus{
				Reason: "database_connection", Message: "Database connection recovery is in progress.", Diagnostic: "connection refused at private-db:5432", Since: now,
				SelfHealing: maintenance.SelfHealingStatus{Enabled: true, Attempts: 2, LastAttempt: &now, NextAttempt: &next},
			})
			req := httptest.NewRequest(http.MethodGet, route.path, nil)
			req.Header.Set("Accept", "application/json")
			recorder := httptest.NewRecorder()
			route.handler(h, recorder, req)
			var response HealthResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if recorder.Code != http.StatusServiceUnavailable || response.Status != "maintenance" {
				t.Fatalf("status = %d/%q, want 503/maintenance", recorder.Code, response.Status)
			}
			if response.Maintenance == nil || response.Maintenance.Reason != "database_connection" || !response.Maintenance.SelfHealing.Enabled || response.Maintenance.SelfHealing.Attempts != 2 {
				t.Errorf("maintenance status = %#v", response.Maintenance)
			}
			if strings.Contains(recorder.Body.String(), "private-db") {
				t.Error("public health response leaked the operator diagnostic")
			}
		})
	}
}

func TestHealthJSONIncludesRegisteredStatsAfterCoreStats(t *testing.T) {
	h := newHealthyHealthHandler(t)
	metrics := NewMetrics(config.DefaultAppConfig(), nil)
	metrics.IncrementSearches()
	h.SetMetrics(metrics)
	registry := health.NewRegistry()
	if err := registry.RegisterStat("engines_healthy", func() uint64 { return 2 }); err != nil {
		t.Fatal(err)
	}
	h.SetHealthRegistry(registry)
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Header.Set("Accept", "application/json")
	recorder := httptest.NewRecorder()
	h.HealthCheck(recorder, req)
	body := recorder.Body.String()
	for _, key := range []string{`"requests_total"`, `"requests_24h"`, `"active_connections"`, `"engines_healthy"`, `"searches_total"`} {
		if !strings.Contains(body, key) {
			t.Errorf("health JSON missing registered/core stat %s", key)
		}
	}
	if strings.Index(body, `"engines_healthy"`) > strings.Index(body, `"searches_total"`) {
		t.Error("registered stats are not emitted in registration order")
	}
	if !strings.Contains(body, `"searches_total": 1`) || !strings.Contains(body, `"engines_healthy": 2`) {
		t.Errorf("health JSON stat values are missing: %s", body)
	}
}

func TestAPIHealthTextIncludesRegisteredStats(t *testing.T) {
	h := newHealthyHealthHandler(t)
	registry := health.NewRegistry()
	if err := registry.RegisterStat("engines_healthy", func() uint64 { return 2 }); err != nil {
		t.Fatal(err)
	}
	h.SetHealthRegistry(registry)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz.txt", nil)
	req.Header.Set("Accept", "text/plain")
	recorder := httptest.NewRecorder()
	h.APIHealthCheck(recorder, req)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "stats.engines_healthy: 2") {
		t.Fatalf("API health text = %d %q; want registered stat", recorder.Code, recorder.Body.String())
	}
}

func TestHealthCheck_EnabledI2PFailureIsDegraded(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.SetI2PService(fakeI2PChecker{enabled: true, err: errors.New("probe failed")})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	h.HealthCheck(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("HealthCheck(I2P failure): status = %d, want 200", rr.Code)
	}
	var response struct {
		Status   string       `json:"status"`
		Features FeaturesInfo `json:"features"`
		Checks   ChecksInfo   `json:"checks"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatalf("HealthCheck(I2P failure): invalid JSON: %v", err)
	}
	if response.Checks.I2P != "degraded" {
		t.Errorf("HealthCheck(I2P failure): checks.i2p = %q, want degraded", response.Checks.I2P)
	}
	if response.Status != "degraded" {
		t.Errorf("HealthCheck(I2P failure): status = %q, want degraded", response.Status)
	}
	if response.Features.I2P.Status != "unavailable" {
		t.Errorf("HealthCheck(I2P failure): features.i2p.status = %q, want unavailable", response.Features.I2P.Status)
	}
	if response.Features.I2P.State != "error" {
		t.Errorf("HealthCheck(I2P failure): features.i2p.state = %q, want error", response.Features.I2P.State)
	}
}

func TestHealthCheck_StartingI2PIsHealthy(t *testing.T) {
	h := newHealthyHealthHandler(t)
	h.SetI2PService(fakeI2PChecker{enabled: true, state: "starting", status: "starting", err: errors.New("not ready")})
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Accept", "application/json")
	h.HealthCheck(rr, req)
	var response struct {
		Status   string       `json:"status"`
		Features FeaturesInfo `json:"features"`
		Checks   ChecksInfo   `json:"checks"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatalf("HealthCheck(I2P starting): invalid JSON: %v", err)
	}
	if rr.Code != http.StatusOK || response.Status != "healthy" || response.Features.I2P.Status != "starting" || response.Checks.I2P != "ok" {
		t.Errorf("HealthCheck(I2P starting): code=%d status=%q feature=%q check=%q", rr.Code, response.Status, response.Features.I2P.Status, response.Checks.I2P)
	}
}

func TestHealthRoutes_DatasetChecksAreCachedOrderedAndAggregated(t *testing.T) {
	for _, test := range []struct {
		name         string
		critical     bool
		wantStatus   string
		wantHTTPCode int
	}{
		{name: "optional error degrades", wantStatus: "degraded", wantHTTPCode: http.StatusOK},
		{name: "critical error is unhealthy", critical: true, wantStatus: "unhealthy", wantHTTPCode: http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			registry := health.NewRegistry()
			if err := registry.Register("geoip_country", test.critical, func() string { return health.StatusError }); err != nil {
				t.Fatal(err)
			}
			registry.Refresh()
			for _, route := range []struct {
				name   string
				handle func(*SearchHandler, http.ResponseWriter, *http.Request)
			}{{"frontend", (*SearchHandler).HealthCheck}, {"api", (*SearchHandler).APIHealthCheck}} {
				t.Run(route.name, func(t *testing.T) {
					h := newHealthyHealthHandler(t)
					h.SetHealthRegistry(registry)
					req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
					req.Header.Set("Accept", "application/json")
					rr := httptest.NewRecorder()
					route.handle(h, rr, req)
					var response struct {
						Status string            `json:"status"`
						Checks map[string]string `json:"checks"`
					}
					if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
						t.Fatalf("invalid health JSON: %v", err)
					}
					if rr.Code != test.wantHTTPCode || response.Status != test.wantStatus || response.Checks["geoip_country"] != health.StatusError {
						t.Errorf("health = code:%d status:%q checks:%#v", rr.Code, response.Status, response.Checks)
					}
					body := rr.Body.String()
					checksIndex := strings.Index(body, `"checks":`)
					coreIndex := strings.Index(body, `"database": "ok"`)
					datasetIndex := strings.Index(body, `"geoip_country": "error"`)
					if checksIndex < 0 || coreIndex < checksIndex || datasetIndex < coreIndex {
						t.Errorf("health check order is wrong: %s", body)
					}
				})
			}
		})
	}
}

func TestHealthRoutes_TorLifecycleContract(t *testing.T) {
	tests := []struct {
		name     string
		running  bool
		starting bool
		enabled  bool
		status   string
		state    string
		check    string
	}{
		{name: "disabled", status: "disabled", state: "disabled"},
		{name: "starting", enabled: true, starting: true, status: "starting", state: "starting", check: "ok"},
		{name: "healthy", enabled: true, running: true, status: "healthy", state: "running", check: "ok"},
		{name: "unavailable", enabled: true, status: "unavailable", state: "error", check: "degraded"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, route := range []struct {
				name   string
				handle func(*SearchHandler, http.ResponseWriter, *http.Request)
			}{{"frontend", (*SearchHandler).HealthCheck}, {"api", (*SearchHandler).APIHealthCheck}} {
				t.Run(route.name, func(t *testing.T) {
					h := newHealthyHealthHandler(t)
					h.SetTorService(&testTorChecker{enabled: test.enabled, running: test.running, starting: test.starting})
					req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
					req.Header.Set("Accept", "application/json")
					rr := httptest.NewRecorder()
					route.handle(h, rr, req)
					var response struct {
						Status   string `json:"status"`
						Features struct {
							Tor TorInfo `json:"tor"`
						} `json:"features"`
						Checks map[string]string `json:"checks"`
					}
					if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
						t.Fatalf("invalid health JSON: %v", err)
					}
					wantStatus := "healthy"
					wantCode := http.StatusOK
					if test.status == "unavailable" {
						wantStatus = "degraded"
					}
					if rr.Code != wantCode || response.Status != wantStatus || response.Features.Tor.Enabled != test.enabled || response.Features.Tor.Running != test.running || response.Features.Tor.Status != test.status || response.Features.Tor.State != test.state || response.Checks["tor"] != test.check {
						t.Errorf("health contract = code:%d status:%s enabled:%t running:%t feature:%s state:%s check:%s", rr.Code, response.Status, response.Features.Tor.Enabled, response.Features.Tor.Running, response.Features.Tor.Status, response.Features.Tor.State, response.Checks["tor"])
					}
					assertHealthCheckSet(t, response.Checks, "tor", test.check)
				})
			}
		})
	}
}

func TestHealthRoutes_I2PLifecycleContract(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
		state   string
		status  string
		err     error
		check   string
	}{
		{name: "disabled", state: "disabled", status: "disabled"},
		{name: "starting", enabled: true, state: "starting", status: "starting", err: errors.New("not ready"), check: "ok"},
		{name: "healthy", enabled: true, state: "running", status: "healthy", check: "ok"},
		{name: "unavailable", enabled: true, state: "error", status: "unavailable", err: errors.New("provider failed"), check: "degraded"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			for _, route := range []struct {
				name   string
				handle func(*SearchHandler, http.ResponseWriter, *http.Request)
			}{{"frontend", (*SearchHandler).HealthCheck}, {"api", (*SearchHandler).APIHealthCheck}} {
				t.Run(route.name, func(t *testing.T) {
					h := newHealthyHealthHandler(t)
					h.appConfig.Server.I2P.Expose = true
					h.SetI2PService(fakeI2PChecker{enabled: test.enabled, state: test.state, status: test.status, address: "private.b32.i2p", err: test.err})
					req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
					req.Header.Set("Accept", "application/json")
					rr := httptest.NewRecorder()
					route.handle(h, rr, req)
					var response struct {
						Status   string `json:"status"`
						Features struct {
							I2P I2PInfo `json:"i2p"`
						} `json:"features"`
						Checks map[string]string `json:"checks"`
					}
					if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
						t.Fatalf("invalid health JSON: %v", err)
					}
					wantStatus := "healthy"
					if test.status == "unavailable" {
						wantStatus = "degraded"
					}
					wantRunning := test.status == "healthy"
					wantHostname := ""
					if wantRunning {
						wantHostname = "private.b32.i2p"
					}
					if rr.Code != http.StatusOK || response.Status != wantStatus || response.Features.I2P.Enabled != test.enabled || response.Features.I2P.Running != wantRunning || response.Features.I2P.Status != test.status || response.Features.I2P.State != test.state || response.Features.I2P.Hostname != wantHostname || response.Checks["i2p"] != test.check {
						t.Errorf("health contract = code:%d status:%s enabled:%t running:%t feature:%s state:%s check:%s", rr.Code, response.Status, response.Features.I2P.Enabled, response.Features.I2P.Running, response.Features.I2P.Status, response.Features.I2P.State, response.Checks["i2p"])
					}
					assertHealthCheckSet(t, response.Checks, "i2p", test.check)
				})
			}
		})
	}
}

func TestHealthCheckHTML_ShowsEnabledI2PAddressAndCopyControl(t *testing.T) {
	setRealTemplatesFS(t)
	h := newHealthyHealthHandler(t)
	h.appConfig.Server.I2P.Expose = true
	h.SetI2PService(fakeI2PChecker{enabled: true, status: "healthy", address: "example.b32.i2p"})
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()
	h.HealthCheck(rr, req)

	body := rr.Body.String()
	if rr.Code != http.StatusOK || !strings.Contains(body, "example.b32.i2p") || !strings.Contains(body, `data-copy="example.b32.i2p"`) {
		t.Fatalf("HealthCheck HTML I2P feature = %d %s", rr.Code, body)
	}
}

func TestHealthCheckHTMLHidesI2PAddressUnlessExposed(t *testing.T) {
	setRealTemplatesFS(t)
	h := newHealthyHealthHandler(t)
	h.SetI2PService(fakeI2PChecker{enabled: true, status: "healthy", address: "private.b32.i2p"})
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()
	h.HealthCheck(rr, req)
	if strings.Contains(rr.Body.String(), "private.b32.i2p") {
		t.Fatalf("health page published an unexposed I2P address: %s", rr.Body.String())
	}
}

func TestHealthCheckHTMLUsesFrontendStatusAndFeatureMarkup(t *testing.T) {
	setRealTemplatesFS(t)
	h := newHealthyHealthHandler(t)
	h.SetI2PService(fakeI2PChecker{enabled: true, status: "healthy"})
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()
	h.HealthCheck(rr, req)

	body := rr.Body.String()
	for _, expected := range []string{
		`class="status-banner status-ok"`,
		"✅",
		`class="page-lead">`,
		`</p>` + "\n                <p>",
		"Last checked:",
		`class="text-muted health-checked"`,
		"Server Statistics",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("health page is missing %q", expected)
		}
	}
	for _, unexpected := range []string{"Tor::", "I2P::", "GeoIP::", `data-copy=""`} {
		if strings.Contains(body, unexpected) {
			t.Errorf("health page contains invalid markup %q", unexpected)
		}
	}
}

func TestFrontendHealthTimestampUsesLocaleAndTorUTC(t *testing.T) {
	t.Setenv("TZ", "America/Los_Angeles")
	cfg := createTestConfig()
	cfg.Server.Tor.OnionAddress = "example.onion"
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(nil) })

	value := "2026-01-05T14:03:07Z"
	if got := frontendHealthTimestamp(value, httptest.NewRequest(http.MethodGet, "http://example.com/healthz", nil), "en"); got != "January 05, 2026 at 06:03:07 PST" {
		t.Fatalf("clearnet timestamp = %q, want localized server-zone value", got)
	}
	if got := frontendHealthTimestamp(value, httptest.NewRequest(http.MethodGet, "http://example.onion/healthz", nil), "en"); got != "January 05, 2026 at 14:03:07 UTC" {
		t.Fatalf("Tor timestamp = %q, want UTC", got)
	}
}

func TestHealthCheckHTMLUsesWarningStatusClassAndIcon(t *testing.T) {
	setRealTemplatesFS(t)
	h := newHealthyHealthHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	rr := httptest.NewRecorder()
	h.renderHealthzHTML(rr, req, "degraded", http.StatusOK, "development", "1m", "2026-01-05T14:03:07Z", map[string]string{
		"database":  "ok",
		"cache":     "ok",
		"disk":      "ok",
		"scheduler": "ok",
	}, nil)

	body := rr.Body.String()
	if !strings.Contains(body, `class="status-banner status-warning"`) || !strings.Contains(body, "⚠️") || strings.Contains(body, ">WARN<") {
		t.Fatalf("degraded health banner does not use frontend warning markup: %s", body)
	}
}
