// SPDX-License-Identifier: MIT
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func seedFirstRunEnvironment(cfg *AppConfig) {
	if cfg == nil {
		return
	}
	if value := os.Getenv("APPLICATION_NAME"); value != "" {
		cfg.Server.Branding.Title = value
	}
	if value := os.Getenv("APPLICATION_TAGLINE"); value != "" {
		cfg.Server.Branding.Tagline = value
	}

	databaseURL := os.Getenv("DATABASE_URL")
	requestedDriver := strings.TrimSpace(os.Getenv("DB_TYPE"))
	legacyDriver := strings.TrimSpace(os.Getenv("DATABASE_DRIVER"))
	if requestedDriver != "" && legacyDriver != "" && normalizeDatabaseDriver(requestedDriver) != normalizeDatabaseDriver(legacyDriver) {
		fmt.Fprintln(os.Stderr, "Warning: DB_TYPE takes precedence over DATABASE_DRIVER")
	}
	if requestedDriver == "" {
		requestedDriver = legacyDriver
	}
	if databaseURL != "" {
		cfg.Server.Database.URL = databaseURL
		if driver := databaseDriverForURL(databaseURL); driver != "" {
			if requestedDriver != "" && normalizeDatabaseDriver(requestedDriver) != driver {
				fmt.Fprintln(os.Stderr, "Warning: DATABASE_URL scheme selects the database driver; DB_TYPE is ignored")
			}
			cfg.Server.Database.Driver = driver
		} else {
			// Preserve rejected URLs as a remote connection target so startup
			// enters database maintenance instead of silently creating SQLite.
			cfg.Server.Database.Driver = "libsql"
		}
		warnIgnoredDatabaseSettings()
	} else {
		if requestedDriver != "" {
			cfg.Server.Database.Driver = normalizeDatabaseDriver(requestedDriver)
		}
		if host := strings.TrimSpace(os.Getenv("DB_HOST")); host != "" {
			driver := normalizeDatabaseDriver(cfg.Server.Database.Driver)
			if requestedDriver == "" {
				if strings.HasPrefix(strings.ToLower(host), "file:") || filepath.IsAbs(host) {
					driver = "sqlite"
				} else {
					fmt.Fprintln(os.Stderr, "Error: DB_TYPE is required when DB_HOST is not a SQLite file path")
					driver = "libsql"
				}
			}
			switch driver {
			case "libsql":
				if !strings.Contains(host, "://") {
					host = "libsql://" + host
				}
			case "sqlite":
				if !strings.HasPrefix(strings.ToLower(host), "file:") && !filepath.IsAbs(host) {
					fmt.Fprintln(os.Stderr, "Error: DB_HOST for sqlite must be a file URL or absolute path")
					driver = "libsql"
				}
			}
			cfg.Server.Database.Driver = driver
			cfg.Server.Database.URL = host
		}
		if token := os.Getenv("DB_TOKEN"); token != "" {
			cfg.Server.Database.Token = token
		}
		warnUnsupportedDatabaseSettings()
	}

	if cacheURL := os.Getenv("CACHE_URL"); cacheURL != "" {
		cfg.Server.Cache.URL = cacheURL
		cfg.Server.Cache.Host = ""
		cfg.Server.Cache.Port = 0
		if cacheType := cacheTypeForURL(cacheURL); cacheType != "" {
			cfg.Server.Cache.Type = cacheType
		}
		warnIgnoredCacheSettings()
	} else {
		cacheType := strings.TrimSpace(os.Getenv("CACHE_TYPE"))
		cacheHost := strings.TrimSpace(os.Getenv("CACHE_HOST"))
		if cacheType != "" {
			cfg.Server.Cache.Type = strings.ToLower(cacheType)
		}
		if cacheHost != "" {
			if strings.HasPrefix(strings.ToLower(cacheHost), "unix://") {
				cfg.Server.Cache.Host = cacheHost
				cfg.Server.Cache.Type = "valkey"
			} else {
				cfg.Server.Cache.Host = cacheHost
				if cacheType == "" {
					cfg.Server.Cache.Type = "valkey"
				}
			}
		}
		if raw := strings.TrimSpace(os.Getenv("CACHE_PORT")); raw != "" && !strings.HasPrefix(strings.ToLower(cacheHost), "unix://") {
			if value, err := strconv.Atoi(raw); err == nil && value >= 1 && value <= 65535 {
				cfg.Server.Cache.Port = value
			} else {
				fmt.Fprintln(os.Stderr, "Warning: ignoring invalid CACHE_PORT")
			}
		}
		if raw := strings.TrimSpace(os.Getenv("CACHE_DB")); raw != "" {
			if value, err := strconv.Atoi(raw); err == nil && value >= 0 {
				cfg.Server.Cache.DB = value
			} else {
				fmt.Fprintln(os.Stderr, "Warning: ignoring invalid CACHE_DB")
			}
		}
		if value := os.Getenv("CACHE_USER"); value != "" {
			cfg.Server.Cache.Username = value
		}
		if value := os.Getenv("CACHE_PASSWORD"); value != "" {
			cfg.Server.Cache.Password = value
		}
	}
}

func databaseDriverForURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "libsql", "libsqls", "turso":
		return "libsql"
	case "sqlite", "sqlite2", "sqlite3", "file":
		return "sqlite"
	default:
		return ""
	}
}

func normalizeDatabaseDriver(driver string) string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "libsql", "turso":
		return "libsql"
	case "sqlite", "sqlite2", "sqlite3", "":
		return "sqlite"
	default:
		return strings.ToLower(strings.TrimSpace(driver))
	}
}

func cacheTypeForURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "valkey", "valkeys":
		return "valkey"
	case "redis", "rediss":
		return "redis"
	case "unix":
		return "valkey"
	default:
		return ""
	}
}

func warnUnsupportedDatabaseSettings() {
	var names []string
	for _, name := range []string{"DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		if os.Getenv(name) != "" {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: ignoring unsupported database settings: %s\n", strings.Join(names, ", "))
	}
}

func warnIgnoredDatabaseSettings() {
	var names []string
	for _, name := range []string{"DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DATABASE_DRIVER"} {
		if os.Getenv(name) != "" {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: DATABASE_URL overrides database settings: %s\n", strings.Join(names, ", "))
	}
}

func warnIgnoredCacheSettings() {
	var names []string
	for _, name := range []string{"CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD"} {
		if os.Getenv(name) != "" {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: CACHE_URL overrides cache settings: %s\n", strings.Join(names, ", "))
	}
}

func applyRuntimeEnvironmentOverrides(cfg *AppConfig) {
	if cfg == nil {
		return
	}
	value, ok := os.LookupEnv("I2P_ENABLED")
	if !ok {
		return
	}
	cfg.Server.I2P.Enabled = ParseBoolOrDefault("I2P_ENABLED", value, cfg.Server.I2P.Enabled)
}
