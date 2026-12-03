// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/mcp"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/ipblock"
	"github.com/apimgr/vidveil/src/server/service/logging"
)

func floodTestServer(t *testing.T, configure func(*config.AppConfig)) (*Server, *ipblock.Service) {
	t.Helper()
	s := newTestServerWithOptions(t, configure)
	schema, err := database.NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = schema.Close() })
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	svc, err := ipblock.NewIPBlockService(context.Background(), schema.GetAppDatabase(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.SetIPBlockService(svc)
	return s, svc
}

func floodRequest(ip, method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.RemoteAddr = ip + ":44321"
	return r
}

func TestRequestFloodDetectsConfiguredClassThreshold(t *testing.T) {
	s, _ := floodTestServer(t, func(cfg *config.AppConfig) {
		cfg.Server.Security.AbuseDetection.RequestFlood = config.RequestFloodConfig{Multiplier: 2, Window: "1h", BlockDuration: "1h"}
		cfg.Server.RateLimit.Read = config.RateLimitClassConfig{Requests: 2, Window: 3600}
		cfg.Server.RateLimit.GlobalBurst = 100
	})
	for i := 0; i < 4; i++ {
		if s.recordFloodRequest(floodRequest("198.51.100.1", http.MethodGet, "/api/v1/search")) {
			t.Fatalf("flood detected at count %d; threshold is strictly greater than 4", i+1)
		}
	}
	if !s.recordFloodRequest(floodRequest("198.51.100.1", http.MethodGet, "/api/v1/search")) {
		t.Fatal("flood was not detected after exceeding read threshold")
	}
}

func TestRequestFloodCountsRequestsAnswered429(t *testing.T) {
	s, _ := floodTestServer(t, func(cfg *config.AppConfig) {
		cfg.Server.Security.AbuseDetection.RequestFlood = config.RequestFloodConfig{Multiplier: 1, Window: "1h", BlockDuration: "1h"}
		cfg.Server.RateLimit.Read = config.RateLimitClassConfig{Requests: 2, Window: 3600}
		cfg.Server.RateLimit.GlobalBurst = 100
	})
	for i := 0; i < 3; i++ {
		w := httptest.NewRecorder()
		w.WriteHeader(http.StatusTooManyRequests)
		if got := s.recordFloodRequest(floodRequest("198.51.100.2", http.MethodGet, "/api/v1/search")); got != (i == 2) {
			t.Fatalf("recordFloodRequest request %d detected=%v, want %v", i+1, got, i == 2)
		}
	}
}

func TestRequestFloodDetectsGlobalThresholdAcrossClasses(t *testing.T) {
	s, _ := floodTestServer(t, func(cfg *config.AppConfig) {
		cfg.Server.Security.AbuseDetection.RequestFlood = config.RequestFloodConfig{Multiplier: 1, Window: "1h", BlockDuration: "1h"}
		cfg.Server.RateLimit.Read = config.RateLimitClassConfig{Requests: 20, Window: 3600}
		cfg.Server.RateLimit.Write = config.RateLimitClassConfig{Requests: 20, Window: 3600}
		cfg.Server.RateLimit.Health = config.RateLimitClassConfig{Requests: 20, Window: 3600}
		cfg.Server.RateLimit.GlobalBurst = 4
	})
	requests := []*http.Request{
		floodRequest("198.51.100.3", http.MethodGet, "/api/v1/search"),
		floodRequest("198.51.100.3", http.MethodPost, "/api/v1/search"),
		floodRequest("198.51.100.3", http.MethodGet, "/healthz"),
		floodRequest("198.51.100.3", http.MethodGet, "/api/v1/other"),
	}
	for _, r := range requests {
		if s.recordFloodRequest(r) {
			t.Fatal("global flood detected before exceeding threshold")
		}
	}
	if !s.recordFloodRequest(floodRequest("198.51.100.3", http.MethodGet, "/healthz")) {
		t.Fatal("global flood was not detected across endpoint classes")
	}
}

func TestAllowlistedRequestsAreNotFloodCounted(t *testing.T) {
	s, _ := floodTestServer(t, func(cfg *config.AppConfig) {
		cfg.Server.Security.AbuseDetection.RequestFlood = config.RequestFloodConfig{Multiplier: 1, Window: "1h", BlockDuration: "1h"}
		cfg.Server.RateLimit.Read = config.RateLimitClassConfig{Requests: 1, Window: 3600}
		cfg.Server.RateLimit.GlobalBurst = 1
	})
	r := floodRequest("198.51.100.4", http.MethodGet, "/api/v1/search")
	r = r.WithContext(context.WithValue(r.Context(), ctxKeyAllowlisted, true))
	for i := 0; i < 5; i++ {
		if s.recordFloodRequest(r) {
			t.Fatal("allowlisted request was counted")
		}
	}
	internal := floodRequest("198.51.100.4", http.MethodGet, "/api/v1/search")
	internal = internal.WithContext(mcp.WithInternalDispatch(internal.Context()))
	for i := 0; i < 5; i++ {
		if s.recordFloodRequest(internal) {
			t.Fatal("internal dispatch request was counted")
		}
	}
}

func TestRequestFloodAutoBlockAndAuditEvent(t *testing.T) {
	s, svc := floodTestServer(t, func(cfg *config.AppConfig) {
		cfg.Server.Security.AbuseDetection.AutoBlockIP = true
		cfg.Server.Security.AbuseDetection.AutoAlert = false
		cfg.Server.Security.AbuseDetection.RequestFlood = config.RequestFloodConfig{Multiplier: 1, Window: "1h", BlockDuration: "1h"}
		cfg.Server.RateLimit.Read = config.RateLimitClassConfig{Requests: 1, Window: 3600}
		cfg.Server.RateLimit.GlobalBurst = 100
	})
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Audit.Enabled = true
	cfg.Server.Logs.Audit.Filename = auditPath
	logger, err := logging.NewAppLogger(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer logger.Close()
	s.logger = logger
	if s.recordFloodRequest(floodRequest("198.51.100.5", http.MethodGet, "/api/v1/search")) {
		t.Fatal("flood detected at exact threshold")
	}
	r := floodRequest("198.51.100.5", http.MethodGet, "/api/v1/search")
	if !s.recordFloodRequest(r) {
		t.Fatal("flood not detected")
	}
	if !s.handleRequestFlood(r) {
		t.Fatal("configured auto-block did not report block success")
	}
	if !svc.IsBlocked("198.51.100.5") {
		t.Fatal("flooding IP was not temporarily blocked")
	}
	if _, err := os.Stat(auditPath); err != nil {
		t.Fatalf("audit output unavailable: %v", err)
	}
	data, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"event":"abuse.request_flood"`) {
		t.Fatalf("audit file missing flood event: %s", data)
	}
	if !strings.Contains(string(data), `"ip":"198.51.xxx.xxx"`) {
		t.Fatalf("audit event missing masked source IP: %s", data)
	}
}
