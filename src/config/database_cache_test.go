// SPDX-License-Identifier: MIT
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDatabaseReadCacheDefaultsAndValidation(t *testing.T) {
	defaults := DefaultAppConfig().Server.Database
	if defaults.Cache.Path != "{data_dir}/db/cache.db" || defaults.Cache.SyncInterval != "30s" || defaults.Cache.MaxAge != "1h" {
		t.Fatalf("unexpected database read cache defaults: %#v", defaults.Cache)
	}
	cfg := defaults
	cfg.Driver = "libsql"
	validateDatabaseConfig(&cfg, defaults)
	if cfg.Cache.Path != defaults.Cache.Path {
		t.Fatalf("remote mirror path = %q, want %q", cfg.Cache.Path, defaults.Cache.Path)
	}
}

func TestDatabaseReadCacheLegacySwitchesAreNotWritten(t *testing.T) {
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML([]byte("db:\n  cache:\n    enabled: false\n    offline_mode: false\n"), cfg); err != nil {
		t.Fatalf("UnmarshalConfigYAML() error: %v", err)
	}
	data, err := yaml.Marshal(cfg.Server.Database.Cache)
	if err != nil {
		t.Fatalf("yaml.Marshal() error: %v", err)
	}
	for _, legacyKey := range []string{"enabled:", "offline_mode:"} {
		if strings.Contains(string(data), legacyKey) {
			t.Errorf("serialized database cache contains removed legacy key %q:\n%s", legacyKey, data)
		}
	}
}

func TestSQLiteCachePath(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	if got, want := SQLiteCachePath("{data_dir}/db/cache.db", dataDir), filepath.Join(dataDir, "db", "cache.db"); got != want {
		t.Fatalf("SQLiteCachePath default = %q, want %q", got, want)
	}
	if got, want := SQLiteCachePath("file:cache/custom.db?mode=rwc", dataDir), filepath.Join(dataDir, "cache", "custom.db"); got != want {
		t.Fatalf("SQLiteCachePath custom = %q, want %q", got, want)
	}
}

func TestValidateLibSQLURLRestrictsPlainHTTP(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{name: "libsql TLS scheme", url: "libsql://db.example.invalid"},
		{name: "https", url: "https://db.example.invalid"},
		{name: "loopback IPv4", url: "http://127.0.0.1:8080"},
		{name: "private IPv4", url: "http://192.168.1.20:8080"},
		{name: "loopback IPv6", url: "http://[::1]:8080"},
		{name: "private IPv6", url: "http://[fd00::20]:8080"},
		{name: "public IPv4", url: "http://203.0.113.20:8080", wantErr: true},
		{name: "unsupported scheme", url: "ftp://db.example.invalid", wantErr: true},
		{name: "missing host", url: "http:///database", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateLibSQLURL(tt.url)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateLibSQLURL(%q) error = %v, wantErr %t", tt.url, err, tt.wantErr)
			}
		})
	}
}

func TestRejectedLibSQLURLDoesNotFallBackToSQLite(t *testing.T) {
	cfg := DefaultAppConfig().Server.Database
	cfg.Driver = "libsql"
	cfg.URL = "http://203.0.113.20:8080"
	diagnostics, err := captureConfigWarnings(t, func() {
		validateDatabaseConfig(&cfg, DefaultAppConfig().Server.Database)
	})
	if err != nil {
		t.Fatalf("capture invalid libSQL URL diagnostic: %v", err)
	}
	if cfg.Driver != "invalid" || cfg.URL != "http://203.0.113.20:8080" {
		t.Fatalf("rejected libSQL config = %#v, want preserved URL and invalid driver", cfg)
	}
	if strings.Count(diagnostics, "ERROR:") != 1 || !strings.Contains(diagnostics, "db.url: invalid value; use the URL form") {
		t.Fatalf("rejected libSQL diagnostics = %q, want one error naming db.url", diagnostics)
	}
	if strings.Contains(diagnostics, "203.0.113.20") {
		t.Fatalf("rejected libSQL diagnostics exposed the URL: %q", diagnostics)
	}
}

func TestExplicitDefaultDatabaseURLStillOverridesRemoteDriver(t *testing.T) {
	defaults := DefaultAppConfig().Server.Database
	cfg := defaults
	cfg.Driver = "postgres"
	cfg.URL = "{data_dir}/db/server.db"
	source := &AppConfig{configSources: map[string]configSourceLocation{"server.database.url": {File: "server.yml", Line: 4}}}
	validateDatabaseConfig(&cfg, defaults, source)
	if cfg.Driver != "sqlite" || cfg.URL != "{data_dir}/db/server.db" {
		t.Fatalf("explicit URL config = %#v, want the explicit URL to select SQLite", cfg)
	}
}

func TestDatabaseTLSConflictDoesNotStopConfigurationLoad(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Database.Driver = "postgres"
	cfg.Server.Database.SSLMode = "disable"
	cfg.Server.Database.SSLCA = "ca.pem"
	cfg.Runtime.ConfigDir = t.TempDir()
	var resolveErr error
	diagnostics, captureErr := captureConfigWarnings(t, func() {
		resolveErr = resolveDatabaseSSLPaths(cfg)
	})
	if captureErr != nil {
		t.Fatalf("capture database TLS diagnostics: %v", captureErr)
	}
	if resolveErr != nil {
		t.Fatalf("resolveDatabaseSSLPaths() error = %v, want nil", resolveErr)
	}
	if cfg.Server.Database.Driver != "invalid" {
		t.Fatalf("database driver = %q, want invalid for maintenance", cfg.Server.Database.Driver)
	}
	if strings.Count(diagnostics, "ERROR:") != 1 || !strings.Contains(diagnostics, "db.sslmode") || !strings.Contains(diagnostics, "db.ssl_ca") {
		t.Fatalf("database TLS diagnostics = %q, want one error naming both keys", diagnostics)
	}
	if strings.Contains(diagnostics, "ca.pem") {
		t.Fatalf("database TLS diagnostics exposed the configured path: %q", diagnostics)
	}
}

func TestDatabaseClientCertificateConflictDoesNotStopConfigurationLoad(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Database.Driver = "postgres"
	cfg.Server.Database.SSLMode = "disable"
	cfg.Server.Database.SSLCert = "client.pem"
	cfg.Server.Database.SSLKey = "client.key"
	cfg.Runtime.ConfigDir = t.TempDir()
	if err := resolveDatabaseSSLPaths(cfg); err != nil {
		t.Fatalf("resolveDatabaseSSLPaths() error = %v, want nil", err)
	}
	if cfg.Server.Database.Driver != "invalid" {
		t.Fatalf("database driver = %q, want invalid for maintenance", cfg.Server.Database.Driver)
	}
}

func TestIncompleteDatabaseTLSCertificateDoesNotStopConfigurationLoad(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Database.Driver = "postgres"
	cfg.Server.Database.SSLCert = "client.pem"
	cfg.Runtime.ConfigDir = t.TempDir()
	if err := resolveDatabaseSSLPaths(cfg); err != nil {
		t.Fatalf("resolveDatabaseSSLPaths() error = %v, want nil", err)
	}
	if cfg.Server.Database.Driver != "invalid" {
		t.Fatalf("database driver = %q, want invalid for maintenance", cfg.Server.Database.Driver)
	}
}

func TestLibSQLTLSIgnoresCAAndResolvesClientCertificateFiles(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal("create TLS directory:", err)
	}
	for _, name := range []string{"ca.pem", "client.pem", "client.key"} {
		if err := os.WriteFile(filepath.Join(sslDir, name), []byte("test material"), 0600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	cfg := DefaultAppConfig()
	cfg.Server.Database.Driver = "libsql"
	cfg.Server.Database.URL = "libsql://db.example.invalid"
	cfg.Server.Database.SSLCA = "ca.pem"
	cfg.Server.Database.SSLCert = "client.pem"
	cfg.Server.Database.SSLKey = "client.key"
	cfg.Runtime.ConfigDir = configDir
	diagnostics, err := captureConfigWarnings(t, func() {
		if resolveErr := resolveDatabaseSSLPaths(cfg); resolveErr != nil {
			t.Errorf("resolveDatabaseSSLPaths() error: %v", resolveErr)
		}
	})
	if err != nil {
		t.Fatalf("resolveDatabaseSSLPaths() error: %v", err)
	}
	if strings.Count(diagnostics, "Warning:") != 1 || !strings.Contains(diagnostics, "db.ssl_ca") || !strings.Contains(diagnostics, "ignoring it") {
		t.Fatalf("libSQL CA diagnostic = %q, want one warning naming db.ssl_ca", diagnostics)
	}
	if cfg.Server.Database.Driver != "libsql" {
		t.Fatalf("database driver = %q, want libsql", cfg.Server.Database.Driver)
	}
	if cfg.Server.Database.SSLMode != "" || cfg.Server.Database.SSLCA != "" {
		t.Fatalf("libSQL TLS settings = mode %q, CA %q; want default system trust and no per-connection CA", cfg.Server.Database.SSLMode, cfg.Server.Database.SSLCA)
	}
	for key, path := range map[string]string{
		"db.ssl_cert": cfg.Server.Database.SSLCert,
		"db.ssl_key":  cfg.Server.Database.SSLKey,
	} {
		if filepath.Dir(path) != sslDir {
			t.Errorf("%s resolved to %q, want a file under config_dir/ssl", key, path)
		}
	}
}

func TestLibSQLTLSRejectsDisabledTLSForSecureURL(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Database.Driver = "libsql"
	cfg.Server.Database.URL = "libsql://db.example.invalid"
	cfg.Server.Database.SSLMode = "disable"
	cfg.Runtime.ConfigDir = t.TempDir()
	if err := resolveDatabaseSSLPaths(cfg); err != nil {
		t.Fatalf("resolveDatabaseSSLPaths() error: %v", err)
	}
	if cfg.Server.Database.Driver != "invalid" {
		t.Fatalf("database driver = %q, want invalid so startup remains in maintenance", cfg.Server.Database.Driver)
	}
}

func TestLibSQLTLSRejectsClientCertificatesForPlainHTTPURL(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Database.Driver = "libsql"
	cfg.Server.Database.URL = "http://127.0.0.1:8080"
	cfg.Server.Database.SSLCert = "client.pem"
	cfg.Server.Database.SSLKey = "client.key"
	cfg.Runtime.ConfigDir = t.TempDir()
	if err := resolveDatabaseSSLPaths(cfg); err != nil {
		t.Fatalf("resolveDatabaseSSLPaths() error: %v", err)
	}
	if cfg.Server.Database.Driver != "invalid" {
		t.Fatalf("database driver = %q, want invalid so startup remains in maintenance", cfg.Server.Database.Driver)
	}
}

func TestInvalidSQLiteDatabaseURLRequiresMaintenance(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	cfg := DefaultAppConfig()
	cfg.Server.Database.Driver = "sqlite"
	cfg.Server.Database.URL = "server.db?mode=ro"
	cfg.Runtime.DataDir = dataDir
	var resolveErr error
	diagnostics, captureErr := captureConfigWarnings(t, func() {
		resolveErr = resolveLoadedDatabasePaths(cfg, dataDir)
	})
	if captureErr != nil {
		t.Fatalf("capture database URL diagnostics: %v", captureErr)
	}
	if resolveErr != nil {
		t.Fatalf("resolveLoadedDatabasePaths() error = %v, want nil", resolveErr)
	}
	if cfg.Server.Database.Driver != "invalid" {
		t.Fatalf("database driver = %q, want invalid so startup enters maintenance", cfg.Server.Database.Driver)
	}
	if cfg.Server.Database.URL != "server.db?mode=ro" {
		t.Fatalf("database URL = %q, want the rejected value preserved for diagnosis", cfg.Server.Database.URL)
	}
	if strings.Count(diagnostics, "ERROR:") != 1 || !strings.Contains(diagnostics, "db.url: invalid SQLite database URL") {
		t.Fatalf("database URL diagnostics = %q, want one error naming db.url", diagnostics)
	}
	if strings.Contains(diagnostics, "server.db?mode=ro") {
		t.Fatalf("database URL diagnostics exposed the rejected value: %q", diagnostics)
	}
}

func TestInvalidSQLiteDatabaseURLReloadRemainsInvalidUntilRestart(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	cfg := DefaultAppConfig()
	cfg.Server.Database.Driver = "sqlite"
	cfg.Server.Database.URL = "server.db?mode=ro"
	if err := resolveReloadDatabasePath(cfg, dataDir); err != nil {
		t.Fatalf("resolveReloadDatabasePath() error = %v, want nil", err)
	}
	if cfg.Server.Database.Driver != "invalid" {
		t.Fatalf("database driver = %q, want invalid pending restart", cfg.Server.Database.Driver)
	}
	if cfg.Server.Database.URL != "server.db?mode=ro" {
		t.Fatalf("database URL = %q, want the rejected value preserved for diagnosis", cfg.Server.Database.URL)
	}
}
