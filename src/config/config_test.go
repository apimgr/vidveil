// SPDX-License-Identifier: MIT
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/paths"
	"gopkg.in/yaml.v3"
)

func TestDefaultAppConfig(t *testing.T) {
	cfg := DefaultAppConfig()

	if cfg == nil {
		t.Fatal("DefaultAppConfig() returned nil")
	}
	if cfg.CLI.BinaryDownload.Dir != "{data_dir}/cli" || cfg.CLI.BinaryDownload.RequireAuth {
		t.Errorf("CLI binary download defaults = %+v, want local data directory and public downloads", cfg.CLI.BinaryDownload)
	}
	if cfg.Web.Reports.RateLimitPerMinute != 60 || cfg.Web.Reports.RateLimitPerIPBurst != 10 {
		t.Errorf("browser report limits = %+v, want 60 per minute and 10 per 10 seconds", cfg.Web.Reports)
	}

	// Check server defaults
	if cfg.Server.Mode != "production" {
		t.Errorf("Expected mode 'production', got '%s'", cfg.Server.Mode)
	}
	if cfg.Server.Database.URL != "" {
		t.Errorf("database URL default = %q, want empty", cfg.Server.Database.URL)
	}
	if cfg.Server.Logs.Level != "" {
		t.Errorf("log level default = %q, want empty for mode-based resolution", cfg.Server.Logs.Level)
	}
	if !cfg.Server.Cache.TLSSkipVerify {
		t.Error("cache TLS skip-verify default = false, want true")
	}
	if cfg.Server.Pages.Help.MCP == "" {
		t.Error("VidVeil MCP project help should be populated from IDEA.md")
	}
	if cfg.Server.Tokens.MaxLinked != 25 || cfg.Server.Tokens.CookieMaxAge != "1y" || cfg.Server.Tokens.IdlePurgeDays != 0 {
		t.Errorf("owner-token defaults = %+v, want max-linked 25, cookie age 1y, and no idle purge", cfg.Server.Tokens)
	}
	if !cfg.Server.Metrics.Enabled || !cfg.Server.Metrics.Root.Enabled || cfg.Server.Metrics.Auth.AllowUnauthenticated {
		t.Errorf("metrics defaults = %+v, want enabled endpoints, root alias, and token authentication", cfg.Server.Metrics)
	}
	if cfg.Data.SecurityDir != "{data_dir}/security" || cfg.Data.CVE.Source != "https://nvd.nist.gov/feeds/json/cve/2.0" || cfg.Data.Trivy.Enabled {
		t.Errorf("security data defaults = %+v, want canonical NVD settings and disabled Trivy", cfg.Data)
	}
	if !cfg.Web.LLMS.IncludeEndpoints || cfg.Web.LLMS.IncludeSchemas {
		t.Errorf("llms.txt defaults = %+v, want endpoints/no schemas", cfg.Web.LLMS)
	}
	wantReportURL := "https://github.com/" + paths.ProjectOrg + "/" + paths.ProjectName + "/security/advisories/new"
	if cfg.Web.Security.ReportURL != wantReportURL {
		t.Errorf("web.security.report_url default = %q, want %q", cfg.Web.Security.ReportURL, wantReportURL)
	}

	if cfg.Server.Branding.Title != "vidveil" {
		t.Errorf("Expected title 'vidveil', got '%s'", cfg.Server.Branding.Title)
	}
	if cfg.Server.SEO.Sitemap.MaxURLs != 50000 || cfg.Server.SEO.Sitemap.IncludeImages {
		t.Errorf("Expected always-on sitemap defaults 50000/no images, got %+v", cfg.Server.SEO.Sitemap)
	}

	if cfg.Server.Address != "[::]" {
		t.Errorf("Expected address '[::]', got '%s'", cfg.Server.Address)
	}
	if cfg.Server.Restore != DefaultRestoreConfig() {
		t.Errorf("restore limits = %+v, want defaults %+v", cfg.Server.Restore, DefaultRestoreConfig())
	}

	// Check web defaults
	if cfg.Web.UI.Theme != "dark" {
		t.Errorf("Expected theme 'dark', got '%s'", cfg.Web.UI.Theme)
	}
	if len(cfg.Web.Security.Keyservers) != 1 || cfg.Web.Security.Keyservers[0] != "keys.openpgp.org" {
		t.Errorf("PGP keyserver defaults = %v, want [keys.openpgp.org]", cfg.Web.Security.Keyservers)
	}

	// Check search defaults
	if cfg.Search.ResultsPerPage != 50 {
		t.Errorf("Expected 50 results per page, got %d", cfg.Search.ResultsPerPage)
	}
	if cfg.Server.Pages.Contact.Antispam.MaxLinks != 10 || cfg.Server.Pages.Contact.Antispam.ReviewMinSeconds != 2 || cfg.Server.Pages.Contact.Antispam.ReviewMaxSeconds != 900 {
		t.Errorf("contact antispam defaults = %+v, want max_links 10 and review window 2..900 seconds", cfg.Server.Pages.Contact.Antispam)
	}
}

func TestTrackingConfigurationUsesCanonicalRootSection(t *testing.T) {
	var cfg AppConfig
	if err := yaml.Unmarshal([]byte("analytics:\n  provider: google\n  id: G-test\n"), &cfg); err != nil {
		t.Fatalf("unmarshal canonical analytics config: %v", err)
	}
	if cfg.Tracking.Type != "google" || cfg.Tracking.ID != "G-test" {
		t.Fatalf("root tracking config = %+v, want google provider and G-test id", cfg.Tracking)
	}
}

func TestDefaultSearchAndEngineConfig(t *testing.T) {
	cfg := DefaultAppConfig()
	if cfg.Search.ConcurrentRequests != 10 || cfg.Search.MinDurationSeconds != 600 || cfg.Search.ThumbnailCacheTTL != 1440 {
		t.Fatalf("search defaults = %+v", cfg.Search)
	}
	if !cfg.Search.AIFilter.Enabled || !cfg.Search.AIFilter.AllowUserOverride || len(cfg.Search.AIFilter.Keywords) == 0 {
		t.Fatalf("AI content filter defaults = %+v", cfg.Search.AIFilter)
	}
	if cfg.Engines.UserAgent.OS != "windows" || cfg.Engines.UserAgent.Version != "11" || cfg.Engines.UserAgent.Browser != "chrome" || cfg.Engines.UserAgent.BrowserVersion != "131" {
		t.Fatalf("engine user agent defaults = %+v", cfg.Engines.UserAgent)
	}
}

func TestDefaultScheduleConfig(t *testing.T) {
	schedule := DefaultAppConfig().Server.Schedule
	if schedule.Timezone != "America/New_York" || schedule.CatchUpWindow != "1h" {
		t.Fatalf("schedule defaults = %+v", schedule)
	}
	if schedule.Tasks["keyserver_retry"].Schedule != "@every 15m" || !schedule.Tasks["keyserver_retry"].Enabled {
		t.Fatalf("keyserver retry schedule = %+v", schedule.Tasks["keyserver_retry"])
	}
	if schedule.Tasks["health_probe"].Schedule != "@every 30s" || !schedule.Tasks["health_probe"].Enabled {
		t.Fatalf("health probe schedule = %+v", schedule.Tasks["health_probe"])
	}
	if schedule.Tasks["cookie_key_rotation"].Schedule != "20 3 * * *" || !schedule.Tasks["cookie_key_rotation"].Enabled {
		t.Fatalf("cookie key rotation schedule = %+v", schedule.Tasks["cookie_key_rotation"])
	}
	if !schedule.Tasks["geoip_update"].RetryOnFail || schedule.Tasks["geoip_update"].RetryDelay != "1h" {
		t.Fatalf("geoip retry defaults = %+v", schedule.Tasks["geoip_update"])
	}
	if !schedule.Tasks["blocklist_update"].RetryOnFail || schedule.Tasks["blocklist_update"].RetryDelay != "1h" {
		t.Fatalf("blocklist retry defaults = %+v", schedule.Tasks["blocklist_update"])
	}
	if !schedule.Tasks["cve_update"].RetryOnFail || schedule.Tasks["cve_update"].RetryDelay != "5m" {
		t.Fatalf("CVE retry defaults = %+v", schedule.Tasks["cve_update"])
	}
}

func TestDefaultContactConfig(t *testing.T) {
	contact := defaultContactConfig("example.test")
	if contact.Admin.Email != "webmaster@example.test" || contact.Security.Email != "security@example.test" {
		t.Fatalf("contact defaults = %+v", contact)
	}
	if contact.Abuse.Email != "abuse@example.test" || contact.Postmaster.Email != "postmaster@example.test" || contact.General.Email != "" || len(contact.Admin.Webhooks) != 0 || len(contact.Security.Webhooks) != 0 {
		t.Fatalf("optional contact defaults = %+v", contact)
	}
	withoutFQDN := defaultContactConfig("")
	if withoutFQDN.Admin.Email != "" || withoutFQDN.Security.Email != "" || withoutFQDN.Abuse.Email != "" || withoutFQDN.Postmaster.Email != "" {
		t.Fatalf("contact defaults without FQDN = %+v", withoutFQDN)
	}
}

func TestDefaultNotificationsConfig(t *testing.T) {
	notifications := defaultNotificationsConfig("example.test")
	if notifications.Email.SMTP.Port != 587 || notifications.Email.SMTP.TLS != "auto" || notifications.Email.From.Email != "no-reply@example.test" {
		t.Fatalf("email defaults = %+v", notifications.Email)
	}
	if !notifications.DatabaseError.Enabled || notifications.DatabaseError.Failures != 3 || !notifications.DiskLow.Enabled {
		t.Fatalf("service notification defaults = %+v", notifications)
	}
	if notifications.Email.Events.Startup || notifications.Email.Events.Shutdown || notifications.Email.Events.BackupComplete || notifications.Email.Events.IPBlocked || notifications.Email.Events.UpdateAvailable {
		t.Fatalf("optional email events default on: %+v", notifications.Email.Events)
	}
	if !notifications.Email.Events.BackupFailed || !notifications.Email.Events.SSLExpiring || !notifications.Email.Events.SSLRenewalFailed || !notifications.Email.Events.SecurityAlert || !notifications.Email.Events.SchedulerError || !notifications.Email.Events.UpdateInstalled || !notifications.Email.Events.UpdateFailed || !notifications.Email.Events.UpdateStaged {
		t.Fatalf("required email events default off: %+v", notifications.Email.Events)
	}
}

func TestI18NConfigDefaultsAndInvalidLocaleFallback(t *testing.T) {
	cfg := DefaultAppConfig()
	expected := make([]string, 0, len(i18n.SupportedLanguageRegistry))
	for _, locale := range i18n.SupportedLanguageRegistry {
		expected = append(expected, locale.Code)
	}
	if cfg.Server.I18N.DefaultLanguage != "en" || !slices.Equal(cfg.Server.I18N.AvailableLanguages, expected) {
		t.Fatalf("i18n defaults = %#v, want English and the complete locale registry %#v", cfg.Server.I18N, expected)
	}

	cfg.Server.I18N = I18NConfig{DefaultLanguage: "en", AvailableLanguages: []string{"en", "es", "fr", "de", "it", "ar"}}
	validateConfig(cfg)
	if len(cfg.Server.I18N.AvailableLanguages) != 6 {
		t.Fatalf("valid required-minimum locale override was not preserved: %#v", cfg.Server.I18N.AvailableLanguages)
	}
	cfg.Server.I18N = I18NConfig{DefaultLanguage: "en", AvailableLanguages: []string{"en", "es", "fr", "de", "it"}}
	validateConfig(cfg)
	if !slices.Equal(cfg.Server.I18N.AvailableLanguages, expected) {
		t.Fatalf("override below the six-language minimum did not restore defaults: %#v", cfg.Server.I18N.AvailableLanguages)
	}

	cfg.Server.I18N = I18NConfig{DefaultLanguage: "xx", AvailableLanguages: []string{"en", "xx"}}
	validateConfig(cfg)
	if cfg.Server.I18N.DefaultLanguage != "en" || len(cfg.Server.I18N.AvailableLanguages) == 0 {
		t.Fatalf("invalid i18n settings were not reset: %#v", cfg.Server.I18N)
	}
}

func TestGenericWebhookRequiresHTTPS(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Contact.Admin.Webhooks = map[string]string{"generic": "http://hooks.example/admin"}
	cfg.Server.Contact.Security.Webhooks = map[string]string{"generic": "HTTPS://hooks.example/security"}
	validateConfig(cfg)
	if cfg.Server.Contact.Admin.Webhooks["generic"] != "" {
		t.Fatal("insecure generic webhook URL was not discarded")
	}
	if cfg.Server.Contact.Security.Webhooks["generic"] != "HTTPS://hooks.example/security" {
		t.Fatal("valid case-insensitive HTTPS webhook URL was discarded")
	}
}

func TestUnmarshalConfigYAMLUsesFlexibleBooleanValues(t *testing.T) {
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML([]byte("server:\n  daemonize: OUI\n  pid_file: maybe\n"), cfg); err != nil {
		t.Fatalf("UnmarshalConfigYAML() error: %v", err)
	}
	if !cfg.Server.Daemonize {
		t.Error("truthy YAML boolean alias was not accepted")
	}
	if !cfg.Server.PIDFile {
		t.Error("invalid YAML boolean did not preserve the default")
	}
}

func TestRemoteLogsDefaultsAndInvalidSettings(t *testing.T) {
	cfg := DefaultAppConfig()
	remote := cfg.Server.Logs.Remote
	if remote.Loki.Enabled || remote.Loki.ForwardDebug || remote.Loki.BatchSize != 1000 || remote.Loki.FlushInterval != "1s" || remote.Loki.QueueCapacity != 10000 {
		t.Fatalf("remote Loki defaults = %+v", remote.Loki)
	}
	if remote.Syslog.Enabled || remote.Syslog.ForwardDebug || remote.Syslog.Transport != "udp" || remote.Syslog.Facility != "user" || remote.Syslog.TLS.VerifyPeer == nil || !*remote.Syslog.TLS.VerifyPeer {
		t.Fatalf("remote syslog defaults = %+v", remote.Syslog)
	}

	cfg.Server.Logs.Remote.Loki = RemoteLokiConfig{Enabled: true, PushURL: "http://example.com/not-loki"}
	validateConfig(cfg)
	if cfg.Server.Logs.Remote.Loki.Enabled {
		t.Fatal("invalid remote Loki configuration remained enabled")
	}
}

func TestGeoIPContentRestrictionsAreEmptyWithoutDurablePublicContent(t *testing.T) {
	cfg := DefaultAppConfig().Server.GeoIP
	cfg.ContentRestrictions = map[string][]string{"TOR": {"video:transient-result"}}
	validateGeoIPConfig(&cfg, DefaultAppConfig().Server.GeoIP)
	if len(cfg.ContentRestrictions) != 0 {
		t.Fatalf("content restrictions = %#v, want empty map", cfg.ContentRestrictions)
	}
}

func TestGeoIPBlockPoliciesUseDocumentedValues(t *testing.T) {
	cfg := DefaultAppConfig().Server.GeoIP
	cfg.UnknownBehavior = "block"
	cfg.TorBehavior = "block"
	validateGeoIPConfig(&cfg, DefaultAppConfig().Server.GeoIP)
	if cfg.UnknownBehavior != "block" || cfg.TorBehavior != "block" {
		t.Fatalf("documented block policies were reset: unknown=%q tor=%q", cfg.UnknownBehavior, cfg.TorBehavior)
	}
}

func TestRemoteSyslogAllowsDefaultTCPPortAndRejectsInvalidAppName(t *testing.T) {
	tests := []struct {
		name   string
		config RemoteSyslogConfig
	}{
		{name: "port must be in range", config: RemoteSyslogConfig{Enabled: true, Address: "logs.example:65536", Transport: "tcp", AppName: "vidveil", Facility: "user"}},
		{name: "app name rejects control characters", config: RemoteSyslogConfig{Enabled: true, Address: "logs.example:514", Transport: "tcp", AppName: "video\tveil", Facility: "user"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := DefaultAppConfig()
			cfg.Server.Logs.Remote.Syslog = test.config
			validateConfig(cfg)
			if cfg.Server.Logs.Remote.Syslog.Enabled {
				t.Fatal("invalid remote syslog configuration remained enabled")
			}
		})
	}
}

func TestRemoteSyslogUnixSocketValidation(t *testing.T) {
	for _, test := range []struct {
		name      string
		transport string
		wantOn    bool
	}{
		{name: "udp socket", transport: "udp", wantOn: true},
		{name: "tcp socket", transport: "tcp", wantOn: true},
		{name: "tls socket", transport: "tls"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := DefaultAppConfig()
			cfg.Server.Logs.Remote.Syslog = RemoteSyslogConfig{Enabled: true, Address: filepath.Join(t.TempDir(), "syslog.sock"), Transport: test.transport, AppName: "vidveil", Facility: "user"}
			validateConfig(cfg)
			if got := cfg.Server.Logs.Remote.Syslog.Enabled; got != test.wantOn {
				t.Fatalf("syslog enabled = %t, want %t", got, test.wantOn)
			}
		})
	}
}

func TestSecurityDataDirResolvesConfiguredRoot(t *testing.T) {
	dataDir := t.TempDir()
	cfg := DefaultAppConfig()
	cfg.Runtime.DataDir = dataDir
	if got, want := SecurityDataDir(cfg), filepath.Join(dataDir, "security"); got != want {
		t.Fatalf("default SecurityDataDir() = %q, want %q", got, want)
	}
	cfg.Data.SecurityDir = "datasets/security"
	if got, want := SecurityDataDir(cfg), filepath.Join(dataDir, "datasets", "security"); got != want {
		t.Fatalf("relative SecurityDataDir() = %q, want %q", got, want)
	}
}

func TestDataConfigRejectsNonCanonicalNVDEndpoint(t *testing.T) {
	defaults := DefaultAppConfig().Data
	for _, source := range []string{
		"https://nvd.nist.gov/",
		"https://nvd.nist.gov/feeds/json/cve/2.0/extra",
		"https://nvd.nist.gov/feeds/json/cve/2.0?redirect=https://example.com",
	} {
		t.Run(source, func(t *testing.T) {
			cfg := defaults
			cfg.CVE.Source = source
			validateDataConfig(&cfg, defaults)
			if cfg.CVE.Source != defaults.CVE.Source {
				t.Fatalf("NVD source = %q, want canonical endpoint %q", cfg.CVE.Source, defaults.CVE.Source)
			}
		})
	}
}

func TestWebReportRateLimitConfig(t *testing.T) {
	cfg := DefaultAppConfig()
	if err := yaml.Unmarshal([]byte("web:\n  reports:\n    rate_limit_per_minute: 45\n    rate_limit_per_ip_burst: 7\n"), cfg); err != nil {
		t.Fatal(err)
	}
	validateConfig(cfg)
	if cfg.Web.Reports.RateLimitPerMinute != 45 || cfg.Web.Reports.RateLimitPerIPBurst != 7 {
		t.Fatalf("configured browser report limits = %+v, want 45 and 7", cfg.Web.Reports)
	}

	cfg.Web.Reports = WebReportsConfig{}
	validateConfig(cfg)
	if cfg.Web.Reports.RateLimitPerMinute != 60 || cfg.Web.Reports.RateLimitPerIPBurst != 10 {
		t.Fatalf("invalid browser report limits = %+v, want defaults 60 and 10", cfg.Web.Reports)
	}
}

func TestWebSecurityPolicyConfigKey(t *testing.T) {
	cfg := DefaultAppConfig()
	const policy = "## Disclosure policy\n\nReport vulnerabilities privately.\n"
	if err := yaml.Unmarshal([]byte("web:\n  security:\n    policy: |\n      ## Disclosure policy\n\n      Report vulnerabilities privately.\n"), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Web.Security.PolicyText != policy {
		t.Fatalf("configured security policy = %q, want %q", cfg.Web.Security.PolicyText, policy)
	}

	encoded, err := yaml.Marshal(cfg.Web.Security)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), "policy:") || strings.Contains(string(encoded), "policy_text:") {
		t.Fatalf("security policy config key is not canonical: %s", encoded)
	}
}

func TestValidatePGPKeyserversRequiresBareHosts(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Web.Security.Keyservers = []string{"https://keys.openpgp.org"}
	validatePGPKeyservers(cfg)
	if len(cfg.Web.Security.Keyservers) != 1 || cfg.Web.Security.Keyservers[0] != "keys.openpgp.org" {
		t.Fatalf("invalid keyserver entry was not replaced with the default: %v", cfg.Web.Security.Keyservers)
	}

	cfg.Web.Security.Keyservers = []string{}
	validatePGPKeyservers(cfg)
	if len(cfg.Web.Security.Keyservers) != 0 {
		t.Fatalf("empty keyserver list should remain disabled: %v", cfg.Web.Security.Keyservers)
	}
}

func TestLocalizedHelpContentResolution(t *testing.T) {
	var body LocalizedContentBody
	if err := yaml.Unmarshal([]byte("fr: français\nen: English\n"), &body); err != nil {
		t.Fatal(err)
	}
	if got := body.ResolveWithFallback("fr", "Built-in"); got != "français" {
		t.Errorf("exact locale = %q, want français", got)
	}
	if got := body.ResolveWithFallback("de", "Built-in"); got != "Built-in" {
		t.Errorf("missing locale fallback = %q, want Built-in", got)
	}
	encoded, err := yaml.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip LocalizedContentBody
	if err := yaml.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if got := roundTrip.ResolveWithFallback("de", "Built-in"); got != "Built-in" {
		t.Errorf("round-trip missing locale fallback = %q, want Built-in; YAML: %s", got, encoded)
	}
	if err := yaml.Unmarshal([]byte("default: fallback\nfr: français\nen: English\n"), &body); err != nil {
		t.Fatal(err)
	}
	if got := body.ResolveWithFallback("de", "Built-in"); got != "fallback" {
		t.Errorf("default locale = %q, want fallback", got)
	}
	if err := yaml.Unmarshal([]byte("single language help"), &body); err != nil {
		t.Fatal(err)
	}
	if got := body.ResolveWithFallback("fr", "Built-in"); got != "single language help" {
		t.Errorf("scalar content = %q", got)
	}
}

func TestPrivacyPageTextIsBuiltIn(t *testing.T) {
	cfg := DefaultAppConfig()
	want := cfg.Server.Privacy.Content
	contents := []byte("server:\n  privacy:\n    content:\n      data_collection: Operator override\n      data_usage: Operator override\n      data_usage_if_sold: Operator override\n      data_security: Operator override\n")
	if err := yaml.Unmarshal(contents, cfg); err != nil {
		t.Fatalf("unmarshal privacy config: %v", err)
	}
	if cfg.Server.Privacy.Content != want {
		t.Fatalf("server.privacy.content changed built-in privacy text: got %+v, want %+v", cfg.Server.Privacy.Content, want)
	}
	encoded, err := marshalYAML(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if strings.Contains(string(encoded), "data_collection:") || strings.Contains(string(encoded), "data_usage_if_sold:") || strings.Contains(string(encoded), "data_security:") {
		t.Fatal("built-in privacy text is serialized as server.yml configuration")
	}
}

func TestNormalizeUpdateChannel(t *testing.T) {
	cases := map[string]string{
		"":              "stable",
		"stable":        "stable",
		"beta":          "beta",
		"devel":         "devel",
		"daily":         "devel",
		"rolling":       "devel",
		"dev":           "devel",
		"development":   "devel",
		" Development ": "devel",
	}
	for input, want := range cases {
		got, valid := NormalizeUpdateChannel(input)
		if !valid || got != want {
			t.Errorf("NormalizeUpdateChannel(%q) = (%q, %v), want (%q, true)", input, got, valid, want)
		}
	}
	if _, valid := NormalizeUpdateChannel("nightly"); valid {
		t.Error("NormalizeUpdateChannel(nightly) unexpectedly succeeded")
	}
}

func TestMCPAndLLMSConfigKeys(t *testing.T) {
	cfg := DefaultAppConfig()
	contents := []byte("server:\n  mcp:\n    enabled: false\n  pages:\n    help:\n      mcp: 'Project MCP help from config'\ndb:\n  driver: sqlite\n  url: /tmp/server.db\n  pool:\n    max_open: 12\n    max_idle: 4\nweb:\n  llms:\n    enabled: false\n    include_endpoints: false\n    include_schemas: true\n    custom_sections:\n      - title: More\n        content: Details\n")
	if err := yaml.Unmarshal(contents, cfg); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if cfg.Server.Pages.Help.MCP != "Project MCP help from config" {
		t.Fatalf("server.pages.help.mcp = %q", cfg.Server.Pages.Help.MCP)
	}
	if cfg.Server.Database.Driver != "sqlite" || cfg.Server.Database.URL != "/tmp/server.db" || cfg.Server.Database.Pool.MaxOpen != 12 || cfg.Server.Database.Pool.MaxIdle != 4 {
		t.Fatalf("db = %+v", cfg.Server.Database)
	}
	if cfg.Web.LLMS.IncludeEndpoints || !cfg.Web.LLMS.IncludeSchemas {
		t.Fatalf("web.llms config = %+v", cfg.Web.LLMS)
	}
	if len(cfg.Web.LLMS.CustomSections) != 1 || cfg.Web.LLMS.CustomSections[0].Title != "More" || cfg.Web.LLMS.CustomSections[0].Content != "Details" {
		t.Fatalf("web.llms custom sections = %#v", cfg.Web.LLMS.CustomSections)
	}
	encoded, err := marshalYAML(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if strings.Contains(string(encoded), "\n  mcp:\n    enabled:") {
		t.Fatal("server.mcp.enabled remains configurable")
	}
	if strings.Contains(string(encoded), "\n    sqlite:") || strings.Contains(string(encoded), "server_db:") {
		t.Fatal("removed server.database.sqlite settings remain configurable")
	}
	if !strings.Contains(string(encoded), "\ndb:\n") || strings.Contains(string(encoded), "database:") {
		t.Fatalf("database settings were not written under canonical db keys:\n%s", encoded)
	}
	legacy := DefaultAppConfig()
	if err := yaml.Unmarshal([]byte("server:\n  database:\n    url: /tmp/legacy.db\n"), legacy); err != nil {
		t.Fatalf("unmarshal legacy server.database key: %v", err)
	}
	if legacy.Server.Database.URL != DefaultAppConfig().Server.Database.URL {
		t.Fatalf("legacy server.database key was loaded: %q", legacy.Server.Database.URL)
	}
}

func TestValidateLLMSConfigRejectsInvalidSections(t *testing.T) {
	cfg := LLMSConfig{CustomSections: []LLMSSection{
		{Title: "Integration", Content: "Use [the API](/api/v1)."},
		{Title: "Unsafe", Content: "[run](javascript:alert(1))"},
		{Title: strings.Repeat("x", 81), Content: "Too long title."},
	}}
	validateLLMSConfig(&cfg)
	if len(cfg.CustomSections) != 1 || cfg.CustomSections[0].Title != "Integration" {
		t.Fatalf("validated custom sections = %#v, want only the valid section", cfg.CustomSections)
	}
}

func TestSQLiteDatabasePath(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	t.Setenv("DATABASE_DIR", "")
	defaultPath := filepath.Join(dataDir, "db", "server.db")
	for _, value := range []string{"", "{data_dir}/db/server.db"} {
		if got := SQLiteDatabasePath(value, dataDir); got != defaultPath {
			t.Errorf("SQLiteDatabasePath(%q) = %q, want %q", value, got, defaultPath)
		}
	}
	configured := filepath.Join(dataDir, "custom.db")
	if got := SQLiteDatabasePath(configured, dataDir); got != configured {
		t.Errorf("SQLiteDatabasePath(custom) = %q, want configured path %q", got, configured)
	}
	withPlaceholder := "{data_dir}/custom.db"
	if got := SQLiteDatabasePath(withPlaceholder, dataDir); got != configured {
		t.Errorf("SQLiteDatabasePath(placeholder) = %q, want %q", got, configured)
	}
}

func TestResolveSQLiteDatabasePath(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	want := filepath.Join(dataDir, "db", "server.db")
	for _, input := range []string{
		"file://" + filepath.ToSlash(want),
		want,
	} {
		got, err := ResolveSQLiteDatabasePath(input, dataDir)
		if err != nil {
			t.Fatalf("ResolveSQLiteDatabasePath(%q): %v", input, err)
		}
		if got != want {
			t.Errorf("ResolveSQLiteDatabasePath(%q) = %q, want %q", input, got, want)
		}
	}
	for _, input := range []string{want + "?mode=ro", "file://" + filepath.ToSlash(want) + "?_pragma=foreign_keys(1)"} {
		if _, err := ResolveSQLiteDatabasePath(input, dataDir); err == nil {
			t.Errorf("ResolveSQLiteDatabasePath(%q) accepted a query", input)
		}
	}
}

func TestLogsDefaultsInheritanceAndSparseYAML(t *testing.T) {
	var cfg AppConfig
	contents := []byte("server:\n  logs:\n    defaults:\n      custom: '{time} {level} {msg}'\n      rotate: daily\n      keep: 7d\n    access:\n      format: custom\n    audit:\n      enabled: true\n      format: json\n      rotate: monthly\n")
	if err := yaml.Unmarshal(contents, &cfg); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if cfg.Server.Logs.Server.Rotate != "daily" || cfg.Server.Logs.Server.Keep != "7d" || cfg.Server.Logs.Access.Custom != "{time} {level} {msg}" {
		t.Fatalf("inherited access log defaults = %+v", cfg.Server.Logs.Access)
	}
	if cfg.Server.Logs.Access.Rotate != "daily" || cfg.Server.Logs.Audit.Rotate != "monthly" || cfg.Server.Logs.Audit.Keep != "7d" {
		t.Fatalf("audit log defaults = %+v, want explicit monthly rotation and inherited retention", cfg.Server.Logs.Audit)
	}
	if cfg.Server.Logs.Server.Filename != "server.log" {
		t.Fatalf("server log filename = %q, want derived server.log", cfg.Server.Logs.Server.Filename)
	}

	encoded, err := marshalYAML(map[string]any{"server": map[string]any{"logs": map[string]any{"defaults": map[string]string{"rotate": "weekly,50MB"}}}})
	if err != nil {
		t.Fatalf("marshal YAML: %v", err)
	}
	if !strings.Contains(string(encoded), "\n  logs:\n    defaults:\n      rotate:") {
		t.Fatalf("YAML does not use two-space nesting:\n%s", encoded)
	}

	defaults := sparseLogsConfig(DefaultAppConfig().Server.Logs)
	if defaults.Debug.Filename != "" || defaults.Server.Filename != "" || defaults.App.Filename != "" {
		t.Fatal("generated log configuration repeats filenames instead of deriving them")
	}
	if defaults.Server.Rotate != "" || defaults.Server.Keep != "" || defaults.Access.Rotate != "monthly" || defaults.Audit.Rotate != "daily" {
		t.Fatalf("generated log overrides = server:%+v access:%+v audit:%+v", defaults.Server, defaults.Access, defaults.Audit)
	}

	customLog := filepath.Join(t.TempDir(), "audit-custom.jsonl")
	logs := DefaultAppConfig().Server.Logs
	logs.Audit.Filename = customLog
	if got := sparseLogsConfig(logs).Audit.Filename; got != customLog {
		t.Fatalf("custom audit filename = %q, want %q", got, customLog)
	}
}

func TestDefaultConfigOmitsAdminPanelSettings(t *testing.T) {
	data, err := yaml.Marshal(DefaultAppConfig())
	if err != nil {
		t.Fatalf("marshal default config: %v", err)
	}
	text := string(data)
	if strings.Contains(text, "server:\n  admin:\n") {
		t.Fatal("default config contains unsupported server.admin panel settings")
	}
	var root map[string]interface{}
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatalf("decode default config: %v", err)
	}
	contact, ok := root["contact"].(map[string]interface{})
	if !ok {
		t.Fatalf("default config omits top-level contact section: %q", text)
	}
	if _, ok := contact["admin"]; !ok {
		t.Fatalf("default config omits contact.admin: %q", text)
	}
}

func TestDefaultOutputSettingsOmitUnsetValues(t *testing.T) {
	data, err := yaml.Marshal(DefaultAppConfig())
	if err != nil {
		t.Fatalf("marshal default config: %v", err)
	}
	text := string(data)
	for _, key := range []string{"color", "emoji"} {
		if strings.Contains(text, key+": null") {
			t.Errorf("default config writes %s as null", key)
		}
	}
}

func TestParseSizeBytes(t *testing.T) {
	tests := []struct {
		value string
		want  uint64
		bad   bool
	}{{"1", 1, false}, {"1G", 1 << 30, false}, {"512M", 512 << 20, false}, {"2 KB", 2 << 10, false}, {"0", 0, true}, {"invalid", 0, true}, {"9223372036854775808", 0, true}}
	for _, test := range tests {
		got, err := ParseSizeBytes(test.value)
		if (err != nil) != test.bad || (!test.bad && got != test.want) {
			t.Errorf("ParseSizeBytes(%q) = %d, %v; want %d, error=%t", test.value, got, err, test.want, test.bad)
		}
	}
}

func TestValidateRestoreConfigUsesSpecDefaults(t *testing.T) {
	cfg := RestoreConfig{MaxArchiveSize: "bad", MaxExpandedSize: "0", MaxFiles: 0, MaxPathLength: 0}
	defaults := DefaultRestoreConfig()
	validateRestoreConfig(&cfg, defaults)
	if cfg != defaults {
		t.Fatalf("validated restore config = %+v, want %+v", cfg, defaults)
	}
}

func TestValidateMetricsConfigResetsInvalidHistogramBuckets(t *testing.T) {
	defaults := DefaultAppConfig().Server.Metrics
	for _, invalid := range [][]float64{
		nil,
		{},
		{0.1, 0.1},
		{0.1, 0.05},
		{-1},
		{math.NaN()},
		{math.Inf(1)},
	} {
		cfg := defaults
		cfg.DurationBuckets = invalid
		cfg.SizeBuckets = invalid
		validateMetricsConfig(&cfg, defaults)
		if !reflect.DeepEqual(cfg.DurationBuckets, defaults.DurationBuckets) || !reflect.DeepEqual(cfg.SizeBuckets, defaults.SizeBuckets) {
			t.Fatalf("invalid buckets %v were not reset to metric defaults", invalid)
		}
	}
}

func TestRestoreAndCLIMinimumConfigurationKeys(t *testing.T) {
	cfg := DefaultAppConfig()
	contents := []byte("server:\n  restore:\n    max_archive_size: 22GB\n    max_expanded_size: 52GB\n    max_files: 2000000\n    max_path_length: 8192\n  update:\n    cli_min_version: 1.2.3\n")
	if err := yaml.Unmarshal(contents, cfg); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	if cfg.Server.Restore != (RestoreConfig{MaxArchiveSize: "22GB", MaxExpandedSize: "52GB", MaxFiles: 2000000, MaxPathLength: 8192}) {
		t.Fatalf("restore config = %+v", cfg.Server.Restore)
	}
	if cfg.Server.Update.CLIMinVersion != "1.2.3" {
		t.Fatalf("minimum CLI version = %q, want 1.2.3", cfg.Server.Update.CLIMinVersion)
	}
}

func TestSaveAppConfigPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := SaveAppConfig(DefaultAppConfig(), path); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	want := os.FileMode(0600)
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("config permissions = %04o, want %04o", got, want)
	}
}

func TestLoadAppConfigRepairsPrivateConfigModesBeforeReading(t *testing.T) {
	configDir, dataDir := t.TempDir(), t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	dropDir := filepath.Join(configDir, "server.d")
	dropinPath := filepath.Join(dropDir, "10-test.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 8080\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretsPath, []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dropDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropinPath, []byte("server:\n  port: 8181\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if _, _, err := LoadAppConfig(configDir, dataDir); err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	for path, want := range map[string]os.FileMode{
		configPath: 0600, secretsPath: 0600, dropDir: 0700, dropinPath: 0600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("mode %s = %04o, want %04o", path, got, want)
		}
	}
}

func TestLoadAppConfigRejectsInsecureReadOnlySymlinkDropin(t *testing.T) {
	configDir, dataDir := t.TempDir(), t.TempDir()
	if err := SaveAppConfig(DefaultAppConfig(), filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatal(err)
	}
	dropDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropDir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "outside.yml")
	if err := os.WriteFile(target, []byte("server:\n  port: 8181\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dropDir, "10-outside.yml")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadAppConfig(configDir, dataDir); !errors.Is(err, ErrPrivatePath) {
		t.Fatalf("LoadAppConfig error = %v, want private path enforcement", err)
	}
}

func TestIsValidOperatorTokenUsesExactAdminFormat(t *testing.T) {
	if !IsValidOperatorToken("adm_0123456789ABCDEFGHIJKLMNOPQRSTUV") {
		t.Fatal("valid 32-character base62 operator token was rejected")
	}
	for _, token := range []string{"", "adm_short", "adm_0123456789ABCDEFGHIJKLMNOPQRSTU!", "mtr_0123456789ABCDEFGHIJKLMNOPQRSTUV"} {
		if IsValidOperatorToken(token) {
			t.Errorf("invalid operator token %q was accepted", token)
		}
	}
}

func TestLoadAppConfigPreservesMalformedSecretsFile(t *testing.T) {
	configDir, dataDir := t.TempDir(), t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  spec_version: "+CurrentSpecVersion+"\n"), 0600); err != nil {
		t.Fatalf("write server.yml: %v", err)
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	malformed := []byte("server: [broken\n")
	if err := os.WriteFile(secretsPath, malformed, 0600); err != nil {
		t.Fatalf("write malformed secrets: %v", err)
	}
	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig with malformed secrets: %v", err)
	}
	if !loaded.SecretsUnreadable || loaded.Server.Token != "" {
		t.Fatalf("malformed secrets state = unreadable:%t token-present:%t", loaded.SecretsUnreadable, loaded.Server.Token != "")
	}
	got, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatalf("read secrets after load: %v", err)
	}
	if !reflect.DeepEqual(got, malformed) {
		t.Fatalf("LoadAppConfig changed malformed secrets file: got %q, want %q", got, malformed)
	}
}

func TestLoadAppConfigReadOnlyDoesNotCreateFirstRunState(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	t.Setenv("DATABASE_URL", "libsql://db.example.invalid")

	loaded, configPath, err := LoadAppConfigReadOnly(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfigReadOnly: %v", err)
	}
	if loaded.Server.Database.Driver != "libsql" || loaded.Server.Database.URL != "libsql://db.example.invalid" {
		t.Fatalf("read-only first-run database settings = %+v", loaded.Server.Database)
	}
	for _, path := range []string{configPath, configDir, dataDir} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("read-only config created %q: %v", path, err)
		}
	}
	if loaded.Server.Security.EncryptionKey != "" || loaded.Server.SpecVersion != "" {
		t.Fatalf("read-only first-run config generated state: encryption_key_set=%t spec_version=%q", loaded.Server.Security.EncryptionKey != "", loaded.Server.SpecVersion)
	}
}

func TestSpecVersionRequiresResetAtConfiguredCutoff(t *testing.T) {
	beforeCutoff := time.Date(2027, 1, 1, 8, 7, 0, 0, time.UTC)
	atCutoff := time.Date(2027, 1, 1, 8, 8, 0, 0, time.UTC)
	for _, test := range []struct {
		name    string
		version string
		before  bool
		at      bool
	}{
		{name: "missing", version: "", before: true, at: true},
		{name: "invalid", version: "invalid", before: true, at: true},
		{name: "old installation", version: "202612310711", before: true, at: true},
		{name: "template cutoff", version: SpecResetCutoff, before: false, at: true},
		{name: "current build", version: CurrentSpecVersion, before: false, at: true},
		{name: "project cutoff", version: AppResetCutoff, before: false, at: false},
	} {
		if got := specVersionRequiresResetAt(test.version, beforeCutoff); got != test.before {
			t.Errorf("%s before reset cutoff = %t, want %t", test.name, got, test.before)
		}
		if got := specVersionRequiresResetAt(test.version, atCutoff); got != test.at {
			t.Errorf("%s at reset cutoff = %t, want %t", test.name, got, test.at)
		}
	}
}

func TestResetFloorEnablesResetWhenAppResetIsOff(t *testing.T) {
	if specResetEnabled(false, "") {
		t.Fatal("reset is enabled without app_reset or reset_floor")
	}
	if !specResetEnabled(false, "202612311211") {
		t.Fatal("reset_floor did not enable the reset")
	}
	if specResetEnabled(false, "not-a-version") {
		t.Fatal("invalid reset_floor enabled the reset")
	}
}

func TestSpecVersionMatchesAITitleAndResetCutoff(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join("..", "..", "AI.md"))
	if err != nil {
		t.Fatalf("read AI.md: %v", err)
	}
	lines := strings.Split(string(spec), "\n")
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "# {PROJECT_NAME} GO API Specification - ") {
		t.Fatalf("AI.md title line is missing the project version: %q", lines[0])
	}
	version := strings.TrimPrefix(lines[0], "# {PROJECT_NAME} GO API Specification - ")
	version = version[strings.LastIndex(version, ".")+1:]
	if CurrentSpecVersion != version {
		t.Fatalf("CurrentSpecVersion = %q, want AI.md title version %q", CurrentSpecVersion, version)
	}
	var cutoff string
	for _, line := range lines {
		const prefix = "- The **reset cutoff** is `"
		if strings.HasPrefix(line, prefix) {
			cutoff = strings.SplitN(strings.TrimPrefix(line, prefix), "`", 2)[0]
			break
		}
	}
	if cutoff == "" || SpecResetCutoff != cutoff {
		t.Fatalf("SpecResetCutoff = %q, want AI.md reset cutoff %q", SpecResetCutoff, cutoff)
	}
}

func TestAppResetBuildSettingMatchesSpec(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join("..", "..", "SPEC.md"))
	if err != nil {
		t.Fatalf("read SPEC.md: %v", err)
	}
	section := false
	appResetLines := 0
	cutoffLines := 0
	setByLines := 0
	for _, line := range strings.Split(string(spec), "\n") {
		if strings.HasPrefix(line, "## ") {
			section = strings.TrimSpace(line) == "## App reset"
			continue
		}
		if !section {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "app_reset:") {
			appResetLines++
			if strings.TrimSpace(strings.TrimPrefix(trimmed, "app_reset:")) != "true" {
				t.Fatalf("SPEC.md app_reset = %q, want true", trimmed)
			}
		}
		if strings.HasPrefix(trimmed, "reset_cutoff:") {
			cutoffLines++
			if strings.TrimSpace(strings.TrimPrefix(trimmed, "reset_cutoff:")) != AppResetCutoff {
				t.Fatalf("SPEC.md reset_cutoff = %q, want %q", trimmed, AppResetCutoff)
			}
		}
		if strings.HasPrefix(trimmed, "reset_floor:") {
			t.Fatalf("SPEC.md unexpectedly configures reset_floor: %q", trimmed)
		}
		if strings.HasPrefix(trimmed, "set_by:") {
			setByLines++
			if strings.TrimSpace(strings.TrimPrefix(trimmed, "set_by:")) != "specification" {
				t.Fatalf("SPEC.md set_by = %q, want specification", trimmed)
			}
		}
	}
	if !AppReset || cutoffLines != 1 || appResetLines != 1 || setByLines != 1 {
		t.Fatalf("reset build settings mismatch: enabled=%t cutoff=%q app_reset_lines=%d cutoff_lines=%d set_by_lines=%d", AppReset, AppResetCutoff, appResetLines, cutoffLines, setByLines)
	}
}

func TestSpecVersionToRecordUsesReachedCutoffAndFloor(t *testing.T) {
	if got := SpecVersionToRecord(time.Date(2027, 1, 1, 8, 7, 0, 0, time.UTC)); got != CurrentSpecVersion {
		t.Fatalf("record before reset cutoff = %q, want title version %q", got, CurrentSpecVersion)
	}
	if got := SpecVersionToRecord(time.Date(2027, 1, 1, 8, 8, 0, 0, time.UTC)); got != AppResetCutoff {
		t.Fatalf("record at reset cutoff = %q, want cutoff %q", got, AppResetCutoff)
	}
}

func TestResetInstallationDirectoriesPreservesRequiredStateAndRemovesLinks(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	backupDir := filepath.Join(dataDir, "backup")
	logDir := filepath.Join(configDir, "logs")
	sslDir := filepath.Join(configDir, "ssl")
	torDir := filepath.Join(configDir, "tor")
	i2pDir := filepath.Join(dataDir, "i2p")
	auditDir := filepath.Join(logDir, "audit")
	for _, path := range []string{configDir, backupDir, logDir, cacheDir, sslDir, torDir, i2pDir, auditDir} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{filepath.Join(configDir, "secrets.yml"), filepath.Join(dataDir, "favorite.db"), filepath.Join(backupDir, "saved.tar"), filepath.Join(logDir, "server.log"), filepath.Join(logDir, "audit.log"), filepath.Join(logDir, "audit.log.anchor"), filepath.Join(sslDir, "cert.pem"), filepath.Join(torDir, "torrc"), filepath.Join(i2pDir, "i2p.conf"), filepath.Join(auditDir, "2026.log")} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("preserve check"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: 202612310902\n"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "keep")
	if err := os.WriteFile(outsideFile, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(cacheDir, "external")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	paths := &AppPaths{Config: configDir, Data: dataDir, Cache: cacheDir, Backup: backupDir, Log: logDir}
	if err := ResetInstallationDirectories(paths); err != nil {
		t.Fatalf("ResetInstallationDirectories: %v", err)
	}
	for _, path := range []string{filepath.Join(dataDir, "favorite.db"), filepath.Join(logDir, "server.log"), filepath.Join(backupDir, "saved.tar"), link} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("reset path %q still exists or failed to inspect: %v", path, err)
		}
	}
	for _, path := range []string{filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "secrets.yml"), filepath.Join(logDir, "audit.log"), filepath.Join(logDir, "audit.log.anchor"), filepath.Join(sslDir, "cert.pem"), filepath.Join(torDir, "torrc"), filepath.Join(i2pDir, "i2p.conf"), filepath.Join(auditDir, "2026.log"), outsideFile} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("preserved path %q is unavailable: %v", path, err)
		}
	}
	configData, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil || strings.Contains(string(configData), "spec_version") {
		t.Fatalf("reset spec version remains in configuration: data=%q err=%v", configData, err)
	}
}

func TestResetKeepsLinkedConfigRootAndPreservesUnrecognizedContents(t *testing.T) {
	root := t.TempDir()
	configLink := filepath.Join(root, "config")
	configTarget := filepath.Join(root, "operator-config")
	dataDir := filepath.Join(root, "data")
	dropinDir := filepath.Join(configTarget, "server.d")
	for _, dir := range []string{configTarget, dataDir, dropinDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configTarget, "server.yml"), []byte("server:\n  spec_version: \"0\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	activeDropin := filepath.Join(dropinDir, "20-reset.yml")
	if err := os.WriteFile(activeDropin, []byte("server:\n  port: 8080\n"), 0600); err != nil {
		t.Fatal(err)
	}
	operatorFile := filepath.Join(configTarget, "operator-notes.txt")
	if err := os.WriteFile(operatorFile, []byte("keep this file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(configTarget, configLink); err != nil {
		t.Skipf("directory symlink creation unavailable: %v", err)
	}
	paths := &AppPaths{Config: configLink, Data: dataDir}
	if err := ResetInstallationDirectoriesWithVersion(paths, nil, CurrentSpecVersion); err != nil {
		t.Fatalf("ResetInstallationDirectoriesWithVersion: %v", err)
	}
	if info, err := os.Lstat(configLink); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlinked config root was not kept: info=%v err=%v", info, err)
	}
	if _, err := os.Stat(activeDropin); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("active drop-in remains after linked root reset: %v", err)
	}
	if data, err := os.ReadFile(operatorFile); err != nil || string(data) != "keep this file\n" {
		t.Fatalf("unrecognized linked-root content = %q, %v; want preserved", data, err)
	}
}

func TestResetLinkedAppRootsRemoveKnownContentsAndPreserveUnknown(t *testing.T) {
	for _, test := range []struct {
		name          string
		knownPath     string
		knownData     string
		lookalikePath string
	}{
		{name: "data", knownPath: "maintenance.flag", knownData: "maintenance"},
		{name: "data-assets", knownPath: filepath.Join("assets", "logo.svg"), knownData: "asset"},
		{name: "data-assets-png", knownPath: filepath.Join("assets", "logo.png"), knownData: "asset"},
		{name: "data-assets-ico", knownPath: filepath.Join("assets", "favicon.ico"), knownData: "asset"},
		{name: "data-assets-webp", knownPath: filepath.Join("assets", "logo.webp"), knownData: "asset"},
		{name: "data-assets-jpg", knownPath: filepath.Join("assets", "logo.jpg"), knownData: "asset"},
		{name: "cache", knownPath: filepath.Join("tmp", ".nvd-feed-reset.tmp"), knownData: "temporary"},
		{name: "log", knownPath: "server.log", knownData: "log"},
		{name: "log-rotation", knownPath: filepath.Join("old", "custom-server.log.20260101-120000"), knownData: "log", lookalikePath: filepath.Join("old", "custom-server.log.notes")},
		{name: "backup", knownPath: "vidveil_backup_2027-01-01.tar.gz", knownData: "backup", lookalikePath: "vidveil_backup_operator-notes.tar.gz"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			configDir := filepath.Join(root, "config")
			linkedRoot := filepath.Join(root, test.name)
			linkedTarget := filepath.Join(root, "operator-"+test.name)
			for _, dir := range []string{configDir, linkedTarget} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Dir(filepath.Join(linkedTarget, test.knownPath)), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: \"0\"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			knownPath := filepath.Join(linkedTarget, test.knownPath)
			if err := os.WriteFile(knownPath, []byte(test.knownData), 0600); err != nil {
				t.Fatal(err)
			}
			operatorFile := filepath.Join(linkedTarget, "operator-notes.txt")
			if err := os.WriteFile(operatorFile, []byte("keep this file\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var lookalikePath string
			if test.lookalikePath != "" {
				lookalikePath = filepath.Join(linkedTarget, test.lookalikePath)
				if err := os.WriteFile(lookalikePath, []byte("keep this file\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(linkedTarget, linkedRoot); err != nil {
				t.Skipf("directory symlink creation unavailable: %v", err)
			}
			paths := &AppPaths{Config: configDir}
			switch test.name {
			case "data", "data-assets", "data-assets-png", "data-assets-ico", "data-assets-webp", "data-assets-jpg":
				paths.Data = linkedRoot
			case "cache":
				paths.Cache = linkedRoot
			case "log", "log-rotation":
				paths.Log = linkedRoot
			case "backup":
				paths.Backup = linkedRoot
			}
			if err := ResetInstallationDirectoriesWithVersion(paths, nil, CurrentSpecVersion); err != nil {
				t.Fatalf("ResetInstallationDirectoriesWithVersion: %v", err)
			}
			if info, err := os.Lstat(linkedRoot); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("symlinked %s root was not kept: info=%v err=%v", test.name, info, err)
			}
			if _, err := os.Stat(knownPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("known %s content remains: %v", test.name, err)
			}
			if data, err := os.ReadFile(operatorFile); err != nil || string(data) != "keep this file\n" {
				t.Errorf("unrecognized %s content = %q, %v; want preserved", test.name, data, err)
			}
			if lookalikePath != "" {
				if data, err := os.ReadFile(lookalikePath); err != nil || string(data) != "keep this file\n" {
					t.Errorf("lookalike %s content = %q, %v; want preserved", test.name, data, err)
				}
			}
		})
	}
}

func TestResetLinkedSecurityRootsPreserveUnknownContents(t *testing.T) {
	for _, test := range []struct {
		name        string
		rootKind    string
		knownPath   string
		unknownPath string
	}{
		{name: "config-keyservers", rootKind: "config", knownPath: filepath.Join("security", "keyservers.state"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "config-private-key", rootKind: "config", knownPath: filepath.Join("security", "pgp.priv.asc.enc"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "config-staged-private-key", rootKind: "config", knownPath: filepath.Join("security", "pgp.priv.asc.enc.new"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "config-retired-private-key", rootKind: "config", knownPath: filepath.Join("security", "pgp.priv.old.asc.enc"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "config-public-key", rootKind: "config", knownPath: filepath.Join("security", "pgp.pub.asc"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "config-staged-public-key", rootKind: "config", knownPath: filepath.Join("security", "pgp.pub.asc.new"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "data-blocklist", rootKind: "data", knownPath: filepath.Join("security", "blocklists", "firehol_level1.txt"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "data-cve", rootKind: "data", knownPath: filepath.Join("security", "cve", "nvd.json"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "data-geoip-database", rootKind: "data", knownPath: filepath.Join("security", "geoip", "origin-asn.mmdb"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "data-geoip-marker", rootKind: "data", knownPath: filepath.Join("security", "geoip", "origin-asn.last_updated"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "data-trivy-database", rootKind: "data", knownPath: filepath.Join("security", "trivy", "trivy.db"), unknownPath: filepath.Join("security", "operator-notes.txt")},
		{name: "data-trivy-metadata", rootKind: "data", knownPath: filepath.Join("security", "trivy", "metadata.json"), unknownPath: filepath.Join("security", "operator-notes.txt")},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			configDir := filepath.Join(root, "config")
			linkedPath := filepath.Join(root, test.name)
			linkedTarget := filepath.Join(root, "operator-"+test.name)
			for _, dir := range []string{configDir, linkedTarget, filepath.Join(linkedTarget, "security"), filepath.Dir(filepath.Join(linkedTarget, test.knownPath))} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			serverConfigDir := configDir
			if test.rootKind == "config" {
				serverConfigDir = linkedTarget
			}
			if err := os.WriteFile(filepath.Join(serverConfigDir, "server.yml"), []byte("server:\n  spec_version: \"0\"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			knownPath := filepath.Join(linkedTarget, test.knownPath)
			if err := os.WriteFile(knownPath, []byte("remove this\n"), 0600); err != nil {
				t.Fatal(err)
			}
			unknownPath := filepath.Join(linkedTarget, test.unknownPath)
			if err := os.WriteFile(unknownPath, []byte("keep this\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(linkedTarget, linkedPath); err != nil {
				t.Skipf("directory symlink creation unavailable: %v", err)
			}
			paths := &AppPaths{Config: configDir}
			if test.rootKind == "config" {
				paths.Config = linkedPath
			} else {
				paths.Data = linkedPath
			}
			if err := ResetInstallationDirectoriesWithVersion(paths, nil, CurrentSpecVersion); err != nil {
				t.Fatalf("ResetInstallationDirectoriesWithVersion: %v", err)
			}
			if _, err := os.Stat(knownPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("known security content remains: %v", err)
			}
			if data, err := os.ReadFile(unknownPath); err != nil || string(data) != "keep this\n" {
				t.Errorf("unknown security content = %q, %v; want preserved", data, err)
			}
		})
	}
}

func TestResetKeepsSymlinkedDropinDirectoryAndDoesNotFollowNestedLinks(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	dropinTarget := filepath.Join(root, "operator-dropins")
	nestedTarget := filepath.Join(root, "unrelated")
	for _, dir := range []string{configDir, dataDir, dropinTarget, nestedTarget} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: \"0\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropinTarget, "old.yml"), []byte("old: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	unrelatedFile := filepath.Join(dropinTarget, "operator-notes.txt")
	if err := os.WriteFile(unrelatedFile, []byte("keep this file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(nestedTarget, "keep")
	if err := os.WriteFile(nestedFile, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(configDir, "server.d")
	if err := os.Symlink(dropinTarget, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	if err := os.Symlink(nestedTarget, filepath.Join(dropinTarget, "linked")); err != nil {
		t.Skipf("nested symlink creation unavailable: %v", err)
	}
	paths := &AppPaths{Config: configDir, Data: dataDir}
	if err := ResetInstallationDirectoriesWithVersion(paths, nil, CurrentSpecVersion); err != nil {
		t.Fatalf("ResetInstallationDirectoriesWithVersion: %v", err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlinked server.d was not kept: info=%v err=%v", info, err)
	}
	entries, err := os.ReadDir(dropinTarget)
	if err != nil || len(entries) != 1 || entries[0].Name() != "operator-notes.txt" {
		t.Fatalf("linked drop-in target entries = %#v, err=%v; want only the unrelated operator file", entries, err)
	}
	if _, err := os.Stat(unrelatedFile); err != nil {
		t.Fatalf("unrelated linked drop-in content was not preserved: %v", err)
	}
	if _, err := os.Stat(nestedFile); err != nil {
		t.Fatalf("nested symlink target was followed during reset: %v", err)
	}
}

func TestResetKeepsLinkedDatabaseNameAndRemovesTargetAndJournals(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	dbLink := filepath.Join(dataDir, "db")
	dbDir := filepath.Join(root, "linked-db-dir")
	targetDir := filepath.Join(root, "external-db")
	for _, dir := range []string{configDir, dataDir, dbDir, targetDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  spec_version: \"0\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(dbLink, "server.db")
	targetPath := filepath.Join(targetDir, "server.db")
	for _, path := range []string{targetPath, targetPath + "-wal", targetPath + "-shm", targetPath + "-journal"} {
		if err := os.WriteFile(path, []byte("db"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(dbDir, dbLink); err != nil {
		t.Skipf("directory symlink creation unavailable: %v", err)
	}
	if err := os.Symlink(targetPath, databasePath); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	paths := &AppPaths{Config: configDir, Data: dataDir}
	if err := ResetInstallationDirectoriesWithVersion(paths, nil, CurrentSpecVersion, databasePath); err != nil {
		t.Fatalf("ResetInstallationDirectoriesWithVersion: %v", err)
	}
	if info, err := os.Lstat(databasePath); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("database link was not kept: info=%v err=%v", info, err)
	}
	if info, err := os.Lstat(dbLink); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("database directory link was not kept: info=%v err=%v", info, err)
	}
	for _, path := range []string{targetPath, targetPath + "-wal", targetPath + "-shm", targetPath + "-journal"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("linked database target %q remains or failed to inspect: %v", path, err)
		}
	}
}

func TestResetInstallationDirectoriesKeepsSpecVersionWhenCleanupFails(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	paths := &AppPaths{
		Config: configDir,
		Data:   filepath.Join(root, "data"),
		Cache:  filepath.Join(root, "cache"),
		Log:    filepath.Join(root, "log"),
		Backup: filepath.Join(root, "backup"),
	}
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	const recordedVersion = "202612311211"
	if err := os.WriteFile(configPath, []byte("server:\n  spec_version: "+recordedVersion+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	blockingDirectory := filepath.Join(root, "database.db")
	if err := os.Mkdir(blockingDirectory, 0700); err != nil {
		t.Fatal(err)
	}

	err := ResetInstallationDirectories(paths, blockingDirectory)
	if err == nil {
		t.Fatal("reset succeeded despite a directory occupying the database file path")
	}
	data, readErr := os.ReadFile(configPath)
	if readErr != nil {
		t.Fatalf("read configuration after interrupted cleanup: %v", readErr)
	}
	if !strings.Contains(string(data), "spec_version: "+recordedVersion) {
		t.Fatalf("spec-version record was removed before cleanup completed: %s", data)
	}
}

func TestResetInstallationDirectoriesRecordsVersionAfterCleanup(t *testing.T) {
	root := t.TempDir()
	paths := &AppPaths{
		Config: filepath.Join(root, "config"),
		Data:   filepath.Join(root, "data"),
		Cache:  filepath.Join(root, "cache"),
		Log:    filepath.Join(root, "log"),
		Backup: filepath.Join(root, "backup"),
	}
	if err := os.MkdirAll(paths.Config, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(paths.Config, "server.yml")
	lockPath := filepath.Join(paths.Config, "instance.lock")
	if err := os.WriteFile(configPath, []byte("server:\n  spec_version: 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, []byte("held"), 0600); err != nil {
		t.Fatal(err)
	}
	transient := filepath.Join(paths.Data, "old.json")
	if err := os.MkdirAll(paths.Data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transient, []byte("old data"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := ResetInstallationDirectoriesWithVersion(paths, nil, CurrentSpecVersion); err != nil {
		t.Fatalf("ResetInstallationDirectoriesWithVersion: %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(data), `spec_version: "`+CurrentSpecVersion+`"`) {
		t.Fatalf("final reset version = %q, err=%v", data, err)
	}
	if _, err := os.Stat(transient); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old data survived completed reset: %v", err)
	}
	if lock, err := os.ReadFile(lockPath); err != nil || string(lock) != "held" {
		t.Fatalf("instance lock changed during reset: content=%q err=%v", lock, err)
	}
}

func TestResetInstallationDirectoriesRerunsAfterInterruptedWipe(t *testing.T) {
	root := t.TempDir()
	paths := &AppPaths{
		Config: filepath.Join(root, "config"),
		Data:   filepath.Join(root, "data"),
		Cache:  filepath.Join(root, "cache"),
		Log:    filepath.Join(root, "log"),
		Backup: filepath.Join(root, "backup"),
	}
	if err := os.MkdirAll(paths.Config, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(paths.Config, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  spec_version: \"0\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	oldData := filepath.Join(paths.Data, "old.json")
	if err := os.MkdirAll(paths.Data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldData, []byte("old data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Backup, []byte("blocks cleanup"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ResetInstallationDirectoriesWithVersion(paths, nil, CurrentSpecVersion); err == nil {
		t.Fatal("reset succeeded with a file blocking the backup directory")
	}
	if _, err := os.Stat(oldData); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("data before the interruption remained: %v", err)
	}
	marker, err := os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(marker), `spec_version: "0"`) {
		t.Fatalf("interrupted reset marker = %q, err=%v; want stale marker", marker, err)
	}
	if err := os.Remove(paths.Backup); err != nil {
		t.Fatalf("remove test blocker: %v", err)
	}
	if err := ResetInstallationDirectoriesWithVersion(paths, nil, CurrentSpecVersion); err != nil {
		t.Fatalf("rerun interrupted reset: %v", err)
	}
	finalConfig, err := os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(finalConfig), `spec_version: "`+CurrentSpecVersion+`"`) {
		t.Fatalf("completed reset record = %q, err=%v", finalConfig, err)
	}
}

func TestResetInstallationDirectoriesPreservesCurrentDatabaseFiles(t *testing.T) {
	root := t.TempDir()
	paths := &AppPaths{
		Config: filepath.Join(root, "config"),
		Data:   filepath.Join(root, "data"),
		Cache:  filepath.Join(root, "cache"),
		Log:    filepath.Join(root, "log"),
		Backup: filepath.Join(root, "backup"),
	}
	if err := os.MkdirAll(paths.Config, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.Config, "server.yml"), []byte("server:\n  spec_version: 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(paths.Data, "db", "server.db")
	for path, content := range map[string][]byte{
		databasePath:          []byte("database"),
		databasePath + "-wal": []byte("wal"),
		databasePath + "-shm": []byte("shm"),
		filepath.Join(paths.Data, "assets", "old.json"): []byte("old data"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	preserved := []string{databasePath, databasePath + "-wal", databasePath + "-shm", databasePath + "-journal"}
	if err := ResetInstallationDirectoriesPreservingFiles(paths, preserved); err != nil {
		t.Fatalf("ResetInstallationDirectoriesPreservingFiles: %v", err)
	}
	for _, path := range preserved[:3] {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("current database file %s was removed: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(paths.Data, "assets", "old.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("unpreserved data remains, stat error = %v", err)
	}
}

func TestWriteResetConnectionConfigKeepsOnlyDatabaseSettings(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	current := DefaultAppConfig()
	current.Server.Database.Driver = "postgres"
	current.Server.Database.Host = "db.example.test"
	current.Server.Database.Password = "db-secret"
	if err := WriteResetConnectionConfig(configPath, current); err != nil {
		t.Fatalf("WriteResetConnectionConfig: %v", err)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(serverData), "driver: postgres") || !strings.Contains(string(serverData), "spec_version: \"0\"") || strings.Contains(string(serverData), "branding:") || strings.Contains(string(serverData), "db-secret") {
		t.Fatalf("reset server config contains unexpected settings: %s", serverData)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secretsData), "db-secret") || strings.Contains(string(secretsData), "operator_token") {
		t.Fatalf("reset secrets do not contain only database credentials: %s", secretsData)
	}
}

func TestWriteResetConnectionConfigPreservesDatabaseEnvironmentReferences(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("db:\n  driver: postgres\n  host: ${VIDVEIL_TEST_DB_HOST}\n  password: ${VIDVEIL_TEST_DB_PASSWORD}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIDVEIL_TEST_DB_HOST", "db.example.test")
	t.Setenv("VIDVEIL_TEST_DB_PASSWORD", "resolved-secret")
	current := DefaultAppConfig()
	current.Server.Database.Driver = "postgres"
	current.Server.Database.Host = "db.example.test"
	current.Server.Database.Password = "resolved-secret"
	if err := WriteResetConnectionConfig(configPath, current); err != nil {
		t.Fatalf("WriteResetConnectionConfig: %v", err)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(serverData), "${VIDVEIL_TEST_DB_HOST}") || strings.Contains(string(serverData), "db.example.test") {
		t.Fatalf("reset configuration did not retain the host reference: %s", serverData)
	}
	if !strings.Contains(string(secretsData), "${VIDVEIL_TEST_DB_PASSWORD}") || strings.Contains(string(secretsData), "resolved-secret") {
		t.Fatalf("reset secrets did not retain the password reference: %s", secretsData)
	}
}

func TestDNSCredentialsAreEncryptedOnDiskAndHiddenFromJSON(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	cfg := DefaultAppConfig()
	cfg.Server.SSL.LetsEncrypt.DNSProvider = "cloudflare"
	cfg.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"CF_DNS_API_TOKEN": "sensitive-token-value"}
	path := filepath.Join(configDir, "server.yml")
	if err := SaveAppConfig(cfg, path); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets: %v", err)
	}
	if strings.Contains(string(contents), "sensitive-token-value") || strings.Contains(string(contents), "dns_credentials") || strings.Contains(string(secrets), "sensitive-token-value") || !strings.Contains(string(secrets), "enc:v1:") {
		t.Fatal("DNS credential was not encrypted at rest")
	}
	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	if got := loaded.Server.SSL.LetsEncrypt.DNSCredentials["CF_DNS_API_TOKEN"]; got != "sensitive-token-value" {
		t.Fatalf("loaded DNS credential = %q", got)
	}
	encoded, err := json.Marshal(loaded.Server.SSL.LetsEncrypt)
	if err != nil {
		t.Fatalf("marshal config JSON: %v", err)
	}
	if strings.Contains(string(encoded), "sensitive-token-value") || strings.Contains(string(encoded), "dns_credentials") {
		t.Fatal("DNS credentials appeared in JSON serialization")
	}
}

func TestDNSCredentialFilePathStaysInServerConfig(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	cfg := DefaultAppConfig()
	cfg.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{
		"DNSUPDATE_TSIG_FILE":   "dns.conf",
		"DNSUPDATE_TSIG_KEY":    "acme-key",
		"DNSUPDATE_TSIG_SECRET": "c2VjcmV0",
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := SaveAppConfig(cfg, configPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read server config: %v", err)
	}
	secretData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets: %v", err)
	}
	if !strings.Contains(string(serverData), "DNSUPDATE_TSIG_FILE: dns.conf") {
		t.Fatalf("key-file path is not in server.yml: %s", serverData)
	}
	if strings.Contains(string(secretData), "DNSUPDATE_TSIG_FILE") || strings.Contains(string(secretData), "acme-key") || strings.Contains(string(secretData), "c2VjcmV0") || !strings.Contains(string(secretData), "enc:v1:") {
		t.Fatalf("DNS key path or plaintext credentials found in secrets.yml: %s", secretData)
	}
	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	credentials := loaded.Server.SSL.LetsEncrypt.DNSCredentials
	if credentials["DNSUPDATE_TSIG_FILE"] != "dns.conf" || credentials["DNSUPDATE_TSIG_KEY"] != "acme-key" || credentials["DNSUPDATE_TSIG_SECRET"] != "c2VjcmV0" {
		t.Fatalf("loaded DNS credentials = %#v", credentials)
	}
	if err := SaveAppConfig(loaded, configPath); err != nil {
		t.Fatalf("SaveAppConfig unchanged import: %v", err)
	}
	serverAfterUnchangedSave, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsAfterUnchangedSave, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	before, beforeErr := decodeConfigMap(serverData)
	after, afterErr := decodeConfigMap(serverAfterUnchangedSave)
	beforePath, beforeOK := pathValue(before, "ssl", "letsencrypt", "dns", "credentials", "DNSUPDATE_TSIG_FILE")
	afterPath, afterOK := pathValue(after, "ssl", "letsencrypt", "dns", "credentials", "DNSUPDATE_TSIG_FILE")
	if beforeErr != nil || afterErr != nil || !beforeOK || !afterOK || beforePath != afterPath {
		t.Fatalf("unchanged imported key-file path changed during config save")
	}
	if !reflect.DeepEqual(secretsAfterUnchangedSave, secretData) {
		before, beforeErr := decodeConfigMap(secretData)
		after, afterErr := decodeConfigMap(secretsAfterUnchangedSave)
		beforeDNS, beforeOK := pathValue(before, "ssl", "letsencrypt", "dns", "credentials")
		afterDNS, afterOK := pathValue(after, "ssl", "letsencrypt", "dns", "credentials")
		if beforeErr != nil || afterErr != nil || !beforeOK || !afterOK || !reflect.DeepEqual(beforeDNS, afterDNS) {
			t.Fatalf("unchanged imported DNS credentials were rewritten")
		}
	}
	loaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_KEY"] = "changed-acme-key"
	loaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_SECRET"] = "bmV3c2VjcmV0"
	if err := SaveAppConfig(loaded, configPath); err != nil {
		t.Fatalf("SaveAppConfig changed import: %v", err)
	}
	reloaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig after changed import: %v", err)
	}
	if reloaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_KEY"] != "changed-acme-key" || reloaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_SECRET"] != "bmV3c2VjcmV0" || reloaded.Server.SSL.LetsEncrypt.DNSCredentials["DNSUPDATE_TSIG_FILE"] != "dns.conf" {
		t.Fatalf("changed file import was not persisted: %#v", reloaded.Server.SSL.LetsEncrypt.DNSCredentials)
	}
}

func TestPeekServerStartupSettingsReadsOnlyDNSKeyFilePath(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	contents := "ssl:\n  letsencrypt:\n    dns:\n      credentials:\n        DNSUPDATE_TSIG_FILE: key.conf\n        DNSUPDATE_TSIG_SECRET: do-not-read-before-drop\n"
	if err := os.WriteFile(configPath, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	peek := PeekServerStartupSettings(configPath, true)
	if peek.DNSKeyFile != "key.conf" {
		t.Fatalf("DNSKeyFile = %q, want key.conf", peek.DNSKeyFile)
	}
	if peek.Address != "" || peek.Port != "" {
		t.Fatalf("DNS-only early peek read unrelated settings: %#v", peek)
	}
}

func TestPeekServerStartupSettingsDoesNotReadDNSKeyFileInUserMode(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := "ssl:\n  letsencrypt:\n    dns:\n      credentials:\n        DNSUPDATE_TSIG_FILE: /root-only/dns.conf\n"
	if err := os.WriteFile(configPath, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	peek := PeekServerStartupSettings(configPath, false)
	if peek.DNSKeyFile != "" {
		t.Fatalf("user-mode peek exposed DNS key file path %q", peek.DNSKeyFile)
	}
}

func TestBackupPasswordIsStoredInSecretsFile(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	cfg := DefaultAppConfig()
	cfg.Server.Backup.Encryption.Enabled = true
	cfg.Server.Backup.Encryption.Password = "private-backup-password"
	configPath := filepath.Join(configDir, "server.yml")
	if err := SaveAppConfig(cfg, configPath); err != nil {
		t.Fatal(err)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverData), "private-backup-password") || strings.Contains(string(secretsData), "private-backup-password") || !strings.Contains(string(secretsData), "enc:v1:") || !strings.Contains(string(secretsData), "encryption:") || !strings.Contains(string(secretsData), "password:") {
		t.Fatalf("backup password was not encrypted in secrets.yml; server=%q secrets=%q", serverData, secretsData)
	}
	secretInfo, err := os.Stat(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if secretInfo.Mode().Perm() != 0600 {
		t.Fatalf("secrets.yml permissions = %04o, want 0600", secretInfo.Mode().Perm())
	}
	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Server.Backup.EncryptionPassword; got != "private-backup-password" {
		t.Fatalf("loaded backup password = %q", got)
	}
	encoded, err := json.Marshal(loaded.Server.Backup)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private-backup-password") {
		t.Fatal("backup password appeared in JSON serialization")
	}
}

func TestUnreadableEncryptedBackupPasswordFailsClosed(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	cfg := DefaultAppConfig()
	cfg.Server.Backup.EncryptionPassword = "private-backup-password"
	configPath := filepath.Join(configDir, "server.yml")
	if err := SaveAppConfig(cfg, configPath); err != nil {
		t.Fatal(err)
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	data, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), cfg.Server.Security.EncryptionKey, strings.Repeat("0", 64), 1)
	if updated == string(data) {
		t.Fatal("could not locate encryption key in secrets.yml")
	}
	if err := os.WriteFile(secretsPath, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Server.Backup.PasswordUnreadable || loaded.Server.Backup.EncryptionPassword != "" {
		t.Fatalf("unreadable backup password state = (%v, %q), want fail-closed unreadable with no usable password", loaded.Server.Backup.PasswordUnreadable, loaded.Server.Backup.EncryptionPassword)
	}
}

func TestMaskedBackupPasswordRestoresAsUnset(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := SaveAppConfig(DefaultAppConfig(), configPath); err != nil {
		t.Fatal(err)
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.WriteFile(secretsPath, []byte("server:\n  backup:\n    encryption_password: \"********\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Server.Backup.EncryptionPassword != "" || loaded.Server.Backup.PasswordUnreadable {
		t.Fatalf("masked backup password loaded as (%q, unreadable=%v), want empty and readable", loaded.Server.Backup.EncryptionPassword, loaded.Server.Backup.PasswordUnreadable)
	}
	data, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "********") {
		t.Fatalf("masked bundle value was not cleared during restore: %s", data)
	}
}

func TestPlaintextDNSCredentialsInSymlinkDropinAreNotWritten(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	if err := SaveAppConfig(DefaultAppConfig(), filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	dropDir := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(dropDir, 0700); err != nil {
		t.Fatalf("create drop-in directory: %v", err)
	}
	targetPath := filepath.Join(dropDir, "dns-target.yml")
	dropPath := filepath.Join(dropDir, "dns.yml")
	if err := os.WriteFile(targetPath, []byte("ssl:\n  letsencrypt:\n    dns:\n      provider: cloudflare\n      credentials:\n        CF_DNS_API_TOKEN: plaintext-token\n"), 0600); err != nil {
		t.Fatalf("write drop-in: %v", err)
	}
	if err := os.Symlink(targetPath, dropPath); err != nil {
		t.Fatalf("symlink drop-in: %v", err)
	}
	if _, _, err := LoadAppConfig(configDir, dataDir); err != nil {
		t.Fatalf("LoadAppConfig rejected a read-only symlink drop-in: %v", err)
	}
	targetData, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatalf("read unchanged symlink target: %v", err)
	}
	if !strings.Contains(string(targetData), "plaintext-token") {
		t.Fatal("read-only symlink target was unexpectedly modified")
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read secrets.yml: %v", err)
	}
	if strings.Contains(string(secretsData), "plaintext-token") || !strings.Contains(string(secretsData), "enc:v1:") {
		t.Fatalf("credential was not encrypted in secrets.yml before leaving the symlink source read-only: %s", secretsData)
	}
}

func TestLoadAppConfigAcceptsServerConfigSymlinkOutsideConfigDir(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "server.yml")
	if err := SaveAppConfig(DefaultAppConfig(), target); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatalf("symlink server.yml: %v", err)
	}
	if _, _, err := LoadAppConfig(configDir, dataDir); err != nil {
		t.Fatalf("LoadAppConfig through server.yml symlink: %v", err)
	}
}

func TestIsTruthy(t *testing.T) {
	tests := []struct {
		input    string
		expected bool
	}{
		// Truthy values
		{"1", true},
		{"yes", true},
		{"YES", true},
		{"true", true},
		{"TRUE", true},
		{"enable", true},
		{"enabled", true},
		{"on", true},
		{"ON", true},
		// Falsy values
		{"0", false},
		{"no", false},
		{"NO", false},
		{"false", false},
		{"FALSE", false},
		{"disable", false},
		{"disabled", false},
		{"off", false},
		{"OFF", false},
		{"", false},
		// Invalid defaults to false
		{"invalid", false},
		{"maybe", false},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := IsTruthy(tt.input)
			if result != tt.expected {
				t.Errorf("IsTruthy(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

func TestNormalizeMode(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"dev", "development"},
		{"devel", "development"},
		{"DEV", "development"},
		{"development", "development"},
		{"DEVELOPMENT", "development"},
		{"debug", "debug"},
		{" DEBUG ", "debug"},
		{"prod", "production"},
		{"PROD", "production"},
		{"production", "production"},
		{"PRODUCTION", "production"},
		{"", "production"},
		{"invalid", "production"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := NormalizeMode(tt.input)
			if result != tt.expected {
				t.Errorf("NormalizeMode(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestGetAppPaths(t *testing.T) {
	// Test with custom paths
	customConfig := "/tmp/test-config"
	customData := "/tmp/test-data"

	paths := GetAppPaths(customConfig, customData)

	if paths.Config != customConfig {
		t.Errorf("Expected config path %q, got %q", customConfig, paths.Config)
	}

	if paths.Data != customData {
		t.Errorf("Expected data path %q, got %q", customData, paths.Data)
	}
}

func TestGetAppPathsUsesEnvOverrides(t *testing.T) {
	t.Setenv("CONFIG_DIR", "/tmp/env-config")
	t.Setenv("DATA_DIR", "/tmp/env-data")
	t.Setenv("CACHE_DIR", "/tmp/env-cache")
	t.Setenv("LOG_DIR", "/tmp/env-log")
	t.Setenv("BACKUP_DIR", "/tmp/env-backup")

	paths := GetAppPaths("", "")

	if paths.Config != "/tmp/env-config" {
		t.Errorf("Expected config path from env, got %q", paths.Config)
	}

	if paths.Data != "/tmp/env-data" {
		t.Errorf("Expected data path from env, got %q", paths.Data)
	}

	if paths.Cache != "/tmp/env-cache" {
		t.Errorf("Expected cache path from env, got %q", paths.Cache)
	}

	if paths.Log != "/tmp/env-log" {
		t.Errorf("Expected log path from env, got %q", paths.Log)
	}

	if paths.Backup != "/tmp/env-backup" {
		t.Errorf("Expected backup path from env, got %q", paths.Backup)
	}
}

func TestPeekServerStartupSettingsReadsOnlyEarlyDirectoryAndUpdateKeys(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	want := ServerStartupPeek{
		DataDir: "/var/lib/vidveil-custom", CacheDir: "/var/cache/vidveil-custom",
		LogDir: "/var/log/vidveil-custom", BackupDir: "/mnt/vidveil-backups",
		UpdateBranch: "beta", Port: "8080",
	}
	data := []byte("data:\n  dir: " + want.DataDir + "\ncache:\n  dir: " + want.CacheDir + "\nlogging:\n  dir: " + want.LogDir + "\nbackup:\n  dir: " + want.BackupDir + "\nupdate:\n  branch: " + want.UpdateBranch + "\nserver:\n  port: \"8080\"\n")
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	got := PeekServerStartupSettings(configPath)
	for _, item := range []struct{ name, got, want string }{
		{"data.dir", got.DataDir, want.DataDir}, {"cache.dir", got.CacheDir, want.CacheDir},
		{"logging.dir", got.LogDir, want.LogDir}, {"backup.dir", got.BackupDir, want.BackupDir},
		{"update.branch", got.UpdateBranch, want.UpdateBranch}, {"server.port", got.Port, want.Port},
	} {
		if item.got != item.want {
			t.Errorf("early peek %s = %q, want %q", item.name, item.got, item.want)
		}
	}
}

func TestGetDatabaseDirUsesEnvOverride(t *testing.T) {
	t.Setenv("DATABASE_DIR", "/tmp/env-sqlite")

	dbDir := GetDatabaseDir("/tmp/env-data")
	if dbDir != "/tmp/env-sqlite" {
		t.Errorf("Expected database dir from env, got %q", dbDir)
	}
}

func TestIsValidHost(t *testing.T) {
	tests := []struct {
		host     string
		devMode  bool
		expected bool
	}{
		// Production mode - valid domains
		{"example.com", false, true},
		{"api.example.com", false, true},
		{" example.com ", false, false},
		{"api.example.com\n", false, false},
		{"https://example.com", false, false},
		{"example.com:443", false, false},
		{"example.com/path", false, false},
		{"user@example.com", false, false},
		{"example.com?query", false, false},
		// Production mode - not allowed
		{"localhost", false, false},
		{"test.local", false, false},
		{"192.168.1.1", false, false},
		{"::1", false, false},
		// Development mode - allowed
		{"localhost", true, true},
		{"test.local", true, true},
		{"example.com", true, true},
		// IPs never allowed even in dev
		{"192.168.1.1", true, false},
	}

	for _, tt := range tests {
		name := tt.host
		if tt.devMode {
			name += "_dev"
		}
		t.Run(name, func(t *testing.T) {
			result := IsValidHost(tt.host, tt.devMode, "vidveil")
			if result != tt.expected {
				t.Errorf("IsValidHost(%q, %v) = %v, want %v", tt.host, tt.devMode, result, tt.expected)
			}
		})
	}
}

func TestLoadAndSave(t *testing.T) {
	// Create temp directory
	tmpDir := t.TempDir()

	configDir := filepath.Join(tmpDir, "config")
	dataDir := filepath.Join(tmpDir, "data")

	// LoadAppConfig should create default config
	cfg, configPath, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig() error: %v", err)
	}

	if cfg == nil {
		t.Fatal("LoadAppConfig() returned nil config")
	}

	if configPath == "" {
		t.Fatal("LoadAppConfig() returned empty config path")
	}
	for _, token := range []struct {
		name  string
		value string
	}{
		{name: "prometheus", value: cfg.Server.Metrics.Auth.Tokens.Prometheus},
		{name: "grafana", value: cfg.Server.Metrics.Auth.Tokens.Grafana},
		{name: "loki", value: cfg.Server.Metrics.Auth.Tokens.Loki},
	} {
		if token.value == "" {
			t.Fatalf("LoadAppConfig() did not generate the %s metrics token", token.name)
		}
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read generated secrets: %v", err)
	}
	for _, tokenName := range []string{"prometheus", "grafana", "loki"} {
		if !strings.Contains(string(secrets), tokenName) {
			t.Errorf("generated secrets do not contain %s metrics token", tokenName)
		}
	}

	// Verify config file was created
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		t.Errorf("Config file not created at %s", configPath)
	}

	// Modify and save
	cfg.Server.Branding.Title = "Test Title"
	if err := SaveAppConfig(cfg, configPath); err != nil {
		t.Fatalf("SaveAppConfig() error: %v", err)
	}

	// Reload and verify
	cfg2, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig() after save error: %v", err)
	}

	if cfg2.Server.Branding.Title != "Test Title" {
		t.Errorf("Expected title 'Test Title', got '%s'", cfg2.Server.Branding.Title)
	}
	if cfg2.Server.Metrics.Auth.Tokens != cfg.Server.Metrics.Auth.Tokens {
		t.Errorf("metrics service tokens changed across reload: got %+v, want original token set", cfg2.Server.Metrics.Auth.Tokens)
	}
}

func TestGetFQDN(t *testing.T) {
	// Test with DOMAIN env var
	t.Setenv("DOMAIN", "test.example.com")

	fqdn := GetFQDN()
	if fqdn != "test.example.com" {
		t.Errorf("Expected FQDN 'test.example.com', got '%s'", fqdn)
	}
}

func TestGetDisplayHost(t *testing.T) {
	cfg := DefaultAppConfig()

	// Set DOMAIN to test
	t.Setenv("DOMAIN", "vidveil.example.com")

	host := GetDisplayHost(cfg)

	// Should return the FQDN, not localhost
	if host == "localhost" || host == "127.0.0.1" || host == "0.0.0.0" {
		t.Errorf("GetDisplayHost returned loopback address: %s", host)
	}
}

func TestIsDevelopmentMode(t *testing.T) {
	cfg := DefaultAppConfig()

	cfg.Server.Mode = "production"
	if cfg.IsDevelopmentMode() {
		t.Error("Expected production mode, got development")
	}

	cfg.Server.Mode = "development"
	if !cfg.IsDevelopmentMode() {
		t.Error("Expected development mode, got production")
	}

	cfg.Server.Mode = "debug"
	if cfg.IsDevelopmentMode() || !cfg.IsDebugMode() || cfg.IsProductionMode() {
		t.Error("Expected debug to remain a distinct non-production mode")
	}
}

// TestParseBool covers truthy input, falsy input, empty string (uses default), and invalid input.
func TestParseBool(t *testing.T) {
	tests := []struct {
		input      string
		defaultVal bool
		wantVal    bool
		wantErr    bool
	}{
		{"yes", false, true, false},
		{"true", false, true, false},
		{"1", false, true, false},
		{"on", false, true, false},
		{"no", true, false, false},
		{"false", true, false, false},
		{"0", true, false, false},
		{"off", true, false, false},
		// Empty string returns the default value
		{"", true, true, false},
		{"", false, false, false},
		// Invalid value returns false and an error
		{"maybe", false, false, true},
		{"invalid", true, false, true},
	}

	for _, tt := range tests {
		name := tt.input
		if name == "" {
			name = "(empty)"
		}
		t.Run(name, func(t *testing.T) {
			got, err := ParseBool(tt.input, tt.defaultVal)
			if (err != nil) != tt.wantErr {
				t.Errorf("ParseBool(%q, %v) error = %v, wantErr %v", tt.input, tt.defaultVal, err, tt.wantErr)
			}
			if got != tt.wantVal {
				t.Errorf("ParseBool(%q, %v) = %v, want %v", tt.input, tt.defaultVal, got, tt.wantVal)
			}
		})
	}
}

// TestParseBoolOrDefault verifies invalid configuration falls back safely.
func TestParseBoolOrDefault(t *testing.T) {
	if got := ParseBoolOrDefault("test.enabled", "yes", false); !got {
		t.Error("ParseBoolOrDefault valid truthy value = false, want true")
	}
	if got := ParseBoolOrDefault("test.enabled", "no", true); got {
		t.Error("ParseBoolOrDefault valid falsy value = true, want false")
	}
	if got := ParseBoolOrDefault("test.enabled", "maybe", true); !got {
		t.Error("ParseBoolOrDefault invalid value did not use the true default")
	}
}

func TestParseBoolOrDefaultWarnsOnlyOnceForInvalidValue(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	name := "test.once." + t.Name()
	for range 2 {
		if got := ParseBoolOrDefault(name, "maybe", true); !got {
			t.Fatal("invalid value did not use the true default")
		}
	}
	if got := strings.Count(output.String(), "invalid boolean; using default"); got != 1 {
		t.Fatalf("invalid boolean warning count = %d, want 1: %s", got, output.String())
	}
}

// TestIsFalsy verifies that falsy strings return true and truthy/empty/invalid return false.
func TestIsFalsy(t *testing.T) {
	falsy := []string{"0", "no", "false", "off", "disable", "disabled", "nope", "nah"}
	for _, s := range falsy {
		if !IsFalsy(s) {
			t.Errorf("IsFalsy(%q) = false, want true", s)
		}
	}

	notFalsy := []string{"yes", "true", "1", "on", "", "invalid"}
	for _, s := range notFalsy {
		if IsFalsy(s) {
			t.Errorf("IsFalsy(%q) = true, want false", s)
		}
	}
}

// TestIsValidBool verifies truthy and falsy strings are valid; empty and invalid are not.
func TestIsValidBool(t *testing.T) {
	valid := []string{"yes", "no", "true", "false", "1", "0", "on", "off", "enable", "disable"}
	for _, s := range valid {
		if !IsValidBool(s) {
			t.Errorf("IsValidBool(%q) = false, want true", s)
		}
	}

	invalid := []string{"", "maybe", "invalid", "yesno"}
	for _, s := range invalid {
		if IsValidBool(s) {
			t.Errorf("IsValidBool(%q) = true, want false", s)
		}
	}
}

// TestParseBoolEnv covers env set to truthy, falsy, unset, and invalid values.
func TestParseBoolEnv(t *testing.T) {
	// Env set to truthy value
	t.Setenv("TEST_BOOL_ENV_TRUTHY", "yes")
	if got := ParseBoolEnv("TEST_BOOL_ENV_TRUTHY", false); got != true {
		t.Errorf("ParseBoolEnv truthy: got %v, want true", got)
	}

	// Env set to falsy value
	t.Setenv("TEST_BOOL_ENV_FALSY", "no")
	if got := ParseBoolEnv("TEST_BOOL_ENV_FALSY", true); got != false {
		t.Errorf("ParseBoolEnv falsy: got %v, want false", got)
	}

	// Env unset — returns default
	if got := ParseBoolEnv("TEST_BOOL_ENV_UNSET_XYZ", true); got != true {
		t.Errorf("ParseBoolEnv unset default true: got %v, want true", got)
	}
	if got := ParseBoolEnv("TEST_BOOL_ENV_UNSET_XYZ", false); got != false {
		t.Errorf("ParseBoolEnv unset default false: got %v, want false", got)
	}

	// Env set to invalid value — returns default
	t.Setenv("TEST_BOOL_ENV_INVALID", "maybe")
	if got := ParseBoolEnv("TEST_BOOL_ENV_INVALID", true); got != true {
		t.Errorf("ParseBoolEnv invalid: got %v, want default true", got)
	}
}

// TestIsProductionMode verifies development mode returns false and production returns true.
func TestIsProductionMode(t *testing.T) {
	cfg := DefaultAppConfig()

	cfg.Server.Mode = "development"
	if cfg.IsProductionMode() {
		t.Error("Expected IsProductionMode false in development mode, got true")
	}

	cfg.Server.Mode = "dev"
	if cfg.IsProductionMode() {
		t.Error("Expected IsProductionMode false for mode 'dev', got true")
	}

	cfg.Server.Mode = "production"
	if !cfg.IsProductionMode() {
		t.Error("Expected IsProductionMode true in production mode, got false")
	}
}

// TestIsValidSSLHost verifies that SSL host validation always uses production rules.
func TestIsValidSSLHost(t *testing.T) {
	if !IsValidSSLHost("example.com") {
		t.Error("IsValidSSLHost(\"example.com\") = false, want true")
	}
	if IsValidSSLHost("localhost") {
		t.Error("IsValidSSLHost(\"localhost\") = true, want false")
	}
	if IsValidSSLHost("192.168.1.1") {
		t.Error("IsValidSSLHost(\"192.168.1.1\") = true, want false")
	}
	if IsValidSSLHost("test.local") {
		t.Error("IsValidSSLHost(\"test.local\") = true, want false")
	}
	for _, host := range []string{" https://example.com ", "example.com:443", "example.com/path", "user@example.com", "example.com?query"} {
		if IsValidSSLHost(host) {
			t.Errorf("IsValidSSLHost(%q) = true, want false for non-bare input", host)
		}
	}
}

// TestGetPublicURL uses detected host inputs and omits unresolved origins.
func TestGetPublicURL(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Port = "8080"
	cfg.Server.FQDN = "stale.example.com"
	t.Setenv("DOMAIN", "public.example.com,alt.example.com")
	if got := cfg.GetPublicURL(); got != "http://public.example.com:8080" {
		t.Errorf("GetPublicURL = %q, want detected primary domain", got)
	}
	cfg.Server.SSL.Enabled = true
	if got := cfg.GetPublicURL(); got != "https://public.example.com:8080" {
		t.Errorf("GetPublicURL with TLS = %q, want HTTPS URL", got)
	}
	cfg.Server.SSL.Enabled = false
	cfg.Server.Port = "8080,8443"
	if got := cfg.GetPublicURL(); got != "https://public.example.com:8443" {
		t.Errorf("GetPublicURL with dual ports = %q, want HTTPS URL on the second port", got)
	}
	if got := buildPublicURL("", "http", "8080", "/prefix/"); got != "" {
		t.Errorf("buildPublicURL unresolved host = %q, want empty", got)
	}
	if got := buildPublicURL("2001:4860:4860::8888", "https", "443", "/prefix/"); got != "https://[2001:4860:4860::8888]/prefix" {
		t.Errorf("buildPublicURL IPv6 = %q", got)
	}
}

func TestInitialServerConfigCreationAndModeUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := CreateInitialServerConfig(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("server.yml permissions = %04o, want 0600", info.Mode().Perm())
	}
	if err := SetServerMode(path, "debug"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded := DefaultAppConfig()
	if err := yaml.Unmarshal(data, loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.Server.Mode != "debug" || loaded.Server.Address != "[::]" {
		t.Errorf("updated config mode/address = %q/%q, want debug/[::]", loaded.Server.Mode, loaded.Server.Address)
	}
	if err := CreateInitialServerConfig(path); !errors.Is(err, os.ErrExist) {
		t.Errorf("second initial config creation error = %v, want os.ErrExist", err)
	}
}

// TestGetFQDNWithEnv verifies that the DOMAIN env var is respected.
func TestGetFQDNWithEnv(t *testing.T) {
	t.Setenv("DOMAIN", "env.example.com")
	if got := GetFQDN(); got != "env.example.com" {
		t.Errorf("GetFQDN with DOMAIN env: got %q, want %q", got, "env.example.com")
	}
}

// TestResolveFQDNFromSourcesLeavesUnresolvedHostEmpty verifies no guessed localhost URL host.
func TestResolveFQDNFromSourcesLeavesUnresolvedHostEmpty(t *testing.T) {
	if got := resolveFQDNFromDomains(nil, "localhost", "127.0.0.1", "", ""); got != "" {
		t.Errorf("unresolved FQDN = %q, want empty", got)
	}
	if got := resolveFQDNFromDomains(normalizeDomainEntries("first.example.com, second.example.com"), "", "", "", ""); got != "first.example.com" {
		t.Errorf("DOMAIN primary = %q, want first entry", got)
	}
	if got := resolveFQDNFromDomains(normalizeDomainEntries("localhost,public.example.com"), "", "", "", ""); got != "public.example.com" {
		t.Errorf("DOMAIN with loopback entry = %q, want first usable domain", got)
	}
	for _, host := range []string{"localhost.", "127.0.0.1:8080", "[::1]"} {
		if !isLoopback(host) {
			t.Errorf("isLoopback(%q) = false, want true", host)
		}
	}
}

func TestNormalizeDomainEntry(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		changed bool
	}{
		{name: "scheme path port and case", input: " https://MyApp.com:8443/path?x=1#top ", want: "myapp.com", changed: true},
		{name: "bare trailing dot", input: "Example.COM.", want: "example.com", changed: true},
		{name: "bare normalized host", input: "example.com", want: "example.com"},
		{name: "unsupported scheme", input: "ftp://example.com", changed: true},
		{name: "userinfo", input: "https://user@example.com", changed: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, changed := NormalizeDomainEntry(test.input)
			if got != test.want || changed != test.changed {
				t.Errorf("NormalizeDomainEntry(%q) = (%q, %t), want (%q, %t)", test.input, got, changed, test.want, test.changed)
			}
		})
	}
}

func TestValidateSSLConfigKeepsNormalizedDomains(t *testing.T) {
	cfg := DefaultAppConfig()
	defaults := DefaultAppConfig()
	cfg.Server.SSL.LetsEncrypt.Domains = []string{"Example.COM.", "example.net"}
	validateSSLConfig(cfg, defaults.Server.SSL)
	want := []string{"example.com", "example.net"}
	if !reflect.DeepEqual(cfg.Server.SSL.LetsEncrypt.Domains, want) {
		t.Fatalf("validated SSL domains = %q, want %q", cfg.Server.SSL.LetsEncrypt.Domains, want)
	}
}

func TestConfiguredDomainsNormalizesAndDeduplicates(t *testing.T) {
	t.Setenv("DOMAIN", "https://Example.com:8443/path, example.com., ftp://ignored.example, https://user@ignored.example")
	got := ConfiguredDomains()
	want := []string{"example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ConfiguredDomains() = %q, want %q", got, want)
	}
}

// TestNewWatcherNonexistentPath verifies that NewWatcher fingerprints a missing file.
func TestNewWatcherNonexistentPath(t *testing.T) {
	cfg := DefaultAppConfig()
	w := NewWatcher("/nonexistent/path/that/does/not/exist.yml", cfg)
	if w == nil {
		t.Fatal("NewWatcher returned nil for nonexistent path")
	}
	if w.lastFingerprint != configFilesFingerprint("/nonexistent/path/that/does/not/exist.yml") {
		t.Errorf("NewWatcher nonexistent path did not store the current fingerprint")
	}
}

// TestNewWatcherExistingFile verifies that NewWatcher captures the current file fingerprint.
func TestNewWatcherExistingFile(t *testing.T) {
	tmp, err := os.CreateTemp(t.TempDir(), "watcher-*.yml")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	if err := tmp.Close(); err != nil {
		t.Fatalf("close temporary config file: %v", err)
	}

	cfg := DefaultAppConfig()
	w := NewWatcher(tmp.Name(), cfg)
	if w == nil {
		t.Fatal("NewWatcher returned nil for existing file")
	}
	if w.lastFingerprint != configFilesFingerprint(tmp.Name()) {
		t.Errorf("NewWatcher existing file did not store the current fingerprint")
	}
}

func TestConfigFilesFingerprintTracksAssets(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server: {}\n"), 0o600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	assetsDir := filepath.Join(configDir, "assets")
	if err := os.Mkdir(assetsDir, 0o700); err != nil {
		t.Fatalf("create assets directory: %v", err)
	}
	assetPath := filepath.Join(assetsDir, "logo.png")
	if err := os.WriteFile(assetPath, []byte("first version"), 0o600); err != nil {
		t.Fatalf("write asset: %v", err)
	}
	firstFingerprint := configFilesFingerprint(configPath)
	if err := os.WriteFile(assetPath, []byte("second version"), 0o600); err != nil {
		t.Fatalf("update asset: %v", err)
	}
	if firstFingerprint == configFilesFingerprint(configPath) {
		t.Fatal("config fingerprint did not change when an asset changed")
	}
}

// TestOnReloadRegistersCallback verifies that each OnReload call appends a callback.
func TestOnReloadRegistersCallback(t *testing.T) {
	cfg := DefaultAppConfig()
	w := NewWatcher("/nonexistent", cfg)

	if len(w.callbacks) != 0 {
		t.Errorf("New watcher should have 0 callbacks, got %d", len(w.callbacks))
	}

	w.OnReload(func(_ *AppConfig) {})
	if len(w.callbacks) != 1 {
		t.Errorf("After first OnReload: expected 1 callback, got %d", len(w.callbacks))
	}

	w.OnReload(func(_ *AppConfig) {})
	if len(w.callbacks) != 2 {
		t.Errorf("After second OnReload: expected 2 callbacks, got %d", len(w.callbacks))
	}
}

// TestWatcherStartStop verifies Start/Stop do not panic and the goroutine exits cleanly.
func TestWatcherStartStop(t *testing.T) {
	cfg := DefaultAppConfig()
	w := NewWatcher("/nonexistent", cfg)
	w.Start()
	w.Stop()
}

// TestWatcherReload verifies that Reload on a valid saved config file returns nil.
func TestWatcherReload(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "server.yml")

	cfg := DefaultAppConfig()
	cfg.Server.SEO.Sitemap.MaxURLs = 19
	cfg.Server.SEO.OGImage = "https://assets.example.test/social.png"
	cfg.Server.Token = "reloaded-operator-token"
	cfg.Server.Contact.General.Email = "contact@example.test"
	cfg.Server.Privacy.Data.Sold = true
	cfg.Server.BaseURL = "/service"
	if err := SaveAppConfig(cfg, configPath); err != nil {
		t.Fatalf("SaveAppConfig failed: %v", err)
	}

	cfg.Server.SEO.Sitemap.MaxURLs = 7
	cfg.Server.SEO.OGImage = ""
	cfg.Server.Token = "old-operator-token"
	cfg.Server.Contact.General.Email = ""
	cfg.Server.Privacy.Data.Sold = false
	cfg.Server.BaseURL = "/"
	w := NewWatcher(configPath, cfg)
	if err := w.Reload(); err != nil {
		t.Errorf("Reload() returned error: %v", err)
	}
	if cfg.Server.SEO.Sitemap.MaxURLs != 19 || cfg.Server.SEO.OGImage != "https://assets.example.test/social.png" {
		t.Errorf("Reload() did not apply SEO settings: %+v", cfg.Server.SEO)
	}
	if cfg.Server.Token != "reloaded-operator-token" ||
		cfg.Server.Contact.General.Email != "contact@example.test" || !cfg.Server.Privacy.Data.Sold || cfg.Server.BaseURL != "/service" {
		t.Errorf("Reload() hot settings: token=%t contact=%q sold=%t baseurl=%q",
			cfg.Server.Token == "reloaded-operator-token",
			cfg.Server.Contact.General.Email, cfg.Server.Privacy.Data.Sold, cfg.Server.BaseURL)
	}
}

func TestWatcherReloadRejectsMalformedDropinAndKeepsLastGood(t *testing.T) {
	configDir, dataDir := t.TempDir(), t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := SaveAppConfig(DefaultAppConfig(), configPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	dropDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropDir, 0700); err != nil {
		t.Fatal(err)
	}
	dropinPath := filepath.Join(dropDir, "10-port.yml")
	if err := os.WriteFile(dropinPath, []byte("server:\n  port: 8181\n"), 0600); err != nil {
		t.Fatal(err)
	}
	active, _, err := LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	if active.Server.Port != "8181" {
		t.Fatalf("active port = %q, want 8181", active.Server.Port)
	}
	watcher := NewWatcher(configPath, active)
	if err := os.WriteFile(dropinPath, []byte("server: [\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := watcher.Reload(); err == nil {
		t.Fatal("Reload() accepted a malformed drop-in")
	}
	if active.Server.Port != "8181" {
		t.Fatalf("active port after rejected reload = %q, want last good 8181", active.Server.Port)
	}
}

func TestWatcherReloadUsesFlexibleYAMLBooleans(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("web:\n  csp:\n    enabled: non\n"), 0600); err != nil {
		t.Fatalf("write server.yml: %v", err)
	}
	cfg := DefaultAppConfig()
	watcher := NewWatcher(configPath, cfg)
	if err := watcher.Reload(); err != nil {
		t.Fatalf("Reload(): %v", err)
	}
	if cfg.Web.CSP.Enabled {
		t.Fatal("CSP enabled = true after reloading falsy alias 'non', want false")
	}
}

func TestWatcherReloadKeepsRestartRequiredSettingsActive(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "server.yml")
	active := DefaultAppConfig()
	originalPort, originalAddress := active.Server.Port, active.Server.Address
	originalDatabaseURL := active.Server.Database.URL
	originalTLSMinVersion := active.Server.SSL.MinVersion
	originalDaemonize, originalPIDFile := active.Server.Daemonize, active.Server.PIDFile
	originalAuditGroup, originalAuditFile := active.Server.Logs.Audit.Group, active.Server.Logs.Audit.Filename
	if err := SaveAppConfig(active, configPath); err != nil {
		t.Fatalf("SaveAppConfig active config: %v", err)
	}

	pending := DefaultAppConfig()
	pending.Server.Mode = "development"
	pending.Server.Port = "9443"
	pending.Server.Address = "127.0.0.1"
	pending.Server.SSL.MinVersion = "TLS1.3"
	pending.Server.SSL.Cert = "/etc/ssl/manual.pem"
	pending.Server.SSL.Key = "/etc/ssl/manual-key.pem"
	pending.Server.Database.URL = "file:replacement.db"
	pending.Server.Daemonize = !active.Server.Daemonize
	pending.Server.PIDFile = !active.Server.PIDFile
	pending.Server.Logs.Audit.Group = "operators"
	pending.Server.Logs.Audit.Filename = "operator-audit.log"
	pending.Server.SEO.OGImage = "https://assets.example.test/reloaded.png"
	if err := SaveAppConfig(pending, configPath); err != nil {
		t.Fatalf("SaveAppConfig pending config: %v", err)
	}

	w := NewWatcher(configPath, active)
	if err := w.Reload(); err != nil {
		t.Fatalf("Reload(): %v", err)
	}
	if !active.PendingRestart {
		t.Fatal("PendingRestart = false, want true")
	}
	wantReasons := []string{"server.mode", "server.port", "server.address", "ssl.cert", "ssl.key", "ssl.min_version", "db", "server.daemonize", "server.pid", "logging.audit_log.group", "logging.audit_log.file"}
	if !reflect.DeepEqual(active.RestartReasons, wantReasons) {
		t.Errorf("RestartReasons = %v, want %v", active.RestartReasons, wantReasons)
	}
	if active.Server.Mode != "production" || active.Server.Port != originalPort || active.Server.Address != originalAddress ||
		active.Server.SSL.Cert != "" || active.Server.SSL.Key != "" || active.Server.SSL.MinVersion != originalTLSMinVersion ||
		active.Server.Database.URL != originalDatabaseURL ||
		active.Server.Daemonize != originalDaemonize || active.Server.PIDFile != originalPIDFile ||
		active.Server.Logs.Audit.Group != originalAuditGroup || active.Server.Logs.Audit.Filename != originalAuditFile {
		t.Errorf("restart-required settings became active before restart: %+v", active.Server)
	}
	if active.Server.SEO.OGImage != pending.Server.SEO.OGImage {
		t.Errorf("hot-reloadable SEO setting did not apply: %q", active.Server.SEO.OGImage)
	}
}

func TestWatcherReloadRetainsRuntimeOverrides(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 0\n  base_path: /file\n"), 0600); err != nil {
		t.Fatalf("write server.yml: %v", err)
	}
	active := DefaultAppConfig()
	active.Runtime = RuntimeConfig{Port: "8125", BaseURL: "/runtime"}
	active.Server.Port = "8125"
	active.Server.BaseURL = "/runtime"
	watcher := NewWatcher(configPath, active)

	if err := watcher.Reload(); err != nil {
		t.Fatalf("Reload(): %v", err)
	}
	if active.Runtime.Port != "8125" || active.Server.Port != "8125" {
		t.Errorf("runtime port was lost on reload: runtime=%q server=%q", active.Runtime.Port, active.Server.Port)
	}
	if active.Runtime.BaseURL != "/runtime" || active.Server.BaseURL != "/runtime" {
		t.Errorf("runtime base URL was lost on reload: runtime=%q server=%q", active.Runtime.BaseURL, active.Server.BaseURL)
	}
}

func TestOutputEnvironmentOverridesShadowInvalidConfigLayers(t *testing.T) {
	configDir, dataDir := t.TempDir(), t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("output:\n  color: invalid\n  emoji: invalid\n"), 0600); err != nil {
		t.Fatal("write server.yml:", err)
	}
	dropinDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropinDir, 0700); err != nil {
		t.Fatal("create server.d:", err)
	}
	if err := os.WriteFile(filepath.Join(dropinDir, "10-output.yml"), []byte("output:\n  color: invalid\n  emoji: invalid\n"), 0600); err != nil {
		t.Fatal("write output drop-in:", err)
	}
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "yes")
	t.Setenv("VIDVEIL_OUTPUT_EMOJI", "off")
	runtimeConfig, err := ParseRuntime(nil)
	if err != nil {
		t.Fatal("ParseRuntime:", err)
	}

	previousStderr := os.Stderr
	warningFile, err := os.CreateTemp(t.TempDir(), "output-config-warning-")
	if err != nil {
		t.Fatal("create warning capture:", err)
	}
	os.Stderr = warningFile
	cfg, _, loadErr := LoadAppConfig(configDir, dataDir, runtimeConfig.Runtime)
	os.Stderr = previousStderr
	if closeErr := warningFile.Close(); closeErr != nil {
		t.Fatal("close warning capture:", closeErr)
	}
	if loadErr != nil {
		t.Fatal("LoadAppConfig:", loadErr)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal("read warning capture:", err)
	}
	if strings.Contains(string(warnings), "output.color") || strings.Contains(string(warnings), "output.emoji") {
		t.Fatalf("shadowed output settings emitted validation warnings: %s", warnings)
	}
	if cfg.Output.Color == nil || !*cfg.Output.Color || cfg.Output.Emoji == nil || *cfg.Output.Emoji {
		t.Fatalf("output env overrides = (%v, %v), want color=true, emoji=false", cfg.Output.Color, cfg.Output.Emoji)
	}
}

func TestValidateConfigInvalidTLSMinVersionUsesDefault(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.SSL.MinVersion = "TLS1.4"

	validateConfig(cfg)

	if cfg.Server.SSL.MinVersion != "TLS1.2" {
		t.Fatalf("ssl.min_version = %q, want TLS1.2", cfg.Server.SSL.MinVersion)
	}
}

// TestUserAgentString verifies that String() on a UserAgentConfig produces a non-empty value.
func TestUserAgentString(t *testing.T) {
	cases := []UserAgentConfig{
		{OS: "windows", Browser: "chrome", BrowserVersion: "120"},
		{OS: "macos", Browser: "edge", BrowserVersion: "120"},
		{OS: "linux", Browser: "firefox", BrowserVersion: "120"},
		// Default OS/browser (empty fields)
		{},
	}

	for _, ua := range cases {
		got := ua.String()
		if got == "" {
			t.Errorf("UserAgentConfig%+v.String() returned empty string", ua)
		}
	}
}

// TestSecChUa verifies that SecChUa returns empty for Firefox and non-empty for Chrome/Edge.
func TestSecChUa(t *testing.T) {
	firefoxUA := UserAgentConfig{Browser: "firefox", BrowserVersion: "120"}
	if got := firefoxUA.SecChUa(); got != "" {
		t.Errorf("SecChUa for firefox: got %q, want empty string", got)
	}

	chromeUA := UserAgentConfig{Browser: "chrome", BrowserVersion: "120"}
	if got := chromeUA.SecChUa(); got == "" {
		t.Error("SecChUa for chrome returned empty string, want non-empty")
	}

	edgeUA := UserAgentConfig{Browser: "edge", BrowserVersion: "120"}
	if got := edgeUA.SecChUa(); got == "" {
		t.Error("SecChUa for edge returned empty string, want non-empty")
	}
}

// TestSecChUaPlatform verifies each OS maps to the correct platform string.
func TestSecChUaPlatform(t *testing.T) {
	cases := []struct {
		os   string
		want string
	}{
		{"windows", `"Windows"`},
		{"macos", `"macOS"`},
		{"linux", `"Linux"`},
		// Unknown OS defaults to Windows
		{"", `"Windows"`},
	}

	for _, tc := range cases {
		ua := UserAgentConfig{OS: tc.os}
		if got := ua.SecChUaPlatform(); got != tc.want {
			t.Errorf("SecChUaPlatform(%q) = %q, want %q", tc.os, got, tc.want)
		}
	}
}

// TestValidateSEOVerification_ValidCodes verifies that correct verification codes pass validation.
func TestValidateSEOVerification_ValidCodes(t *testing.T) {
	v := SEOVerificationConfig{
		Google:    "abc123_-XYZ",
		Bing:      "ABCDEF0123456789",
		Yandex:    "abcdef01234567890",
		Baidu:     "abc123XYZ",
		Pinterest: "abcdef0123456789",
		Facebook:  "abc123",
	}
	bad := validateSEOVerification(v)
	if len(bad) != 0 {
		t.Errorf("validateSEOVerification() with valid codes returned errors: %v", bad)
	}
}

// TestValidateSEOVerification_InvalidCodes verifies that malformed codes are flagged.
func TestValidateSEOVerification_InvalidCodes(t *testing.T) {
	v := SEOVerificationConfig{
		// Bing must be uppercase hex; lowercase is invalid
		Bing: "abcdef",
		// Yandex must be lowercase hex; uppercase is invalid
		Yandex: "ABCDEF",
	}
	bad := validateSEOVerification(v)
	if len(bad) != 2 {
		t.Errorf("validateSEOVerification() expected 2 bad fields, got %d: %v", len(bad), bad)
	}
}

// TestValidateSEOVerification_EmptyCodes verifies that empty codes are skipped (no error).
func TestValidateSEOVerification_EmptyCodes(t *testing.T) {
	v := SEOVerificationConfig{}
	bad := validateSEOVerification(v)
	if len(bad) != 0 {
		t.Errorf("validateSEOVerification() with empty config returned errors: %v", bad)
	}
}

// TestValidateSEOVerification_CustomTag verifies custom tag validation.
func TestValidateSEOVerification_CustomTag(t *testing.T) {
	v := SEOVerificationConfig{
		Custom: []SEOCustomTag{
			{Name: "my-tag", Content: "valid-content"},
		},
	}
	bad := validateSEOVerification(v)
	if len(bad) != 0 {
		t.Errorf("validateSEOVerification() with valid custom tag returned errors: %v", bad)
	}

	v2 := SEOVerificationConfig{
		Custom: []SEOCustomTag{
			// Missing both name and property is invalid
			{Content: "some-content"},
		},
	}
	bad2 := validateSEOVerification(v2)
	if len(bad2) == 0 {
		t.Error("validateSEOVerification() with empty name/property should return errors")
	}
}

func TestSanitizeSEOVerificationRemovesInvalidValues(t *testing.T) {
	verification := SEOVerificationConfig{
		Google: "<script>",
		Bing:   "ABCDEF",
		Custom: []SEOCustomTag{
			{Name: "valid-tag", Content: "valid"},
			{Name: "invalid tag", Content: "bad"},
		},
	}
	bad := sanitizeSEOVerification(&verification)
	if len(bad) != 2 {
		t.Fatalf("invalid fields = %v, want 2", bad)
	}
	if verification.Google != "" || verification.Bing != "ABCDEF" {
		t.Fatalf("provider values were not filtered correctly: %+v", verification)
	}
	if len(verification.Custom) != 1 || verification.Custom[0].Name != "valid-tag" {
		t.Fatalf("invalid custom tags were not removed: %+v", verification.Custom)
	}
}

// TestSEOVerifyPattern tests the pattern-matching helper.
func TestSEOVerifyPattern(t *testing.T) {
	tests := []struct {
		pattern string
		value   string
		want    bool
	}{
		{`^[a-z0-9]+$`, "abc123", true},
		{`^[a-z0-9]+$`, "ABC123", false},
		{`^[a-zA-Z0-9_-]{1,43}$`, "Valid_Code-123", true},
		{`^[A-F0-9]{1,32}$`, "DEADBEEF", true},
		{`^[A-F0-9]{1,32}$`, "deadbeef", false},
	}
	for _, tc := range tests {
		got := seoVerifyPattern(tc.pattern, tc.value)
		if got != tc.want {
			t.Errorf("seoVerifyPattern(%q, %q) = %v, want %v", tc.pattern, tc.value, got, tc.want)
		}
	}
}

// TestIsChromiumBased verifies that only Firefox is not Chromium-based.
func TestIsChromiumBased(t *testing.T) {
	firefox := UserAgentConfig{Browser: "firefox"}
	if firefox.IsChromiumBased() {
		t.Error("IsChromiumBased() for firefox = true, want false")
	}

	chrome := UserAgentConfig{Browser: "chrome"}
	if !chrome.IsChromiumBased() {
		t.Error("IsChromiumBased() for chrome = false, want true")
	}

	edge := UserAgentConfig{Browser: "edge"}
	if !edge.IsChromiumBased() {
		t.Error("IsChromiumBased() for edge = false, want true")
	}

	// Empty browser defaults to chrome path (not firefox)
	empty := UserAgentConfig{}
	if !empty.IsChromiumBased() {
		t.Error("IsChromiumBased() for empty browser = false, want true")
	}
}

// TestParsePorts verifies AI.md PART 15 port-splitting rules.
func TestParsePorts(t *testing.T) {
	cases := []struct {
		name       string
		port       string
		sslEnabled bool
		wantHTTP   string
		wantHTTPS  string
	}{
		{"single http", "8080", false, "8080", ""},
		{"single 443 https only", "443", false, "", "443"},
		{"single http ssl override", "8080", true, "", "8080"},
		{"dual 80 443", "80,443", false, "80", "443"},
		{"dual custom", "8080,8443", false, "8080", "8443"},
		{"dual with spaces", " 80 , 443 ", false, "80", "443"},
		{"empty", "", false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotHTTP, gotHTTPS := ParsePorts(tc.port, tc.sslEnabled)
			if gotHTTP != tc.wantHTTP || gotHTTPS != tc.wantHTTPS {
				t.Errorf("ParsePorts(%q, %v) = (%q, %q), want (%q, %q)",
					tc.port, tc.sslEnabled, gotHTTP, gotHTTPS, tc.wantHTTP, tc.wantHTTPS)
			}
		})
	}
}

func TestHasHTTPSListener(t *testing.T) {
	cases := []struct {
		name       string
		port       string
		sslEnabled bool
		testMode   bool
		want       bool
	}{
		{"port 443", "443", false, false, true},
		{"dual ports", "8080,8443", false, false, true},
		{"ssl override", "8080", true, false, true},
		{"http only", "8080", false, false, false},
		{"test mode", "443", false, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultAppConfig()
			cfg.Server.Port = tc.port
			cfg.Server.SSL.Enabled = tc.sslEnabled
			cfg.Runtime.TestMode = tc.testMode
			if got := HasHTTPSListener(cfg); got != tc.want {
				t.Fatalf("HasHTTPSListener() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestBearerTokenPrefixesAndFormat(t *testing.T) {
	for _, prefix := range []string{"adm_", "mtr_"} {
		token, err := newBearerToken(prefix)
		if err != nil {
			t.Fatalf("newBearerToken(%q): %v", prefix, err)
		}
		if !strings.HasPrefix(token, prefix) || len(token) != 36 {
			t.Errorf("newBearerToken(%q) = %q, want prefix and 32 base62 characters", prefix, token)
		}
		for _, char := range token[len(prefix):] {
			if !strings.ContainsRune(bearerAlphabet, char) {
				t.Errorf("newBearerToken(%q) contains non-base62 character %q", prefix, char)
				break
			}
		}
	}
}

func TestClearSiteDataSettingsDefaultsAndDecode(t *testing.T) {
	defaults := DefaultAppConfig().Web.Headers
	if !defaults.ClearSiteDataOnConsentWithdrawal || !defaults.ClearSiteDataOnTokenRevocation || defaults.ClearSiteDataExecutionContexts {
		t.Fatalf("Clear-Site-Data defaults = %#v", defaults)
	}
	loaded := DefaultAppConfig()
	if err := UnmarshalConfigYAML([]byte("web:\n  headers:\n    clear_site_data_on_consent_withdrawal: false\n    clear_site_data_on_token_revocation: false\n    clear_site_data_execution_contexts: true\n"), loaded); err != nil {
		t.Fatalf("UnmarshalConfigYAML: %v", err)
	}
	got := loaded.Web.Headers
	if got.ClearSiteDataOnConsentWithdrawal || got.ClearSiteDataOnTokenRevocation || !got.ClearSiteDataExecutionContexts {
		t.Fatalf("decoded Clear-Site-Data settings = %#v", got)
	}
}
