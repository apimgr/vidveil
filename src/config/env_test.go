// SPDX-License-Identifier: MIT
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirstRunEnvironmentIsSeededAndThenIgnored(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("APPLICATION_NAME", "First Run Name")
	t.Setenv("APPLICATION_TAGLINE", "First Run Tagline")
	t.Setenv("DATABASE_URL", "libsql://db.invalid?authToken=database-credential")
	t.Setenv("DATABASE_DRIVER", "libsql")
	t.Setenv("DB_TYPE", "")
	t.Setenv("DB_HOST", "")
	t.Setenv("DB_TOKEN", "")
	t.Setenv("DB_PORT", "")
	t.Setenv("DB_NAME", "")
	t.Setenv("DB_USER", "")
	t.Setenv("DB_PASSWORD", "")
	t.Setenv("CACHE_URL", "valkey://cache-user:cache-credential@cache.invalid:6379/0")
	t.Setenv("CACHE_TYPE", "")
	t.Setenv("CACHE_HOST", "")
	t.Setenv("CACHE_PORT", "")
	t.Setenv("CACHE_DB", "")
	t.Setenv("CACHE_USER", "")
	t.Setenv("CACHE_PASSWORD", "")

	first, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load first-run config: %v", err)
	}
	if first.Server.Branding.Title != "First Run Name" || first.Server.Branding.Tagline != "First Run Tagline" {
		t.Fatal("first-run branding values were not loaded")
	}
	if first.Server.Database.Driver != "libsql" || first.Server.Database.URL != "libsql://db.invalid?authToken=database-credential" {
		t.Fatal("first-run database connection was not loaded")
	}
	if first.Server.Cache.Type != "valkey" || first.Server.Cache.URL != "valkey://cache-user:cache-credential@cache.invalid:6379/0" {
		t.Fatal("first-run cache connection was not loaded")
	}
	serverData, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatalf("read server config: %v", err)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets config: %v", err)
	}
	brandingData, err := os.ReadFile(filepath.Join(configDir, "yaml.d", "branding.yml"))
	if err != nil {
		t.Fatalf("read branding drop-in: %v", err)
	}
	if strings.Contains(string(serverData), "database-credential") || strings.Contains(string(serverData), "cache-credential") {
		t.Fatal("connection credentials were written to server.yml")
	}
	if !strings.Contains(string(secretsData), "database-credential") || !strings.Contains(string(secretsData), "cache-credential") {
		t.Fatal("connection credentials were not persisted to secrets.yml")
	}
	if !strings.Contains(string(brandingData), "First Run Name") || !strings.Contains(string(brandingData), "First Run Tagline") {
		t.Fatal("first-run branding values were not persisted")
	}

	t.Setenv("APPLICATION_NAME", "Changed Environment Name")
	t.Setenv("APPLICATION_TAGLINE", "Changed Environment Tagline")
	t.Setenv("DATABASE_URL", "libsql://other.invalid?authToken=changed")
	t.Setenv("DATABASE_DRIVER", "sqlite")
	t.Setenv("CACHE_URL", "redis://other.invalid:6379/1")
	portOverride := "64000"
	if first.Server.Port == portOverride {
		portOverride = "64001"
	}
	t.Setenv("VIDVEIL_SERVER_PORT", portOverride)
	second, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
	if second.Server.Branding.Title != "First Run Name" || second.Server.Branding.Tagline != "First Run Tagline" {
		t.Fatal("init-only branding environment variables replaced persisted values")
	}
	if second.Server.Database.Driver != "libsql" || second.Server.Database.URL != first.Server.Database.URL {
		t.Fatal("init-only database environment variables replaced persisted values")
	}
	if second.Server.Cache.Type != "valkey" || second.Server.Cache.URL != first.Server.Cache.URL {
		t.Fatal("init-only cache environment variables replaced persisted values")
	}
	if second.Server.Port != first.Server.Port {
		t.Fatal("unlisted VIDVEIL_SERVER_PORT override changed persisted server.port")
	}
}

func TestRuntimeEnvironmentOverridesOnlyI2PSetting(t *testing.T) {
	t.Setenv("I2P_ENABLED", "yes")
	t.Setenv("VIDVEIL_SERVER_PORT", "64999")
	cfg := DefaultAppConfig()
	cfg.Server.Port = "64998"
	applyRuntimeEnvironmentOverrides(cfg)
	if !cfg.Server.I2P.Enabled {
		t.Fatal("I2P_ENABLED did not enable I2P")
	}
	if cfg.Server.Port != "64998" {
		t.Fatal("unlisted environment variable changed server.port")
	}
}

func TestFirstRunDatabaseSeparateSettingsAndUnixCacheURL(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DATABASE_DRIVER", "")
	t.Setenv("DB_TYPE", "libsql")
	t.Setenv("DB_HOST", "db.invalid")
	t.Setenv("DB_TOKEN", "private-token")
	t.Setenv("DB_PORT", "")
	t.Setenv("DB_NAME", "")
	t.Setenv("DB_USER", "")
	t.Setenv("DB_PASSWORD", "")
	t.Setenv("CACHE_URL", "unix:///run/valkey/valkey.sock")
	t.Setenv("CACHE_TYPE", "")
	t.Setenv("CACHE_HOST", "")
	t.Setenv("CACHE_PORT", "")
	t.Setenv("CACHE_DB", "")
	t.Setenv("CACHE_USER", "")
	t.Setenv("CACHE_PASSWORD", "")

	cfg, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load first-run config: %v", err)
	}
	if cfg.Server.Database.Driver != "libsql" || cfg.Server.Database.URL != "libsql://db.invalid" || cfg.Server.Database.Token != "private-token" {
		t.Fatalf("database settings = %#v, want libsql URL and token seeded", cfg.Server.Database)
	}
	if cfg.Server.Cache.Type != "valkey" || cfg.Server.Cache.URL != "unix:///run/valkey/valkey.sock" {
		t.Fatalf("cache settings = %#v, want Unix socket URL on valkey", cfg.Server.Cache)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets config: %v", err)
	}
	if !strings.Contains(string(secretsData), "private-token") {
		t.Fatal("database token was not persisted to secrets.yml")
	}
}

func TestFirstRunRejectedDatabaseURLDoesNotSelectSQLite(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("DATABASE_URL", "jdbc:sqlserver://db.invalid;databaseName=vidveil")
	for _, name := range []string{"DATABASE_DRIVER", "DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		t.Setenv(name, "")
	}
	t.Setenv("CACHE_URL", "")
	for _, name := range []string{"CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD"} {
		t.Setenv(name, "")
	}

	cfg, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load first-run config: %v", err)
	}
	if cfg.Server.Database.Driver != "libsql" || cfg.Server.Database.URL != "jdbc:sqlserver://db.invalid;databaseName=vidveil" {
		t.Fatalf("rejected URL was replaced or selected SQLite: %#v", cfg.Server.Database)
	}
}

func TestFirstRunCacheSeparateSettings(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	for _, name := range []string{"DATABASE_URL", "DATABASE_DRIVER", "DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "CACHE_URL"} {
		t.Setenv(name, "")
	}
	t.Setenv("CACHE_TYPE", "redis")
	t.Setenv("CACHE_HOST", "cache.internal")
	t.Setenv("CACHE_PORT", "6380")
	t.Setenv("CACHE_DB", "2")
	t.Setenv("CACHE_USER", "cache-user")
	t.Setenv("CACHE_PASSWORD", "cache-secret")

	cfg, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load first-run config: %v", err)
	}
	cache := cfg.Server.Cache
	if cache.Type != "redis" || cache.URL != "" || cache.Host != "cache.internal" || cache.Port != 6380 || cache.DB != 2 || cache.Username != "cache-user" || cache.Password != "cache-secret" {
		t.Fatalf("cache settings = %#v, want all CACHE_* values", cache)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets config: %v", err)
	}
	if !strings.Contains(string(secretsData), "cache-secret") {
		t.Fatal("cache password was not persisted to secrets.yml")
	}
}

func TestFirstRunCacheUnixSocketHostRetainsCredentialsAndDatabase(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	for _, name := range []string{"DATABASE_URL", "DATABASE_DRIVER", "DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "CACHE_URL", "CACHE_TYPE"} {
		t.Setenv(name, "")
	}
	t.Setenv("CACHE_HOST", "unix:///run/valkey/valkey.sock")
	t.Setenv("CACHE_PORT", "6380")
	t.Setenv("CACHE_DB", "2")
	t.Setenv("CACHE_USER", "cache-user")
	t.Setenv("CACHE_PASSWORD", "cache-secret")

	cfg, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load first-run config: %v", err)
	}
	cache := cfg.Server.Cache
	if cache.Type != "valkey" || cache.URL != "" || cache.Host != "unix:///run/valkey/valkey.sock" || cache.Port != 6379 || cache.DB != 2 || cache.Username != "cache-user" || cache.Password != "cache-secret" {
		t.Fatalf("cache settings = %#v, want Unix socket host with credentials/database and default port", cache)
	}
}
