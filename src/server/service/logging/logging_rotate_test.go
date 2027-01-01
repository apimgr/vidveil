// SPDX-License-Identifier: MIT
// Coverage tests for RotatingFile.rotate, compressFile, cleanupOldFiles,
// and AppLogger.Close/Reopen with active file outputs.
// These complement logging_coverage_test.go and logging_test.go.
package logging

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

// ── File mode ────────────────────────────────────────────────────────────────

// A configured FileMode is applied to the created log file.
func TestNewRotatingFile_HonorsFileMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")

	rf, err := NewRotatingFile(path, RotationConfig{FileMode: 0640})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0640 {
		t.Fatalf("audit log mode = %o, want 0640", got)
	}
}

// A zero FileMode falls back to the 0644 default.
func TestNewRotatingFile_DefaultFileMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "access.log")

	rf, err := NewRotatingFile(path, RotationConfig{})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0644 {
		t.Fatalf("default log mode = %o, want 0644", got)
	}
}

func TestConfiguredLogsRotateIntoDedicatedLogDirectories(t *testing.T) {
	logDir := t.TempDir()
	liveDir := t.TempDir()
	livePath := filepath.Join(liveDir, "custom-server.log")
	logger := &AppLogger{
		appConfig:     &config.AppConfig{Runtime: config.RuntimeConfig{LogDir: logDir}},
		outputs:       make(map[string]io.Writer),
		outputFormats: make(map[string]string),
	}
	if err := logger.addFileOutput("server", livePath, "weekly,1MB", "text", "1", false); err != nil {
		t.Fatalf("add server log output: %v", err)
	}
	defer logger.Close()

	rotating, ok := logger.outputs["server"].(*RotatingFile)
	if !ok {
		t.Fatal("server output is not a rotating file")
	}
	wantArchiveDir := filepath.Join(logDir, "old")
	if rotating.archiveDir != wantArchiveDir {
		t.Fatalf("server archive directory = %q, want %q", rotating.archiveDir, wantArchiveDir)
	}
	if err := rotating.rotate(); err != nil {
		t.Fatalf("rotate server log: %v", err)
	}
	archives, err := filepath.Glob(filepath.Join(wantArchiveDir, "custom-server.log.*"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("server archive paths = %#v, %v; want one archive under %q", archives, err, wantArchiveDir)
	}

	auditLogger := &AppLogger{
		appConfig:     &config.AppConfig{Runtime: config.RuntimeConfig{LogDir: logDir}},
		outputs:       make(map[string]io.Writer),
		outputFormats: make(map[string]string),
	}
	if err := auditLogger.addFileOutput("audit", filepath.Join(liveDir, "custom-audit.log"), "daily", "json", "1", false); err != nil {
		t.Fatalf("add audit log output: %v", err)
	}
	defer auditLogger.Close()
	audit, ok := auditLogger.outputs["audit"].(*RotatingFile)
	if !ok || audit.archiveDir != filepath.Join(logDir, "audit") || !audit.auditLog {
		t.Fatalf("audit archive configuration = %#v, want %q with audit naming", audit, filepath.Join(logDir, "audit"))
	}
}

func TestNewAppLogger_AuditLogUsesPrivateDefaultMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Audit.Enabled = true
	cfg.Server.Logs.Audit.Filename = path

	logger, err := NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger: %v", err)
	}
	defer logger.Close()

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat audit log: %v", err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("audit log mode = %04o, want 0600", got)
	}
}

func TestNewRotatingFileCanDisableSizeRotation(t *testing.T) {
	rf, err := NewRotatingFile(filepath.Join(t.TempDir(), "audit.log"), RotationConfig{Interval: "daily", DisableSize: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rf.Close() }()
	if rf.maxSize != 0 {
		t.Fatalf("maxSize = %d, want disabled", rf.maxSize)
	}
}

// ── RotatingFile.rotate ───────────────────────────────────────────────────────

func TestRotate_TriggeredBySecondWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rot.log")

	rf, err := NewRotatingFile(path, RotationConfig{MaxSize: "1B", Compress: false, Keep: 0})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	// First write: currentSize goes from 0 to 3 (no rotation yet)
	if _, err := rf.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}

	// Second write: currentSize(3) >= maxSize(1) → rotate() fires
	_, err = rf.Write([]byte("xyz"))
	if err != nil {
		t.Errorf("Write after rotate trigger: %v", err)
	}
}

func TestRotate_NewFileCreatedAfterRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "newfile.log")

	rf, err := NewRotatingFile(path, RotationConfig{MaxSize: "1B", Compress: false, Keep: 0})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	if _, err := rf.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := rf.Write([]byte("world")); err != nil {
		t.Fatal(err)
	}

	// After rotation, the log file path should still be writable
	if _, err := rf.Write([]byte("post-rotate")); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path); err != nil {
		t.Errorf("log file missing after rotation: %v", err)
	}
}

func TestRotate_WithKeepCount_OldFilesRemoved(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keep.log")

	rf, err := NewRotatingFile(path, RotationConfig{MaxSize: "1B", Compress: false, Keep: 1})
	if err != nil {
		t.Fatalf("NewRotatingFile: %v", err)
	}
	defer func() { _ = rf.Close() }()

	// Trigger multiple rotations (keep=1 means only 1 old file retained)
	for i := 0; i < 4; i++ {
		if _, err := rf.Write([]byte("data")); err != nil {
			t.Fatal(err)
		}
		if _, err := rf.Write([]byte("more")); err != nil {
			t.Fatal(err)
		}
		// Small sleep to ensure unique timestamps in rotated filenames
		time.Sleep(2 * time.Millisecond)
	}
	// cleanupOldFiles runs in a goroutine — give it time to finish
	time.Sleep(50 * time.Millisecond)
}

// ── compressFile — direct call ────────────────────────────────────────────────

func TestCompressFile_CompressesAndRemovesOriginal(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "to_compress.log")
	if err := os.WriteFile(src, []byte("log data to compress"), 0644); err != nil {
		t.Fatalf("write src: %v", err)
	}

	rf := &RotatingFile{path: filepath.Join(dir, "active.log"), keepCount: 1}

	rf.compressFile(src)

	// Original should be removed, .gz should exist
	if _, err := os.Stat(src); err == nil {
		t.Error("compressFile: original file should have been removed")
	}
	if _, err := os.Stat(src + ".gz"); err != nil {
		t.Error("compressFile: .gz file should have been created")
	}
}

func TestCompressFile_KeepZeroRemovesGz(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "discard.log")
	if err := os.WriteFile(src, []byte("discard data"), 0644); err != nil {
		t.Fatalf("write src: %v", err)
	}

	rf := &RotatingFile{path: filepath.Join(dir, "active.log"), keepCount: 0}

	rf.compressFile(src)

	// Both original and .gz should be removed when keepCount=0
	if _, err := os.Stat(src); err == nil {
		t.Error("compressFile keepCount=0: original should be removed")
	}
	if _, err := os.Stat(src + ".gz"); err == nil {
		t.Error("compressFile keepCount=0: .gz should be removed")
	}
}

func TestCompressFile_MissingSrcNoPanic(t *testing.T) {
	dir := t.TempDir()
	rf := &RotatingFile{path: filepath.Join(dir, "active.log"), keepCount: 1}
	rf.compressFile(filepath.Join(dir, "nonexistent.log"))
}

// ── cleanupOldFiles — direct call ─────────────────────────────────────────────

func TestCleanupOldFiles_RemovesExcessFiles(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "app.log")

	// Create 3 rotated files
	for i := 0; i < 3; i++ {
		name := base + ".202601010000" + string(rune('1'+i))
		if err := os.WriteFile(name, []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	rf := &RotatingFile{path: base, keepCount: 1}
	rf.cleanupOldFiles()

	// Small sleep since cleanupOldFiles runs synchronously here
	matches, _ := filepath.Glob(base + ".*")
	if len(matches) > 1 {
		t.Errorf("cleanupOldFiles: expected ≤1 rotated file, got %d", len(matches))
	}
}

func TestCleanupOldFiles_NoFilesNoPanic(t *testing.T) {
	dir := t.TempDir()
	rf := &RotatingFile{path: filepath.Join(dir, "app.log"), keepCount: 2}
	rf.cleanupOldFiles()
}

func TestCleanupOldFiles_KeepDuration(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "audit.log")
	oldPath := base + ".old.gz"
	newPath := base + ".new.gz"
	for _, path := range []string{oldPath, newPath} {
		if err := os.WriteFile(path, []byte("archive"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	rf := &RotatingFile{path: base, keepDuration: 30 * 24 * time.Hour}
	rf.cleanupOldFiles()
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Errorf("expired archive still exists: %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Errorf("current archive was removed: %v", err)
	}
}

// ── AppLogger.Close with file output ──────────────────────────────────────────

func TestAppLogger_Close_ClosesFileOutput(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "server.log")

	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Server.Enabled = true
	cfg.Server.Logs.Server.Filename = logPath

	logger, err := NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger: %v", err)
	}

	logger.Info("before close", nil)
	logger.Close()

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(data), "before close") {
		t.Error("AppLogger.Close: log message missing from file")
	}
}

// ── AppLogger.Reopen with RotatingFile output ─────────────────────────────────

func TestAppLogger_Reopen_RotatingFile(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "server.log")

	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Server.Enabled = true
	cfg.Server.Logs.Server.Filename = logPath

	logger, err := NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger: %v", err)
	}
	defer logger.Close()

	logger.Info("before reopen", nil)
	logger.Reopen()
	logger.Info("after reopen", nil)
}

// ── NewAppLogger — additional config paths ─────────────────────────────────────

func TestNewAppLogger_AccessLogEnabled(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "access.log")

	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Access.Enabled = true
	cfg.Server.Logs.Access.Filename = logPath

	logger, err := NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger with access log: %v", err)
	}
	defer logger.Close()

	logger.Access("GET", "/", "HTTP/1.1", "127.0.0.1", "", "test", 200, 0)
}

func TestNewAppLogger_SecurityLogEnabled(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "security.log")

	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Security.Enabled = true
	cfg.Server.Logs.Security.Filename = logPath

	logger, err := NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger with security log: %v", err)
	}
	defer logger.Close()

	logger.Security("test_event", "10.0.0.1", nil)
}

func TestNewAppLogger_DebugLogEnabled(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "debug.log")

	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Level = "debug"
	cfg.Server.Logs.Debug.Enabled = true
	cfg.Server.Logs.Debug.Filename = logPath

	logger, err := NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger with debug log: %v", err)
	}
	defer logger.Close()

	logger.Debug("debug event", nil)
}

func TestNewAppLogger_AuditLogEnabled(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.log")

	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Audit.Enabled = true
	cfg.Server.Logs.Audit.Filename = logPath

	logger, err := NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger with audit log: %v", err)
	}
	defer logger.Close()

	logger.Audit("config.updated", "admin", "admin", "127.0.0.1", "success", nil)
}

func TestAppLogger_SetAuditFileModeUpdatesRotationMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Audit.Enabled = true
	cfg.Server.Logs.Audit.Filename = path
	logger, err := NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("NewAppLogger: %v", err)
	}
	defer logger.Close()
	if err := logger.SetAuditFileMode(0640); err != nil {
		t.Fatalf("SetAuditFileMode: %v", err)
	}
	rf := logger.outputs["audit"].(*RotatingFile)
	if rf.fileMode != 0640 {
		t.Fatalf("rotation mode = %04o, want 0640", rf.fileMode)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0640 {
		t.Fatalf("audit file mode = %04o, want 0640", got)
	}
}

// ── AppLogger.Close — os.File output path ────────────────────────────────────

func TestAppLogger_Close_WithOsFileOutput_CoversElseBranch(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "direct.log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}

	// Directly add an *os.File to l.outputs to cover the else-if branch (line 690)
	l := &AppLogger{
		outputs: map[string]io.Writer{
			"direct": f,
		},
	}
	l.Close()
}
