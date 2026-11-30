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
