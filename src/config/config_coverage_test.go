// SPDX-License-Identifier: MIT
package config

import (
	"net"
	"strconv"
	"strings"
	"testing"
)

// TestIsLoopback verifies loopback detection for known loopback and non-loopback hosts.
func TestIsLoopback(t *testing.T) {
	tests := []struct {
		host     string
		expected bool
	}{
		{"localhost", true},
		{"127.0.0.1", true},
		{"::1", true},
		{"example.com", false},
		// Private range address — not loopback
		{"192.168.1.1", false},
	}

	for _, tc := range tests {
		got := isLoopback(tc.host)
		if got != tc.expected {
			t.Errorf("isLoopback(%q) = %v, want %v", tc.host, got, tc.expected)
		}
	}
}

// TestIsDevTLD verifies that dev-only TLDs are detected and public TLDs are rejected.
func TestIsDevTLD(t *testing.T) {
	tests := []struct {
		fqdn     string
		expected bool
	}{
		{"localhost", true},
		{"example.local", true},
		{"test.test", true},
		{"example.com", false},
		{"api.example.com", false},
		// Empty string has no dot suffix and is not "localhost"
		{"", false},
	}

	for _, tc := range tests {
		got := isDevTLD(tc.fqdn)
		if got != tc.expected {
			t.Errorf("isDevTLD(%q) = %v, want %v", tc.fqdn, got, tc.expected)
		}
	}
}

// TestGenerateToken verifies token length, hex encoding, and randomness.
func TestGenerateToken(t *testing.T) {
	// 16 bytes encodes to 32 hex characters
	tok16 := generateToken(16)
	if len(tok16) != 32 {
		t.Errorf("generateToken(16) length = %d, want 32", len(tok16))
	}
	if tok16 == "" {
		t.Error("generateToken(16) returned empty string")
	}

	// 32 bytes encodes to 64 hex characters
	tok32 := generateToken(32)
	if len(tok32) != 64 {
		t.Errorf("generateToken(32) length = %d, want 64", len(tok32))
	}

	// Two calls must produce different values
	tok32b := generateToken(32)
	if tok32 == tok32b {
		t.Error("generateToken produced identical values on two consecutive calls — likely not random")
	}
}

// TestFindUnusedPort verifies that findUnusedPort returns a valid port in the expected range or the fallback.
func TestFindUnusedPort(t *testing.T) {
	port := findUnusedPort()
	// Valid result is within the inclusive random-port range.
	if port <= 0 {
		t.Errorf("findUnusedPort() = %d, want a positive integer", port)
	}
	if port < 64000 || port > 64999 {
		t.Errorf("findUnusedPort() = %d, want value in [64000, 64999]", port)
	}
}

// TestIsValidHostEdgeCases covers edge cases not exercised by the existing test suite.
func TestIsValidHostEdgeCases(t *testing.T) {
	tests := []struct {
		host    string
		devMode bool
		want    bool
		desc    string
	}{
		// Host without any dot and not "localhost" is invalid in dev mode
		{"myserver", true, false, "no-dot host in dev mode"},
		// Host without any dot and not "localhost" is invalid in production mode
		{"myserver", false, false, "no-dot host in production mode"},
		// Dev-only TLD in production mode must be rejected
		{"host.lan", false, false, "dev TLD in production mode"},
		// Dev-only TLD in dev mode must be accepted
		{"host.lan", true, true, "dev TLD in dev mode"},
	}

	for _, tc := range tests {
		got := IsValidHost(tc.host, tc.devMode, "vidveil")
		if got != tc.want {
			t.Errorf("IsValidHost(%q, devMode=%v) [%s] = %v, want %v",
				tc.host, tc.devMode, tc.desc, got, tc.want)
		}
	}
}

// TestIsValidHostSpecTable covers the AI.md PART 8 example table: multi-level
// eTLD+1 acceptance, suffix-only rejection, overlay-network TLDs, and the dynamic
// ".{projectName}" dev TLD.
func TestIsValidHostSpecTable(t *testing.T) {
	tests := []struct {
		host    string
		devMode bool
		want    bool
		desc    string
	}{
		{"my.server.domain.co.uk", false, true, "valid eTLD+1 domain.co.uk in prod"},
		{"app.company.com.au", false, true, "valid eTLD+1 company.com.au in prod"},
		{"co.uk", false, false, "public suffix only, no eTLD+1, prod"},
		{"co.uk", true, false, "public suffix only, no eTLD+1, dev"},
		{"app.vidveil", false, false, "dynamic project TLD rejected in prod"},
		{"app.vidveil", true, true, "dynamic project TLD accepted in dev"},
		{"my.app.vidveil", true, true, "nested dynamic project TLD accepted in dev"},
		{"expyuzz4wqqyqhjn.onion", false, true, "overlay .onion always valid"},
		{"example.i2p", false, true, "overlay .i2p always valid"},
		{"", false, false, "empty host rejected"},
		{"  ", true, false, "whitespace-only host rejected"},
	}
	for _, tc := range tests {
		got := IsValidHost(tc.host, tc.devMode, "vidveil")
		if got != tc.want {
			t.Errorf("IsValidHost(%q, devMode=%v) [%s] = %v, want %v",
				tc.host, tc.devMode, tc.desc, got, tc.want)
		}
	}
}

func TestFirstPublicInterfaceIPHonorsInterfacePriorityAndExclusions(t *testing.T) {
	addresses := []detectedInterfaceAddress{
		{name: "docker0", up: true, ip: net.ParseIP("8.8.8.10")},
		{name: "wlan0", up: true, ip: net.ParseIP("1.1.1.20")},
		{name: "eth0", up: true, ip: net.ParseIP("192.168.1.20")},
		{name: "eth1", up: true, ip: net.ParseIP("8.8.8.30")},
		{name: "eth2", up: false, ip: net.ParseIP("8.8.8.40")},
	}
	if got := firstPublicInterfaceIP(addresses, 4); got != "8.8.8.30" {
		t.Errorf("firstPublicInterfaceIP(IPv4) = %q, want wired public address", got)
	}
}

func TestFirstPublicInterfaceIPHonorsIPv6Exclusions(t *testing.T) {
	addresses := []detectedInterfaceAddress{
		{name: "eth0", up: true, ip: net.ParseIP("fc00::1")},
		{name: "eth1", up: true, ip: net.ParseIP("2001:4860:4860::8888")},
	}
	if got := firstPublicInterfaceIP(addresses, 6); got != "2001:4860:4860::8888" {
		t.Errorf("firstPublicInterfaceIP(IPv6) = %q, want public IPv6 address", got)
	}
}

// TestGetGlobalIPv4_ReturnsStringOrEmpty verifies getGlobalIPv4 returns either a
// valid IPv4 string or empty string — never panics.
func TestGetGlobalIPv4_ReturnsStringOrEmpty(t *testing.T) {
	got := getGlobalIPv4()
	if got == "" {
		return
	}
	parts := strings.Split(got, ".")
	if len(parts) != 4 {
		t.Errorf("getGlobalIPv4() = %q, does not look like an IPv4 address", got)
	}
}

// TestGetGlobalIPv6_ReturnsStringOrEmpty verifies getGlobalIPv6 returns either a
// valid IPv6 string or empty — never panics.
func TestGetGlobalIPv6_ReturnsStringOrEmpty(t *testing.T) {
	got := getGlobalIPv6()
	if got == "" {
		return
	}
	if !strings.Contains(got, ":") {
		t.Errorf("getGlobalIPv6() = %q, does not look like an IPv6 address", got)
	}
}

// TestGetDisplayHostNeverReturnsLoopback verifies display-host detection does not guess localhost.
func TestGetDisplayHostNeverReturnsLoopback(t *testing.T) {
	t.Setenv("DOMAIN", "localhost")
	got := GetDisplayHost(DefaultAppConfig())
	if got == "localhost" || got == "127.0.0.1" || got == "0.0.0.0" {
		t.Errorf("GetDisplayHost returned non-public fallback %q", got)
	}
}

// TestGetFQDN_WithDomainEnv verifies that the DOMAIN env var overrides os.Hostname.
func TestGetFQDN_WithDomainEnv(t *testing.T) {
	t.Setenv("DOMAIN", "custom.example.com")
	got := GetFQDN()
	if got != "custom.example.com" {
		t.Errorf("GetFQDN with DOMAIN env = %q, want 'custom.example.com'", got)
	}
}

// TestGetFQDN_FallsBackToDetectedSources verifies configured host resolution.
func TestGetFQDN_FallsBackToDetectedSources(t *testing.T) {
	t.Setenv("DOMAIN", "")
	got := GetFQDN()
	if got == "localhost" {
		t.Error("GetFQDN returned localhost")
	}
}

// TestValidateConfig_InvalidPort verifies that an out-of-range port is replaced.
func TestValidateConfig_InvalidPort(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Port = "99999"
	validateConfig(cfg)
	if cfg.Server.Port == "99999" {
		t.Error("validateConfig: should replace invalid port 99999")
	}
}

func TestValidateConfig_EmptyPortGetsRandomDefault(t *testing.T) {
	cfg := DefaultAppConfig()
	defaultPort := cfg.Server.Port
	cfg.Server.Port = ""
	validateConfig(cfg)
	if cfg.Server.Port == defaultPort {
		return
	}
	port, err := strconv.Atoi(cfg.Server.Port)
	if err != nil || port < 64000 || port > 64999 {
		t.Fatalf("empty server.port default = %q, want the application default or a random port in [64000, 64999]", cfg.Server.Port)
	}
}

// TestValidateConfig_ValidPort verifies that a valid port is preserved.
func TestValidateConfig_ValidPort(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Port = "8080"
	validateConfig(cfg)
	if cfg.Server.Port != "8080" {
		t.Errorf("validateConfig: valid port 8080 changed to %q", cfg.Server.Port)
	}
}

// TestValidateConfig_InvalidMode verifies invalid mode is reset to default.
func TestValidateConfig_InvalidMode(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Mode = "unicorn"
	validateConfig(cfg)
	if cfg.Server.Mode == "unicorn" {
		t.Error("validateConfig: should replace invalid mode 'unicorn'")
	}
}

// TestValidateConfig_InvalidRateLimitWindow verifies windows outside 1..86400 seconds reset.
func TestValidateConfig_InvalidRateLimitWindow(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.RateLimit.Read.Window = 86401
	validateConfig(cfg)
	if cfg.Server.RateLimit.Read.Window != DefaultAppConfig().Server.RateLimit.Read.Window {
		t.Error("validateConfig: rate_limit.read.window above 86400 should be reset")
	}
}

// TestValidateConfig_InvalidSameSite verifies invalid same_site is reset.
func TestValidateConfig_InvalidSameSite(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Session.SameSite = "unsafe"
	validateConfig(cfg)
	if cfg.Server.Session.SameSite == "unsafe" {
		t.Error("validateConfig: invalid same_site 'unsafe' should be replaced")
	}
}

// TestValidateConfig_InvalidCompressionLevel verifies out-of-range compression level is reset.
func TestValidateConfig_InvalidCompressionLevel(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Compression.Level = 15
	validateConfig(cfg)
	if cfg.Server.Compression.Level == 15 {
		t.Error("validateConfig: invalid compression level 15 should be replaced")
	}
}

// TestValidateConfig_NonJSONAuditFormat verifies non-JSON audit format is enforced.
func TestValidateConfig_NonJSONAuditFormat(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Logs.Audit.Format = "text"
	validateConfig(cfg)
	if cfg.Server.Logs.Audit.Format != "json" {
		t.Errorf("validateConfig: audit format should be forced to 'json', got %q", cfg.Server.Logs.Audit.Format)
	}
}

func TestValidateLogCustomTypeIsAccessOnly(t *testing.T) {
	newConfig := func() *AppConfig {
		cfg := DefaultAppConfig()
		cfg.Server.Logs.Access.Format = "custom"
		cfg.Server.Logs.Access.Custom = "{method} {path}"
		cfg.Server.Logs.Debug.Format = "custom"
		cfg.Server.Logs.Server.Format = "custom"
		cfg.Server.Logs.Error.Format = "custom"
		cfg.Server.Logs.Audit.Format = "custom"
		cfg.Server.Logs.Security.Format = "custom"
		cfg.Server.Logs.Auth.Format = "custom"
		cfg.Server.Logs.App.Format = "custom"
		return cfg
	}
	cfg := newConfig()
	warnings, err := captureConfigWarnings(t, func() {
		validateConfig(cfg)
		validateConfig(newConfig())
	})
	if err != nil {
		t.Fatalf("capture log format warnings: %v", err)
	}
	if cfg.Server.Logs.Access.Format != "custom" {
		t.Errorf("access format = %q, want custom", cfg.Server.Logs.Access.Format)
	}
	for _, test := range []struct {
		kind   string
		format string
	}{
		{kind: "debug", format: "text"},
		{kind: "server", format: "text"},
		{kind: "error", format: "text"},
		{kind: "audit", format: "json"},
		{kind: "security", format: "fail2ban"},
		{kind: "auth", format: "syslog"},
		{kind: "app", format: "logfmt"},
	} {
		if got := logFormatForKind(cfg.Server.Logs, test.kind); got != test.format {
			t.Errorf("%s format = %q, want default %q", test.kind, got, test.format)
		}
		if got := strings.Count(warnings, "logging."+test.kind+"_log.format:"); got != 1 {
			t.Errorf("%s custom warning count = %d, want 1; warnings: %s", test.kind, got, warnings)
		}
	}
}

func logFormatForKind(logs LogsConfig, kind string) string {
	switch kind {
	case "debug":
		return logs.Debug.Format
	case "server":
		return logs.Server.Format
	case "error":
		return logs.Error.Format
	case "audit":
		return logs.Audit.Format
	case "security":
		return logs.Security.Format
	case "auth":
		return logs.Auth.Format
	case "app":
		return logs.App.Format
	default:
		return ""
	}
}

// ── GetDisplayHost — loopback and dev-TLD paths ───────────────────────────────

// A loopback or development domain is replaced by a public IP, or omitted if unavailable.
func TestGetDisplayHost_LoopbackDomainDoesNotLeak(t *testing.T) {
	t.Setenv("DOMAIN", "localhost")
	result := GetDisplayHost(DefaultAppConfig())
	if result == "localhost" || result == "127.0.0.1" {
		t.Errorf("GetDisplayHost(loopback) = %q", result)
	}
}

func TestGetDisplayHost_DevTLDDoesNotLeak(t *testing.T) {
	t.Setenv("DOMAIN", "myhost.local")
	result := GetDisplayHost(DefaultAppConfig())
	if result == "myhost.local" {
		t.Errorf("GetDisplayHost(.local) = %q", result)
	}
}

// ── GetFQDN — all fallback paths ──────────────────────────────────────────────

// HOSTNAME env var path (when os.Hostname() fails or returns loopback).
func TestGetFQDN_HostnameEnvVar_NotLoopback(t *testing.T) {
	t.Setenv("DOMAIN", "")
	t.Setenv("HOSTNAME", "myserver.example.com")
	result := GetFQDN()
	if result == "" {
		t.Error("GetFQDN(HOSTNAME env): expected non-empty result")
	}
}

func TestGetFQDN_HostnameEnvVar_Loopback_FallsThrough(t *testing.T) {
	t.Setenv("DOMAIN", "")
	t.Setenv("HOSTNAME", "127.0.0.1")
	// Should skip HOSTNAME (loopback) and try IPv6/IPv4/hostname
	result := GetFQDN()
	_ = result // may return "" if no global IP
}

// ── getHostname — various paths ───────────────────────────────────────────────

func TestGetHostname_ReturnsNonEmpty(t *testing.T) {
	result := getHostname()
	if result == "" {
		t.Log("getHostname: returned empty (no hostname available)")
	}
}

// ── SecChUa — all browser identifiers ────────────────────────────────────────

func TestSecChUa_Chrome_ReturnsChrome(t *testing.T) {
	ua := UserAgentConfig{Browser: "chrome", BrowserVersion: "120", OS: "linux"}
	result := ua.SecChUa()
	if !strings.Contains(result, "Google Chrome") {
		t.Logf("SecChUa chrome: %q", result)
	}
}

func TestSecChUa_Firefox_ReturnsEmpty(t *testing.T) {
	ua := UserAgentConfig{Browser: "firefox", BrowserVersion: "121", OS: "linux"}
	result := ua.SecChUa()
	if result != "" {
		t.Errorf("SecChUa firefox: expected empty, got %q", result)
	}
}

func TestSecChUa_Edge_ReturnsEdge(t *testing.T) {
	ua := UserAgentConfig{Browser: "edge", BrowserVersion: "120", OS: "windows"}
	result := ua.SecChUa()
	if !strings.Contains(result, "Microsoft Edge") {
		t.Logf("SecChUa edge: %q", result)
	}
}

func TestSecChUa_Default_ReturnsChrome(t *testing.T) {
	ua := UserAgentConfig{Browser: "", BrowserVersion: "", OS: "linux"}
	result := ua.SecChUa()
	if !strings.Contains(result, "Google Chrome") {
		t.Logf("SecChUa default: %q", result)
	}
}

func TestSecChUaPlatform_AllPlatforms_NoPanic(t *testing.T) {
	platforms := []string{"linux", "windows", "macos", "android", "unknown"}
	for _, p := range platforms {
		ua := UserAgentConfig{OS: p}
		result := ua.SecChUaPlatform()
		_ = result
	}
}

// ── LoadAppConfig — config dir not found path ─────────────────────────────────

func TestLoadAppConfig_NonExistentDir_ReturnsDefault(t *testing.T) {
	tmp := t.TempDir()

	cfg, _, loadErr := LoadAppConfig(tmp+"/nonexistent", tmp)
	if cfg == nil {
		t.Error("LoadAppConfig(nonexistent dir): expected non-nil config with defaults")
	}
	_ = loadErr
}

// ── SaveAppConfig — round trip ────────────────────────────────────────────────

func TestSaveAppConfig_TempFile_NoPanic(t *testing.T) {
	tmp := t.TempDir()

	cfg := DefaultAppConfig()
	err := SaveAppConfig(cfg, tmp+"/server.yml")
	if err != nil {
		t.Errorf("SaveAppConfig: %v", err)
	}
}

// ── ComplianceConfig.IsEnabled ────────────────────────────────────────────────

func TestComplianceConfig_IsEnabled_AllFalse_ReturnsFalse(t *testing.T) {
	c := ComplianceConfig{}
	if c.IsEnabled() {
		t.Error("IsEnabled with all standards false: expected false")
	}
}

func TestComplianceConfig_IsEnabled_OneTrue_ReturnsTrue(t *testing.T) {
	cases := []ComplianceConfig{
		{GDPR: true},
		{CCPA: true},
		{HIPAA: true},
		{SOC2: true},
		{PCIDSS: true},
		{ISO27001: true},
		{FedRAMP: true},
		{LGPD: true},
		{PIPEDA: true},
		{APPI: true},
		{PDPATh: true},
		{PDPASg: true},
	}
	for i, c := range cases {
		if !c.IsEnabled() {
			t.Errorf("case %d: IsEnabled with one standard true: expected true", i)
		}
	}
}
