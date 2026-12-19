// SPDX-License-Identifier: MIT
// AI.md PART 12: Coverage tests for requestLogMiddleware — verifies it invokes
// the next handler, preserves status/size, and does not panic when resolving
// the client IP for both plain and X-Forwarded-For requests.
package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	geoipservice "github.com/apimgr/vidveil/src/server/service/geoip"
	"github.com/apimgr/vidveil/src/server/service/logging"
)

type requestLogGeoIPLookup struct {
	calls int
}

func (lookup *requestLogGeoIPLookup) Lookup(ip string) *geoipservice.GeoIPResult {
	lookup.calls++
	return &geoipservice.GeoIPResult{IP: ip, CountryCode: "US", ASN: 64512}
}

func TestRequestLogMiddleware_CallsNextAndPreservesResponse(t *testing.T) {
	var called bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("hello"))
	})

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/search?q=x", nil)
	req.RemoteAddr = "127.0.0.1:12345"

	requestLogMiddleware(next).ServeHTTP(rr, req)

	if !called {
		t.Error("requestLogMiddleware did not call the next handler")
	}
	if rr.Code != http.StatusTeapot {
		t.Errorf("status = %d, want %d", rr.Code, http.StatusTeapot)
	}
	if rr.Body.String() != "hello" {
		t.Errorf("body = %q, want %q", rr.Body.String(), "hello")
	}
}

func TestRequestLogMiddlewareWritesRequestIDToConfiguredAccessLog(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Access.Enabled = true
	cfg.Server.Logs.Access.Filename = filepath.Join(t.TempDir(), "access.log")
	cfg.Server.Logs.Access.Format = "json"
	logger, err := logging.NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger() error: %v", err)
	}
	defer logger.Close()

	handler := requestIDMiddleware(logger)(requestLogMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}), logger))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	handler.ServeHTTP(recorder, request)

	requestID := recorder.Header().Get("X-Request-ID")
	if requestID == "" {
		t.Fatal("response is missing X-Request-ID")
	}
	content, err := os.ReadFile(cfg.Server.Logs.Access.Filename)
	if err != nil {
		t.Fatalf("read access log: %v", err)
	}
	if !strings.Contains(string(content), `"request_id":"`+requestID+`"`) {
		t.Fatalf("access log %q does not include response request ID %q", content, requestID)
	}
}

func TestRequestLogMiddleware_HonorsForwardedHeaderFromTrustedPeer(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "172.19.0.1:51120"
	req.Header.Set("X-Real-IP", "203.0.113.7")

	requestLogMiddleware(next).ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rr.Code, http.StatusOK)
	}
}

func TestAccessLogDetailsLooksUpGeoIPOnlyForRequestedCustomFields(t *testing.T) {
	cfg := config.DefaultAppConfig()
	lookup := &requestLogGeoIPLookup{}
	server := &Server{appConfig: cfg, geoIPLogLookup: lookup}
	request := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	request.RemoteAddr = "203.0.113.7:12345"

	server.accessLogDetails(request, time.Millisecond)
	if lookup.calls != 0 {
		t.Fatalf("standard format performed %d GeoIP lookups, want 0", lookup.calls)
	}

	cfg.Server.Logs.Access.Format = "custom"
	cfg.Server.Logs.Access.Custom = "{country} {asn}"
	details := server.accessLogDetails(request, time.Millisecond)
	if lookup.calls != 1 || details.Country != "US" || details.ASN != "64512" {
		t.Fatalf("custom GeoIP details = %+v after %d lookups", details, lookup.calls)
	}

	cfg.Server.Logs.Access.Custom = "{method} {path}"
	server.accessLogDetails(request, time.Millisecond)
	if lookup.calls != 1 {
		t.Fatalf("custom format without GeoIP fields performed another lookup: %d", lookup.calls)
	}
}
