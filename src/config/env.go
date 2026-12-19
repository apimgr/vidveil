// SPDX-License-Identifier: MIT
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

func seedFirstRunEnvironment(cfg *AppConfig) {
	if cfg == nil {
		return
	}
	seedFirstRunApplicationEnvironment(cfg)
	seedFirstRunSMTPEnvironment(cfg)
	seedFirstRunDatabaseEnvironment(cfg)
	seedFirstRunCacheEnvironment(cfg)
}

func seedFirstRunApplicationEnvironment(cfg *AppConfig) {
	if value, ok := os.LookupEnv("I2P_ENABLED"); ok {
		cfg.Server.I2P.Enabled = ParseBoolOrDefault("I2P_ENABLED", value, cfg.Server.I2P.Enabled)
	}
	if value := os.Getenv("APPLICATION_NAME"); value != "" {
		cfg.Server.Branding.Title = value
	}
	if value := os.Getenv("APPLICATION_TAGLINE"); value != "" {
		cfg.Server.Branding.Tagline = value
	}
}

func seedFirstRunDatabaseEnvironment(cfg *AppConfig) {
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
		seedFirstRunDatabaseURL(cfg, databaseURL)
		return
	}
	clearDatabaseURLForSeparateEnvironment(cfg)
	seedFirstRunSeparateDatabaseEnvironment(cfg, requestedDriver)
}

func seedFirstRunDatabaseURL(cfg *AppConfig, databaseURL string) {
	cfg.Server.Database.URL = databaseURL
	if driver := databaseDriverForURL(databaseURL); driver != "" {
		cfg.Server.Database.Driver = driver
	} else {
		// Preserve rejected URLs as a remote connection target so startup
		// enters database maintenance instead of silently creating SQLite.
		cfg.Server.Database.Driver = "libsql"
	}
	normalizeLibSQLConnectionURL(&cfg.Server.Database)
	warnIgnoredDatabaseSettings()
}

func clearDatabaseURLForSeparateEnvironment(cfg *AppConfig) {
	for _, name := range []string{"DB_TYPE", "DATABASE_DRIVER", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		if os.Getenv(name) != "" {
			cfg.Server.Database.URL = ""
			return
		}
	}
}

func seedFirstRunSeparateDatabaseEnvironment(cfg *AppConfig, requestedDriver string) {
	if requestedDriver != "" {
		cfg.Server.Database.Driver = normalizeDatabaseDriver(requestedDriver)
	}
	if host := strings.TrimSpace(os.Getenv("DB_HOST")); host != "" {
		seedFirstRunDatabaseHost(cfg, requestedDriver, host)
	}
	if value := strings.TrimSpace(os.Getenv("DB_PORT")); value != "" {
		cfg.Server.Database.Port = value
	}
	if value := os.Getenv("DB_NAME"); value != "" {
		cfg.Server.Database.Name = value
	}
	if value := os.Getenv("DB_USER"); value != "" {
		cfg.Server.Database.Username = value
	}
	if value := os.Getenv("DB_PASSWORD"); value != "" {
		cfg.Server.Database.Password = value
	}
	if token := os.Getenv("DB_TOKEN"); token != "" {
		cfg.Server.Database.Token = token
	}
}

func seedFirstRunDatabaseHost(cfg *AppConfig, requestedDriver, host string) {
	driver := normalizeDatabaseDriver(cfg.Server.Database.Driver)
	if requestedDriver == "" {
		if strings.HasPrefix(strings.ToLower(host), "file:") || filepath.IsAbs(host) {
			driver = "sqlite"
		} else {
			fmt.Fprintln(os.Stderr, "ERROR: DB_TYPE is required when DB_HOST is not a SQLite file path")
			driver = "invalid"
		}
	}
	switch driver {
	case "libsql":
		if !strings.Contains(host, "://") {
			host = "libsql://" + host
		}
		cfg.Server.Database.URL = host
	case "sqlite":
		if !strings.HasPrefix(strings.ToLower(host), "file:") && !filepath.IsAbs(host) {
			fmt.Fprintln(os.Stderr, "ERROR: DB_HOST for sqlite must be a file URL or absolute path")
			driver = "invalid"
		} else {
			cfg.Server.Database.URL = host
		}
	default:
		cfg.Server.Database.Host = host
	}
	cfg.Server.Database.Driver = driver
}

func seedFirstRunCacheEnvironment(cfg *AppConfig) {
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

func seedFirstRunSMTPEnvironment(cfg *AppConfig) {
	if value := os.Getenv("SMTP_HOST"); value != "" {
		cfg.Server.Notifications.Email.SMTP.Host = value
	}
	if raw := strings.TrimSpace(os.Getenv("SMTP_PORT")); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value >= 1 && value <= 65535 {
			cfg.Server.Notifications.Email.SMTP.Port = value
		} else {
			fmt.Fprintln(os.Stderr, "Warning: SMTP_PORT: notify.email.smtp_port: invalid value; using default")
		}
	}
	if value := os.Getenv("SMTP_USERNAME"); value != "" {
		cfg.Server.Notifications.Email.SMTP.Username = value
	}
	if value := os.Getenv("SMTP_PASSWORD"); value != "" {
		cfg.Server.Notifications.Email.SMTP.Password = value
	}
	if value := os.Getenv("SMTP_TLS"); value != "" {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "auto", "starttls", "tls", "none":
			cfg.Server.Notifications.Email.SMTP.TLS = strings.ToLower(strings.TrimSpace(value))
		default:
			fmt.Fprintln(os.Stderr, "Warning: SMTP_TLS: notify.email.smtp_tls: invalid value; using default")
		}
	}
	if value := os.Getenv("SMTP_FROM_NAME"); value != "" {
		cfg.Server.Notifications.Email.From.Name = value
	}
	if value := os.Getenv("SMTP_FROM_EMAIL"); value != "" {
		cfg.Server.Notifications.Email.From.Email = value
	}
}

func databaseDriverForURL(raw string) string {
	if separator := strings.Index(raw, "://"); separator > 0 {
		switch strings.ToLower(raw[:separator]) {
		case "libsql", "https", "http":
			return "libsql"
		case "postgres", "postgresql":
			return "postgres"
		case "mysql", "mariadb":
			return "mysql"
		case "sqlserver", "mssql":
			return "mssql"
		case "sqlite", "sqlite2", "sqlite3", "file":
			return "sqlite"
		default:
			return ""
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return databaseDriverForNativeConnection(raw)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "libsql", "https", "http":
		return "libsql"
	case "postgres", "postgresql":
		return "postgres"
	case "mysql", "mariadb":
		return "mysql"
	case "sqlserver", "mssql":
		return "mssql"
	case "sqlite", "sqlite2", "sqlite3", "file":
		return "sqlite"
	default:
		if parsed.Scheme == "" {
			if driver := databaseDriverForNativeConnection(raw); driver != "" {
				return driver
			}
			if !strings.Contains(raw, "=") {
				return "sqlite"
			}
		}
		return ""
	}
}

func normalizeLibSQLConnectionURL(database *DatabaseConfig) {
	if database == nil || normalizeDatabaseDriver(database.Driver) != "libsql" {
		return
	}
	parsed, err := url.Parse(database.URL)
	if err != nil || parsed.RawQuery == "" {
		return
	}
	query := parsed.Query()
	unknown := make([]string, 0, len(query))
	for key, values := range query {
		switch strings.ToLower(key) {
		case "authtoken", "auth_token", "jwt":
			if len(values) > 0 && values[len(values)-1] != "" {
				database.Token = values[len(values)-1]
			}
			query.Del(key)
		default:
			unknown = append(unknown, key)
			query.Del(key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		fmt.Fprintf(os.Stderr, "Warning: db.url: removed unsupported libSQL URL options: %s\n", strings.Join(unknown, ", "))
	}
	parsed.RawQuery = query.Encode()
	database.URL = parsed.String()
}

func databaseDriverForNativeConnection(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}
	if regexp.MustCompile(`(?i)(?:^|;)\s*(?:server|data source)\s*=`).MatchString(value) {
		return "mssql"
	}
	if regexp.MustCompile(`(?i)(?:^|\s)(?:host|hostaddr)\s*=`).MatchString(value) && regexp.MustCompile(`(?i)(?:^|\s)(?:dbname|database)\s*=`).MatchString(value) {
		return "postgres"
	}
	return ""
}

var nativePasswordValuePattern = regexp.MustCompile(`(?i)(\bpassword\s*=\s*)(?:\{[^}]*\}|\x27[^\x27]*\x27|[^\s;]+)`)

func nativeConnectionHasPassword(raw string) bool {
	return nativePasswordValuePattern.MatchString(raw)
}

func redactNativeConnectionPassword(raw string) string {
	return nativePasswordValuePattern.ReplaceAllString(raw, `${1}********`)
}

func normalizeDatabaseDriver(driver string) string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "libsql", "turso":
		return "libsql"
	case "postgres", "pgsql", "postgresql":
		return "postgres"
	case "mysql", "mariadb":
		return "mysql"
	case "mssql":
		return "mssql"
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

func warnChangedConnectionEnvironment(cfg *AppConfig) {
	if cfg == nil {
		return
	}
	var databaseNames []string
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DATABASE_DRIVER", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		value, set := os.LookupEnv(name)
		if set && value != "" && !databaseEnvironmentMatches(cfg.Server.Database, name, value) {
			databaseNames = append(databaseNames, name)
		}
	}
	if len(databaseNames) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: init-only database environment variables differ from saved configuration and were ignored: %s\n", strings.Join(databaseNames, ", "))
	}
	var cacheNames []string
	for _, name := range []string{"CACHE_URL", "CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD"} {
		value, set := os.LookupEnv(name)
		if set && value != "" && !cacheEnvironmentMatches(cfg.Server.Cache, name, value) {
			cacheNames = append(cacheNames, name)
		}
	}
	if len(cacheNames) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: init-only cache environment variables differ from saved configuration and were ignored: %s\n", strings.Join(cacheNames, ", "))
	}
}

func databaseEnvironmentMatches(saved DatabaseConfig, name, value string) bool {
	switch name {
	case "DATABASE_URL":
		candidate := DatabaseConfig{Driver: databaseDriverForURL(value), URL: value}
		if candidate.Driver == "" {
			candidate.Driver = "invalid"
		}
		if normalizeDatabaseDriver(candidate.Driver) == "libsql" {
			candidate.Token = libSQLTokenFromURL(candidate.URL)
			candidate.URL = stripLibSQLURLOptions(candidate.URL)
		}
		return candidate.URL == saved.URL && candidate.Token == saved.Token
	case "DB_TYPE", "DATABASE_DRIVER":
		return normalizeDatabaseDriver(value) == normalizeDatabaseDriver(saved.Driver)
	case "DB_HOST":
		return value == saved.Host
	case "DB_PORT":
		return value == saved.Port
	case "DB_NAME":
		return value == saved.Name
	case "DB_USER":
		return value == saved.Username
	case "DB_PASSWORD":
		return value == saved.Password
	case "DB_TOKEN":
		return value == saved.Token
	default:
		return true
	}
}

func cacheEnvironmentMatches(saved CacheConfig, name, value string) bool {
	switch name {
	case "CACHE_URL":
		return value == saved.URL
	case "CACHE_TYPE":
		return strings.EqualFold(strings.TrimSpace(value), saved.Type)
	case "CACHE_HOST":
		return value == saved.Host
	case "CACHE_PORT":
		port, err := strconv.Atoi(value)
		return err == nil && port == saved.Port
	case "CACHE_DB":
		database, err := strconv.Atoi(value)
		return err == nil && database == saved.DB
	case "CACHE_USER":
		return value == saved.Username
	case "CACHE_PASSWORD":
		return value == saved.Password
	default:
		return true
	}
}

func libSQLTokenFromURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	for key, values := range parsed.Query() {
		switch strings.ToLower(key) {
		case "authtoken", "auth_token", "jwt":
			if len(values) > 0 {
				return values[len(values)-1]
			}
		}
	}
	return ""
}

func stripLibSQLURLOptions(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	return parsed.String()
}
