// SPDX-License-Identifier: MIT
// Coverage tests for errors.go, debug.go, and metrics.go in the handler package.
// All tests use same-package access (package handler) for unexported types.
package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/engine"
	"github.com/apimgr/vidveil/src/server/service/maintenance"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

// newChiCtx returns a context with a chi route parameter set.
func newChiCtx(key, value string) context.Context {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return context.WithValue(context.Background(), chi.RouteCtxKey, rctx)
}

// ── AppError ────────────────────────────────────────────────────────────────

func TestAppError_Error_ReturnsMessage(t *testing.T) {
	e := &AppError{Message: "something broke"}
	if got := e.Error(); got != "something broke" {
		t.Errorf("AppError.Error() = %q, want %q", got, "something broke")
	}
}

func TestNewAppError_Code(t *testing.T) {
	e := NewAppError(CodeNotFound, MsgNotFound)
	if e.Code != CodeNotFound {
		t.Errorf("NewAppError.Code = %q, want %q", e.Code, CodeNotFound)
	}
}

func TestNewAppError_Message(t *testing.T) {
	e := NewAppError(CodeBadRequest, MsgBadRequest)
	if e.Message != MsgBadRequest {
		t.Errorf("NewAppError.Message = %q, want %q", e.Message, MsgBadRequest)
	}
}

func TestNewAppError_HTTPStatus(t *testing.T) {
	e := NewAppError(CodeNotFound, MsgNotFound)
	if e.HTTPStatus != http.StatusNotFound {
		t.Errorf("NewAppError.HTTPStatus = %d, want %d", e.HTTPStatus, http.StatusNotFound)
	}
}

func TestAppError_WithInternal_SetsInternalError(t *testing.T) {
	inner := errors.New("db error")
	e := NewAppError(CodeServerError, MsgServerError).WithInternal(inner)
	if !errors.Is(e.Internal, inner) {
		t.Errorf("WithInternal: Internal = %v, want %v", e.Internal, inner)
	}
}

func TestAppError_WithInternal_ReturnsChain(t *testing.T) {
	e := NewAppError(CodeServerError, MsgServerError)
	if returned := e.WithInternal(errors.New("x")); returned != e {
		t.Error("WithInternal should return the same *AppError for chaining")
	}
}

func TestAppError_WithRequestID_SetsRequestID(t *testing.T) {
	e := NewAppError(CodeBadRequest, MsgBadRequest).WithRequestID("req-abc")
	if e.RequestID != "req-abc" {
		t.Errorf("WithRequestID: RequestID = %q, want %q", e.RequestID, "req-abc")
	}
}

func TestAppError_WithRequestID_ReturnsChain(t *testing.T) {
	e := NewAppError(CodeBadRequest, MsgBadRequest)
	if returned := e.WithRequestID("x"); returned != e {
		t.Error("WithRequestID should return the same *AppError for chaining")
	}
}

func TestSendError_StatusCode(t *testing.T) {
	e := NewAppError(CodeNotFound, MsgNotFound)
	rr := httptest.NewRecorder()
	SendError(rr, e.Code, e.Message)
	if rr.Code != http.StatusNotFound {
		t.Errorf("SendError status = %d, want %d", rr.Code, http.StatusNotFound)
	}
}

func TestSendError_WritesBody(t *testing.T) {
	e := NewAppError(CodeBadRequest, MsgBadRequest)
	rr := httptest.NewRecorder()
	SendError(rr, e.Code, e.Message)
	body := rr.Body.String()
	if body == "" {
		t.Error("SendError body should not be empty")
	}
}

// ── Pre-defined error variables ────────────────────────────────────────────

func TestPredefinedAppErrors_NonNil(t *testing.T) {
	for name, err := range map[string]*AppError{
		"ErrBadRequest":   ErrBadRequest,
		"ErrUnauthorized": ErrUnauthorized,
		"ErrForbidden":    ErrForbidden,
		"ErrNotFound":     ErrNotFound,
		"ErrConflict":     ErrConflict,
		"ErrRateLimited":  ErrRateLimited,
		"ErrServerError":  ErrServerError,
		"ErrMaintenance":  ErrMaintenance,
	} {
		if err == nil {
			t.Errorf("predefined error %s is nil", name)
		}
	}
}

// ── IsRetryable ─────────────────────────────────────────────────────────────

func TestIsRetryable_DeadlineExceeded_True(t *testing.T) {
	if !IsRetryable(context.DeadlineExceeded) {
		t.Error("IsRetryable(DeadlineExceeded) = false, want true")
	}
}

func TestIsRetryable_ContextCanceled_False(t *testing.T) {
	if IsRetryable(context.Canceled) {
		t.Error("IsRetryable(Canceled) = true, want false")
	}
}

func TestIsRetryable_ECONNREFUSED_True(t *testing.T) {
	if !IsRetryable(syscall.ECONNREFUSED) {
		t.Error("IsRetryable(ECONNREFUSED) = false, want true")
	}
}

func TestIsRetryable_ECONNRESET_True(t *testing.T) {
	if !IsRetryable(syscall.ECONNRESET) {
		t.Error("IsRetryable(ECONNRESET) = false, want true")
	}
}

func TestIsRetryable_ETIMEDOUT_True(t *testing.T) {
	if !IsRetryable(syscall.ETIMEDOUT) {
		t.Error("IsRetryable(ETIMEDOUT) = false, want true")
	}
}

func TestIsRetryable_AppError503_True(t *testing.T) {
	e := &AppError{HTTPStatus: 503}
	if !IsRetryable(e) {
		t.Error("IsRetryable(503 AppError) = false, want true")
	}
}

func TestIsRetryable_AppError400_False(t *testing.T) {
	e := &AppError{HTTPStatus: 400}
	if IsRetryable(e) {
		t.Error("IsRetryable(400 AppError) = true, want false")
	}
}

func TestIsRetryable_GenericError_False(t *testing.T) {
	if IsRetryable(errors.New("some error")) {
		t.Error("IsRetryable(generic error) = true, want false")
	}
}

// ── WithRetry ───────────────────────────────────────────────────────────────

func TestWithRetry_SuccessOnFirstAttempt(t *testing.T) {
	calls := 0
	err := WithRetry(context.Background(), func() error {
		calls++
		return nil
	})
	if err != nil {
		t.Errorf("WithRetry: unexpected error %v", err)
	}
	if calls != 1 {
		t.Errorf("WithRetry: fn called %d times, want 1", calls)
	}
}

func TestWithRetry_NonRetryableErrorStopsImmediately(t *testing.T) {
	sentinel := errors.New("not retryable")
	calls := 0
	err := WithRetry(context.Background(), func() error {
		calls++
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Errorf("WithRetry: error = %v, want %v", err, sentinel)
	}
	if calls != 1 {
		t.Errorf("WithRetry: fn called %d times, want 1 for non-retryable", calls)
	}
}

func TestWithRetry_CancelledContextStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := WithRetry(ctx, func() error {
		return context.DeadlineExceeded
	})
	// Cancelled context returns ctx.Err() before waiting
	if !errors.Is(err, context.Canceled) {
		t.Errorf("WithRetry(cancelled ctx) = %v, want context.Canceled", err)
	}
}

// ── logError ────────────────────────────────────────────────────────────────

func TestLogError_5xxLogsError(t *testing.T) {
	e := &AppError{Code: CodeServerError, HTTPStatus: 500, Message: "internal error"}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	// Must not panic; we only verify it doesn't crash
	logError(context.Background(), e, logger)
}

func TestLogError_4xxLogsWarn(t *testing.T) {
	e := &AppError{Code: CodeBadRequest, HTTPStatus: 400, Message: "bad request"}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	logError(context.Background(), e, logger)
}

func TestLogError_WithRequestIDAndInternal(t *testing.T) {
	e := &AppError{
		Code:       CodeServerError,
		HTTPStatus: 500,
		Message:    "boom",
		RequestID:  "req-xyz",
		Internal:   errors.New("internal db error"),
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	logError(context.Background(), e, logger)
}

// ── debug.go ────────────────────────────────────────────────────────────────

func TestDebugVars_Returns200(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/debug/vars", nil)
	rr := httptest.NewRecorder()
	DebugVars(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("DebugVars status = %d, want %d", rr.Code, http.StatusOK)
	}
}

func TestDebugPprof_Returns200(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
	rr := httptest.NewRecorder()
	DebugPprof(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("DebugPprof status = %d, want %d", rr.Code, http.StatusOK)
	}
}

func TestDebugPprofCmdline_Returns200(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/cmdline", nil)
	rr := httptest.NewRecorder()
	DebugPprofCmdline(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("DebugPprofCmdline status = %d, want %d", rr.Code, http.StatusOK)
	}
}

func TestDebugPprofSymbol_Returns200(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/symbol", nil)
	rr := httptest.NewRecorder()
	DebugPprofSymbol(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("DebugPprofSymbol status = %d, want %d", rr.Code, http.StatusOK)
	}
}

func TestDebugPprofProfile_ContextCancelled_ReturnsFast(t *testing.T) {
	// Cancel the context immediately so pprof.Profile's sleep returns instantly.
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/profile?seconds=1", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	debugPprofProfile(rr, req)
	// Accept any status — we only care that it doesn't block.
}

func TestDebugPprofTrace_ContextCancelled_ReturnsFast(t *testing.T) {
	// Cancel the context immediately so pprof.Trace's sleep returns instantly.
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/trace?seconds=1", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	debugPprofTrace(rr, req)
	// Accept any status — we only care that it doesn't block.
}

func TestDebugPprofHandler_Goroutine_Returns200(t *testing.T) {
	// DebugPprofHandler uses chi.URLParam to get the handler name; without a
	// chi router context the name resolves to "goroutine" which is a known
	// pprof handler and returns 200.
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/goroutine", nil)
	// Inject chi context with the "name" URL parameter.
	rctx := newChiCtx("name", "goroutine")
	req = req.WithContext(rctx)
	rr := httptest.NewRecorder()
	DebugPprofHandler(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("DebugPprofHandler(goroutine) status = %d, want 200", rr.Code)
	}
}

// ── metrics.go: slidingWindowCounter ────────────────────────────────────────

func TestSlidingWindowCounter_NewIsZero(t *testing.T) {
	c := newSlidingWindowCounter()
	if c == nil {
		t.Fatal("newSlidingWindowCounter() returned nil")
	}
	if c.count() != 0 {
		t.Errorf("new counter count = %d, want 0", c.count())
	}
}

func TestSlidingWindowCounter_IncrementAndCount(t *testing.T) {
	c := newSlidingWindowCounter()
	c.increment()
	if c.count() != 1 {
		t.Errorf("count after 1 increment = %d, want 1", c.count())
	}
}

func TestSlidingWindowCounter_MultipleIncrements(t *testing.T) {
	c := newSlidingWindowCounter()
	for i := 0; i < 5; i++ {
		c.increment()
	}
	if c.count() != 5 {
		t.Errorf("count after 5 increments = %d, want 5", c.count())
	}
}

// ── ServerMetrics ────────────────────────────────────────────────────────────

func TestNewMetrics_NonNil(t *testing.T) {
	cfg := config.DefaultAppConfig()
	m := NewMetrics(cfg, nil)
	if m == nil {
		t.Fatal("NewMetrics() returned nil")
	}
}

func TestServerMetrics_IncrementRequests(t *testing.T) {
	m := NewMetrics(config.DefaultAppConfig(), nil)
	m.IncrementRequests()
	if m.GetRequestsTotal() != 1 {
		t.Errorf("GetRequestsTotal after 1 increment = %d, want 1", m.GetRequestsTotal())
	}
}

func TestServerMetricsRestoresAndFlushesRequestStats(t *testing.T) {
	manager, err := database.NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close schema manager: %v", err)
		}
	})
	if err := manager.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	metrics := NewMetrics(config.DefaultAppConfig(), nil)
	if err := metrics.SetPersistence(manager.GetAppDatabase()); err != nil {
		t.Fatal(err)
	}
	metrics.IncrementRequests()
	metrics.IncrementRequests()
	if err := metrics.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := NewMetrics(config.DefaultAppConfig(), nil)
	if err := restarted.SetPersistence(manager.GetAppDatabase()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := restarted.Close(); err != nil {
			t.Errorf("close restarted metrics: %v", err)
		}
	})
	if got := restarted.GetRequestsTotal(); got != 2 {
		t.Fatalf("restored requests_total = %d, want 2", got)
	}
	if got := restarted.GetRequests24h(); got != 2 {
		t.Fatalf("restored requests_24h = %d, want 2", got)
	}
}

func TestServerMetrics_IncrementSearches(t *testing.T) {
	m := NewMetrics(config.DefaultAppConfig(), nil)
	m.IncrementSearches()
	if m.GetSearchesTotal() != 1 {
		t.Errorf("GetSearchesTotal after 1 increment = %d, want 1", m.GetSearchesTotal())
	}
}

func TestServerMetrics_IncrementSearchErrors(t *testing.T) {
	m := NewMetrics(config.DefaultAppConfig(), nil)
	m.IncrementSearchErrors()
	if m.GetSearchErrors() != 1 {
		t.Errorf("GetSearchErrors after 1 increment = %d, want 1", m.GetSearchErrors())
	}
}

func TestServerMetrics_IncrementAPIRequests(t *testing.T) {
	m := NewMetrics(config.DefaultAppConfig(), nil)
	m.IncrementAPIRequests()
	if m.GetAPIRequestsTotal() != 1 {
		t.Errorf("GetAPIRequestsTotal after 1 increment = %d, want 1", m.GetAPIRequestsTotal())
	}
}

func TestServerMetrics_GetRequests24h_InitiallyZero(t *testing.T) {
	m := NewMetrics(config.DefaultAppConfig(), nil)
	if m.GetRequests24h() != 0 {
		t.Errorf("GetRequests24h initially = %d, want 0", m.GetRequests24h())
	}
}

func TestServerMetrics_GetSearches24h_AfterIncrement(t *testing.T) {
	m := NewMetrics(config.DefaultAppConfig(), nil)
	m.IncrementSearches()
	if m.GetSearches24h() != 1 {
		t.Errorf("GetSearches24h after 1 increment = %d, want 1", m.GetSearches24h())
	}
}

func TestServerMetrics_StartTimeRecent(t *testing.T) {
	before := time.Now()
	m := NewMetrics(config.DefaultAppConfig(), nil)
	after := time.Now()
	if m.startTime.Before(before) || m.startTime.After(after) {
		t.Errorf("startTime = %v, want between %v and %v", m.startTime, before, after)
	}
}

// NewMetrics with real engine manager (nil is acceptable per the engine package)
func TestNewMetrics_WithNilEngine(t *testing.T) {
	var mgr *engine.EngineManager
	m := NewMetrics(config.DefaultAppConfig(), mgr)
	if m == nil {
		t.Fatal("NewMetrics(cfg, nil engine) returned nil")
	}
}

// ── ServerMetrics nil-counter fallback paths (GetRequests24h / GetSearches24h) ─

func TestServerMetrics_GetRequests24h_NilCounter_ReturnsZero(t *testing.T) {
	// Create struct directly so requests24h == nil → returns 0 via line 176
	m := &ServerMetrics{}
	if got := m.GetRequests24h(); got != 0 {
		t.Errorf("GetRequests24h(nil counter) = %d, want 0", got)
	}
}

func TestServerMetrics_GetSearches24h_NilCounter_ReturnsZero(t *testing.T) {
	m := &ServerMetrics{}
	if got := m.GetSearches24h(); got != 0 {
		t.Errorf("GetSearches24h(nil counter) = %d, want 0", got)
	}
}

// ── WriteJSON — marshal error fallback path ───────────────────────────────────

func TestWriteJSON_MarshalError_WritesErrorBody(t *testing.T) {
	rr := httptest.NewRecorder()
	// Channels are not JSON-serializable → MarshalIndent returns an error
	WriteJSON(rr, http.StatusOK, make(chan int))
	body := rr.Body.String()
	if body == "" {
		t.Error("WriteJSON(chan): expected non-empty error body")
	}
}

// ── RenderErrorPage — plain text fallback (template FS empty in tests) ────────

func TestRenderErrorPage_EmptyFS_ServesPlainText(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/not-found", nil)

	h.RenderErrorPage(rr, req, http.StatusNotFound, "Not Found", "The page does not exist")

	if rr.Code == http.StatusOK {
		t.Error("RenderErrorPage: expected non-200 code with empty FS")
	}
}

// ── ServerMetrics IncrementRequests — nil counter path ────────────────────────

func TestServerMetrics_IncrementRequests_NilCounter_NoPanic(t *testing.T) {
	m := &ServerMetrics{}
	m.IncrementRequests()
	if m.GetRequestsTotal() != 1 {
		t.Errorf("IncrementRequests(nil 24h counter) = %d, want 1", m.GetRequestsTotal())
	}
}

func TestServerMetrics_IncrementSearches_NilCounter_NoPanic(t *testing.T) {
	m := &ServerMetrics{}
	m.IncrementSearches()
	if m.GetSearchesTotal() != 1 {
		t.Errorf("IncrementSearches(nil 24h counter) = %d, want 1", m.GetSearchesTotal())
	}
}

// ── MaintenanceModeMiddleware — active maintenance mode ───────────────────────

func TestMaintenanceModeMiddleware_MaintenanceFlagRejectsWrites(t *testing.T) {
	isolateMaintenanceDataDir(t)
	h := newRenderTestHandler()

	// Write maintenance flag to the expected location
	paths := config.GetAppPaths("", "")
	flagFile := paths.Data + "/maintenance.flag"
	if err := os.MkdirAll(paths.Data, 0755); err != nil {
		t.Skipf("cannot create data dir %s: %v", paths.Data, err)
	}
	if err := os.WriteFile(flagFile, []byte(""), 0644); err != nil {
		t.Skipf("cannot create maintenance flag: %v", err)
	}
	defer func() { _ = os.Remove(flagFile) }()

	handler := h.MaintenanceModeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/search", nil)
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("MaintenanceModeMiddleware(active): status = %d, want 503", rr.Code)
	}
}

func TestMaintenanceModeMiddleware_AllowsCookieConsentPost(t *testing.T) {
	isolateMaintenanceDataDir(t)
	h := newRenderTestHandler()
	h.SetMaintenanceStatus(&maintenance.MaintenanceStatus{Reason: "database_connection"})

	called := false
	handler := h.MaintenanceModeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusSeeOther)
	}))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice=accept"))
	handler.ServeHTTP(recorder, request)

	if !called || recorder.Code != http.StatusSeeOther {
		t.Fatalf("consent request during database maintenance reached=%t status=%d, want reached=true status=%d", called, recorder.Code, http.StatusSeeOther)
	}
}

func TestMaintenanceModeMiddleware_AllowsReadOnlyRequests(t *testing.T) {
	isolateMaintenanceDataDir(t)
	h := newRenderTestHandler()
	paths := config.GetAppPaths("", "")
	if err := os.MkdirAll(paths.Data, 0755); err != nil {
		t.Skipf("cannot create data dir %s: %v", paths.Data, err)
	}
	flagFile := filepath.Join(paths.Data, "maintenance.flag")
	if err := os.WriteFile(flagFile, []byte(time.Now().UTC().Format(time.RFC3339)), 0600); err != nil {
		t.Skipf("cannot create maintenance flag: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Remove(flagFile); err != nil && !os.IsNotExist(err) {
			t.Errorf("remove maintenance flag: %v", err)
		}
	})
	middleware := h.MaintenanceModeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		recorder := httptest.NewRecorder()
		middleware.ServeHTTP(recorder, httptest.NewRequest(method, "/api/v1/search?q=test", nil))
		if recorder.Code != http.StatusOK {
			t.Errorf("%s read request status = %d, want 200", method, recorder.Code)
		}
	}
}

func TestMaintenanceModeMiddleware_OfflineCacheMissReturnsMaintenance(t *testing.T) {
	h := newRenderTestHandler()
	cacheDir := filepath.Join(t.TempDir(), "private-cache")
	if err := os.Mkdir(cacheDir, 0700); err != nil {
		t.Fatal("create private cache directory:", err)
	}
	manager, err := database.NewAppDatabase(database.DatabaseConfig{
		Driver: database.DriverLibSQL,
		URL:    "libsql://127.0.0.1:1",
		Cache: database.ReadCacheConfig{
			Path: filepath.Join(cacheDir, "cache.db"),
		},
	})
	if err != nil {
		t.Fatalf("create offline database manager: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	h.store = manager
	h.SetMaintenanceStatus(&maintenance.MaintenanceStatus{Reason: "database_connection"})

	handler := h.MaintenanceModeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var value string
		_ = h.store.QueryRowContext(r.Context(), "SELECT value FROM unsynced_table").Scan(&value)
		http.Error(w, "database unavailable", http.StatusInternalServerError)
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/search", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("offline unsynced cache read status = %d, want 503", recorder.Code)
	}
	var payload struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil || payload.OK || payload.Error != CodeMaintenance {
		t.Errorf("offline unsynced cache response = %q, want canonical MAINTENANCE envelope (decode error: %v)", recorder.Body.String(), err)
	}
}

func TestMaintenanceModeMiddleware_PWAAssetsPassThrough(t *testing.T) {
	isolateMaintenanceDataDir(t)
	h := newRenderTestHandler()
	paths := config.GetAppPaths("", "")
	flagFile := paths.Data + "/maintenance.flag"
	if err := os.MkdirAll(paths.Data, 0755); err != nil {
		t.Skipf("cannot create data dir %s: %v", paths.Data, err)
	}
	if err := os.WriteFile(flagFile, []byte(""), 0644); err != nil {
		t.Skipf("cannot create maintenance flag: %v", err)
	}
	defer func() { _ = os.Remove(flagFile) }()

	handler := h.MaintenanceModeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for _, path := range []string{"/sw.js", "/manifest.json"} {
		t.Run(path, func(t *testing.T) {
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
			if rr.Code != http.StatusOK {
				t.Errorf("MaintenanceModeMiddleware(%s): status = %d, want 200", path, rr.Code)
			}
		})
	}
}

// TestMaintenanceModeMiddleware_APIPath_ReturnsJSONEnvelope verifies that
// /api/** requests blocked by maintenance mode get the canonical
// {"ok":false,"error":"MAINTENANCE",...} JSON body and X-Maintenance-*
// headers per AI.md PART 5/6, not the hardcoded HTML page.
func TestMaintenanceModeMiddleware_APIPath_ReturnsJSONEnvelope(t *testing.T) {
	isolateMaintenanceDataDir(t)
	h := newRenderTestHandler()

	paths := config.GetAppPaths("", "")
	flagFile := paths.Data + "/maintenance.flag"
	if err := os.MkdirAll(paths.Data, 0755); err != nil {
		t.Skipf("cannot create data dir %s: %v", paths.Data, err)
	}
	if err := os.WriteFile(flagFile, []byte(""), 0644); err != nil {
		t.Skipf("cannot create maintenance flag: %v", err)
	}
	defer func() { _ = os.Remove(flagFile) }()

	handler := h.MaintenanceModeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/search", nil)
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("MaintenanceModeMiddleware(/api/v1/search): status = %d, want 503", rr.Code)
	}
	ct := rr.Header().Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Errorf("MaintenanceModeMiddleware(/api/v1/search): Content-Type = %q, want application/json", ct)
	}
	if rr.Header().Get("X-Maintenance-Mode") != "true" {
		t.Errorf("MaintenanceModeMiddleware(/api/v1/search): X-Maintenance-Mode = %q, want true", rr.Header().Get("X-Maintenance-Mode"))
	}
	if rr.Header().Get("X-Maintenance-Reason") == "" {
		t.Error("MaintenanceModeMiddleware(/api/v1/search): X-Maintenance-Reason header missing")
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Error("MaintenanceModeMiddleware(/api/v1/search): Retry-After header missing")
	}
	body := rr.Body.String()
	var envelope map[string]interface{}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		t.Fatalf("MaintenanceModeMiddleware(/api/v1/search): invalid JSON body %q: %v", body, err)
	}
	if ok, _ := envelope["ok"].(bool); ok || envelope["error"] != "MAINTENANCE" {
		t.Errorf("MaintenanceModeMiddleware(/api/v1/search): body = %q, want canonical MAINTENANCE envelope", body)
	}
}

// TestMaintenanceModeMiddleware_BrowserPath_ReturnsHTML verifies a plain
// browser request blocked by maintenance mode still gets the HTML page, not
// the JSON envelope.
func TestMaintenanceModeMiddleware_BrowserPath_ReturnsHTML(t *testing.T) {
	isolateMaintenanceDataDir(t)
	h := newRenderTestHandler()

	paths := config.GetAppPaths("", "")
	flagFile := paths.Data + "/maintenance.flag"
	if err := os.MkdirAll(paths.Data, 0755); err != nil {
		t.Skipf("cannot create data dir %s: %v", paths.Data, err)
	}
	if err := os.WriteFile(flagFile, []byte(""), 0644); err != nil {
		t.Skipf("cannot create maintenance flag: %v", err)
	}
	defer func() { _ = os.Remove(flagFile) }()

	handler := h.MaintenanceModeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/search", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Gecko/20100101 Firefox/128.0")
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("MaintenanceModeMiddleware(/search, browser): status = %d, want 503", rr.Code)
	}
	ct := rr.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/html") {
		t.Errorf("MaintenanceModeMiddleware(/search, browser): Content-Type = %q, want text/html", ct)
	}
	if !strings.Contains(rr.Body.String(), i18n.Translate("en", "healthz.status_maintenance")) {
		t.Error("MaintenanceModeMiddleware(/search, browser): body missing HTML maintenance page")
	}
}

func TestMaintenanceModeMiddleware_HealthzPath_PassesThrough(t *testing.T) {
	isolateMaintenanceDataDir(t)
	h := newRenderTestHandler()

	called := false
	handler := h.MaintenanceModeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	handler.ServeHTTP(rr, req)

	if !called {
		t.Error("MaintenanceModeMiddleware(/healthz): expected next handler to be called")
	}
}

// ── SecurityTxt — branches ────────────────────────────────────────────────────

func TestSecurityTxt_ContactWithMailto_SkipsPrefix(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.Contact.Security.Email = "mailto:security@example.com"
	cfg.Web.Security.Expires = "2026-01-01T00:00:00Z"
	h := NewSearchHandler(cfg, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/security.txt", nil)
	h.SecurityTxt(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("SecurityTxt: status = %d, want 200", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "mailto:security@example.com") {
		t.Error("SecurityTxt: expected existing mailto prefix preserved")
	}
}

func TestSecurityTxt_ContactWithoutMailto_AddsPrefix(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.Contact.Security.Email = "security@example.com"
	cfg.Web.Security.Expires = ""
	h := NewSearchHandler(cfg, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/security.txt", nil)
	h.SecurityTxt(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("SecurityTxt: status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "mailto:security@example.com") {
		t.Errorf("SecurityTxt: expected mailto prefix added, got %q", body)
	}
}

// ── SearchPage with metrics ───────────────────────────────────────────────────

func TestSearchPage_WithMetrics_IncrementsCounter(t *testing.T) {
	// Use DefaultAppConfig to ensure ResultsPerPage != 0 (avoids divide-by-zero in Search)
	cfg := config.DefaultAppConfig()
	mgr := engine.NewEngineManager(cfg)
	h := NewSearchHandler(cfg, mgr)
	h.metrics = NewMetrics(cfg, mgr)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	req.Header.Set("Accept", "application/json")
	h.SearchPage(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("SearchPage with metrics: status = %d, want 200", rr.Code)
	}
	if h.metrics.GetSearchesTotal() == 0 {
		t.Error("SearchPage with metrics: IncrementSearches not called")
	}
}

// ── SecurityTxt — empty contact path (line 1478-1479) ────────────────────────

func TestSecurityTxt_EmptySecurityContactDoesNotInventAddress(t *testing.T) {
	t.Setenv("DOMAIN", "vidveil.example.com")
	cfg := createTestConfig()
	cfg.Server.Contact.Security.Email = ""
	cfg.Server.Contact.Admin.Email = ""
	cfg.Server.FQDN = "vidveil.example.com"
	h := NewSearchHandler(cfg, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/security.txt", nil)
	h.SecurityTxt(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("SecurityTxt(empty contact): status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	if strings.Contains(body, "security@vidveil.example.com") {
		t.Errorf("SecurityTxt(empty security contact): invented an address: %q", body)
	}
}

// ── HumansTxt — empty app name path (line 1503-1504) ─────────────────────────

func TestHumansTxt_EmptyTitle_UsesVidveilDefault(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.Branding.Title = ""
	cfg.Server.Port = "443"
	h := NewSearchHandler(cfg, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/humans.txt", nil)
	h.HumansTxt(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("HumansTxt(empty title): status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "Vidveil") {
		t.Errorf("HumansTxt(empty title): expected 'Vidveil' in body, got %q", body)
	}
}

// ── LlmsTxt — AI-agent discovery file per AI.md PART 14 ──────────────────────

func TestLlmsTxt_ServesDiscoveryFile(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.Branding.Title = ""
	cfg.Server.Branding.Description = ""
	cfg.Server.FQDN = "vidveil.example.com"
	h := NewSearchHandler(cfg, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/llms.txt", nil)
	h.LlmsTxt(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("LlmsTxt: status = %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("LlmsTxt: Content-Type = %q, want text/plain", ct)
	}
	body := rr.Body.String()
	// Defaults applied when branding is empty.
	if !strings.Contains(body, "# Vidveil") {
		t.Errorf("LlmsTxt: expected default name heading, got %q", body)
	}
	// Public API section and endpoints must be advertised.
	for _, want := range []string{"## API", "## Endpoints", "/api/v1/search", "## Contact"} {
		if !strings.Contains(body, want) {
			t.Errorf("LlmsTxt: body missing %q", want)
		}
	}
	// The internal-only metrics endpoint must never be advertised (PART 14).
	if strings.Contains(body, "/metrics") {
		t.Errorf("LlmsTxt: must not advertise /metrics, got %q", body)
	}
}

func TestLlmsTxt_UsesConfiguredReadRateLimit(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.RateLimit.Read.Requests = 60
	cfg.Server.RateLimit.Read.Window = 60
	h := NewSearchHandler(cfg, nil)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/.well-known/llms.txt", nil)
	h.LlmsTxt(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("LlmsTxt: status = %d, want 200", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "Rate limit:") {
		t.Errorf("LlmsTxt(rate limit enabled): expected rate-limit line, got %q", rr.Body.String())
	}
}

func TestLlmsTxt_ConfigurableSectionsAndMCP(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.Contact.General.Email = "api@example.test"
	cfg.Server.Contact.Security.Email = "security@example.test"
	cfg.Web.LLMS.CustomSections = []config.LLMSSection{{Title: "Integration", Content: "Use the API directly. <script>alert(1)</script>"}}
	h := NewSearchHandler(cfg, nil)
	rr := httptest.NewRecorder()
	h.LlmsTxt(rr, httptest.NewRequest(http.MethodGet, "/llms.txt", nil))
	body := rr.Body.String()
	for _, want := range []string{"MCP: ", "/mcp (Streamable HTTP; same Bearer token as the API)", "API issues: api@example.test", "Security: security@example.test", "## Integration", "&lt;script&gt;alert(1)&lt;/script&gt;", "Bearer token for protected endpoints"} {
		if !strings.Contains(body, want) {
			t.Errorf("llms output missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "<script>") {
		t.Errorf("llms output contains unescaped HTML: %s", body)
	}
	if strings.Contains(body, "Operator endpoints") || strings.Contains(body, "all listed endpoints are public") {
		t.Errorf("llms output includes stale or admin-only authentication claims: %s", body)
	}
}

func TestLlmsTxtAlwaysServed(t *testing.T) {
	cfg := createTestConfig()
	h := NewSearchHandler(cfg, nil)
	rr := httptest.NewRecorder()
	h.LlmsTxt(rr, httptest.NewRequest(http.MethodGet, "/llms.txt", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "# Test Vidveil") {
		t.Fatalf("llms status/body = %d/%q, want an always-served discovery document", rr.Code, rr.Body.String())
	}
}

func TestLlmsTxtIgnoresClearnetOverrideOnTor(t *testing.T) {
	cfg := createTestConfig()
	overrideDir := t.TempDir()
	onionAddress := "abcdefghijklmnopabcdefghijklmnopabcdefghijklmnopabcdefgh.onion"
	cfg.Server.Tor.OnionAddress = onionAddress
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(nil) })
	cfg.Runtime.DataDir = overrideDir
	wellKnownDir := filepath.Join(overrideDir, "web", ".well-known")
	if err := os.MkdirAll(wellKnownDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wellKnownDir, "llms.txt"), []byte("clearnet override"), 0600); err != nil {
		t.Fatal(err)
	}
	h := NewSearchHandler(cfg, nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://"+onionAddress+"/llms.txt", nil)
	h.LlmsTxt(rr, req)
	if strings.Contains(rr.Body.String(), "clearnet override") {
		t.Fatalf("Tor llms.txt used the clearnet override: %q", rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "# ") {
		t.Fatalf("Tor llms.txt did not serve generated content: %q", rr.Body.String())
	}
}
