// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for downloadAndParse and Update (enabled path).
// Uses a local httptest.Server — no real network calls.
package blocklist

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

// ipListText is a simple IP blocklist in plain-text format.
const ipListText = "# comment\n192.0.2.1\n10.0.0.0/8\n\n203.0.113.5\n"

// domainListText is a simple domain blocklist.
const domainListText = "# comment\nexample-blocked.com\nbad-domain.net\n\n"

// newBlocklistServiceForTest creates a BlocklistService with a temp dataDir.
func newBlocklistServiceForTest(t *testing.T) *BlocklistService {
	t.Helper()
	tmp := t.TempDir()
	return &BlocklistService{
		appConfig: config.DefaultAppConfig(),
		dataDir:   tmp,
		ipBlocks:  make(map[string]bool),
		subnets:   make([]*net.IPNet, 0),
		domains:   make(map[string]bool),
		mu:        sync.RWMutex{},
	}
}

func TestIsRequestBlockedChecksSubmittedURLAndRestoresBody(t *testing.T) {
	s := newBlocklistServiceForTest(t)
	s.domains["blocked.example"] = true
	body := []byte(`{"url":"https://blocked.example/path","email":"person@safe.example"}`)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/links", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if !s.IsRequestBlocked(r) {
		t.Fatal("request with a blocked submitted URL was not rejected")
	}
	restored, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("read restored body: %v", err)
	}
	if !bytes.Equal(restored, body) {
		t.Fatalf("handler body changed: got %q", restored)
	}
}

// ── downloadAndParse ──────────────────────────────────────────────────────────

func TestDownloadAndParse_IPType_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(ipListText)); err != nil {
			t.Errorf("write test response: %v", err)
		}
	}))
	defer srv.Close()

	s := newBlocklistServiceForTest(t)
	source := config.BlocklistSource{
		ID:      "test-ip",
		URL:     srv.URL,
		Type:    "ip",
		Enabled: true,
	}
	if err := s.downloadAndParse(context.Background(), source); err != nil {
		t.Errorf("downloadAndParse IP: unexpected error: %v", err)
	}
	if !s.IsBlocked("192.0.2.1") {
		t.Error("downloadAndParse IP: expected 192.0.2.1 to be blocked")
	}
}

func TestDownloadAndParse_DomainType_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(domainListText)); err != nil {
			t.Errorf("write test response: %v", err)
		}
	}))
	defer srv.Close()

	s := newBlocklistServiceForTest(t)
	source := config.BlocklistSource{
		ID:      "test-domain",
		URL:     srv.URL,
		Type:    "domain",
		Enabled: true,
	}
	if err := s.downloadAndParse(context.Background(), source); err != nil {
		t.Errorf("downloadAndParse domain: unexpected error: %v", err)
	}
	if !s.IsBlocked("example-blocked.com") {
		t.Error("downloadAndParse domain: expected example-blocked.com to be blocked")
	}
}

func TestDownloadAndParse_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	s := newBlocklistServiceForTest(t)
	source := config.BlocklistSource{ID: "test", URL: srv.URL, Type: "ip"}
	if err := s.downloadAndParse(context.Background(), source); err == nil {
		t.Error("downloadAndParse on 403: expected error, got nil")
	}
}

func TestDownloadAndParse_InvalidURL(t *testing.T) {
	s := newBlocklistServiceForTest(t)
	source := config.BlocklistSource{ID: "test", URL: "://bad-url", Type: "ip"}
	if err := s.downloadAndParse(context.Background(), source); err == nil {
		t.Error("downloadAndParse invalid URL: expected error, got nil")
	}
}

func TestDownloadAndParse_ConnRefused(t *testing.T) {
	s := newBlocklistServiceForTest(t)
	source := config.BlocklistSource{ID: "test", URL: "http://127.0.0.1:1", Type: "ip"}
	if err := s.downloadAndParse(context.Background(), source); err == nil {
		t.Error("downloadAndParse conn refused: expected error, got nil")
	}
}

// ── Update (enabled, source configured) ──────────────────────────────────────

func TestUpdate_EnabledSingleSource(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(ipListText)); err != nil {
			t.Errorf("write test response: %v", err)
		}
	}))
	defer srv.Close()

	appCfg := config.DefaultAppConfig()
	appCfg.Server.Security.Blocklists.Enabled = true
	appCfg.Server.Security.Blocklists.ExtraSources = []config.BlocklistSource{
		{ID: "test", URL: srv.URL, Type: "ip", Enabled: true},
	}

	s := newBlocklistServiceForTest(t)
	s.appConfig = appCfg
	s.sourcesOverrideSet = true
	s.sourcesOverride = appCfg.Server.Security.Blocklists.ExtraSources

	if err := s.Update(context.Background()); err != nil {
		t.Errorf("Update enabled with source: unexpected error: %v", err)
	}
}

func TestUpdate_EnabledSourceDownloadFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	appCfg := config.DefaultAppConfig()
	appCfg.Server.Security.Blocklists.Enabled = true
	appCfg.Server.Security.Blocklists.ExtraSources = []config.BlocklistSource{
		{ID: "fail-source", URL: srv.URL, Type: "ip", Enabled: true},
	}

	s := newBlocklistServiceForTest(t)
	s.appConfig = appCfg
	s.sourcesOverrideSet = true
	s.sourcesOverride = appCfg.Server.Security.Blocklists.ExtraSources

	err := s.Update(context.Background())
	if err == nil {
		t.Error("Update with failed source: expected error, got nil")
	}
}
