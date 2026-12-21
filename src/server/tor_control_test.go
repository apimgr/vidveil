// SPDX-License-Identifier: MIT
// Coverage tests for the internal loopback-only Tor control channel
// (AI.md PART 31 "CLI-to-running-server control channel"): isLoopbackPeer,
// requireLoopback, route registration, and every handler in tor_control.go,
// including the torControl == nil not-configured path.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/apimgr/vidveil/src/server/service/tor"
)

// fakeTorControl is a minimal, fully scriptable TorControl implementation
// used to exercise every handler branch without a real Tor process.
type fakeTorControl struct {
	enabled          bool
	running          bool
	starting         bool
	status           tor.TorServiceStatus
	statusString     string
	uptime           string
	onionAddress     string
	info             map[string]interface{}
	vanityStatus     *tor.VanityStatus
	vanityCandidates []string
	testResult       *tor.TestConnectionResult

	regenerateErr error
	vanityErr     error
	applyErr      error
	importErr     error
	restartErr    error

	cancelCalled      bool
	lastVanityPrefix  string
	lastVanityWorkers int
	lastImportedKey   []byte
	regenerateCalls   int
	applyCalls        int
}

func (f *fakeTorControl) IsEnabled() bool                 { return f.enabled }
func (f *fakeTorControl) IsRunning() bool                 { return f.running }
func (f *fakeTorControl) IsStarting() bool                { return f.starting }
func (f *fakeTorControl) GetStatus() tor.TorServiceStatus { return f.status }
func (f *fakeTorControl) GetStatusString() string         { return f.statusString }
func (f *fakeTorControl) GetUptime() string               { return f.uptime }
func (f *fakeTorControl) GetOnionAddress() string         { return f.onionAddress }
func (f *fakeTorControl) GetInfo() map[string]interface{} { return f.info }
func (f *fakeTorControl) GetControlStatus() map[string]interface{} {
	return map[string]interface{}{
		"running": f.running, "version": "", "onion_address": f.onionAddress,
		"bootstrap_percent": 0, "circuit_established": false,
		"vanity": map[string]interface{}{"state": "idle"},
	}
}
func (f *fakeTorControl) GetVanityStatus() *tor.VanityStatus {
	if f.vanityStatus != nil {
		return f.vanityStatus
	}
	return &tor.VanityStatus{Workers: f.lastVanityWorkers}
}
func (f *fakeTorControl) GetVanityCandidates() []string             { return f.vanityCandidates }
func (f *fakeTorControl) TestConnection() *tor.TestConnectionResult { return f.testResult }
func (f *fakeTorControl) CancelVanityGeneration()                   { f.cancelCalled = true }

func (f *fakeTorControl) RegenerateAddress() error {
	f.regenerateCalls++
	if f.regenerateErr != nil {
		return f.regenerateErr
	}
	f.onionAddress = "regenerated.onion"
	return nil
}

func (f *fakeTorControl) GenerateVanityAddress(prefix string, workers ...int) error {
	f.lastVanityPrefix = prefix
	if len(workers) > 0 {
		f.lastVanityWorkers = workers[0]
	}
	return f.vanityErr
}

func (f *fakeTorControl) ApplyVanityAddress(address ...string) error {
	f.applyCalls++
	if f.applyErr != nil {
		return f.applyErr
	}
	f.onionAddress = "applied.onion"
	return nil
}

func (f *fakeTorControl) ImportKeys(secretKey []byte) error {
	f.lastImportedKey = secretKey
	if f.importErr != nil {
		return f.importErr
	}
	f.onionAddress = "imported.onion"
	return nil
}

func (f *fakeTorControl) Restart(ctx context.Context) error { return f.restartErr }

// newTestServerWithTorControl builds a bare Server with only the fields the
// Tor control handlers touch, plus a mounted chi router carrying the routes.
func newTestServerWithTorControl(tc TorControl) (*Server, *chi.Mux) {
	s := &Server{torControl: tc, operatorTokenHash: sha256.Sum256([]byte("test-operator-token")), operatorTokenSet: true}
	r := chi.NewRouter()
	s.registerTorControlRoutes(r)
	return s, r
}

func doLoopback(r *chi.Mux, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("Authorization", "Bearer test-operator-token")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func doNonLoopback(r *chi.Mux, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.7:54321"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// ── isLoopbackPeer ────────────────────────────────────────────────────────────

func TestIsLoopbackPeer_IPv4Loopback(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	if !isLoopbackPeer(r) {
		t.Error("isLoopbackPeer(127.0.0.1) = false, want true")
	}
}

func TestIsLoopbackPeer_IPv6Loopback(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "[::1]:12345"
	if !isLoopbackPeer(r) {
		t.Error("isLoopbackPeer(::1) = false, want true")
	}
}

func TestIsLoopbackPeer_RemoteHost(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "203.0.113.7:12345"
	if isLoopbackPeer(r) {
		t.Error("isLoopbackPeer(203.0.113.7) = true, want false")
	}
}

func TestIsLoopbackPeer_NoPort(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "127.0.0.1"
	if !isLoopbackPeer(r) {
		t.Error("isLoopbackPeer(127.0.0.1, no port) = false, want true")
	}
}

// ── requireLoopback / route gating ──────────────────────────────────────────

func TestRegisterTorControlRoutes_NonLoopbackIs404(t *testing.T) {
	_, r := newTestServerWithTorControl(&fakeTorControl{})
	rec := doNonLoopback(r, http.MethodGet, "/server/tor/status", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("non-loopback GET /server/tor/status = %d, want 404", rec.Code)
	}
}

func TestRegisterTorControlRoutes_LoopbackRequiresOperatorToken(t *testing.T) {
	_, router := newTestServerWithTorControl(&fakeTorControl{enabled: true})
	for _, token := range []string{"", "wrong-token"} {
		req := httptest.NewRequest(http.MethodGet, "/server/tor/status", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("token %q returned %d, want 404", token, rec.Code)
		}
		var envelope struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || envelope.OK || envelope.Error != "NOT_FOUND" {
			t.Errorf("token %q response = %q, want canonical NOT_FOUND envelope", token, rec.Body.String())
		}
	}
}

func TestRegisterTorControlRoutes_LoopbackReachesHandler(t *testing.T) {
	_, r := newTestServerWithTorControl(&fakeTorControl{enabled: true})
	rec := doLoopback(r, http.MethodGet, "/server/tor/status", "")
	if rec.Code != http.StatusOK {
		t.Errorf("loopback GET /server/tor/status = %d, want 200", rec.Code)
	}
}

func TestTorControlMethodMismatchReturnsNotFound(t *testing.T) {
	_, r := newTestServerWithTorControl(&fakeTorControl{enabled: true})
	for _, remote := range []bool{false, true} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPut, "/server/tor/status", nil)
		if remote {
			request.RemoteAddr = "192.0.2.10:12345"
		} else {
			request.RemoteAddr = "127.0.0.1:12345"
		}
		r.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound {
			t.Errorf("remote=%t wrong method returned %d, want 404", remote, recorder.Code)
		}
		var envelope struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil || envelope.OK || envelope.Error != "NOT_FOUND" {
			t.Errorf("remote=%t wrong-method response = %q, want canonical NOT_FOUND envelope", remote, recorder.Body.String())
		}
	}
}

// ── handleTorControlStatus ───────────────────────────────────────────────────

func TestHandleTorControlStatus_NilControl(t *testing.T) {
	_, r := newTestServerWithTorControl(nil)
	rec := doLoopback(r, http.MethodGet, "/server/tor/status", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("status with nil torControl = %d, want 404", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "NOT_FOUND") {
		t.Errorf("status with nil torControl: body = %q, want NOT_FOUND", rec.Body.String())
	}
}

func TestHandleTorControlStatus_Populated(t *testing.T) {
	tc := &fakeTorControl{
		enabled:      true,
		running:      true,
		status:       tor.TorServiceStatusConnected,
		statusString: "Connected",
		onionAddress: "abc123.onion",
		info:         map[string]interface{}{"num_intro_points": 3},
	}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodGet, "/server/tor/status", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "abc123.onion") {
		t.Errorf("status body missing onion address: %q", rec.Body.String())
	}
}

// ── handleTorControlValidate ─────────────────────────────────────────────────

func TestHandleTorControlValidate_NilControl(t *testing.T) {
	_, r := newTestServerWithTorControl(nil)
	rec := doLoopback(r, http.MethodPost, "/server/tor/validate", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("validate with nil torControl = %d, want 404", rec.Code)
	}
}

func TestHandleTorControlValidate_Success(t *testing.T) {
	tc := &fakeTorControl{testResult: &tor.TestConnectionResult{Connected: true, Message: "reachable"}}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/validate", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("validate = %d, want 200", rec.Code)
	}
	var response struct {
		Data struct {
			Valid  bool                `json:"valid"`
			Errors []map[string]string `json:"errors"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode validate response: %v", err)
	}
	if !response.Data.Valid || len(response.Data.Errors) != 0 {
		t.Errorf("validate response missing contract fields: %q", rec.Body.String())
	}
}

// ── handleTorControlRestart ──────────────────────────────────────────────────

func TestHandleTorControlRestart_NilControl(t *testing.T) {
	_, r := newTestServerWithTorControl(nil)
	rec := doLoopback(r, http.MethodPost, "/server/tor/restart", "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("restart with nil torControl = %d, want 404", rec.Code)
	}
}

func TestHandleTorControlRestart_Success(t *testing.T) {
	tc := &fakeTorControl{onionAddress: "exampleonion.onion"}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/restart", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("restart = %d, want 200", rec.Code)
	}
	var response struct {
		Data struct {
			Restarted    bool   `json:"restarted"`
			OnionAddress string `json:"onion_address"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode restart response: %v", err)
	}
	if !response.Data.Restarted || response.Data.OnionAddress == "" {
		t.Errorf("restart response missing contract fields: %q", rec.Body.String())
	}
}

func TestHandleTorControlRestart_Error(t *testing.T) {
	tc := &fakeTorControl{restartErr: errors.New("tor is not enabled")}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/restart", "")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("restart error = %d, want 500", rec.Code)
	}
	var response map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode restart error: %v", err)
	}
	if strings.Contains(rec.Body.String(), "tor is not enabled") || response["error"] != "SERVER_ERROR" {
		t.Errorf("restart error response must hide internal details: %q", rec.Body.String())
	}
}

func TestTorControlOperationErrorsHideInternalDetails(t *testing.T) {
	const privateDetail = "failed opening /private/tor/secret-key"
	keyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(keyDir, "hs_ed25519_secret_key"), make([]byte, 64), 0600); err != nil {
		t.Fatal(err)
	}
	tc := &fakeTorControl{
		restartErr:    errors.New(privateDetail),
		regenerateErr: errors.New(privateDetail),
		vanityErr:     errors.New(privateDetail),
		applyErr:      errors.New(privateDetail),
		importErr:     errors.New(privateDetail),
	}
	_, r := newTestServerWithTorControl(tc)
	requests := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/server/tor/restart", ""},
		{http.MethodPost, "/server/tor/regenerate", `{"confirm":true}`},
		{http.MethodPost, "/server/tor/vanity/start", `{"prefix":"abc"}`},
		{http.MethodPost, "/server/tor/vanity/apply", `{"confirm":true}`},
		{http.MethodPost, "/server/tor/import-keys", `{"path":"` + keyDir + `","confirm":true}`},
	}
	for _, request := range requests {
		rec := doLoopback(r, request.method, request.path, request.body)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s %s status = %d, want 500", request.method, request.path, rec.Code)
		}
		var response map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Errorf("%s %s decode error: %v", request.method, request.path, err)
			continue
		}
		if strings.Contains(rec.Body.String(), privateDetail) || response["error"] != "SERVER_ERROR" {
			t.Errorf("%s %s exposed internal error details: %q", request.method, request.path, rec.Body.String())
		}
	}
}

func TestHandleTorControlVanityStop(t *testing.T) {
	tc := &fakeTorControl{vanityStatus: &tor.VanityStatus{Active: true}, vanityCandidates: []string{"abc.onion"}}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/stop", "")
	var payload struct {
		OK   bool `json:"ok"`
		Data struct {
			Stopped    bool     `json:"stopped"`
			Candidates []string `json:"candidates"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || !tc.cancelCalled || !payload.OK || !payload.Data.Stopped || len(payload.Data.Candidates) != 1 || payload.Data.Candidates[0] != "abc.onion" {
		t.Errorf("vanity stop response=%d %q cancel=%v", rec.Code, rec.Body.String(), tc.cancelCalled)
	}
}

// ── handleTorControlRegenerate ───────────────────────────────────────────────

func TestHandleTorControlRegenerate_NilControl(t *testing.T) {
	_, r := newTestServerWithTorControl(nil)
	rec := doLoopback(r, http.MethodPost, "/server/tor/regenerate", `{"confirm":true}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("regenerate with nil torControl = %d, want 404", rec.Code)
	}
}

func TestHandleTorControlRegenerate_Success(t *testing.T) {
	tc := &fakeTorControl{onionAddress: "previous.onion"}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/regenerate", `{"confirm":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("regenerate = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "regenerated.onion") {
		t.Errorf("regenerate body missing new address: %q", rec.Body.String())
	}
	var response struct {
		Data struct {
			PreviousAddress string `json:"previous_address"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode regenerate response: %v", err)
	}
	if response.Data.PreviousAddress != "previous.onion" {
		t.Errorf("regenerate body missing previous address: %q", rec.Body.String())
	}
}

func TestHandleTorControlRegenerate_Error(t *testing.T) {
	tc := &fakeTorControl{regenerateErr: errors.New("boom")}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/regenerate", `{"confirm":true}`)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("regenerate error = %d, want 500", rec.Code)
	}
}

func TestHandleTorControlRegenerate_RequiresConfirmation(t *testing.T) {
	tc := &fakeTorControl{}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/regenerate", `{}`)
	if rec.Code != http.StatusBadRequest || tc.regenerateCalls != 0 {
		t.Errorf("regenerate without confirmation: status=%d calls=%d, want 400 and no mutation", rec.Code, tc.regenerateCalls)
	}
}

// ── handleTorControlVanityStart ──────────────────────────────────────────────

func TestHandleTorControlVanityStart_NilControl(t *testing.T) {
	_, r := newTestServerWithTorControl(nil)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/start", `{"prefix":"abc","workers":2}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("vanity start with nil torControl = %d, want 404", rec.Code)
	}
}

func TestHandleTorControlVanityStart_MissingPrefix(t *testing.T) {
	tc := &fakeTorControl{}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/start", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("vanity start missing prefix = %d, want 400", rec.Code)
	}
}

func TestHandleTorControlVanityStart_Success(t *testing.T) {
	tc := &fakeTorControl{}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/start", `{"prefix":"abc","workers":2}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("vanity start = %d, want 202", rec.Code)
	}
	if tc.lastVanityPrefix != "abc" {
		t.Errorf("vanity start: prefix passed through = %q, want %q", tc.lastVanityPrefix, "abc")
	}
	var payload struct {
		OK   bool `json:"ok"`
		Data struct {
			Workers int `json:"workers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if tc.lastVanityWorkers != 2 || !payload.OK || payload.Data.Workers != 2 {
		t.Errorf("vanity start workers = %d response=%q, want 2", tc.lastVanityWorkers, rec.Body.String())
	}
}

func TestHandleTorControlVanityStart_Conflict(t *testing.T) {
	tc := &fakeTorControl{vanityErr: errors.New(`vanity search already running for prefix "abc"`)}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/start", `{"prefix":"xyz"}`)
	if rec.Code != http.StatusConflict {
		t.Errorf("vanity start conflict = %d, want 409", rec.Code)
	}
}

func TestHandleTorControlVanityStart_Error(t *testing.T) {
	tc := &fakeTorControl{vanityErr: errors.New("disk write failed")}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/start", `{"prefix":"abc"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("vanity start error = %d, want 500", rec.Code)
	}
}

// ── handleTorControlVanityApply ──────────────────────────────────────────────

func TestHandleTorControlVanityApply_NilControl(t *testing.T) {
	_, r := newTestServerWithTorControl(nil)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/apply", `{"confirm":true}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("vanity apply with nil torControl = %d, want 404", rec.Code)
	}
}

func TestHandleTorControlVanityApply_Success(t *testing.T) {
	tc := &fakeTorControl{}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/apply", `{"confirm":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("vanity apply = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "applied.onion") {
		t.Errorf("vanity apply body missing address: %q", rec.Body.String())
	}
}

func TestHandleTorControlVanityApply_RequiresConfirmation(t *testing.T) {
	tc := &fakeTorControl{}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/apply", `{}`)
	if rec.Code != http.StatusBadRequest || tc.applyCalls != 0 {
		t.Errorf("vanity apply without confirmation: status=%d calls=%d, want 400 and no mutation", rec.Code, tc.applyCalls)
	}
}

func TestHandleTorControlVanityApply_Error(t *testing.T) {
	tc := &fakeTorControl{applyErr: errors.New("no pending address")}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/vanity/apply", `{"confirm":true}`)
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("vanity apply error = %d, want 500", rec.Code)
	}
}

// ── handleTorControlImportKeys ───────────────────────────────────────────────

func TestHandleTorControlImportKeys_NilControl(t *testing.T) {
	_, r := newTestServerWithTorControl(nil)
	rec := doLoopback(r, http.MethodPost, "/server/tor/import-keys", `{"path":"/tmp/keys","confirm":true}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("import-keys with nil torControl = %d, want 404", rec.Code)
	}
}

func TestHandleTorControlImportKeys_MissingKey(t *testing.T) {
	tc := &fakeTorControl{}
	_, r := newTestServerWithTorControl(tc)
	rec := doLoopback(r, http.MethodPost, "/server/tor/import-keys", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("import-keys missing key = %d, want 400", rec.Code)
	}
}

func TestHandleTorControlImportKeys_Success(t *testing.T) {
	tc := &fakeTorControl{}
	_, r := newTestServerWithTorControl(tc)
	keyDir := t.TempDir()
	secretKey := []byte(strings.Repeat("k", 64))
	if err := os.WriteFile(filepath.Join(keyDir, "hs_ed25519_secret_key"), secretKey, 0600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(torImportKeysRequest{Path: keyDir, Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	rec := doLoopback(r, http.MethodPost, "/server/tor/import-keys", string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("import-keys = %d, want 200, body=%s", rec.Code, rec.Body.String())
	}
	if string(tc.lastImportedKey) != string(secretKey) {
		t.Errorf("import-keys: loaded key = %q, want supplied key", tc.lastImportedKey)
	}
	if !strings.Contains(rec.Body.String(), "imported.onion") {
		t.Errorf("import-keys body missing address: %q", rec.Body.String())
	}
}

func TestHandleTorControlImportKeys_Error(t *testing.T) {
	tc := &fakeTorControl{importErr: errors.New("invalid key format")}
	_, r := newTestServerWithTorControl(tc)
	keyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(keyDir, "hs_ed25519_secret_key"), []byte(strings.Repeat("k", 64)), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(torImportKeysRequest{Path: keyDir, Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	rec := doLoopback(r, http.MethodPost, "/server/tor/import-keys", string(body))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("import-keys error = %d, want 500", rec.Code)
	}
}

func TestHandleTorControlImportKeys_RequiresPathConfirmationAndNoSecretBody(t *testing.T) {
	for name, body := range map[string]string{
		"missing confirmation": `{"path":"/tmp/keys"}`,
		"relative path":        `{"path":"keys","confirm":true}`,
		"raw secret rejected":  `{"secret_key":"aGVsbG8=","confirm":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, r := newTestServerWithTorControl(&fakeTorControl{})
			rec := doLoopback(r, http.MethodPost, "/server/tor/import-keys", body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("import-keys status = %d, want 400", rec.Code)
			}
		})
	}
}

// ── SetTorControl ─────────────────────────────────────────────────────────────

func TestSetTorControl_WiresField(t *testing.T) {
	s := &Server{}
	tc := &fakeTorControl{}
	s.SetTorControl(tc)
	if s.torControl != tc {
		t.Error("SetTorControl did not wire s.torControl")
	}
}
