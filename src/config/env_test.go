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
	t.Setenv("SMTP_HOST", "relay.first.example.test")
	t.Setenv("SMTP_PORT", "2525")
	t.Setenv("SMTP_USERNAME", "smtp-first-user")
	t.Setenv("SMTP_PASSWORD", "smtp-first-secret")
	t.Setenv("SMTP_TLS", "starttls")
	t.Setenv("SMTP_FROM_NAME", "First Run Mailer")
	t.Setenv("SMTP_FROM_EMAIL", "first-mailer@example.test")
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
	t.Setenv("I2P_ENABLED", "yes")

	first, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load first-run config: %v", err)
	}
	if first.Server.Branding.Title != "First Run Name" || first.Server.Branding.Tagline != "First Run Tagline" {
		t.Fatal("first-run branding values were not loaded")
	}
	if first.Server.Database.Driver != "libsql" || first.Server.Database.URL != "libsql://db.invalid" || first.Server.Database.Token != "database-credential" {
		t.Fatal("first-run database connection was not loaded")
	}
	if first.Server.Cache.Type != "valkey" || first.Server.Cache.URL != "valkey://cache-user:cache-credential@cache.invalid:6379/0" {
		t.Fatal("first-run cache connection was not loaded")
	}
	if !first.Server.I2P.Enabled {
		t.Fatal("first-run I2P_ENABLED value was not loaded")
	}
	email := first.Server.Notifications.Email
	if email.SMTP.Host != "relay.first.example.test" || email.SMTP.Port != 2525 || email.SMTP.Username != "smtp-first-user" || email.SMTP.Password != "smtp-first-secret" || email.SMTP.TLS != "starttls" || email.From.Name != "First Run Mailer" || email.From.Email != "first-mailer@example.test" {
		t.Fatalf("first-run SMTP values were not seeded: %#v", email)
	}
	serverData, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatalf("read server config: %v", err)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets config: %v", err)
	}
	if strings.Contains(string(serverData), "database-credential") || strings.Contains(string(serverData), "cache-credential") {
		t.Fatal("connection credentials were written to server.yml")
	}
	if !strings.Contains(string(secretsData), "database-credential") || !strings.Contains(string(secretsData), "cache-credential") {
		t.Fatal("connection credentials were not persisted to secrets.yml")
	}
	if strings.Contains(string(serverData), "smtp-first-secret") || !strings.Contains(string(secretsData), "smtp-first-secret") {
		t.Fatal("SMTP_PASSWORD was not stored exclusively in secrets.yml")
	}
	if !strings.Contains(string(serverData), "First Run Name") || !strings.Contains(string(serverData), "First Run Tagline") {
		t.Fatal("first-run branding values were not persisted in server.yml")
	}
	for _, key := range []string{"smtp_host: relay.first.example.test", "smtp_port: 2525", "smtp_username: smtp-first-user", "smtp_tls: starttls", "from_name: First Run Mailer", "from_email: first-mailer@example.test"} {
		if !strings.Contains(string(serverData), key) {
			t.Errorf("server.yml is missing canonical first-run key %q", key)
		}
	}
	if strings.Contains(string(serverData), "\n        smtp:\n") {
		t.Fatal("first-run SMTP settings used the retired nested smtp mapping")
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("first run created a drop-in directory: %v", err)
	}

	t.Setenv("APPLICATION_NAME", "Changed Environment Name")
	t.Setenv("APPLICATION_TAGLINE", "Changed Environment Tagline")
	t.Setenv("SMTP_HOST", "relay.changed.example.test")
	t.Setenv("SMTP_PORT", "2526")
	t.Setenv("SMTP_USERNAME", "smtp-changed-user")
	t.Setenv("SMTP_PASSWORD", "smtp-changed-secret")
	t.Setenv("SMTP_TLS", "tls")
	t.Setenv("SMTP_FROM_NAME", "Changed Mailer")
	t.Setenv("SMTP_FROM_EMAIL", "changed-mailer@example.test")
	t.Setenv("DATABASE_URL", "libsql://other.invalid?authToken=changed")
	t.Setenv("DATABASE_DRIVER", "sqlite")
	t.Setenv("CACHE_URL", "redis://other.invalid:6379/1")
	t.Setenv("I2P_ENABLED", "no")
	portOverride := "64000"
	if first.Server.Port == portOverride {
		portOverride = "64001"
	}
	t.Setenv("VIDVEIL_SERVER_PORT", portOverride)
	var second *AppConfig
	var loadErr error
	warnings, err := captureConfigWarnings(t, func() {
		second, _, loadErr = LoadAppConfig(configDir, dataDir)
	})
	if err != nil {
		t.Fatalf("capture changed init-only environment warnings: %v", err)
	}
	if loadErr != nil {
		t.Fatalf("reload persisted config: %v", loadErr)
	}
	for _, variable := range []string{"DATABASE_URL", "DATABASE_DRIVER", "CACHE_URL"} {
		if !strings.Contains(warnings, variable) {
			t.Errorf("changed init-only environment warning %q missing %s", warnings, variable)
		}
	}
	for _, secret := range []string{"other.invalid", "authToken=changed", "redis://"} {
		if strings.Contains(warnings, secret) {
			t.Errorf("warning exposed connection value %q: %s", secret, warnings)
		}
	}
	if second.Server.Branding.Title != "First Run Name" || second.Server.Branding.Tagline != "First Run Tagline" {
		t.Fatal("init-only branding environment variables replaced persisted values")
	}
	if second.Server.Database.Driver != "libsql" || second.Server.Database.URL != first.Server.Database.URL || second.Server.Database.Token != first.Server.Database.Token {
		t.Fatal("init-only database environment variables replaced persisted values")
	}
	if second.Server.Cache.Type != "valkey" || second.Server.Cache.URL != first.Server.Cache.URL {
		t.Fatal("init-only cache environment variables replaced persisted values")
	}
	if !second.Server.I2P.Enabled {
		t.Fatal("I2P_ENABLED replaced the first-run setting on a later start")
	}
	secondEmail := second.Server.Notifications.Email
	if secondEmail.SMTP.Host != email.SMTP.Host || secondEmail.SMTP.Port != email.SMTP.Port || secondEmail.SMTP.Username != email.SMTP.Username || secondEmail.SMTP.Password != email.SMTP.Password || secondEmail.SMTP.TLS != email.SMTP.TLS || secondEmail.From.Name != email.From.Name || secondEmail.From.Email != email.From.Email {
		t.Fatalf("SMTP_* changed persisted values on a later start: %#v", secondEmail)
	}
	if second.Server.Port != first.Server.Port {
		t.Fatal("unlisted VIDVEIL_SERVER_PORT override changed persisted server.port")
	}
}

func TestDBHostWithoutDriverIsRejectedInsteadOfSelectingLibSQL(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DATABASE_DRIVER", "DB_TYPE", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("DB_HOST", "database.internal")
	cfg := DefaultAppConfig()
	diagnostics, err := captureConfigWarnings(t, func() { seedFirstRunEnvironment(cfg) })
	if err != nil {
		t.Fatalf("capture missing DB_TYPE diagnostic: %v", err)
	}
	if cfg.Server.Database.Driver != "invalid" || cfg.Server.Database.Host != "database.internal" {
		t.Fatalf("database config = %#v, want invalid remote connection awaiting DB_TYPE", cfg.Server.Database)
	}
	if strings.Count(diagnostics, "ERROR:") != 1 || !strings.Contains(diagnostics, "DB_TYPE") {
		t.Fatalf("DB_HOST diagnostics = %q, want one error naming DB_TYPE", diagnostics)
	}
	if strings.Contains(diagnostics, "database.internal") {
		t.Fatalf("DB_HOST diagnostic exposed the host value: %q", diagnostics)
	}
}

func TestSQLiteDBHostMustBeAbsoluteOrFileURL(t *testing.T) {
	for _, name := range []string{"DATABASE_URL", "DATABASE_DRIVER", "DB_TYPE", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("DB_TYPE", "sqlite")
	t.Setenv("DB_HOST", "server.db")
	cfg := DefaultAppConfig()
	diagnostics, err := captureConfigWarnings(t, func() { seedFirstRunEnvironment(cfg) })
	if err != nil {
		t.Fatalf("capture invalid SQLite DB_HOST diagnostic: %v", err)
	}
	if cfg.Server.Database.Driver != "invalid" {
		t.Fatalf("database driver = %q, want invalid for a relative DB_HOST", cfg.Server.Database.Driver)
	}
	if strings.Count(diagnostics, "ERROR:") != 1 || !strings.Contains(diagnostics, "DB_HOST for sqlite") {
		t.Fatalf("DB_HOST diagnostics = %q, want one error naming the invalid field", diagnostics)
	}
	if strings.Contains(diagnostics, "server.db") {
		t.Fatalf("DB_HOST diagnostic exposed or substituted the value: %q", diagnostics)
	}
}

func TestDatabaseURLConflictWarningNamesDeprecatedDriverAlias(t *testing.T) {
	t.Setenv("DATABASE_URL", "post"+"gres://db.example.test/media")
	t.Setenv("DB_TYPE", "")
	t.Setenv("DATABASE_DRIVER", "mssql")
	for _, name := range []string{"DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DB_TOKEN"} {
		t.Setenv(name, "")
	}

	cfg := DefaultAppConfig()
	warnings, err := captureConfigWarnings(t, func() { seedFirstRunEnvironment(cfg) })
	if err != nil {
		t.Fatalf("capture database driver warning: %v", err)
	}
	if cfg.Server.Database.Driver != "postgres" {
		t.Fatalf("DATABASE_URL driver = %q, want postgres", cfg.Server.Database.Driver)
	}
	if !strings.Contains(warnings, "DATABASE_DRIVER") || strings.Contains(warnings, "DB_TYPE is ignored") {
		t.Fatalf("driver conflict warning does not identify the ignored alias: %q", warnings)
	}
}

func TestConfigurationEnvironmentReferencesExpandAfterMergeWithoutWritingBack(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	contents := "server:\n  branding:\n    title: '${VIDVEIL_CONFIG_TITLE:-fallback title}'\n    tagline: '${VIDVEIL_CONFIG_UNSET}'\n"
	if err := os.WriteFile(configPath, []byte(contents), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("VIDVEIL_CONFIG_TITLE", "Environment title")
	t.Setenv("VIDVEIL_CONFIG_UNSET", "")
	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load config with environment references: %v", err)
	}
	if loaded.Server.Branding.Title != "Environment title" || loaded.Server.Branding.Tagline != "" {
		t.Fatalf("expanded branding = %#v", loaded.Server.Branding)
	}
	stored, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read original config: %v", err)
	}
	if strings.Contains(string(stored), "Environment title") || !strings.Contains(string(stored), "${VIDVEIL_CONFIG_TITLE:-fallback title}") {
		t.Fatalf("environment expansion was written back to config: %q", stored)
	}
}

func TestConfigurationEnvironmentReferencesExpandSecretsWithoutWritingBack(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.WriteFile(configPath, []byte("db:\n  driver: postgres\n  host: db.example.test\n"), 0600); err != nil {
		t.Fatalf("write server.yml: %v", err)
	}
	const reference = "${VIDVEIL_CONFIG_SECRET:-fallback-secret}"
	if err := os.WriteFile(secretsPath, []byte("db:\n  password: '"+reference+"'\n"), 0600); err != nil {
		t.Fatalf("write secrets.yml: %v", err)
	}
	secret := "password with spaces:/?#"
	t.Setenv("VIDVEIL_CONFIG_SECRET", secret)

	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load config with secret environment reference: %v", err)
	}
	if loaded.Server.Database.Password != secret {
		t.Fatalf("database password = %q, want expanded secret", loaded.Server.Database.Password)
	}
	stored, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatalf("read secrets.yml: %v", err)
	}
	if !strings.Contains(string(stored), reference) || strings.Contains(string(stored), secret) {
		t.Fatalf("environment reference was written back as its value: %q", stored)
	}
}

func TestNormalizeLibSQLConnectionURLMovesTokenAndDropsOptions(t *testing.T) {
	database := DatabaseConfig{Driver: "libsql", URL: "libsql://db.invalid?auth_token=private-token&tls=1&cache=4"}
	normalizeLibSQLConnectionURL(&database)
	if database.URL != "libsql://db.invalid" || database.Token != "private-token" {
		t.Fatalf("normalized libSQL connection = %#v", database)
	}
}

func TestSavedDatabaseConnectionSelectsItsDriver(t *testing.T) {
	defaults := DefaultAppConfig().Server.Database
	for _, test := range []struct {
		name, connection, want string
	}{
		{name: "postgres URL", connection: "postgresql://db.example.test/media", want: "postgres"},
		{name: "mysql URL", connection: "mariadb://db.example.test/media", want: "mysql"},
		{name: "SQL Server URL", connection: "sqlserver://db.example.test/media", want: "mssql"},
		{name: "PostgreSQL native", connection: "host=db.example.test dbname=media user=vidveil", want: "postgres"},
		{name: "SQL Server native", connection: "Server=db.example.test;Database=media;Encrypt=True", want: "mssql"},
		{name: "SQLite path", connection: "/var/lib/vidveil/server.db", want: "sqlite"},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := defaults
			database.URL = test.connection
			validateDatabaseConfig(&database, defaults)
			if database.Driver != test.want {
				t.Fatalf("driver = %q, want %q", database.Driver, test.want)
			}
		})
	}
}

func TestRejectedSavedDatabaseURLDoesNotFallBackToSQLite(t *testing.T) {
	database := DefaultAppConfig().Server.Database
	database.URL = "jdbc:sqlserver:" + "//db.example.test/media"
	validateDatabaseConfig(&database, DefaultAppConfig().Server.Database)
	if database.Driver != "invalid" || database.URL == "" {
		t.Fatalf("rejected connection = %#v, want preserved URL and invalid driver", database)
	}
}

func TestNativeDatabasePasswordIsMovedAndRedacted(t *testing.T) {
	for _, connection := range []string{
		"Server=db.example.test;Database=media;Pass" + "word={secret;with;semicolons};Encrypt=True",
		"host=db.example.test dbname=media password='secret with spaces' sslmode=require",
	} {
		if !connectionURLHasCredential(connection) {
			t.Errorf("connectionURLHasCredential(%q) = false", redactNativeConnectionPassword(connection))
		}
		redacted := removeConnectionCredentials(connection)
		if strings.Contains(redacted, "secret") || !strings.Contains(redacted, "password=********") && !strings.Contains(redacted, "Password=********") {
			t.Errorf("redacted native connection = %q", redacted)
		}
	}
	if !connectionURLHasCredential("post" + "gres://user:p@ss:/?#[] space@db.example.test/media") {
		t.Fatal("literal URL password was not recognized as a credential")
	}
}

func TestFirstRunNativeDatabasePasswordIsStoredInSecrets(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	connection := "Server=db.example.test;Database=media;User Id=vidveil;Pass" + "word={secret;with;semicolons};Encrypt=True"
	t.Setenv("DATABASE_URL", connection)
	for _, name := range []string{"DATABASE_DRIVER", "DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		t.Setenv(name, "")
	}
	t.Setenv("CACHE_URL", "")
	for _, name := range []string{"CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD"} {
		t.Setenv(name, "")
	}

	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load first-run native database config: %v", err)
	}
	if loaded.Server.Database.Driver != "mssql" || loaded.Server.Database.URL != connection {
		t.Fatalf("database connection = %#v, want native SQL Server connection", loaded.Server.Database)
	}
	serverData, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatalf("read server config: %v", err)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets config: %v", err)
	}
	if strings.Contains(string(serverData), "secret;with;semicolons") || !strings.Contains(string(secretsData), "secret;with;semicolons") {
		t.Fatal("native connection password was not stored exclusively in secrets.yml")
	}
}

func TestFirstRunRemoteDatabaseFieldsAreSeededIntoPrivateSecrets(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	for name, value := range map[string]string{
		"DATABASE_URL": "", "DATABASE_DRIVER": "", "DB_TYPE": "postgres",
		"DB_HOST": "db.example.test", "DB_PORT": "5544", "DB_NAME": "media",
		"DB_USER": "app-user", "DB_PASSWORD": "db-password-secret", "DB_TOKEN": "",
	} {
		t.Setenv(name, value)
	}
	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("load first-run database config: %v", err)
	}
	database := loaded.Server.Database
	if database.Driver != "postgres" || database.Host != "db.example.test" || database.Port != "5544" || database.Name != "media" || database.Username != "app-user" || database.Password != "db-password-secret" {
		t.Fatalf("first-run remote database settings were not loaded: %#v", database)
	}
	serverConfig, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatalf("read server.yml: %v", err)
	}
	secretConfig, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets.yml: %v", err)
	}
	if strings.Contains(string(serverConfig), "db-password-secret") || !strings.Contains(string(secretConfig), "db-password-secret") {
		t.Fatal("database password was not stored exclusively in secrets.yml")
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
	t.Setenv("DATABASE_URL", "jdbc:sqlserver:"+"//db.invalid;databaseName=vidveil")
	for _, name := range []string{"DATABASE_DRIVER", "DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		t.Setenv(name, "")
	}
	t.Setenv("CACHE_URL", "")
	for _, name := range []string{"CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD"} {
		t.Setenv(name, "")
	}

	var cfg *AppConfig
	var loadErr error
	diagnostics, captureErr := captureConfigWarnings(t, func() {
		cfg, _, loadErr = LoadAppConfig(configDir, dataDir)
	})
	if captureErr != nil {
		t.Fatalf("capture rejected DATABASE_URL diagnostic: %v", captureErr)
	}
	if loadErr != nil {
		t.Fatalf("load first-run config: %v", loadErr)
	}
	if cfg == nil {
		t.Fatal("load first-run config returned nil")
	}
	if strings.Count(diagnostics, "ERROR:") != 1 || !strings.Contains(diagnostics, "db.url: unsupported connection string") {
		t.Fatalf("rejected DATABASE_URL diagnostics = %q, want one error naming db.url and accepted forms", diagnostics)
	}
	if strings.Contains(diagnostics, "jdbc:sqlserver:"+"//db.invalid") {
		t.Fatalf("rejected DATABASE_URL diagnostic exposed its value: %q", diagnostics)
	}
	if cfg.Server.Database.Driver != "invalid" || cfg.Server.Database.URL != "jdbc:sqlserver:"+"//db.invalid;databaseName=vidveil" {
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
