// SPDX-License-Identifier: MIT
// Coverage tests for the tor CLI helpers in tor_cli.go.
// Mutating subcommands (restart/regenerate/vanity/import-keys) now reach the
// server-owned Tor process over the internal loopback control channel
// (AI.md PART 31 "CLI-to-running-server control channel") instead of
// touching Tor state directly, so each is exercised both against a fake
// control-channel HTTP server and via its "no running server" error path.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/system"
)

// captureStderr redirects os.Stderr to a buffer for the duration of f,
// returning the captured output.
func captureStderr(f func()) string {
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	orig := os.Stderr
	os.Stderr = w
	f()
	_ = w.Close()
	os.Stderr = orig
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, readErr := r.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if readErr != nil {
			break
		}
	}
	_ = r.Close()
	return string(buf)
}

// startFakeControlServer starts a real HTTP listener bound to 127.0.0.1 on an
// OS-assigned port, serving mux, and writes a matching server.yml under a
// fresh temp configDir/dataDir pair so resolveServerAddr(configDir, dataDir)
// resolves straight to it. The listener is closed automatically at test end.
func startFakeControlServer(t *testing.T, mux *http.ServeMux) (configDir, dataDir string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})

	port := ln.Addr().(*net.TCPAddr).Port
	base := t.TempDir()
	configDir = filepath.Join(base, "config")
	dataDir = filepath.Join(base, "data")

	cfg, configPath, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.Port = strconv.Itoa(port)
	if err := config.SaveAppConfig(cfg, configPath); err != nil {
		t.Fatal(err)
	}
	return configDir, dataDir
}

func jsonOK(w http.ResponseWriter, data map[string]interface{}) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "data": data})
}

func jsonError(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "error": "SERVER_ERROR", "message": message})
}

func TestTorControlRequestSendsOperatorBearerToken(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/status", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer operator-token" {
			t.Errorf("Authorization = %q, want operator bearer token", got)
		}
		jsonOK(w, map[string]interface{}{"running": true})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	if _, err := torControlRequest(http.MethodGet, addr, "/server/tor/status", "operator-token", nil); err != nil {
		t.Fatalf("torControlRequest() error = %v", err)
	}
}

func TestTorControlRequestMapsHiddenNotFoundToAuthenticationFailure(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	_, err := torControlRequest(http.MethodGet, addr, "/server/tor/status", "bad-token", nil)
	if !errors.Is(err, errTorControlUnauthorized) {
		t.Fatalf("torControlRequest() error = %v, want hidden authentication failure", err)
	}
}

func TestTorControlRequestPreservesCanonicalFailureCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok": false, "error": "VALIDATION_FAILED", "message": "invalid prefix",
		})
	}))
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	_, err := torControlRequest(http.MethodPost, addr, "/server/tor/vanity/start", "operator-token", map[string]string{"prefix": "bad!"})
	var responseError *torControlResponseError
	if !errors.As(err, &responseError) || responseError.Code != "VALIDATION_FAILED" {
		t.Fatalf("torControlRequest() error = %#v, want VALIDATION_FAILED", err)
	}
	if got := torControlFailure(err, "start vanity search"); got != 65 {
		t.Fatalf("validation failure exit code = %d, want 65", got)
	}
}

func TestTorOperatorTokenReportsConfigurationLoadFailure(t *testing.T) {
	if !system.IsRunningAsRoot() {
		t.Skip("requires root to read the configured operator token")
	}
	base := t.TempDir()
	configPath := filepath.Join(base, "config-file")
	if err := os.WriteFile(configPath, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	_, code := torOperatorToken(configPath, filepath.Join(base, "data"))
	if code != 78 {
		t.Fatalf("torOperatorToken config exit code = %d, want 78", code)
	}
}

func TestTorImportKeysInputExitCodes(t *testing.T) {
	base := t.TempDir()
	filePath := filepath.Join(base, "key-file")
	if err := os.WriteFile(filePath, []byte("key"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		path string
		want int
	}{
		{name: "relative path", path: "relative/keys", want: 65},
		{name: "missing path", path: filepath.Join(base, "missing"), want: 66},
		{name: "not a directory", path: filePath, want: 65},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := torImportKeys("", "", test.path, true, ""); got != test.want {
				t.Fatalf("torImportKeys exit code = %d, want %d", got, test.want)
			}
		})
	}
}

// ── torDirs ───────────────────────────────────────────────────────────────────

func TestTorDirs_JoinsTorAndSite(t *testing.T) {
	base := t.TempDir()
	torDir, siteDir := torDirs(filepath.Join(base, "config"), filepath.Join(base, "data"))
	if torDir != filepath.Join(base, "data", "tor") {
		t.Errorf("torDirs: torDir = %q, want %q", torDir, filepath.Join(base, "data", "tor"))
	}
	if siteDir != filepath.Join(torDir, "site") {
		t.Errorf("torDirs: siteDir = %q, want %q", siteDir, filepath.Join(torDir, "site"))
	}
}

// ── readHostnameFile ──────────────────────────────────────────────────────────

func TestReadHostnameFile_Missing(t *testing.T) {
	if got := readHostnameFile(t.TempDir()); got != "" {
		t.Errorf("readHostnameFile on missing file = %q, want empty", got)
	}
}

func TestReadHostnameFile_TrimsWhitespace(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hostname"), []byte("abcd1234.onion\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readHostnameFile(dir); got != "abcd1234.onion" {
		t.Errorf("readHostnameFile = %q, want %q", got, "abcd1234.onion")
	}
}

// ── printTorHelp ──────────────────────────────────────────────────────────────

func TestPrintTorHelp_ListsAllSubcommands(t *testing.T) {
	out := captureStdout(printTorHelp)
	// Per AI.md PART 31 CLI table: all seven operations must be documented
	for _, cmd := range []string{"tor status", "tor validate", "tor restart", "tor regenerate", "tor vanity start", "tor vanity stop", "tor vanity apply", "tor import-keys"} {
		if !strings.Contains(out, cmd) {
			t.Errorf("printTorHelp: missing %q", cmd)
		}
	}
	for _, option := range []string{"tor regenerate [--yes]", "tor vanity apply [address] [--yes]", "tor import-keys <path> [--yes]"} {
		if !strings.Contains(out, option) {
			t.Errorf("printTorHelp: missing confirmation option %q", option)
		}
	}
	for _, code := range []string{
		"65 input is malformed or fails validation",
		"66 requested input or resource is missing",
		"69 required server is unavailable",
		"77 operator token missing or invalid",
		"78 required configuration cannot be loaded",
	} {
		if !strings.Contains(out, code) {
			t.Errorf("Tor help does not document applicable exit code %q:\n%s", code, out)
		}
	}
	if !strings.Contains(out, "Exit Codes:") {
		t.Fatalf("Tor help does not document its authentication exit code:\n%s", out)
	}
}

// ── handleTorCommand ──────────────────────────────────────────────────────────

func TestHandleTorCommand_NoArgs(t *testing.T) {
	var code int
	captureStderr(func() { code = handleTorCommand(nil, "", "") })
	if code != 2 {
		t.Errorf("handleTorCommand(nil) = %d, want 2", code)
	}
}

func TestHandleTorCommand_RequiresServerBeforeOperatorToken(t *testing.T) {
	t.Setenv("PORT", "0")
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dataDir := filepath.Join(base, "data")
	commands := [][]string{
		{"restart"},
		{"regenerate", "--yes"},
		{"vanity", "start", "abc"},
		{"vanity", "stop"},
		{"vanity", "apply", "--yes"},
		{"import-keys", filepath.Join(base, "keys")},
	}
	for _, args := range commands {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var code int
			stderr := captureStderr(func() { code = handleTorCommand(args, configDir, dataDir) })
			if code != errNoRunningServerExitCode || stderr != errNoRunningServer+"\n" {
				t.Fatalf("handleTorCommand(%v) = %d, stderr %q; want no-running-server exit %d", args, code, stderr, errNoRunningServerExitCode)
			}
		})
	}
}

func TestHandleTorCommandExplicitLanguageOverridesServerLanguage(t *testing.T) {
	t.Setenv("PORT", "0")
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dataDir := filepath.Join(base, "data")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 8080\n  i18n:\n    default_language: de\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var code int
	stderr := captureStderr(func() {
		code = handleTorCommand([]string{"restart"}, configDir, dataDir, "es")
	})
	if code != errNoRunningServerExitCode || stderr != "Error: no se detectó ningún servidor en ejecución; inicie el servidor primero\n" {
		t.Fatalf("handleTorCommand with --lang es = %d, stderr %q; want Spanish no-server error and exit %d", code, stderr, errNoRunningServerExitCode)
	}
}

func TestHandleTorCommand_RejectsYesForCommandsWithoutConfirmation(t *testing.T) {
	t.Setenv("PORT", "0")
	for _, args := range [][]string{
		{"status", "--yes"},
		{"validate", "--yes"},
		{"restart", "--yes"},
		{"vanity", "start", "abc", "--yes"},
		{"vanity", "stop", "--yes"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			base := t.TempDir()
			configDir := filepath.Join(base, "config")
			dataDir := filepath.Join(base, "data")
			var code int
			stderr := captureStderr(func() { code = handleTorCommand(args, configDir, dataDir) })
			if code != 2 || !strings.Contains(stderr, "--yes is only valid") {
				t.Fatalf("handleTorCommand(%v) = %d, stderr %q; want usage exit 2", args, code, stderr)
			}
		})
	}
}

func TestHandleTorCommand_Help(t *testing.T) {
	var code int
	out := captureStdout(func() { code = handleTorCommand([]string{"help"}, "", "") })
	if code != 0 {
		t.Errorf("handleTorCommand(help) = %d, want 0", code)
	}
	if !strings.Contains(out, "Tor Hidden Service Commands") {
		t.Error("handleTorCommand(help): missing help header")
	}
}

func TestHandleTorCommand_Unknown(t *testing.T) {
	var code int
	captureStderr(func() { code = handleTorCommand([]string{"bogus"}, "", "") })
	if code != 2 {
		t.Errorf("handleTorCommand(bogus) = %d, want 2", code)
	}
}

func TestHandleTorCommand_VanityMissingSubcommand(t *testing.T) {
	if code := handleTorCommand([]string{"vanity"}, "", ""); code != 2 {
		t.Errorf("handleTorCommand(vanity) = %d, want 2", code)
	}
}

func TestHandleTorCommand_VanityStartMissingPrefix(t *testing.T) {
	if code := handleTorCommand([]string{"vanity", "start"}, "", ""); code != 2 {
		t.Errorf("handleTorCommand(vanity start) = %d, want 2", code)
	}
}

func TestHandleTorCommand_VanityUnknown(t *testing.T) {
	if code := handleTorCommand([]string{"vanity", "bogus"}, "", ""); code != 2 {
		t.Errorf("handleTorCommand(vanity bogus) = %d, want 2", code)
	}
}

func TestHandleTorCommand_ImportKeysMissingPath(t *testing.T) {
	if code := handleTorCommand([]string{"import-keys"}, "", ""); code != 2 {
		t.Errorf("handleTorCommand(import-keys) = %d, want 2", code)
	}
}

// ── torStatus (server not running, disk fallback) ─────────────────────────────

func TestTorStatus_ServerStoppedWithHostname(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dataDir := filepath.Join(base, "data")
	siteDir := filepath.Join(dataDir, "tor", "site")
	if err := os.MkdirAll(siteDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siteDir, "hostname"), []byte("teststatus.onion\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var code int
	out := captureStdout(func() { code = torStatus(configDir, dataDir, "") })
	if code != 0 {
		t.Errorf("torStatus = %d, want 0", code)
	}
	if !strings.Contains(out, "teststatus.onion") {
		t.Errorf("torStatus: missing stored address, got %q", out)
	}
}

func TestTorStatus_ServerStoppedNoKeys(t *testing.T) {
	base := t.TempDir()
	var code int
	out := captureStdout(func() {
		code = torStatus(filepath.Join(base, "config"), filepath.Join(base, "data"), "")
	})
	if code != 0 {
		t.Errorf("torStatus = %d, want 0", code)
	}
	if !strings.Contains(out, "server not running") {
		t.Errorf("torStatus: missing stopped notice, got %q", out)
	}
}

func TestTorStatus_ServerRunning(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/status", func(w http.ResponseWriter, r *http.Request) {
		jsonOK(w, map[string]interface{}{
			"running":       true,
			"starting":      false,
			"enabled":       true,
			"status_string": "connected",
			"onion_address": "running123.onion",
		})
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	var code int
	out := captureStdout(func() { code = torStatus(configDir, dataDir, "") })
	if code != 0 {
		t.Errorf("torStatus = %d, want 0", code)
	}
	if !strings.Contains(out, "Connected") || !strings.Contains(out, "running123.onion") {
		t.Errorf("torStatus: missing live status/address, got %q", out)
	}
}

func TestTorStatus_RejectsUnauthorizedLiveControlRequest(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/status", func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	})
	configDir, dataDir := startFakeControlServer(t, mux)
	var code int
	errOut := captureStderr(func() { code = torStatus(configDir, dataDir, "bad-token") })
	if code != 77 || !strings.Contains(errOut, "operator token missing or invalid") {
		t.Fatalf("torStatus unauthorized response = %d, %q; want 77 with authentication error", code, errOut)
	}
}

func TestCheckStatusExitAndStreams(t *testing.T) {
	for _, test := range []struct {
		name       string
		statusCode int
		health     string
		wantExit   int
		wantStdout string
		wantStderr string
	}{
		{name: "healthy", statusCode: http.StatusOK, health: "healthy", wantExit: 0, wantStdout: "Server Status: Running"},
		{name: "degraded", statusCode: http.StatusOK, health: "degraded", wantExit: 1, wantStdout: "Health: degraded", wantStderr: "server health is degraded"},
		{name: "unhealthy", statusCode: http.StatusServiceUnavailable, health: "unhealthy", wantExit: 1, wantStdout: "Health: unhealthy", wantStderr: "server health is unhealthy"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/server/healthz", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.statusCode)
				_, _ = fmt.Fprintf(w, `{"status":%q,"mode":"production","uptime":"1m","features":{"tor":{"status":"disabled"},"i2p":{"status":"disabled"}}}`, test.health)
			})
			configDir, dataDir := startFakeControlServer(t, mux)
			t.Setenv("CONFIG_DIR", configDir)
			t.Setenv("DATA_DIR", dataDir)
			t.Setenv("PORT", "")

			var exitCode int
			var stdout, stderr string
			stdout = captureStdout(func() {
				stderr = captureStderr(func() { exitCode = checkStatus() })
			})
			if exitCode != test.wantExit {
				t.Fatalf("checkStatus exit = %d, want %d (stderr: %q)", exitCode, test.wantExit, stderr)
			}
			if !strings.Contains(stdout, test.wantStdout) {
				t.Errorf("checkStatus stdout = %q, want substring %q", stdout, test.wantStdout)
			}
			if !strings.Contains(stderr, test.wantStderr) {
				t.Errorf("checkStatus stderr = %q, want substring %q", stderr, test.wantStderr)
			}
		})
	}
}

// ── torValidate ───────────────────────────────────────────────────────────────

func TestTorValidate_FreshDirs(t *testing.T) {
	base := t.TempDir()
	var code int
	out := captureStdout(func() {
		code = torValidate(filepath.Join(base, "config"), filepath.Join(base, "data"), "")
	})
	if code != 0 {
		t.Errorf("torValidate = %d, want 0 (missing tor binary is a warning, not an error)", code)
	}
	if !strings.Contains(out, "Config:") {
		t.Errorf("torValidate: missing config line, got %q", out)
	}
}

func TestTorValidate_SecretKeyWithoutHostname(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dataDir := filepath.Join(base, "data")
	siteDir := filepath.Join(dataDir, "tor", "site")
	if err := os.MkdirAll(siteDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siteDir, "hs_ed25519_secret_key"), []byte("stub"), 0600); err != nil {
		t.Fatal(err)
	}

	var code int
	captureStdout(func() { code = torValidate(configDir, dataDir, "") })
	if code != 1 {
		t.Errorf("torValidate with orphaned secret key = %d, want 1", code)
	}
}

func TestTorValidate_LiveConnectionTest(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/validate", func(w http.ResponseWriter, r *http.Request) {
		jsonOK(w, map[string]interface{}{"connected": true, "message": "reachable"})
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	var code int
	out := captureStdout(func() { code = torValidate(configDir, dataDir, "") })
	if code != 0 {
		t.Errorf("torValidate = %d, want 0", code)
	}
	if !strings.Contains(out, "Live connection test: reachable") {
		t.Errorf("torValidate: missing live connection test line, got %q", out)
	}
}

// ── torRestart ────────────────────────────────────────────────────────────────

func TestTorRestart_NoRunningServer(t *testing.T) {
	base := t.TempDir()
	var code int
	errOut := captureStderr(func() {
		code = torRestart(filepath.Join(base, "config"), filepath.Join(base, "data"), "")
	})
	if code != errNoRunningServerExitCode {
		t.Errorf("torRestart without a running server = %d, want %d", code, errNoRunningServerExitCode)
	}
	if !strings.Contains(errOut, "no running server detected") {
		t.Errorf("torRestart: stderr = %q, want to contain %q", errOut, errNoRunningServer)
	}
}

func TestTorRestart_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/restart", func(w http.ResponseWriter, r *http.Request) {
		jsonOK(w, map[string]interface{}{"message": "tor restarted"})
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	var code int
	out := captureStdout(func() { code = torRestart(configDir, dataDir, "") })
	if code != 0 {
		t.Errorf("torRestart = %d, want 0", code)
	}
	if !strings.Contains(out, "Tor restarted") {
		t.Errorf("torRestart: missing success message, got %q", out)
	}
}

func TestTorRestart_ServerError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/restart", func(w http.ResponseWriter, r *http.Request) {
		jsonError(w, "tor is not enabled")
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	var code int
	errOut := captureStderr(func() { code = torRestart(configDir, dataDir, "") })
	if code != 1 {
		t.Errorf("torRestart with server error = %d, want 1", code)
	}
	if !strings.Contains(errOut, "tor is not enabled") {
		t.Errorf("torRestart: stderr = %q, want to contain server error message", errOut)
	}
}

// ── torRegenerate ─────────────────────────────────────────────────────────────

func TestTorRegenerate_NoRunningServer(t *testing.T) {
	base := t.TempDir()
	var code int
	errOut := captureStderr(func() {
		code = torRegenerate(filepath.Join(base, "config"), filepath.Join(base, "data"), true, "")
	})
	if code != errNoRunningServerExitCode {
		t.Errorf("torRegenerate without a running server = %d, want %d", code, errNoRunningServerExitCode)
	}
	if !strings.Contains(errOut, errNoRunningServer) {
		t.Errorf("torRegenerate: stderr = %q, want to contain %q", errOut, errNoRunningServer)
	}
}

func TestTorRegenerate_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/regenerate", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Confirm bool `json:"confirm"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Confirm {
			jsonError(w, "confirm is required")
			return
		}
		jsonOK(w, map[string]interface{}{"onion_address": "regenerated.onion"})
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	var code int
	out := captureStdout(func() { code = torRegenerate(configDir, dataDir, true, "") })
	if code != 0 {
		t.Errorf("torRegenerate = %d, want 0", code)
	}
	if !strings.Contains(out, "regenerated.onion") {
		t.Errorf("torRegenerate: missing new address, got %q", out)
	}
}

// ── torVanityStart / torVanityApply ────────────────────────────────────────────

func TestTorVanityStart_NoRunningServer(t *testing.T) {
	base := t.TempDir()
	var code int
	errOut := captureStderr(func() {
		code = torVanityStart(filepath.Join(base, "config"), filepath.Join(base, "data"), "", "abc")
	})
	if code != errNoRunningServerExitCode {
		t.Errorf("torVanityStart without a running server = %d, want %d", code, errNoRunningServerExitCode)
	}
	if !strings.Contains(errOut, errNoRunningServer) {
		t.Errorf("torVanityStart: stderr = %q, want to contain %q", errOut, errNoRunningServer)
	}
}

func TestTorVanityStart_FindsPendingAddress(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/vanity/start", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Prefix  string `json:"prefix"`
			Workers int    `json:"workers"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Prefix != "abc" || req.Workers != 2 {
			jsonError(w, "invalid vanity request")
			return
		}
		jsonOK(w, map[string]interface{}{"message": "vanity generation started"})
	})
	mux.HandleFunc("/server/tor/status", func(w http.ResponseWriter, r *http.Request) {
		// Report generation already finished so the poll loop exits on its
		// first iteration (still incurs the single 2s poll interval sleep).
		jsonOK(w, map[string]interface{}{
			"info": map[string]interface{}{
				"vanity": map[string]interface{}{"active": false, "attempts": float64(42)},
			},
		})
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	torDir, _ := torDirs(configDir, dataDir)
	if err := os.MkdirAll(filepath.Join(torDir, "vanity_pending"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(torDir, "vanity_pending", "hostname"), []byte("abcvanity.onion\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var code int
	out := captureStdout(func() { code = torVanityStart(configDir, dataDir, "", "abc", 2) })
	if code != 0 {
		t.Errorf("torVanityStart = %d, want 0", code)
	}
	if !strings.Contains(out, "abcvanity.onion") {
		t.Errorf("torVanityStart: missing pending address, got %q", out)
	}
}

func TestTorVanityApply_NoRunningServer(t *testing.T) {
	base := t.TempDir()
	var code int
	errOut := captureStderr(func() {
		code = torVanityApply(filepath.Join(base, "config"), filepath.Join(base, "data"), true, "")
	})
	if code != errNoRunningServerExitCode {
		t.Errorf("torVanityApply without a running server = %d, want %d", code, errNoRunningServerExitCode)
	}
	if !strings.Contains(errOut, errNoRunningServer) {
		t.Errorf("torVanityApply: stderr = %q, want to contain %q", errOut, errNoRunningServer)
	}
}

func TestTorVanityApply_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/vanity/apply", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Confirm bool `json:"confirm"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Confirm {
			jsonError(w, "confirm is required")
			return
		}
		jsonOK(w, map[string]interface{}{"onion_address": "applied.onion"})
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	var code int
	out := captureStdout(func() { code = torVanityApply(configDir, dataDir, true, "") })
	if code != 0 {
		t.Errorf("torVanityApply = %d, want 0", code)
	}
	if !strings.Contains(out, "applied.onion") {
		t.Errorf("torVanityApply: missing applied address, got %q", out)
	}
}

func TestTorVanityStop_NoRunningServer(t *testing.T) {
	base := t.TempDir()
	var code int
	errOut := captureStderr(func() {
		code = torVanityStop(filepath.Join(base, "config"), filepath.Join(base, "data"), "")
	})
	if code != errNoRunningServerExitCode || errOut != errNoRunningServer+"\n" {
		t.Errorf("torVanityStop without server: code=%d stderr=%q", code, errOut)
	}
}

func TestTorVanityStop_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/vanity/stop", func(w http.ResponseWriter, r *http.Request) {
		jsonOK(w, map[string]interface{}{"stopped": true, "candidates": []string{"abc.onion"}})
	})
	configDir, dataDir := startFakeControlServer(t, mux)
	var code int
	out := captureStdout(func() { code = torVanityStop(configDir, dataDir, "") })
	if code != 0 || !strings.Contains(out, "Vanity search stopped") {
		t.Errorf("torVanityStop: code=%d output=%q", code, out)
	}
}

// ── torImportKeys ─────────────────────────────────────────────────────────────

func TestTorImportKeys_NoRunningServer(t *testing.T) {
	base := t.TempDir()
	keyDir := filepath.Join(base, "keys")
	if err := os.MkdirAll(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	var code int
	errOut := captureStderr(func() {
		code = torImportKeys(filepath.Join(base, "config"), filepath.Join(base, "data"), keyDir, true, "")
	})
	if code != errNoRunningServerExitCode {
		t.Errorf("torImportKeys without a running server = %d, want %d", code, errNoRunningServerExitCode)
	}
	if !strings.Contains(errOut, errNoRunningServer) {
		t.Errorf("torImportKeys: stderr = %q, want to contain %q", errOut, errNoRunningServer)
	}
}

func TestTorImportKeys_MissingFile(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/import-keys", func(w http.ResponseWriter, r *http.Request) {
		t.Error("import-keys handler must not be reached when the key file is unreadable")
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	var code int
	errOut := captureStderr(func() {
		code = torImportKeys(configDir, dataDir, filepath.Join(dataDir, "nope"), true, "")
	})
	if code != 66 {
		t.Errorf("torImportKeys with missing file = %d, want 66", code)
	}
	if !strings.Contains(errOut, "Key directory is unavailable") {
		t.Errorf("torImportKeys: stderr = %q, want to contain unavailable-directory message", errOut)
	}
}

func TestTorImportKeys_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/server/tor/import-keys", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Path    string `json:"path"`
			Confirm bool   `json:"confirm"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" || !req.Confirm {
			jsonError(w, "path and confirmation are required")
			return
		}
		jsonOK(w, map[string]interface{}{"onion_address": "imported.onion"})
	})
	configDir, dataDir := startFakeControlServer(t, mux)

	keyPath := filepath.Join(dataDir, "imported")
	if err := os.MkdirAll(keyPath, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyPath, "hs_ed25519_secret_key"), []byte("stub-secret-key-bytes"), 0600); err != nil {
		t.Fatal(err)
	}

	var code int
	out := captureStdout(func() { code = torImportKeys(configDir, dataDir, keyPath, true, "") })
	if code != 0 {
		t.Errorf("torImportKeys = %d, want 0", code)
	}
	if !strings.Contains(out, "imported.onion") {
		t.Errorf("torImportKeys: missing new address, got %q", out)
	}
}

// ── serverReachable ───────────────────────────────────────────────────────────

func TestServerReachable_EmptyAddr(t *testing.T) {
	if serverReachable("") {
		t.Error("serverReachable(\"\") = true, want false")
	}
}

func TestServerReachable_ClosedPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	if serverReachable(addr) {
		t.Error("serverReachable on a closed port = true, want false")
	}
}
