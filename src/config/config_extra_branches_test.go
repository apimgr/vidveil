// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for uncovered LoadAppConfig and validateConfig branches.
package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/vidveil/src/common/terminal"
)

// ── LoadAppConfig: YAML parse error ──────────────────────────────────────────

func TestLoadAppConfig_InvalidYAML_FallsBackToDefault(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(cfgPath, []byte(":\nbroken: [\nyaml"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// Per AI.md PART 5: never fail startup on invalid config — warn and
	// replace with default. LoadAppConfig must return the default config
	// (no error) when server.yml is unparseable.
	cfg, _, err := LoadAppConfig(dir, t.TempDir())
	if err != nil {
		t.Errorf("LoadAppConfig with invalid YAML: expected no error (default fallback), got %v", err)
	}
	if cfg == nil {
		t.Fatal("LoadAppConfig with invalid YAML: expected non-nil default config")
	}
	defaultCfg := DefaultAppConfig()
	if cfg.Server.Mode != defaultCfg.Server.Mode {
		t.Errorf("LoadAppConfig with invalid YAML: expected default mode %q, got %q", defaultCfg.Server.Mode, cfg.Server.Mode)
	}
}

func TestValidateConfigAuditLogPermissionsValues(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Logs.Audit.Filename = "../outside.log"
	cfg.Server.Logs.Audit.Group = "bad group"
	validateConfig(cfg)
	if cfg.Server.Logs.Audit.Filename != "audit.log" {
		t.Errorf("invalid audit filename = %q, want audit.log", cfg.Server.Logs.Audit.Filename)
	}
	if cfg.Server.Logs.Audit.Group != "" {
		t.Errorf("invalid audit group = %q, want empty", cfg.Server.Logs.Audit.Group)
	}
}

// ── LoadAppConfig: DATABASE_DIR env overrides the default SQLite path ─────────

func TestLoadAppConfig_DatabaseDirEnv_OverridesDefault(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()
	dbOverride := t.TempDir()

	// Create a valid minimal config file so LoadAppConfig reads it (not the default-save path).
	cfg := DefaultAppConfig()
	cfg.Server.Database.URL = ""
	if err := SaveAppConfig(cfg, filepath.Join(dir, "server.yml")); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}

	t.Setenv("DATABASE_DIR", dbOverride)

	loaded, _, err := LoadAppConfig(dir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	want := filepath.Join(dbOverride, "server.db")
	if loaded.Server.Database.URL != want {
		t.Errorf("DATABASE_DIR env: database.url = %q, want %q", loaded.Server.Database.URL, want)
	}
}

// Legacy configuration filenames are ignored; only server.yml is loaded.

func TestLoadAppConfigIgnoresLegacyYAMLFilename(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()

	cfg := DefaultAppConfig()
	cfg.Server.Port = "18888"
	yamlPath := filepath.Join(dir, "server.yaml")
	if err := SaveAppConfig(cfg, yamlPath); err != nil {
		t.Fatalf("SaveAppConfig to server.yaml: %v", err)
	}
	cfg.Server.Port = "18889"
	configPath := filepath.Join(dir, "server.yml")
	if err := SaveAppConfig(cfg, configPath); err != nil {
		t.Fatalf("SaveAppConfig to server.yml: %v", err)
	}

	loaded, cfgPath, err := LoadAppConfig(dir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	if loaded == nil {
		t.Fatal("LoadAppConfig returned nil config")
	}
	if filepath.Base(cfgPath) != "server.yml" {
		t.Errorf("config path: got %q, want ...server.yml", cfgPath)
	}
	if loaded.Server.Port != cfg.Server.Port {
		t.Fatalf("server.yml port = %q, want %q", loaded.Server.Port, cfg.Server.Port)
	}
	if _, err := os.Stat(yamlPath); err != nil {
		t.Fatalf("legacy server.yaml was changed or removed: %v", err)
	}
}

// ── validateConfig: SSL + LetsEncrypt + no email ─────────────────────────────

func TestValidateConfig_SSLLetsEncryptNoEmail(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Email = ""
	// An empty ACME email is valid because SSL resolves the admin contact fallback.
	validateConfig(cfg)
	if cfg.Server.SSL.LetsEncrypt.Email != "" {
		t.Fatalf("validation rewrote the optional ACME email: %q", cfg.Server.SSL.LetsEncrypt.Email)
	}
}

func TestReloadIndicatorRespectsNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	terminal.SetEmojiMode(terminal.ColorModeAuto)
	t.Cleanup(func() { terminal.SetEmojiMode(terminal.ColorModeAuto) })
	if got := reloadIndicator("🔄", "[OK]"); got != "[OK]" {
		t.Fatalf("reload indicator = %q with NO_COLOR set, want fallback", got)
	}
}

// ── validateConfig: reject incomplete dual-port values ────────────────────────

func TestValidateConfig_PortListWithEmptyEntryUsesDefault(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Port = "8080,"
	validateConfig(cfg)
	if !validRuntimePort(cfg.Server.Port) || cfg.Server.Port == "8080," {
		t.Errorf("invalid dual-port value fell through validation: %q", cfg.Server.Port)
	}
}
