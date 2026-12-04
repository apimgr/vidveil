// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for uncovered LoadAppConfig and validateConfig branches.
package config

import (
	"os"
	"path/filepath"
	"testing"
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

// ── LoadAppConfig: server.yaml → server.yml migration ────────────────────────

func TestLoadAppConfig_YamlToYmlMigration(t *testing.T) {
	dir := t.TempDir()
	dataDir := t.TempDir()

	// Create server.yaml but NOT server.yml — triggers the rename migration.
	cfg := DefaultAppConfig()
	yamlPath := filepath.Join(dir, "server.yaml")
	if err := SaveAppConfig(cfg, yamlPath); err != nil {
		t.Fatalf("SaveAppConfig to server.yaml: %v", err)
	}

	loaded, cfgPath, err := LoadAppConfig(dir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig after yaml→yml migration: %v", err)
	}
	if loaded == nil {
		t.Fatal("LoadAppConfig returned nil config")
	}
	// After migration the returned path should end in server.yml.
	if filepath.Base(cfgPath) != "server.yml" {
		t.Errorf("migrated config path: got %q, want ...server.yml", cfgPath)
	}
}

// ── validateConfig: SSL + LetsEncrypt + no email ─────────────────────────────

func TestValidateConfig_SSLLetsEncryptNoEmail(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Email = ""
	// Must not panic; warning is written to stderr.
	validateConfig(cfg)
}

// ── validateConfig: port list with trailing comma (empty port entry) ──────────

func TestValidateConfig_PortListWithEmptyEntry(t *testing.T) {
	cfg := DefaultAppConfig()
	// Trailing comma produces an empty string token in the split.
	cfg.Server.Port = "8080,"
	validateConfig(cfg)
	// Port should remain unchanged since 8080 is valid.
	if cfg.Server.Port == "" {
		t.Error("validateConfig: Port should not be cleared for valid port with trailing comma")
	}
}
