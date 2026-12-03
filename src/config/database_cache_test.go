// SPDX-License-Identifier: MIT
package config

import (
	"path/filepath"
	"testing"
)

func TestDatabaseReadCacheDefaultsAndValidation(t *testing.T) {
	defaults := DefaultAppConfig().Server.Database
	if defaults.Cache.Enabled {
		t.Fatal("database read cache must be disabled by default")
	}
	if defaults.Cache.Path != "{data_dir}/db/cache.db" || defaults.Cache.SyncInterval != "30s" || defaults.Cache.MaxAge != "1h" {
		t.Fatalf("unexpected database read cache defaults: %#v", defaults.Cache)
	}
	cfg := defaults
	cfg.Driver = "libsql"
	cfg.Cache.Enabled = true
	cfg.Cache.OfflineMode = nil
	validateDatabaseConfig(&cfg, defaults)
	if cfg.Cache.OfflineMode == nil || !*cfg.Cache.OfflineMode {
		t.Fatal("offline_mode must default to true for an enabled cache")
	}
	cfg = defaults
	cfg.Cache.Enabled = true
	validateDatabaseConfig(&cfg, defaults)
	if cfg.Cache.Enabled {
		t.Fatal("SQLite must not enable a remote database read cache")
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
