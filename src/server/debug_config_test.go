// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/mode"
	"github.com/go-chi/chi/v5"
)

func TestDebugMiddlewareLogsSanitizedBodiesAndHeaders(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebug(true)
	t.Cleanup(func() { mode.SetDebug(previousDebug) })
	previousLogger := slog.Default()
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	appConfig := config.DefaultAppConfig()
	appConfig.Debug.LogBodies = true
	server := &Server{appConfig: appConfig}
	requestBody := `{"owner_token":"request-secret","email":"visitor@example.com"}`
	var received string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		received = string(body)
		w.Header().Set("Set-Cookie", "owner_token=response-cookie-secret")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"api_token":"response-secret"}`)
	})
	request := httptest.NewRequest(http.MethodPost, "http://example.test/submit", strings.NewReader(requestBody))
	request.Header.Set("Authorization", "Bearer request-header-secret")
	request.Header.Set("Cookie", "owner_token=request-cookie-secret")
	server.debugMiddleware(next).ServeHTTP(httptest.NewRecorder(), request)

	if received != requestBody {
		t.Fatalf("middleware changed request body: got %q, want %q", received, requestBody)
	}
	logged := output.String()
	for _, secret := range []string{
		"request-secret", "response-secret", "visitor@example.com",
		"request-header-secret", "request-cookie-secret", "response-cookie-secret",
	} {
		if strings.Contains(logged, secret) {
			t.Errorf("debug log contains sensitive value %q", secret)
		}
	}
	for _, field := range []string{"request_headers", "response_headers", "request_body", "response_body", "[REDACTED]"} {
		if !strings.Contains(logged, field) {
			t.Errorf("debug log is missing %q: %s", field, logged)
		}
	}
}

func TestDebugMiddlewareOmitsBodiesOverConfiguredLimit(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebug(true)
	t.Cleanup(func() { mode.SetDebug(previousDebug) })
	previousLogger := slog.Default()
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	appConfig := config.DefaultAppConfig()
	appConfig.Debug.LogBodies = true
	appConfig.Debug.MaxBodyLogSize = "10"
	server := &Server{appConfig: appConfig}
	requestBody := "owner_token=request-secret-value"
	var received string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		received = string(body)
		_, _ = io.WriteString(w, "response-secret-value")
	})
	request := httptest.NewRequest(http.MethodPost, "http://example.test/submit", strings.NewReader(requestBody))
	server.debugMiddleware(next).ServeHTTP(httptest.NewRecorder(), request)

	if received != requestBody {
		t.Fatalf("middleware changed oversized request body: got %q, want %q", received, requestBody)
	}
	logged := output.String()
	for _, secret := range []string{"request-secret-value", "response-secret-value"} {
		if strings.Contains(logged, secret) {
			t.Errorf("debug log contains oversized body value %q", secret)
		}
	}
	if !strings.Contains(logged, "[body omitted: exceeds configured limit]") {
		t.Errorf("debug log does not report omitted oversized bodies: %s", logged)
	}
}

func TestDebugRoutesHonorPprofAndRuntimeEndpointSettings(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebug(true)
	t.Cleanup(func() { mode.SetDebug(previousDebug) })

	appConfig := config.DefaultAppConfig()
	appConfig.Debug.Pprof = false
	appConfig.Debug.RuntimeEndpoints = false
	router := chi.NewRouter()
	server := &Server{appConfig: appConfig, router: router}
	server.registerDebugRoutes(router)

	for _, path := range []string{"/debug/pprof", "/debug/vars"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("disabled endpoint %s returned %d, want 404", path, recorder.Code)
		}
	}

	appConfig.Debug.Pprof = true
	appConfig.Debug.RuntimeEndpoints = true
	for _, path := range []string{"/debug/pprof", "/debug/vars"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("enabled unauthenticated endpoint %s returned %d, want 401", path, recorder.Code)
		}
	}
}

func TestDebugPprofIndexTrailingSlashRedirectsToCanonicalPath(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebug(true)
	t.Cleanup(func() { mode.SetDebug(previousDebug) })

	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil)
	recorder := httptest.NewRecorder()
	server.router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusMovedPermanently {
		t.Fatalf("GET /debug/pprof/ returned %d, want 301", recorder.Code)
	}
	if location := recorder.Header().Get("Location"); location != "/debug/pprof" {
		t.Fatalf("GET /debug/pprof/ redirected to %q, want /debug/pprof", location)
	}
}

func TestDebugQueryAndCacheLoggingCanBeDisabled(t *testing.T) {
	previousDebug := mode.IsDebugEnabled()
	mode.SetDebug(true)
	t.Cleanup(func() { mode.SetDebug(previousDebug) })
	previousLogger := slog.Default()
	var output bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	appConfig := config.DefaultAppConfig()
	appConfig.Debug.LogQueries = false
	appConfig.Debug.LogCache = false
	server := &Server{appConfig: appConfig}
	server.debugLogDB("SELECT ?", []any{"query-secret"}, 0, nil)
	server.debugLogCache("get", "api_token=cache-secret", true, 0)
	if output.Len() != 0 {
		t.Fatalf("disabled debug logs emitted output: %s", output.String())
	}

	appConfig.Debug.LogQueries = true
	appConfig.Debug.LogCache = true
	server.debugLogDB("SELECT ?", []any{"query-secret"}, 0, nil)
	server.debugLogCache("get", "api_token=cache-secret", true, 0)
	logged := output.String()
	if !strings.Contains(logged, "db query") || !strings.Contains(logged, "cache") {
		t.Fatalf("enabled debug logs were not emitted: %s", logged)
	}
	for _, secret := range []string{"query-secret", "cache-secret"} {
		if strings.Contains(logged, secret) {
			t.Errorf("debug logs contain sensitive value %q", secret)
		}
	}
}
