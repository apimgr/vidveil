// SPDX-License-Identifier: MIT
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAppConfigMarshalsCanonicalSectionsAndRoundTrips(t *testing.T) {
	config := DefaultAppConfig()
	config.Server.Port = "8090"
	config.Server.Host = "tls.example.com"
	config.Server.Database.Driver = "sqlite"
	config.Server.Tor.Expose = true
	config.Server.Tor.UseNetwork = true
	config.Server.RateLimit.Read.Requests = 99
	config.Server.RateLimit.GlobalBurst = 240
	config.Server.Backup.Retention.KeepWeekly = 2
	config.Server.Update.DeferDays = 5
	config.Server.Update.CLIMinVersion = "1.2.3"
	config.Server.GeoIP.UnknownBehavior = "block"
	config.Server.Compliance.GDPR = true
	config.Server.Pages.Contact.Captcha = "hcaptcha"
	config.Server.Pages.Contact.CaptchaSiteKey = "public-key"
	config.Server.Pages.Contact.CaptchaSecretKey = "private-key"
	config.Server.CORS.AllowedOrigins = []string{"fqdn", "https://app.example.com"}
	config.Web.UI.Theme = "light"
	config.Server.Privacy.Consent.PolicyVersion = "2"
	config.ThirdParty.Maps = ThirdPartyMapsConfig{Enabled: true, Provider: "custom", TileURL: "https://maps.example.test/{z}/{x}/{y}.png", Attribution: "Map data", Proxy: true, GeocoderURL: "https://maps.example.test/geocode"}

	data, err := marshalYAML(config)
	if err != nil {
		t.Fatalf("marshal AppConfig: %v", err)
	}
	text := string(data)
	for _, expected := range []string{"server:\n  port: \"8090\"", "db:\n", "logging:\n", "metric:\n", "terminal: {}\n", "publish_address: true", "outbound: true", "limit:\n", "per_client_max: 240", "token_ops:", "daily: 1", "weekly: 2", "defer: 5", "min_version:\n", "cli: 1.2.3", "unknown: block", "standards:\n", "- gdpr", "captcha:\n", "provider: hcaptcha", "site_key: public-key", "secret_key: private-key", "web:\n", "third_party:\n", "policy_version: \"2\"", "provider: custom", "cors: fqdn,https://app.example.com"} {
		if !strings.Contains(text, expected) {
			t.Errorf("canonical YAML missing %q:\n%s", expected, text)
		}
	}
	for _, forbidden := range []string{"database:", "\nlog:\n", "metrics:\n", "output:\n", "server:\n  database:", "server:\n  tor:", "server:\n  host:", "rate_limit:", "global_burst:", "defer_days:", "cli_min_version:", "unknown_behavior:", "tor_behavior:", "captcha_site_key:", "captcha_secret_key:", "cert_path:"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("YAML contains legacy layout %q:\n%s", forbidden, text)
		}
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf("parse serialized configuration: %v", err)
	}
	warnings, err := captureConfigWarnings(t, func() {
		discardUnknownConfigKeys(document.Content[0], "server.yml")
	})
	if err != nil {
		t.Fatalf("capture serialized configuration schema warnings: %v", err)
	}
	if warnings != "" {
		t.Errorf("serialized configuration used non-canonical keys:\n%s", strings.TrimSpace(warnings))
	}

	var decoded AppConfig
	if err := UnmarshalConfigYAML(data, &decoded); err != nil {
		t.Fatalf("unmarshal canonical YAML: %v", err)
	}
	if decoded.Server.Port != "8090" || decoded.Server.Database.Driver != "sqlite" || !decoded.Server.Tor.Expose || decoded.Web.UI.Theme != "light" || strings.Join(decoded.Server.CORS.AllowedOrigins, ",") != "fqdn,https://app.example.com" || decoded.Server.Privacy.Consent.PolicyVersion != "2" || !decoded.Server.Privacy.Cookies.AnalyticsEnabled || decoded.ThirdParty.Maps.Provider != "custom" || !decoded.ThirdParty.Maps.Proxy {
		t.Fatalf("canonical values did not round trip: server=%+v db=%+v tor=%+v web=%+v", decoded.Server, decoded.Server.Database, decoded.Server.Tor, decoded.Web)
	}
}

func TestRuntimePIDPathIsNotConfigProvenance(t *testing.T) {
	cfg := DefaultAppConfig()
	applyRuntimeConfigSources(cfg, RuntimeConfig{PIDFile: "/run/vidveil/vidveil.pid", Arguments: []string{"--pid=/run/vidveil/vidveil.pid"}})
	if _, exists := cfg.configSources["server.pid"]; exists {
		t.Fatal("runtime PID path was reported as the server.pid configuration source")
	}
}

func TestSetConfigSourceLocationsClearsSourcesOnReadFailure(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 80\n"), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.Symlink(secretsPath, secretsPath); err != nil {
		t.Fatalf("create unreadable secrets symlink: %v", err)
	}
	cfg := DefaultAppConfig()
	cfg.configSources = map[string]configSourceLocation{"server.port": {File: "stale.yml", Line: 3}}
	setConfigSourceLocations(cfg, configPath, nil, true, "startup")
	if cfg.configSources != nil {
		t.Fatalf("config source locations after a read failure = %+v, want nil", cfg.configSources)
	}
}

func TestConfigSourceLocationsFollowEffectiveDropin(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	dropinPath := filepath.Join(configDir, "server.d", "20-ssl.yml")
	if err := os.MkdirAll(filepath.Dir(dropinPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("ssl:\n  min_version: TLS1.2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropinPath, []byte("ssl:\n  min_version: TLS1.3\n"), 0600); err != nil {
		t.Fatal(err)
	}

	sources, err := loadConfigSourceLocations(configPath, []string{dropinPath}, false)
	if err != nil {
		t.Fatalf("loadConfigSourceLocations(): %v", err)
	}
	want := configSourceLocation{File: dropinPath, Line: 2}
	if got := sources["ssl.min_version"]; got != want {
		t.Fatalf("source location = %+v, want %+v", got, want)
	}
	cfg := DefaultAppConfig()
	cfg.configSources = sources
	if got, want := formatConfigWarning(cfg, "ssl.min_version", "invalid value"), "Warning: "+dropinPath+":2: ssl.min_version: invalid value\n"; got != want {
		t.Fatalf("formatted warning = %q, want %q", got, want)
	}
}

func TestConfigSourceLocationsIncludeSequenceEntryKeys(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("security:\n  allowlist:\n    - cidr: invalid\n"), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}
	sources, err := loadConfigSourceLocations(configPath, nil, false)
	if err != nil {
		t.Fatalf("loadConfigSourceLocations(): %v", err)
	}
	want := configSourceLocation{File: configPath, Line: 3}
	if got := sources["security.allowlist[0].cidr"]; got != want {
		t.Fatalf("sequence item source = %+v, want %+v", got, want)
	}
}

func TestDirectoryKeysAreAcceptedAndResolveRuntimeConsumers(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "yaml-data")
	cacheDir := filepath.Join(root, "yaml-cache")
	logDir := filepath.Join(root, "yaml-log")
	backupDir := filepath.Join(root, "yaml-backup")
	for _, key := range []string{"CONFIG_DIR", "DATA_DIR", "CACHE_DIR", "LOG_DIR", "BACKUP_DIR"} {
		t.Setenv(key, "")
	}
	content := "config:\n  dir: /informational/config\ndata:\n  dir: " + dataDir + "\ncache:\n  dir: " + cacheDir + "\nlogging:\n  dir: " + logDir + "\nbackup:\n  dir: " + backupDir + "\n"
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, gotPath, err := LoadAppConfig(configDir, "")
	if err != nil {
		t.Fatalf("LoadAppConfig(): %v", err)
	}
	if gotPath != configPath || loaded.Runtime.ConfigDir != configDir || loaded.Config.Dir != "/informational/config" {
		t.Fatalf("config.dir relocated config or was rejected: path=%q runtime=%+v key=%q", gotPath, loaded.Runtime, loaded.Config.Dir)
	}
	for _, item := range []struct{ name, got, want string }{
		{"data", loaded.Runtime.DataDir, dataDir}, {"cache", loaded.Runtime.CacheDir, cacheDir},
		{"log", loaded.Runtime.LogDir, logDir}, {"backup", loaded.Runtime.BackupDir, backupDir},
	} {
		if item.got != item.want {
			t.Errorf("resolved %s directory = %q, want %q", item.name, item.got, item.want)
		}
		if info, statErr := os.Stat(item.want); statErr != nil || !info.IsDir() {
			t.Errorf("resolved %s directory was not created: %v", item.name, statErr)
		}
	}
	encoded, err := marshalYAML(loaded)
	if err != nil {
		t.Fatalf("marshal loaded config: %v", err)
	}
	if strings.Contains(string(encoded), "config:\n") {
		t.Fatalf("config.dir was written to server.yml despite locating itself: %s", encoded)
	}
}

func TestDirectoryKeyChangesAreRetainedUntilRestart(t *testing.T) {
	current, next := DefaultAppConfig(), DefaultAppConfig()
	current.Config.Dir, next.Config.Dir = "/active/config", "/pending/config"
	current.Data.Dir, next.Data.Dir = "/active/data", "/pending/data"
	current.Server.Cache.Dir, next.Server.Cache.Dir = "/active/cache", "/pending/cache"
	current.Server.Logs.Dir, next.Server.Logs.Dir = "/active/log", "/pending/log"
	current.Server.Backup.Dir, next.Server.Backup.Dir = "/active/backup", "/pending/backup"
	current.Runtime = RuntimeConfig{ConfigDir: "/active/config", DataDir: "/active/data", CacheDir: "/active/cache", LogDir: "/active/log", BackupDir: "/active/backup"}
	next.Runtime = RuntimeConfig{ConfigDir: "/pending/config", DataDir: "/pending/data", CacheDir: "/pending/cache", LogDir: "/pending/log", BackupDir: "/pending/backup"}
	want := []string{"config.dir", "data.dir", "cache.dir", "logging.dir", "backup.dir"}
	if got := preserveRestartRequiredSettings(current, next); !reflect.DeepEqual(got, want) {
		t.Fatalf("restart reasons = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(next.Runtime, current.Runtime) || next.Config.Dir != current.Config.Dir || next.Data.Dir != current.Data.Dir ||
		next.Server.Cache.Dir != current.Server.Cache.Dir || next.Server.Logs.Dir != current.Server.Logs.Dir || next.Server.Backup.Dir != current.Server.Backup.Dir {
		t.Fatalf("directory changes became active before restart: runtime=%+v config=%+v data=%+v", next.Runtime, next.Config, next.Data)
	}
}

func TestSemanticValidationWarningsNameEffectiveSource(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Mode = "invalid-mode"
	cfg.Server.Address = "not-an-ip"
	cfg.Server.APIVersion = "invalid"
	cfg.Server.Session.SameSite = "invalid"
	cfg.Server.Compression.Level = 10
	cfg.Server.Security.Allowlist = []AllowlistEntry{{CIDR: "invalid"}}
	cfg.configSources = map[string]configSourceLocation{
		"server.address":                    {File: "/config/server.yml", Line: 2},
		"server.mode":                       {File: "/config/server.yml", Line: 3},
		"server.api_version":                {File: "/config/server.d/20-api.yml", Line: 4},
		"session.same_site":                 {File: "/config/server.d/30-session.yml", Line: 5},
		"compression.level":                 {File: "/config/server.yml", Line: 6},
		"web.reports.rate_limit_per_minute": {File: "/config/server.d/40-web.yml", Line: 7},
		"security.allowlist[0].cidr":        {File: "/config/server.d/50-security.yml", Line: 8},
	}
	cfg.Web.Reports.RateLimitPerMinute = 0

	warningFile, err := os.CreateTemp(t.TempDir(), "config-semantic-warning-")
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = warningFile
	t.Cleanup(func() { os.Stderr = previousStderr })
	validateConfig(cfg)
	if err := warningFile.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := warningFile.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"/config/server.yml:2: server.address:",
		"/config/server.yml:3: server.mode:",
		"/config/server.d/20-api.yml:4: server.api_version:",
		"/config/server.d/30-session.yml:5: session.same_site:",
		"/config/server.yml:6: compression.level:",
		"/config/server.d/40-web.yml:7: web.reports.rate_limit_per_minute:",
		"/config/server.d/50-security.yml:8: security.allowlist[0].cidr:",
	} {
		if !strings.Contains(string(warnings), want) {
			t.Errorf("warning output %q does not contain %q", warnings, want)
		}
	}
	if err := warningFile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimePortOverrideShadowsWrongTypeFileValue(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: [invalid]\n"), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}

	warningFile, err := os.CreateTemp(t.TempDir(), "config-shadow-warning-")
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = warningFile
	t.Cleanup(func() { os.Stderr = previousStderr })
	cfg, _, err := LoadAppConfig(configDir, dataDir, RuntimeConfig{Port: "8080", Arguments: []string{"--port=8080"}})
	if err != nil {
		t.Fatalf("LoadAppConfig with PORT override: %v", err)
	}
	if cfg.Server.Port != "8080" {
		t.Fatalf("effective server.port = %q, want runtime override 8080", cfg.Server.Port)
	}
	if got := cfg.configSources["server.port"]; got != (configSourceLocation{File: "--port"}) {
		t.Fatalf("server.port source = %+v, want --port", got)
	}
	if err := warningFile.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := warningFile.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(warnings), "server.port") {
		t.Fatalf("shadowed file value produced a server.port warning: %q", warnings)
	}
	if err := warningFile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitFalseDaemonFlagOverridesConfig(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  daemonize: true\n"), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}
	runtimeConfig, err := ParseRuntime([]string{"--daemon=false"})
	if err != nil {
		t.Fatalf("parse explicit false daemon flag: %v", err)
	}
	if runtimeConfig.Runtime.Daemon {
		t.Fatal("runtime daemon flag = true, want explicit false")
	}
	loaded, _, err := LoadAppConfig(configDir, dataDir, runtimeConfig.Runtime)
	if err != nil {
		t.Fatalf("load config with explicit false daemon flag: %v", err)
	}
	if loaded.Server.Daemonize {
		t.Fatal("server.daemonize remained enabled despite --daemon=false")
	}
	if got := loaded.configSources["server.daemonize"].File; got != "--daemon" {
		t.Fatalf("server.daemonize source = %q, want --daemon", got)
	}
}

func TestRuntimeSourcesFollowValidFallbackAfterInvalidFlags(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: \"8123\"\n  address: \"[::]\"\n  mode: production\n"), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}
	t.Setenv("PORT", "8124")
	t.Setenv("LISTEN", "127.0.0.1")
	t.Setenv("MODE", "development")
	runtimeConfig, err := ParseRuntime([]string{"--port=invalid", "--address=invalid", "--mode=invalid"})
	if err != nil {
		t.Fatalf("ParseRuntime: %v", err)
	}
	if runtimeConfig.Runtime.PortSource != "PORT" || runtimeConfig.Runtime.AddressSource != "LISTEN" || runtimeConfig.Runtime.ModeSource != "MODE" {
		t.Fatalf("resolved runtime sources = %q/%q/%q, want PORT/LISTEN/MODE", runtimeConfig.Runtime.PortSource, runtimeConfig.Runtime.AddressSource, runtimeConfig.Runtime.ModeSource)
	}
	cfg, _, err := LoadAppConfig(configDir, dataDir, runtimeConfig.Runtime)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	for key, want := range map[string]string{"server.port": "PORT", "server.address": "LISTEN", "server.mode": "MODE"} {
		if got := cfg.configSources[key].File; got != want {
			t.Errorf("%s source = %q, want %q", key, got, want)
		}
	}
}

func TestInvalidEveryStartValuesFallBackToFile(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: \"8123\"\n  mode: development\n"), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}
	t.Setenv("PORT", "not-a-port")
	t.Setenv("MODE", "not-a-mode")

	warningFile, err := os.CreateTemp(t.TempDir(), "config-invalid-runtime-warning-")
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = warningFile
	t.Cleanup(func() { os.Stderr = previousStderr })
	cfg, err := Load([]string{"--config", configDir, "--data", dataDir})
	if err != nil {
		t.Fatalf("Load with invalid every-start values: %v", err)
	}
	if cfg.Server.Port != "8123" || cfg.Server.Mode != "development" {
		t.Fatalf("effective port/mode = %q/%q, want file values 8123/development", cfg.Server.Port, cfg.Server.Mode)
	}
	if cfg.Runtime.Port != "8123" || cfg.Runtime.Mode != "development" {
		t.Fatalf("runtime port/mode = %q/%q, want resolved file values 8123/development", cfg.Runtime.Port, cfg.Runtime.Mode)
	}
	if err := warningFile.Sync(); err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PORT: server.port: invalid value", "MODE: server.mode: invalid value"} {
		if !strings.Contains(string(warnings), want) {
			t.Errorf("warning output %q does not contain %q", warnings, want)
		}
	}
	if err := warningFile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidFlagsFallBackToValidEveryStartEnvironment(t *testing.T) {
	t.Setenv("PORT", "8124")
	t.Setenv("MODE", "debug")
	cfg, err := ParseRuntime([]string{"--port=invalid", "--mode=invalid"})
	if err != nil {
		t.Fatalf("ParseRuntime: %v", err)
	}
	if cfg.Runtime.Port != "8124" || cfg.Runtime.Mode != "debug" {
		t.Fatalf("runtime port/mode = %q/%q, want lower-priority environment values 8124/debug", cfg.Runtime.Port, cfg.Runtime.Mode)
	}
}

func TestSecretsFileDuplicateKeysAreIgnoredAtThatLayer(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  mode: production\n  operator_token: base-token\n"), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}
	if err := os.WriteFile(secretsPath, []byte("server:\n  operator_token: first-token\n  operator_token: second-token\n"), 0600); err != nil {
		t.Fatalf("write secrets config: %v", err)
	}
	warningFile, err := os.CreateTemp(t.TempDir(), "config-duplicate-warning-")
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = warningFile
	t.Cleanup(func() { os.Stderr = previousStderr })

	data, _, _, err := loadMergedConfigFiles(configPath, true)
	if err != nil {
		t.Fatalf("load config with duplicate secret key: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		t.Fatalf("decode merged config: %v", err)
	}
	if cfg.Server.Token != "base-token" {
		t.Fatalf("merged token = %q, want base-layer value because duplicate secret key is ignored", cfg.Server.Token)
	}
	if err := warningFile.Sync(); err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(warnings), "duplicated key"); got != 1 {
		t.Fatalf("duplicate-key warning count = %d, want 1: %q", got, warnings)
	}
	if !strings.Contains(string(warnings), secretsPath+":2: server.operator_token:") {
		t.Fatalf("duplicate-key warning lacks source file, line and key: %q", warnings)
	}
	if err := warningFile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownConfigKeysAreSilentlyIgnoredAcrossLayers(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	dropinPath := filepath.Join(configDir, "server.d", "20-extra.yml")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.MkdirAll(filepath.Dir(dropinPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  port: \"8123\"\n  daemonize: oui\n  mystery_server: value\nssl:\n  enabled: true\n  mystery_base: value\nmystery_root: value\nmetric:\n  loki:\n    environment: test-env\ndata:\n  nvd:\n    url: https://nvd.nist.gov/feeds/json/cve/2.0\n    filter_by_cpe: true\n"), 0600); err != nil {
		t.Fatalf("write base config: %v", err)
	}
	if err := os.WriteFile(dropinPath, []byte("ssl:\n  enabled: false\n  mystery_dropin: value\n"), 0600); err != nil {
		t.Fatalf("write drop-in: %v", err)
	}
	if err := os.WriteFile(secretsPath, []byte("server:\n  operator_token: secret\nssl:\n  mystery_secret: value\n"), 0600); err != nil {
		t.Fatalf("write secrets: %v", err)
	}

	warningFile, err := os.CreateTemp(t.TempDir(), "unknown-config-warning-")
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = warningFile
	defer func() {
		os.Stderr = previousStderr
		_ = warningFile.Close()
	}()

	merged, _, _, err := loadMergedConfigFiles(configPath, true)
	if err != nil {
		t.Fatalf("load config layers: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(merged, cfg); err != nil {
		t.Fatalf("decode merged config: %v", err)
	}
	if cfg.Server.Port != "8123" || !cfg.Server.Daemonize || cfg.Server.SSL.Enabled {
		t.Fatalf("known settings after unknown-key filtering: port=%q daemonize=%t ssl.enabled=%t", cfg.Server.Port, cfg.Server.Daemonize, cfg.Server.SSL.Enabled)
	}
	if cfg.Server.Logs.Remote.Loki.Labels["environment"] != "test-env" {
		t.Fatalf("known metric.loki.environment was not preserved: labels=%v", cfg.Server.Logs.Remote.Loki.Labels)
	}
	if cfg.Data.CVE.Source == "" {
		t.Fatal("unknown data.cve.filter_by_cpe key changed the defined CVE defaults")
	}

	if err := warningFile.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := warningFile.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("unknown config keys produced warnings: %q", warnings)
	}
}

func TestOverlayTuningKeysAreUnknownAndIgnored(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	content := "tor:\n  enabled: true\n  startup_timeout: 120\n  circuit_timeout: 73\n  max_streams_per_circuit: 222\n  close_circuit_on_stream_limit: false\n  num_intro_points: 5\n  max_monthly_bandwidth: unlimited\n  allow_user_ip_forward: true\n  onion_address: invalid.onion\ni2p:\n  enabled: false\n  virtual_port: 81\n  inbound_length: 4\n  outbound_length: 4\n  inbound_quantity: 6\n  outbound_quantity: 6\n  signature_type: 6\n  bootstrap_timeout: 600\n"
	if err := os.WriteFile(configPath, []byte(content), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}
	warningFile, err := os.CreateTemp(t.TempDir(), "overlay-config-warning-")
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = warningFile
	t.Cleanup(func() {
		os.Stderr = previousStderr
		_ = warningFile.Close()
	})

	merged, _, _, err := loadMergedConfigFiles(configPath, true)
	if err != nil {
		t.Fatalf("load config layers: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(merged, cfg); err != nil {
		t.Fatalf("decode merged config: %v", err)
	}
	if !cfg.Server.Tor.Enabled || cfg.Server.I2P.Enabled || cfg.Server.Tor.OnionAddress != "" {
		t.Fatalf("supported overlay settings changed: tor=%+v i2p=%+v", cfg.Server.Tor, cfg.Server.I2P)
	}
	if err := warningFile.Sync(); err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Errorf("unknown overlay keys produced warnings: %q", warnings)
	}
}

func TestStartupRemovesUnknownConfigKeysWithBackupAndComments(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	original := []byte("# Keep this operator note.\nserver:\n  port: \"8123\"\n  mystery: value\nanalytics:\n  provider: simple\n  unknown: value\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadMergedConfigFilesForStartup(configPath, false); err != nil {
		t.Fatalf("load startup configuration: %v", err)
	}
	backup, err := os.ReadFile(configPath + ".bak")
	if err != nil {
		t.Fatalf("read source backup: %v", err)
	}
	if string(backup) != string(original) {
		t.Fatalf("backup bytes differ from original: got %q, want %q", backup, original)
	}
	info, err := os.Stat(configPath + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("backup mode = %04o, want 0600", info.Mode().Perm())
	}
	cleaned, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleaned), "mystery") || strings.Contains(string(cleaned), "unknown:") ||
		!strings.Contains(string(cleaned), "# Keep this operator note.") ||
		!strings.Contains(string(cleaned), "analytics:\n  provider: simple") || strings.Contains(string(cleaned), "tracking:") {
		t.Fatalf("cleaned config did not remove the unknown key and retain comments: %s", cleaned)
	}
}

func TestInvalidDropinBooleanKeepsBaseValue(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	dropinPath := filepath.Join(configDir, "server.d", "20-daemon.yml")
	if err := os.MkdirAll(filepath.Dir(dropinPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  daemonize: true\n"), 0600); err != nil {
		t.Fatalf("write base config: %v", err)
	}
	if err := os.WriteFile(dropinPath, []byte("server:\n  daemonize: sometimes\n"), 0600); err != nil {
		t.Fatalf("write drop-in config: %v", err)
	}

	data, _, _, err := loadMergedConfigFiles(configPath, false)
	if err != nil {
		t.Fatalf("load config with invalid drop-in boolean: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		t.Fatalf("decode merged config: %v", err)
	}
	if !cfg.Server.Daemonize {
		t.Fatal("invalid drop-in boolean replaced the valid base-layer value")
	}
}

func TestInvalidDropinSemanticValueKeepsBaseValue(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	dropinPath := filepath.Join(configDir, "server.d", "20-ssl.yml")
	if err := os.MkdirAll(filepath.Dir(dropinPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("ssl:\n  min_version: TLS1.3\n"), 0600); err != nil {
		t.Fatalf("write base config: %v", err)
	}
	if err := os.WriteFile(dropinPath, []byte("ssl:\n  min_version: TLS1.1\n"), 0600); err != nil {
		t.Fatalf("write drop-in config: %v", err)
	}

	data, _, _, err := loadMergedConfigFiles(configPath, false)
	if err != nil {
		t.Fatalf("load config with invalid drop-in value: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		t.Fatalf("decode merged config: %v", err)
	}
	if cfg.Server.SSL.MinVersion != "TLS1.3" {
		t.Fatalf("invalid drop-in value produced min_version %q, want lower-layer TLS1.3", cfg.Server.SSL.MinVersion)
	}
}

func TestInvalidDropinServerAddressKeepsBaseValue(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	dropinPath := filepath.Join(configDir, "server.d", "20-address.yml")
	if err := os.MkdirAll(filepath.Dir(dropinPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  address: 127.0.0.1\n"), 0600); err != nil {
		t.Fatalf("write base config: %v", err)
	}
	if err := os.WriteFile(dropinPath, []byte("server:\n  address: not-an-ip\n"), 0600); err != nil {
		t.Fatalf("write drop-in config: %v", err)
	}

	data, _, _, err := loadMergedConfigFiles(configPath, false)
	if err != nil {
		t.Fatalf("load config with invalid address drop-in: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		t.Fatalf("decode merged config: %v", err)
	}
	if cfg.Server.Address != "127.0.0.1" {
		t.Fatalf("merged server.address = %q, want lower-layer value 127.0.0.1", cfg.Server.Address)
	}
}

func TestInvalidSecretTypeKeepsBaseValue(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.WriteFile(configPath, []byte("metric:\n  prometheus:\n    token: base-token\n"), 0600); err != nil {
		t.Fatalf("write base config: %v", err)
	}
	if err := os.WriteFile(secretsPath, []byte("metric:\n  prometheus:\n    token:\n      - invalid-type\n"), 0600); err != nil {
		t.Fatalf("write secrets config: %v", err)
	}

	data, _, _, err := loadMergedConfigFiles(configPath, true)
	if err != nil {
		t.Fatalf("load config with invalid secret type: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		t.Fatalf("decode merged config: %v", err)
	}
	if cfg.Server.Metrics.Auth.Tokens.Prometheus != "base-token" {
		t.Fatalf("invalid secrets value replaced base token with %q", cfg.Server.Metrics.Auth.Tokens.Prometheus)
	}
}

func TestManualTLSPathsDecodeFromConfiguration(t *testing.T) {
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML([]byte("ssl:\n  cert: /etc/ssl/manual.pem\n  key: /etc/ssl/manual-key.pem\n"), cfg); err != nil {
		t.Fatalf("unmarshal manual TLS paths: %v", err)
	}
	if cfg.Server.SSL.Cert != "/etc/ssl/manual.pem" || cfg.Server.SSL.Key != "/etc/ssl/manual-key.pem" {
		t.Fatalf("manual TLS paths = %q/%q", cfg.Server.SSL.Cert, cfg.Server.SSL.Key)
	}
}

func TestManualTLSKeyWithoutCertificateIsIgnored(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.SSL.Key = "/etc/ssl/orphan-key.pem"
	validateConfig(cfg)
	if cfg.Server.SSL.Key != "" {
		t.Fatalf("orphan ssl.key = %q, want ignored", cfg.Server.SSL.Key)
	}
}

func TestSecretsFileIgnoresNonSecretKeysWithoutChangingSource(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  mode: debug\n"), 0600); err != nil {
		t.Fatalf("write server config: %v", err)
	}
	secretData := []byte("server:\n  mode: production\n  operator_token: secret-token\n")
	if err := os.WriteFile(secretsPath, secretData, 0600); err != nil {
		t.Fatalf("write secrets config: %v", err)
	}

	data, _, _, err := loadMergedConfigFiles(configPath, true)
	if err != nil {
		t.Fatalf("load config with non-secret setting in secrets.yml: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		t.Fatalf("decode merged config: %v", err)
	}
	if cfg.Server.Mode != "debug" || cfg.Server.Token != "secret-token" {
		t.Fatalf("merged mode/token = %q/%q, want base mode and secrets token", cfg.Server.Mode, cfg.Server.Token)
	}
	after, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatalf("read secrets config after load: %v", err)
	}
	if string(after) != string(secretData) {
		t.Fatalf("secrets.yml changed while ignoring non-secret key: %q", after)
	}
}

func TestConfigFileLayersFollowSpecifiedPrecedenceAndMergeRules(t *testing.T) {
	configDir := t.TempDir()
	dropinDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropinDir, 0700); err != nil {
		t.Fatalf("create drop-in directory: %v", err)
	}
	files := map[string]string{
		filepath.Join(configDir, "server.yml"):    "server:\n  port: \"8123\"\n  operator_token: adm_00000000000000000000000000000000\nweb:\n  hsts:\n    enabled: true\n    max_age: 600\nsecurity:\n  allowlist:\n    - cidr: 192.0.2.0/24\n",
		filepath.Join(dropinDir, "10-first.yml"):  "server:\n  port: \"8124\"\n  operator_token: adm_22222222222222222222222222222222\nweb:\n  hsts:\n    enabled: false\nsecurity:\n  allowlist:\n    - cidr: 198.51.100.0/24\n",
		filepath.Join(dropinDir, "20-second.yml"): "server:\n  port: \"8125\"\nweb:\n  hsts:\n    max_age: 1800\nsecurity:\n  allowlist:\n    - cidr: 203.0.113.0/24\n",
		filepath.Join(configDir, "secrets.yml"):   "server:\n  operator_token: adm_11111111111111111111111111111111\n",
	}
	for path, contents := range files {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatalf("write %s: %v", filepath.Base(path), err)
		}
	}
	data, _, _, err := loadMergedConfigFiles(filepath.Join(configDir, "server.yml"), true)
	if err != nil {
		t.Fatalf("load configuration layers: %v", err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		t.Fatalf("decode merged configuration: %v", err)
	}
	if cfg.Server.Port != "8125" || cfg.Server.Token != "adm_11111111111111111111111111111111" {
		t.Fatalf("effective port/token = %q/%q, want last drop-in and secrets.yml values", cfg.Server.Port, cfg.Server.Token)
	}
	if cfg.Web.HSTS.Enabled || cfg.Web.HSTS.MaxAgeSeconds != 1800 {
		t.Fatalf("recursive map merge lost a lower-layer field: %+v", cfg.Web.HSTS)
	}
	if len(cfg.Server.Security.Allowlist) != 1 || cfg.Server.Security.Allowlist[0].CIDR != "203.0.113.0/24" {
		t.Fatalf("higher-layer list did not replace the lower list: %+v", cfg.Server.Security.Allowlist)
	}
}

func TestAppConfigUnmarshalUsesCurrentTopLevelSectionsOnly(t *testing.T) {
	data := []byte("server:\n  port: 8091\n  database:\n    driver: postgres\n  tor:\n    expose: true\ndb:\n  driver: sqlite\ntor:\n  publish_address: true\n")
	var decoded AppConfig
	if err := UnmarshalConfigYAML(data, &decoded); err != nil {
		t.Fatalf("unmarshal current configuration: %v", err)
	}
	if decoded.Server.Port != "8091" || decoded.Server.Database.Driver != "sqlite" || !decoded.Server.Tor.Expose {
		t.Fatalf("current top-level settings were not loaded or nested settings were accepted: server=%+v db=%+v tor=%+v", decoded.Server, decoded.Server.Database, decoded.Server.Tor)
	}
}

func TestAppConfigUnmarshalCanonicalCORS(t *testing.T) {
	var decoded AppConfig
	if err := UnmarshalConfigYAML([]byte("web:\n  cors: \"fqdn,remote,https://app.example.com\"\n"), &decoded); err != nil {
		t.Fatalf("unmarshal canonical CORS: %v", err)
	}
	if got := strings.Join(decoded.Server.CORS.AllowedOrigins, ","); got != "fqdn,remote,https://app.example.com" {
		t.Fatalf("canonical CORS = %q, want configured origins", got)
	}
}

func TestContactWebhookCanonicalKeysRoundTrip(t *testing.T) {
	data := []byte("contact:\n  admin:\n    webhooks_discord: https://hooks.example/admin\n  security:\n    webhooks_slack: https://hooks.example/security\n")
	var decoded AppConfig
	if err := UnmarshalConfigYAML(data, &decoded); err != nil {
		t.Fatalf("unmarshal canonical contact webhooks: %v", err)
	}
	if got := decoded.Server.Contact.Admin.Webhooks["discord"]; got != "https://hooks.example/admin" {
		t.Fatalf("admin Discord webhook = %q", got)
	}
	if got := decoded.Server.Contact.Security.Webhooks["slack"]; got != "https://hooks.example/security" {
		t.Fatalf("security Slack webhook = %q", got)
	}

	encoded, err := marshalYAML(decoded)
	if err != nil {
		t.Fatalf("marshal contact webhooks: %v", err)
	}
	text := string(encoded)
	for _, expected := range []string{"webhooks_discord: https://hooks.example/admin", "webhooks_slack: https://hooks.example/security"} {
		if !strings.Contains(text, expected) {
			t.Errorf("canonical YAML missing %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "webhooks:\n") {
		t.Errorf("canonical YAML contains nested webhooks map:\n%s", text)
	}
}

func TestAppConfigUnmarshalCanonicalLimits(t *testing.T) {
	data := []byte("limit:\n  rate:\n    health:\n      requests: 5000\n    per_client_max: 10000\n  max_body_size: 20MB\n  max_active_requests: 256\n  timeout:\n    read: 45s\n")
	var decoded AppConfig
	if err := UnmarshalConfigYAML(data, &decoded); err != nil {
		t.Fatalf("unmarshal canonical limits: %v", err)
	}
	if decoded.Server.RateLimit.Health.Requests != 5000 || decoded.Server.RateLimit.Health.Window != 60 || decoded.Server.RateLimit.GlobalBurst != 10000 {
		t.Errorf("canonical rate limits = %+v, want configured values", decoded.Server.RateLimit)
	}
	if decoded.Server.Limits.MaxBodySize != "20MB" || !decoded.Server.Limits.MaxActiveRequests.Present || decoded.Server.Limits.MaxActiveRequests.Value != 256 || decoded.Server.Limits.ReadTimeout != "45s" {
		t.Errorf("canonical request limits = %+v, want configured values", decoded.Server.Limits)
	}
}

func TestURLDetectionConfigUsesCanonicalSectionAndDefaults(t *testing.T) {
	config := DefaultAppConfig()
	if config.Server.URLDetection != (URLDetectionConfig{
		Learning: true, MinSamples: 3, SampleWindow: "5m", LogChanges: true, LiveReload: true,
	}) {
		t.Fatalf("URL detection defaults = %+v", config.Server.URLDetection)
	}
	config.Server.URLDetection = URLDetectionConfig{
		Learning: false, MinSamples: 5, SampleWindow: "10m", LogChanges: false, LiveReload: false,
	}

	data, err := marshalYAML(config)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if !strings.Contains(string(data), "url_detection:\n  learning: false\n  min_samples: 5\n  sample_window: 10m\n  log_changes: false\n  live_reload: false") {
		t.Fatalf("canonical url_detection section missing or incorrect:\n%s", data)
	}

	var decoded AppConfig
	if err := UnmarshalConfigYAML(data, &decoded); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if decoded.Server.URLDetection != config.Server.URLDetection {
		t.Fatalf("URL detection round trip = %+v, want %+v", decoded.Server.URLDetection, config.Server.URLDetection)
	}
}

func TestURLDetectionInvalidValuesUseDefaultsAndNameSource(t *testing.T) {
	config := DefaultAppConfig()
	config.Server.URLDetection.MinSamples = 0
	config.Server.URLDetection.SampleWindow = "invalid"
	config.configSources = map[string]configSourceLocation{
		"url_detection.min_samples":   {File: "/config/server.d/20-url.yml", Line: 4},
		"url_detection.sample_window": {File: "/config/server.d/20-url.yml", Line: 5},
	}

	warningFile, err := os.CreateTemp(t.TempDir(), "config-warning-")
	if err != nil {
		t.Fatal(err)
	}
	previousStderr := os.Stderr
	os.Stderr = warningFile
	t.Cleanup(func() { os.Stderr = previousStderr })
	validateURLDetectionConfig(config, DefaultAppConfig().Server.URLDetection)
	if err := warningFile.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := warningFile.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	text := string(warnings)
	for _, want := range []string{
		"/config/server.d/20-url.yml:4: url_detection.min_samples:",
		"/config/server.d/20-url.yml:5: url_detection.sample_window:",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("warning output %q does not contain %q", text, want)
		}
	}
	if config.Server.URLDetection.MinSamples != 3 || config.Server.URLDetection.SampleWindow != "5m" {
		t.Fatalf("invalid URL detection values not reset: %+v", config.Server.URLDetection)
	}
	if err := warningFile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestURLDetectionConfiguredBounds(t *testing.T) {
	for _, test := range []struct {
		name       string
		minSamples int
		window     string
	}{
		{name: "minimum accepted", minSamples: 1, window: "1m"},
		{name: "maximum accepted", minSamples: 1000, window: "24h"},
		{name: "sample count above maximum", minSamples: 1001, window: "5m"},
		{name: "window below minimum", minSamples: 3, window: "59s"},
		{name: "window above maximum", minSamples: 3, window: "24h1m"},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := DefaultAppConfig()
			config.Server.URLDetection.MinSamples = test.minSamples
			config.Server.URLDetection.SampleWindow = test.window
			validateURLDetectionConfig(config, DefaultAppConfig().Server.URLDetection)
			wantSamples, wantWindow := test.minSamples, test.window
			if wantSamples < 1 || wantSamples > 1000 {
				wantSamples = 3
			}
			if test.window == "59s" || test.window == "24h1m" {
				wantWindow = "5m"
			}
			if config.Server.URLDetection.MinSamples != wantSamples || config.Server.URLDetection.SampleWindow != wantWindow {
				t.Fatalf("validated URL detection = %+v, want min_samples=%d sample_window=%s", config.Server.URLDetection, wantSamples, wantWindow)
			}
		})
	}
}

func TestDebugConfigCanonicalRoundTrip(t *testing.T) {
	config := DefaultAppConfig()
	wantDefaults := DebugConfig{
		Pprof: true, LogQueries: true, LogCache: true,
		MaxBodyLogSize: "10KB", BlockProfileRate: 1,
		MutexProfileFraction: 1, RuntimeEndpoints: true,
	}
	if config.Debug != wantDefaults {
		t.Fatalf("debug defaults = %+v, want %+v", config.Debug, wantDefaults)
	}
	config.Debug = DebugConfig{
		Pprof: false, LogQueries: false, LogCache: false, LogBodies: true,
		MaxBodyLogSize: "32KB", BlockProfileRate: 0,
		MutexProfileFraction: 0, RuntimeEndpoints: false,
	}
	data, err := marshalYAML(config)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if !strings.Contains(string(data), "debug:\n  pprof: false\n  log_queries: false\n  log_cache: false\n  log_bodies: true\n  max_body_log_size: 32KB\n  block_profile_rate: 0\n  mutex_profile_fraction: 0\n  runtime_endpoints: false") {
		t.Fatalf("canonical debug section missing or incorrect:\n%s", data)
	}
	if strings.Contains(string(data), "server:\n  debug:") {
		t.Fatalf("debug section was nested under server:\n%s", data)
	}

	var decoded AppConfig
	if err := UnmarshalConfigYAML(data, &decoded); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if decoded.Debug != config.Debug {
		t.Fatalf("debug round trip = %+v, want %+v", decoded.Debug, config.Debug)
	}
}

func TestDebugConfigRejectsNestedServerSection(t *testing.T) {
	config := DefaultAppConfig()
	config.Debug.Pprof = true
	if err := UnmarshalConfigYAML([]byte("server:\n  debug:\n    pprof: false\n"), config); err != nil {
		t.Fatalf("unmarshal nested debug section: %v", err)
	}
	if !config.Debug.Pprof {
		t.Fatal("nested server.debug changed top-level debug configuration")
	}
}

func TestPrivacyConsentUsesCanonicalFlatKeys(t *testing.T) {
	input := []byte("privacy:\n  consent:\n    policy_text: Data policy\n    policy_url: /privacy/custom\n    buttons_decline: No thanks\n    buttons_accept: Continue\n")
	var decoded AppConfig
	if err := UnmarshalConfigYAML(input, &decoded); err != nil {
		t.Fatalf("unmarshal canonical privacy consent: %v", err)
	}
	consent := decoded.Server.Privacy.Consent
	if consent.PolicyText != "Data policy" || consent.PolicyURL != "/privacy/custom" ||
		consent.ButtonsDecline != "No thanks" || consent.ButtonsAccept != "Continue" {
		t.Fatalf("canonical consent values were not applied: %+v", consent)
	}

	encoded, err := marshalYAML(decoded)
	if err != nil {
		t.Fatalf("marshal canonical privacy consent: %v", err)
	}
	text := string(encoded)
	for _, expected := range []string{
		"policy_text: Data policy", "policy_url: /privacy/custom",
		"buttons_decline: No thanks", "buttons_accept: Continue",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("canonical privacy YAML missing %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "policy:\n") || strings.Contains(text, "buttons:\n") {
		t.Errorf("canonical privacy YAML contains nested consent groups:\n%s", text)
	}
}

func TestDebugInvalidValuesUseDocumentedDefaults(t *testing.T) {
	config := DefaultAppConfig()
	config.Debug.MaxBodyLogSize = "not-a-size"
	config.Debug.BlockProfileRate = -1
	config.Debug.MutexProfileFraction = -1
	validateDebugConfig(config, DefaultAppConfig().Debug)
	want := DefaultAppConfig().Debug
	if config.Debug.MaxBodyLogSize != want.MaxBodyLogSize ||
		config.Debug.BlockProfileRate != want.BlockProfileRate ||
		config.Debug.MutexProfileFraction != want.MutexProfileFraction {
		t.Fatalf("invalid debug settings were not reset: got %+v, want defaults %+v", config.Debug, want)
	}
}

func TestEncodeConfigPreservingCommentsDoesNotMutateValues(t *testing.T) {
	values := map[string]interface{}{"ssl": map[string]interface{}{"letsencrypt": map[string]interface{}{"credentials_encrypted": "enc:v1:preserved"}}}
	original := []byte("ssl:\n  letsencrypt:\n    credentials_encrypted: enc:v1:preserved\n")
	if _, err := encodeConfigPreservingComments(original, values); err != nil {
		t.Fatalf("encode configuration: %v", err)
	}
	credential, ok := pathValue(values, "ssl", "letsencrypt", "credentials_encrypted")
	if !ok || credential != "enc:v1:preserved" {
		t.Fatalf("encoding mutated configuration values: %#v", values)
	}
}

func TestConfigSchemaRecognizesEveryAIServerKey(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller could not locate this test source")
	}
	spec, err := os.ReadFile(filepath.Join(filepath.Dir(sourceFile), "..", "..", "AI.md"))
	if err != nil {
		t.Fatalf("read AI.md configuration key reference: %v", err)
	}
	idea, err := os.ReadFile(filepath.Join(filepath.Dir(sourceFile), "..", "..", "IDEA.md"))
	if err != nil {
		t.Fatalf("read IDEA.md archive-import declaration: %v", err)
	}
	keys := aiConfigurationKeys(string(spec), declaresArchiveImport(string(idea)))
	if len(keys) == 0 {
		t.Fatal("AI.md configuration key reference contained no keys")
	}

	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, key := range keys {
		setYAMLNodePath(root, strings.Split(key, "."), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "value"})
	}
	warnings, err := captureConfigWarnings(t, func() { discardUnknownConfigKeys(root, "AI.md") })
	if err != nil {
		t.Fatalf("capture schema warnings: %v", err)
	}
	if warnings != "" {
		t.Fatalf("canonical AI.md keys were rejected by the config schema (%d keys checked):\n%s", len(keys), strings.TrimSpace(warnings))
	}
}

func TestConfigSchemaRejectsRuntimeKeyAliases(t *testing.T) {
	for _, input := range []string{
		"log:\n  level: info\n",
		"metrics:\n  enabled: true\n",
		"output:\n  color: auto\n",
		"web:\n  hsts:\n    max_age_seconds: 3600\n",
		"web:\n  headers:\n    honor_sec_gpc: true\n",
		"security:\n  blocklists:\n    extra_sources: []\n    reject_message: denied\n",
		"token:\n  cookie_max_age: 1y\n  idle_purge_days: 30\n",
		"seo:\n  canonical: https://example.test\n",
		"notify:\n  disk_low:\n    threshold_percent: 20\n",
		"notify:\n  email:\n    smtp:\n      username: operator\n    from:\n      email: operator@example.test\n",
	} {
		var document yaml.Node
		if err := yaml.Unmarshal([]byte(input), &document); err != nil {
			t.Fatalf("parse runtime alias fixture %q: %v", input, err)
		}
		removed := discardUnknownConfigKeys(document.Content[0], "server.yml")
		if !removed {
			t.Errorf("runtime alias was not removed: %q", input)
		}
	}
}

func TestEveryAIConfigKeyHasItsDeclaredRuntimeType(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller could not locate this test source")
	}
	spec, err := os.ReadFile(filepath.Join(filepath.Dir(sourceFile), "..", "..", "AI.md"))
	if err != nil {
		t.Fatalf("read AI.md configuration key reference: %v", err)
	}
	idea, err := os.ReadFile(filepath.Join(filepath.Dir(sourceFile), "..", "..", "IDEA.md"))
	if err != nil {
		t.Fatalf("read IDEA.md archive-import declaration: %v", err)
	}
	for _, row := range aiConfigurationKeyRows(string(spec), declaresArchiveImport(string(idea))) {
		t.Run(row.key, func(t *testing.T) {
			fieldType, found := aiConfigRuntimeFieldType(row.key)
			if !found {
				t.Fatalf("AI.md configuration key has no runtime field: %s", row.key)
			}
			if !aiDefaultMatchesRuntimeType(row.defaultValue, fieldType) {
				t.Errorf("AI.md default %q for %s does not match runtime field type %s", row.defaultValue, row.key, fieldType)
			}
		})
	}
}

func TestCacheDurationDefaultsAndValidationFollowAISpec(t *testing.T) {
	defaults := DefaultAppConfig().Server.Cache
	if defaults.Timeout != "5s" || defaults.TTL != "1h" {
		t.Fatalf("cache duration defaults = timeout %q, TTL %q; want 5s and 1h", defaults.Timeout, defaults.TTL)
	}
	cacheConfig := defaults
	cacheConfig.Timeout = "invalid"
	cacheConfig.TTL = "0s"
	validateCacheConfig(&cacheConfig, defaults, DefaultAppConfig())
	if cacheConfig.Timeout != defaults.Timeout || cacheConfig.TTL != defaults.TTL {
		t.Fatalf("invalid cache durations were not reset: got timeout %q, TTL %q", cacheConfig.Timeout, cacheConfig.TTL)
	}
}

type aiConfigKeyRow struct {
	key          string
	defaultValue string
}

func aiConfigurationKeyRows(spec string, archiveImport bool) []aiConfigKeyRow {
	readingKeys := false
	var rows []aiConfigKeyRow
	for _, line := range strings.Split(spec, "\n") {
		heading := strings.TrimSpace(line)
		if heading == "### Configuration Key Reference" {
			readingKeys = true
			continue
		}
		if readingKeys && heading == "#### Recorded state (written by the server, not settings)" {
			break
		}
		if readingKeys && heading == "### server.yml Examples" {
			break
		}
		if !readingKeys || !strings.HasPrefix(heading, "| ") {
			continue
		}
		columns := markdownTableCells(heading)
		if len(columns) < 3 {
			continue
		}
		key := strings.Trim(columns[0], " `")
		if key == "" || key == "Key" || strings.Contains(key, " ") || (!archiveImport && strings.HasPrefix(key, "import.")) || strings.HasPrefix(key, "builds.") {
			continue
		}
		defaultValue := strings.Trim(columns[1], " `")
		if strings.Contains(key, ".{name}.") {
			for _, name := range []string{"header", "about", "privacy", "terms", "footer"} {
				rows = append(rows, aiConfigKeyRow{key: strings.ReplaceAll(key, "{name}", name), defaultValue: defaultValue})
			}
			continue
		}
		if strings.Contains(key, "{role}") && strings.Contains(key, "{transport}") {
			for _, role := range []string{"admin", "security", "abuse", "general"} {
				for _, transport := range []string{"telegram", "discord", "slack", "generic"} {
					rows = append(rows, aiConfigKeyRow{key: strings.NewReplacer("{role}", role, "{transport}", transport).Replace(key), defaultValue: defaultValue})
				}
			}
			continue
		}
		rows = append(rows, aiConfigKeyRow{key: key, defaultValue: defaultValue})
	}
	return rows
}

func aiConfigRuntimeFieldType(key string) (reflect.Type, bool) {
	if key == "logging.syslog.debug" {
		return reflect.TypeOf(false), true
	}
	if key == "notify.email.smtp.tls.mode" {
		return reflect.TypeOf(""), true
	}
	if strings.HasPrefix(key, "metric.") {
		key = "metrics." + strings.TrimPrefix(key, "metric.")
	}
	if key == "web.cors" {
		return reflect.TypeOf(""), true
	}
	if key == "log.custom" || key == "log.rotate" || key == "log.keep" {
		key = strings.Replace(key, "log.", "log.defaults.", 1)
	}
	if key == "metrics.allow_unauthenticated" {
		key = "metrics.auth.allow_unauthenticated"
	}
	if strings.HasPrefix(key, "db.cache.") {
		key = "db." + strings.TrimPrefix(key, "db.")
	}
	if strings.HasPrefix(key, "limit.rate.") {
		parts := strings.Split(key, ".")
		if len(parts) == 4 && parts[2] == "auth_failures" && parts[3] == "per_ip" {
			key = "server.rate_limit.auth_failures.requests"
		} else if len(parts) == 3 && parts[2] == "per_client_max" {
			key = "server.rate_limit.global_burst"
		} else {
			class := parts[2]
			if class == "token_ops" {
				class = "strict"
			}
			key = "server.rate_limit." + class + "." + strings.Join(parts[3:], ".")
		}
	} else if strings.HasPrefix(key, "limit.timeout.") {
		key = "server.limits." + strings.TrimPrefix(key, "limit.timeout.") + "_timeout"
	} else if strings.HasPrefix(key, "limit.") && strings.Contains(key, ".") {
		parts := strings.Split(key, ".")
		if len(parts) > 2 && (parts[1] == "read" || parts[1] == "write" || parts[1] == "health" || parts[1] == "strict" || parts[1] == "auth_failures") {
			key = "server.rate_limit." + strings.Join(parts[1:], ".")
		} else if parts[1] == "global_burst" {
			key = "server.rate_limit.global_burst"
		}
	}
	parts := strings.Split(key, ".")
	if len(parts) == 0 {
		return nil, false
	}
	path := parts[0]
	var typ reflect.Type
	if parts[0] == "server" {
		typ = reflect.TypeOf(ServerSettings{})
		parts = parts[1:]
	} else {
		var ok bool
		typ, ok = canonicalConfigSectionType(parts[0])
		if !ok {
			return nil, false
		}
		parts = parts[1:]
	}
	for _, part := range parts {
		fieldType, ok := canonicalRuntimeFieldType(typ, part, path)
		if !ok {
			return nil, false
		}
		typ = fieldType
		path += "." + part
	}
	return typ, true
}

func aiDefaultMatchesRuntimeType(defaultValue string, fieldType reflect.Type) bool {
	if fieldType == reflect.TypeOf(OptionalInt{}) && defaultValue == "CPU-scaled" {
		return true
	}
	if fieldType == reflect.TypeOf(LocalizedContentBody{}) {
		return true
	}
	if fieldType == reflect.TypeOf(EmailEventsConfig{}) && strings.HasPrefix(defaultValue, "[") {
		return true
	}
	if fieldType == reflect.TypeOf([]SharingCondition{}) && strings.HasPrefix(defaultValue, "the three conditions") {
		return true
	}
	if fieldType.Kind() == reflect.String && (defaultValue == "0" || strings.HasSuffix(defaultValue, "d") || strings.HasSuffix(defaultValue, "w") || strings.HasSuffix(defaultValue, "mo")) {
		return true
	}
	if fieldType.Kind() == reflect.Int && (strings.HasSuffix(defaultValue, "y") || strings.HasSuffix(defaultValue, "d")) {
		return true
	}
	if strings.HasPrefix(defaultValue, "{") && !strings.Contains(defaultValue, ":") && (strings.HasSuffix(defaultValue, "}") && defaultValue != "{}" || strings.Contains(defaultValue, "}/")) {
		return fieldType.Kind() == reflect.String
	}
	if (fieldType.Kind() == reflect.Bool || fieldType == reflect.TypeOf(OptionalInt{}) || fieldType.Kind() == reflect.Pointer && fieldType.Elem().Kind() == reflect.Bool) && (defaultValue == "auto" || defaultValue == "unset") {
		return true
	}
	if fieldType == reflect.TypeOf([]string{}) && strings.HasPrefix(defaultValue, "[") && strings.Contains(defaultValue, "plus every embedded extra locale") {
		return true
	}
	for fieldType.Kind() == reflect.Pointer {
		fieldType = fieldType.Elem()
	}
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(defaultValue), &node); err != nil || len(node.Content) == 0 {
		return fieldType.Kind() == reflect.String || fieldType.Kind() == reflect.Interface
	}
	return yamlDefaultNodeMatchesType(node.Content[0], fieldType)
}

func yamlDefaultNodeMatchesType(node *yaml.Node, fieldType reflect.Type) bool {
	for fieldType.Kind() == reflect.Pointer {
		fieldType = fieldType.Elem()
	}
	if fieldType.Kind() == reflect.Interface {
		return true
	}
	switch node.Kind {
	case yaml.MappingNode:
		return fieldType.Kind() == reflect.Map || fieldType.Kind() == reflect.Struct
	case yaml.SequenceNode:
		return fieldType.Kind() == reflect.Slice || fieldType.Kind() == reflect.Array
	case yaml.ScalarNode:
		switch node.Tag {
		case "!!str":
			return fieldType.Kind() == reflect.String
		case "!!bool":
			return fieldType.Kind() == reflect.Bool
		case "!!int":
			switch fieldType.Kind() {
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
				return true
			}
		case "!!float":
			return fieldType.Kind() == reflect.Float32 || fieldType.Kind() == reflect.Float64
		case "!!null":
			return fieldType.Kind() == reflect.Pointer || fieldType.Kind() == reflect.Map || fieldType.Kind() == reflect.Slice
		}
	}
	return false
}

func TestEveryAIConfigKeyAndDefaultIsDocumented(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller could not locate this test source")
	}
	projectDir := filepath.Join(filepath.Dir(sourceFile), "..", "..")
	spec, err := os.ReadFile(filepath.Join(projectDir, "AI.md"))
	if err != nil {
		t.Fatalf("read AI.md configuration key reference: %v", err)
	}
	idea, err := os.ReadFile(filepath.Join(projectDir, "IDEA.md"))
	if err != nil {
		t.Fatalf("read IDEA.md archive-import declaration: %v", err)
	}
	documentation, err := os.ReadFile(filepath.Join(projectDir, "docs", "configuration.md"))
	if err != nil {
		t.Fatalf("read configuration documentation: %v", err)
	}
	content := string(documentation)
	for _, key := range aiConfigurationKeys(string(spec), declaresArchiveImport(string(idea))) {
		documentedKey := key
		if strings.HasPrefix(key, "branding.content.") {
			parts := strings.SplitN(key, ".", 4)
			if len(parts) == 4 {
				documentedKey = strings.Join(parts[:2], ".") + ".{name}." + parts[3]
			}
		}
		if strings.HasPrefix(key, "contact.") && strings.Contains(key, ".webhooks.") {
			documentedKey = "contact.{role}.webhooks.{transport}"
		}
		if !strings.Contains(content, "`"+documentedKey+"`") {
			t.Errorf("AI.md configuration key %q is missing from docs/configuration.md", key)
		}
	}
	documentedDefaults := configurationDocumentationDefaults(content)
	for key, want := range aiConfigurationDefaults(string(spec), declaresArchiveImport(string(idea))) {
		if key == "i18n.available_languages" {
			want = "[" + strings.Join(defaultAvailableLanguages(), ", ") + "]"
		}
		documentedKey := key
		if strings.HasPrefix(key, "branding.content.") {
			parts := strings.SplitN(key, ".", 4)
			if len(parts) == 4 {
				documentedKey = strings.Join(parts[:2], ".") + ".{name}." + parts[3]
			}
		}
		if strings.HasPrefix(key, "contact.") && strings.Contains(key, ".webhooks.") {
			documentedKey = "contact.{role}.webhooks.{transport}"
		}
		got, ok := documentedDefaults[documentedKey]
		if !ok {
			t.Errorf("AI.md default for %q has no configuration-reference row", key)
			continue
		}
		if got != want {
			t.Errorf("docs/configuration.md default for %q = %q, AI.md requires %q", key, got, want)
		}
	}
}

func aiConfigurationDefaults(spec string, archiveImport bool) map[string]string {
	readingKeys := false
	defaults := make(map[string]string)
	for _, line := range strings.Split(spec, "\n") {
		heading := strings.TrimSpace(line)
		if heading == "### Configuration Key Reference" {
			readingKeys = true
			continue
		}
		if readingKeys && heading == "#### Recorded state (written by the server, not settings)" {
			break
		}
		if readingKeys && heading == "### server.yml Examples" {
			break
		}
		if !readingKeys || !strings.HasPrefix(heading, "| ") {
			continue
		}
		columns := markdownTableCells(heading)
		if len(columns) < 3 {
			continue
		}
		key := strings.Trim(columns[0], " `")
		if key == "" || key == "Key" || strings.Contains(key, " ") || (!archiveImport && strings.HasPrefix(key, "import.")) {
			continue
		}
		value := strings.Trim(columns[1], " `")
		if strings.Contains(key, ".{name}.") {
			for _, name := range []string{"header", "about", "privacy", "terms", "footer"} {
				defaults[strings.ReplaceAll(key, "{name}", name)] = value
			}
			continue
		}
		defaults[key] = value
	}
	return defaults
}

func configurationDocumentationDefaults(documentation string) map[string]string {
	defaults := make(map[string]string)
	for _, line := range strings.Split(documentation, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "| ") {
			continue
		}
		columns := markdownTableCells(strings.TrimSpace(line))
		if len(columns) < 3 {
			continue
		}
		key := strings.Trim(columns[0], " `")
		if strings.HasPrefix(key, "configuration key") || key == "Key" || key == "" {
			continue
		}
		defaults[key] = strings.Trim(columns[1], " `")
	}
	return defaults
}

func markdownTableCells(line string) []string {
	parts := strings.Split(strings.Trim(line, "| "), "|")
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	return parts
}

func TestEveryAIConfigKeySurvivesRuntimeMapping(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller could not locate this test source")
	}
	spec, err := os.ReadFile(filepath.Join(filepath.Dir(sourceFile), "..", "..", "AI.md"))
	if err != nil {
		t.Fatalf("read AI.md configuration key reference: %v", err)
	}
	idea, err := os.ReadFile(filepath.Join(filepath.Dir(sourceFile), "..", "..", "IDEA.md"))
	if err != nil {
		t.Fatalf("read IDEA.md archive-import declaration: %v", err)
	}
	keys := aiConfigurationKeys(string(spec), declaresArchiveImport(string(idea)))
	for index, key := range keys {
		t.Run(key, func(t *testing.T) {
			const markerPrefix = "vidveil-config-key-probe-"
			marker := fmt.Sprintf("%s%d", markerPrefix, index)
			root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			setYAMLNodePath(root, strings.Split(key, "."), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: marker})
			warnings, err := captureConfigWarnings(t, func() { discardUnknownConfigKeys(root, "AI.md") })
			if err != nil {
				t.Fatalf("capture schema warnings: %v", err)
			}
			if warnings != "" {
				t.Fatalf("canonical key was rejected: %s", strings.TrimSpace(warnings))
			}
			data, err := yaml.Marshal(root)
			if err != nil {
				t.Fatalf("marshal canonical key: %v", err)
			}
			configMap, err := decodeConfigMap(data)
			if err != nil {
				t.Fatalf("decode canonical key: %v", err)
			}
			runtimeMap, err := canonicalToRuntimeConfig(configMap)
			if err != nil {
				t.Fatalf("map canonical key to runtime configuration: %v", err)
			}
			runtimeData, err := yaml.Marshal(runtimeMap)
			if err != nil {
				t.Fatalf("marshal runtime configuration: %v", err)
			}
			if !strings.Contains(string(runtimeData), marker) {
				t.Fatalf("canonical value for %q was lost during runtime mapping:\n%s", key, runtimeData)
			}
		})
	}
}

func TestCanonicalConfigKeysPopulateRuntimeSettings(t *testing.T) {
	const input = `
logging:
  rotate: daily
  retention: 7
  access_log:
    pattern: '%msg%'
metric:
  allow_unauthenticated: true
ssl:
  letsencrypt:
    staging: true
    domains: [example.com, www.example.com]
limit:
  auth_failures:
    prefix_requests: 30
    global_requests: 2000
proxy:
  trusted: [192.0.2.0/24]
  ip_header: X-Forwarded-For
scheduler:
  geoip_update:
    enabled: false
    schedule: '@every 1h'
web:
  hsts:
    enabled: false
    max_age: 3600
  headers:
    honor_dnt: true
    nel_enabled: false
branding:
  content:
    about:
      format: html
      body:
        default: '<p>Default about</p>'
        fr: '<p>About {project_name}</p>'
`
	var cfg ServerConfig
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("unmarshal canonical configuration: %v", err)
	}
	if cfg.Server.Logs.Access.Custom != "%msg%" || cfg.Server.Logs.Defaults.Rotate != "daily" || cfg.Server.Logs.Defaults.Keep != "7" {
		t.Errorf("canonical log defaults were not mapped: %+v", cfg.Server.Logs.Defaults)
	}
	if !cfg.Server.Metrics.Auth.AllowUnauthenticated {
		t.Error("metrics.allow_unauthenticated was not mapped")
	}
	if !cfg.Server.SSL.LetsEncrypt.Staging || !reflect.DeepEqual(cfg.Server.SSL.LetsEncrypt.Domains, []string{"example.com", "www.example.com"}) {
		t.Errorf("Let's Encrypt settings were not mapped: %+v", cfg.Server.SSL.LetsEncrypt)
	}
	if cfg.Server.RateLimit.AuthFailures.PrefixRequests != 30 || cfg.Server.RateLimit.AuthFailures.GlobalRequests != 2000 {
		t.Errorf("auth-failure budgets were not mapped: %+v", cfg.Server.RateLimit.AuthFailures)
	}
	if !reflect.DeepEqual(cfg.Server.TrustedProxies.Additional, []string{"192.0.2.0/24"}) || cfg.Server.TrustedProxies.IPHeader != "X-Forwarded-For" {
		t.Errorf("proxy settings were not mapped: %+v", cfg.Server.TrustedProxies)
	}
	if task := cfg.Server.Schedule.Tasks["geoip_update"]; task.Enabled || task.Schedule != "@every 1h" {
		t.Errorf("scheduler task settings were not mapped: %+v", task)
	}
	if cfg.Web.HSTS.Enabled || cfg.Web.HSTS.MaxAgeSeconds != 3600 || !cfg.Web.Headers.HonorDNT || cfg.Web.Headers.NELEnabled {
		t.Errorf("web header settings were not mapped: hsts=%+v headers=%+v", cfg.Web.HSTS, cfg.Web.Headers)
	}
	if about := cfg.Server.Branding.Content.About; about.Format != "html" || about.Body.Resolve("fr") != "<p>About {project_name}</p>" || about.Body.Resolve("de") != "<p>Default about</p>" {
		t.Errorf("wildcard About content settings were not mapped: %+v", about)
	}
}

func TestLocalizedBrandingContentBodyUnmarshalsLanguageMap(t *testing.T) {
	var config ServerConfig
	input := "branding:\n  content:\n    about:\n      format: html\n      body:\n        default: '<p>Default</p>'\n        fr: '<p>French</p>'\n"
	if err := yaml.Unmarshal([]byte(input), &config); err != nil {
		t.Fatalf("unmarshal localized branding content: %v", err)
	}
	if got := config.Server.Branding.Content.About.Body.Resolve("fr"); got != "<p>French</p>" {
		t.Fatalf("French content = %q, want localized value", got)
	}
	if got := config.Server.Branding.Content.About.Body.Resolve("de"); got != "<p>Default</p>" {
		t.Fatalf("fallback content = %q, want default value", got)
	}
}

func TestTrustedProxyConfigRejectsDNSNames(t *testing.T) {
	config := DefaultAppConfig()
	config.Server.TrustedProxies.Additional = []string{"proxy.example.com", "192.0.2.10", "2001:db8::/32"}
	validateProxyConfig(config, DefaultAppConfig().Server.TrustedProxies)
	if !reflect.DeepEqual(config.Server.TrustedProxies.Additional, []string{"192.0.2.10", "2001:db8::/32"}) {
		t.Fatalf("proxy list after invalid DNS entry = %v, want remaining IP/CIDR values", config.Server.TrustedProxies.Additional)
	}

	config.Server.TrustedProxies.Additional = []string{"192.0.2.10", "2001:db8::/32"}
	validateProxyConfig(config, DefaultAppConfig().Server.TrustedProxies)
	if !reflect.DeepEqual(config.Server.TrustedProxies.Additional, []string{"192.0.2.10", "2001:db8::/32"}) {
		t.Fatalf("valid proxy list = %v, want preserved IP/CIDR values", config.Server.TrustedProxies.Additional)
	}
}

func aiConfigurationKeys(spec string, archiveImport bool) []string {
	readingKeys := false
	var keys []string
	for _, line := range strings.Split(spec, "\n") {
		heading := strings.TrimSpace(line)
		if heading == "### Configuration Key Reference" {
			readingKeys = true
			continue
		}
		if readingKeys && heading == "#### Recorded state (written by the server, not settings)" {
			break
		}
		if readingKeys && heading == "### server.yml Examples" {
			break
		}
		if !readingKeys || !strings.HasPrefix(heading, "| ") {
			continue
		}
		columnEnd := strings.Index(heading[2:], "|")
		if columnEnd < 0 {
			continue
		}
		key := strings.Trim(strings.TrimSpace(heading[2:2+columnEnd]), string(rune(96)))
		if key != "" && key != "Key" && !strings.Contains(key, " ") && !strings.HasPrefix(key, "builds.") {
			if !archiveImport && strings.HasPrefix(key, "import.") {
				continue
			}
			if strings.Contains(key, ".{name}.") {
				for _, name := range []string{"header", "about", "privacy", "terms", "footer"} {
					keys = append(keys, strings.ReplaceAll(key, "{name}", name))
				}
				continue
			}
			if strings.Contains(key, "{role}") && strings.Contains(key, "{transport}") {
				for _, role := range []string{"admin", "security", "abuse", "general"} {
					for _, transport := range []string{"telegram", "discord", "slack", "generic"} {
						keys = append(keys, strings.NewReplacer("{role}", role, "{transport}", transport).Replace(key))
					}
				}
				continue
			}
			keys = append(keys, key)
		}
	}
	return keys
}

func declaresArchiveImport(idea string) bool {
	scopeStart := strings.Index(idea, "### Product scope & non-goals")
	if scopeStart < 0 {
		return false
	}
	scopeEnd := strings.Index(idea[scopeStart+len("### Product scope & non-goals"):], "\n### ")
	if scopeEnd >= 0 {
		scopeEnd += scopeStart + len("### Product scope & non-goals")
	} else {
		scopeEnd = len(idea)
	}
	scope := strings.ToLower(idea[scopeStart:scopeEnd])
	return strings.Contains(scope, "archive upload") || strings.Contains(scope, "archive import") || strings.Contains(scope, "import archive")
}

func captureConfigWarnings(t *testing.T, run func()) (string, error) {
	t.Helper()
	warningFile, err := os.CreateTemp(t.TempDir(), "vidveil-config-schema-warnings-")
	if err != nil {
		return "", err
	}
	defer func() { _ = warningFile.Close() }()
	previousStderr := os.Stderr
	os.Stderr = warningFile
	func() {
		defer func() { os.Stderr = previousStderr }()
		run()
	}()
	if err := warningFile.Sync(); err != nil {
		return "", err
	}
	if _, err := warningFile.Seek(0, 0); err != nil {
		return "", err
	}
	var warnings strings.Builder
	if _, err := warningFile.WriteTo(&warnings); err != nil {
		return "", err
	}
	return warnings.String(), nil
}
