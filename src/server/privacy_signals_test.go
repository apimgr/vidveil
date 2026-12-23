// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/handler"
	"github.com/apimgr/vidveil/src/server/service/logging"
)

// runPrivacySignals runs the middleware against a request carrying the given
// headers and returns the honored opt-out flag seen by the downstream handler.
func runPrivacySignals(cfg *config.AppConfig, headers map[string]string) bool {
	s := newTestServerWithConfig(cfg)
	var optOut bool
	h := s.privacySignalsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		optOut = handler.GPCOptOut(r)
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest("GET", "/", nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.RemoteAddr = "1.2.3.4:5678"
	h.ServeHTTP(httptest.NewRecorder(), req)
	return optOut
}

func TestPrivacySignals_SecGPCHonored(t *testing.T) {
	cfg := config.DefaultAppConfig()
	if !runPrivacySignals(cfg, map[string]string{"Sec-GPC": "1"}) {
		t.Error("Sec-GPC: 1 should set the request opt-out flag")
	}
}

func TestPrivacySignals_SecGPCCanBeExplicitlyDisabled(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Web.Headers.HonorSecGPC = false
	if runPrivacySignals(cfg, map[string]string{"Sec-GPC": "1"}) {
		t.Error("Sec-GPC: 1 must be ignored when web.headers.honor_sec_gpc is false")
	}
}

func TestPrivacySignals_NoSignal(t *testing.T) {
	cfg := config.DefaultAppConfig()
	if runPrivacySignals(cfg, nil) {
		t.Error("no privacy signal should leave the opt-out flag false")
	}
}

func TestPrivacySignals_DNTNotHonoredByDefault(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Web.Headers.HonorDNT = false
	if runPrivacySignals(cfg, map[string]string{"DNT": "1"}) {
		t.Error("DNT: 1 must NOT be honored when web.headers.honor_dnt is false")
	}
}

func TestPrivacySignals_DNTHonoredWhenOptedIn(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Web.Headers.HonorDNT = true
	if !runPrivacySignals(cfg, map[string]string{"DNT": "1"}) {
		t.Error("DNT: 1 should be honored when web.headers.honor_dnt is true")
	}
}

func TestPrivacySignalsAuditKeepsTheFullClientAddress(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Dir = t.TempDir()
	cfg.Server.Logs.Audit.Filename = filepath.Join(cfg.Server.Logs.Dir, "audit.log")
	logger, err := logging.NewAppLogger(cfg)
	if err != nil {
		t.Fatal("create audit logger:", err)
	}
	s := newTestServerWithConfig(cfg)
	s.logger = logger
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	request.RemoteAddr = "192.0.2.123:8080"
	request.Header.Set("Sec-GPC", "1")
	s.privacySignalsMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), request)
	logger.Close()
	contents, err := os.ReadFile(cfg.Server.Logs.Audit.Filename)
	if err != nil {
		t.Fatal("read audit log:", err)
	}
	if !strings.Contains(string(contents), "192.0.2.123") {
		t.Fatalf("audit entry does not retain the full client address: %s", contents)
	}
}
