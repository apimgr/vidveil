// SPDX-License-Identifier: MIT
// Coverage tests for tor service paths not covered by service_test.go.
// Targets: buildTorrc, ensureTorrc, copyFile, GetInfo, GetPublicKeyHex.
// No Tor binary or network access required — all pure-logic or filesystem.
package tor

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

// ── copyFile ─────────────────────────────────────────────────────────────────

func TestCopyFile_ContentMatches(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.txt")
	dst := filepath.Join(dir, "dst.txt")
	want := "hello tor"
	if err := os.WriteFile(src, []byte(want), 0600); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("copyFile: %v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if string(data) != want {
		t.Errorf("dst content = %q, want %q", string(data), want)
	}
}

func TestCopyFile_MissingSrcReturnsError(t *testing.T) {
	dir := t.TempDir()
	err := copyFile(filepath.Join(dir, "nonexistent.txt"), filepath.Join(dir, "dst.txt"))
	if err == nil {
		t.Error("copyFile with missing src: expected error, got nil")
	}
}

func TestCopyFile_EmptyFileSucceeds(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "empty.txt")
	dst := filepath.Join(dir, "dst.txt")
	if err := os.WriteFile(src, []byte{}, 0600); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Errorf("copyFile empty: %v", err)
	}
}

// ── buildTorrc ────────────────────────────────────────────────────────────────

func TestBuildTorrc_NilConfigDefaultsAccepted(t *testing.T) {
	got := buildTorrc(nil, "/tmp/hs", 64500, "/tmp/log/tor.log")
	if got == "" {
		t.Error("buildTorrc(nil): expected non-empty string")
	}
}

func TestBuildTorrc_UseNetworkEnablesSocks(t *testing.T) {
	cfg := config.DefaultTorConfig()
	cfg.UseNetwork = true
	got := buildTorrc(&cfg, "/tmp/hs", 64500, "/tmp/log/tor.log")
	if !strings.Contains(got, "SocksPort 127.0.0.1:auto") || !strings.Contains(got, "SocksPolicy accept 127.0.0.1") {
		t.Errorf("buildTorrc with UseNetwork=true: expected loopback-only SOCKS listener and policy, got:\n%s", got)
	}
}

func TestBuildTorrc_NoNetworkDisablesSocks(t *testing.T) {
	cfg := config.DefaultTorConfig()
	cfg.UseNetwork = false
	got := buildTorrc(&cfg, "/tmp/hs", 64500, "/tmp/log/tor.log")
	if !strings.Contains(got, "SocksPort 0") {
		t.Errorf("buildTorrc with UseNetwork=false: expected SocksPort 0, got:\n%s", got)
	}
}

func TestBuildTorrc_SafeLoggingTrue(t *testing.T) {
	cfg := config.DefaultTorConfig()
	got := buildTorrc(&cfg, "/tmp/hs", 64500, "/tmp/log/tor.log")
	if !strings.Contains(got, "SafeLogging 1") {
		t.Errorf("buildTorrc SafeLogging=true: expected SafeLogging 1, got:\n%s", got)
	}
}

func TestBuildTorrcUsesFixedBandwidthValues(t *testing.T) {
	cfg := config.DefaultTorConfig()
	got := buildTorrc(&cfg, "/tmp/hs", 64500, "/tmp/log/tor.log")
	for _, directive := range []string{"BandwidthRate 1 MB", "BandwidthBurst 2 MB", "AccountingStart month 1 00:00", "AccountingMax 100 GB"} {
		if !strings.Contains(got, directive) {
			t.Errorf("torrc missing fixed bandwidth directive %q:\n%s", directive, got)
		}
	}
}

func TestBuildTorrc_NoRelayOrExit(t *testing.T) {
	cfg := config.DefaultTorConfig()
	got := buildTorrc(&cfg, "/tmp/hs", 64500, "/tmp/log/tor.log")
	if !strings.Contains(got, "ExitRelay 0") {
		t.Errorf("buildTorrc: expected ExitRelay 0, got:\n%s", got)
	}
	if !strings.Contains(got, "ORPort 0") {
		t.Errorf("buildTorrc: expected ORPort 0, got:\n%s", got)
	}
}

func TestBuildTorrc_HiddenServiceDeclared(t *testing.T) {
	cfg := config.DefaultTorConfig()
	got := buildTorrc(&cfg, "/tmp/hs", 64500, "/tmp/log/tor.log")
	if !strings.Contains(got, "HiddenServiceDir /tmp/hs") {
		t.Errorf("buildTorrc: expected HiddenServiceDir /tmp/hs, got:\n%s", got)
	}
	if !strings.Contains(got, "HiddenServicePort 80 127.0.0.1:64500") {
		t.Errorf("buildTorrc: expected HiddenServicePort 80 127.0.0.1:64500, got:\n%s", got)
	}
	if !strings.Contains(got, "HiddenServiceExportCircuitID haproxy") {
		t.Errorf("buildTorrc: expected HiddenServiceExportCircuitID haproxy, got:\n%s", got)
	}
	if !strings.Contains(got, "ControlPort 127.0.0.1:auto") {
		t.Errorf("buildTorrc: expected ControlPort 127.0.0.1:auto, got:\n%s", got)
	}
}

func TestBuildTorrcUsesFixedCircuitAndHiddenServiceLimits(t *testing.T) {
	cfg := config.DefaultTorConfig()
	got := buildTorrc(&cfg, "/tmp/hs", 64500, "/tmp/log/tor.log")
	for _, directive := range []string{
		"MaxClientCircuitsPending 32",
		"LearnCircuitBuildTimeout 0",
		"CircuitBuildTimeout 60",
		"HiddenServiceNumIntroductionPoints 3",
		"HiddenServiceMaxStreams 100",
		"HiddenServiceMaxStreamsCloseCircuit 1",
	} {
		if !strings.Contains(got, directive) {
			t.Errorf("torrc missing fixed directive %q:\n%s", directive, got)
		}
	}
}

func TestEnforceTorPrivatePathFixesModes(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "private")
	if err := os.Mkdir(directory, 0755); err != nil {
		t.Fatal(err)
	}
	if err := enforceTorPrivatePath(directory, true); err != nil {
		t.Fatalf("enforce directory permissions: %v", err)
	}
	if got := fileMode(t, directory); got != 0700 {
		t.Fatalf("directory mode = %04o, want 0700", got)
	}
	filePath := filepath.Join(directory, "secret")
	if err := os.WriteFile(filePath, []byte("key"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := enforceTorPrivatePath(filePath, false); err != nil {
		t.Fatalf("enforce file permissions: %v", err)
	}
	if got := fileMode(t, filePath); got != 0600 {
		t.Fatalf("file mode = %04o, want 0600", got)
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// ── ensureTorrc ───────────────────────────────────────────────────────────────

func TestEnsureTorrc_CreatesFileWhenMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "torrc")
	created, err := ensureTorrc(path, "# test torrc\n")
	if err != nil {
		t.Fatalf("ensureTorrc: %v", err)
	}
	if !created {
		t.Error("ensureTorrc: expected created=true for new file")
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Error("ensureTorrc: file was not created on disk")
	}
}

func TestEnsureTorrc_ContentWritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "torrc")
	content := "# test content\nSocksPort 0\n"
	if _, err := ensureTorrc(path, content); err != nil {
		t.Fatalf("ensureTorrc: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != content {
		t.Errorf("ensureTorrc content = %q, want %q", string(data), content)
	}
}

func TestEnsureTorrc_ExistingFileOverwritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "torrc")
	original := "# original\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatalf("pre-write: %v", err)
	}
	newContent := "# new content\n"
	created, err := ensureTorrc(path, newContent)
	if err != nil {
		t.Fatalf("ensureTorrc: %v", err)
	}
	if created {
		t.Error("ensureTorrc: expected created=false for pre-existing file")
	}
	data, _ := os.ReadFile(path)
	if string(data) != newContent {
		t.Errorf("ensureTorrc: expected file to be overwritten with new content: got %q, want %q", string(data), newContent)
	}
}

func TestEnsureTorrc_CreatesParentDirectories(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "subdir", "deeper", "torrc")
	if _, err := ensureTorrc(path, "# test\n"); err != nil {
		t.Fatalf("ensureTorrc with nested dirs: %v", err)
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Error("ensureTorrc: file not created in nested dir")
	}
}

// ── GetPublicKeyHex ───────────────────────────────────────────────────────────

func TestGetPublicKeyHex_EmptyWhenNoKey(t *testing.T) {
	s := newTestService(t)
	got := s.GetPublicKeyHex()
	if got != "" {
		t.Errorf("GetPublicKeyHex with no key = %q, want empty string", got)
	}
}

func TestGetPublicKeyHex_EncodesPublicKey(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	s := newTestService(t)
	s.publicKey = pub
	got := s.GetPublicKeyHex()
	want := hex.EncodeToString(pub)
	if got != want {
		t.Errorf("GetPublicKeyHex = %q, want %q", got, want)
	}
}

// ── GetInfo ───────────────────────────────────────────────────────────────────

func TestGetInfo_DisabledStatusReturnsMap(t *testing.T) {
	s := newTestService(t)
	info := s.GetInfo()
	if info == nil {
		t.Fatal("GetInfo returned nil")
	}
}

func TestGetInfoSnapshotDoesNotReacquireTorLock(t *testing.T) {
	s := newTestService(t)
	s.status = TorServiceStatusConnected
	s.startTime = time.Now().Add(-time.Minute)
	s.mu.RLock()

	writerReady := make(chan struct{})
	writerLocked := make(chan struct{})
	go func() {
		close(writerReady)
		s.mu.Lock()
		close(writerLocked)
		s.mu.Unlock()
	}()
	<-writerReady
	deadline := time.Now().Add(time.Second)
	for s.mu.TryRLock() {
		s.mu.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("Tor writer did not queue behind the held read lock")
		}
		runtime.Gosched()
	}

	infoDone := make(chan map[string]interface{}, 1)
	go func() {
		infoDone <- s.infoLocked(time.Now())
	}()
	select {
	case info := <-infoDone:
		s.mu.RUnlock()
		<-writerLocked
		if info["uptime"] == nil {
			t.Fatal("connected Tor info is missing uptime")
		}
	case <-time.After(time.Second):
		s.mu.RUnlock()
		<-writerLocked
		<-infoDone
		t.Fatal("Tor info snapshot blocked on a nested read lock while a writer was queued")
	}
}

func TestGetInfo_StatusKeyPresent(t *testing.T) {
	s := newTestService(t)
	info := s.GetInfo()
	if _, ok := info["status"]; !ok {
		t.Error("GetInfo: missing 'status' key")
	}
}

func TestGetInfo_EnabledKeyPresent(t *testing.T) {
	s := newTestService(t)
	info := s.GetInfo()
	if _, ok := info["enabled"]; !ok {
		t.Error("GetInfo: missing 'enabled' key")
	}
}

func TestGetInfo_OutboundKeyPresent(t *testing.T) {
	s := newTestService(t)
	info := s.GetInfo()
	if _, ok := info["outbound"]; !ok {
		t.Error("GetInfo: missing 'outbound' key")
	}
}

func TestGetInfo_DisabledEnabledFalse(t *testing.T) {
	s := newTestService(t)
	info := s.GetInfo()
	enabled, ok := info["enabled"].(bool)
	if !ok {
		t.Fatal("GetInfo: 'enabled' is not bool")
	}
	if enabled {
		t.Error("GetInfo: disabled service should have enabled=false")
	}
}

func TestGetInfo_ConnectedEnabledTrue(t *testing.T) {
	s := newTestService(t)
	s.status = TorServiceStatusConnected
	s.startTime = s.startTime.Add(0)
	info := s.GetInfo()
	enabled, ok := info["enabled"].(bool)
	if !ok {
		t.Fatal("GetInfo: 'enabled' is not bool")
	}
	if !enabled {
		t.Error("GetInfo: connected service should have enabled=true")
	}
}

func TestGetInfo_NoTorBinaryDisabled(t *testing.T) {
	s := newTestService(t)
	s.status = TorServiceStatusNoTorBinary
	info := s.GetInfo()
	enabled, ok := info["enabled"].(bool)
	if !ok {
		t.Fatal("GetInfo: 'enabled' is not bool")
	}
	if enabled {
		t.Error("GetInfo: Tor features must be disabled when the Tor binary is missing")
	}
	if _, present := info["onion_address"]; present {
		t.Error("GetInfo: disabled Tor must not expose an active onion address")
	}
}

func TestGetInfo_OutboundNotActiveWhenDialerNil(t *testing.T) {
	s := newTestService(t)
	info := s.GetInfo()
	outbound, ok := info["outbound"].(map[string]interface{})
	if !ok {
		t.Fatal("GetInfo: 'outbound' is not map")
	}
	active, ok := outbound["active"].(bool)
	if !ok {
		t.Fatal("GetInfo: outbound 'active' is not bool")
	}
	if active {
		t.Error("GetInfo: outbound should not be active when dialer is nil")
	}
}
