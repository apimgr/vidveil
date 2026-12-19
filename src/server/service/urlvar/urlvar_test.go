// SPDX-License-Identifier: MIT
// AI.md PART 8: URL Variables & Reverse Proxy Headers - unit tests
package urlvar

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

// --- DefaultURLVarsConfig ---

// DefaultURLVarsConfig must return a config with every field set to the
// documented default values so callers that embed it get sane behaviour
// without any extra configuration.
func TestDefaultURLVarsConfigFields(t *testing.T) {
	cfg := DefaultURLVarsConfig()

	if !cfg.Learning {
		t.Error("DefaultURLVarsConfig.Learning = false, want true")
	}
	if cfg.MinSamples != 3 {
		t.Errorf("DefaultURLVarsConfig.MinSamples = %d, want 3", cfg.MinSamples)
	}
	if cfg.SampleWindow != 5*time.Minute {
		t.Errorf("DefaultURLVarsConfig.SampleWindow = %v, want 5m", cfg.SampleWindow)
	}
	if !cfg.LogChanges {
		t.Error("DefaultURLVarsConfig.LogChanges = false, want true")
	}
	if !cfg.LiveReload {
		t.Error("DefaultURLVarsConfig.LiveReload = false, want true")
	}
}

func TestURLVarsConfigFromAppConfig(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Server.URLDetection = config.URLDetectionConfig{
		Learning: false, MinSamples: 7, SampleWindow: "12m", LogChanges: false, LiveReload: false,
	}
	want := URLVarsConfig{
		Learning: false, MinSamples: 7, SampleWindow: 12 * time.Minute,
		LogChanges: false, LiveReload: false,
	}
	if got := URLVarsConfigFromAppConfig(appConfig); got != want {
		t.Fatalf("URLVarsConfigFromAppConfig() = %+v, want %+v", got, want)
	}
	if got := URLVarsConfigFromAppConfig(nil); got != DefaultURLVarsConfig() {
		t.Fatalf("nil app config = %+v, want defaults %+v", got, DefaultURLVarsConfig())
	}
}

func TestURLResolverUsesConfiguredLearningSetting(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Server.URLDetection.Learning = false
	resolver := NewURLResolver(DefaultURLVarsConfig())
	resolver.SetConfig(URLVarsConfigFromAppConfig(appConfig))
	request := httptest.NewRequest(http.MethodGet, "http://videos.example.com/", nil)
	resolver.GetURLVars(request)
	if got := resolver.GetLearnedDomains(); len(got) != 0 {
		t.Fatalf("learning-disabled resolver recorded domains %v", got)
	}
}

// --- NewURLResolver ---

// NewURLResolver must return a non-nil resolver and store the supplied config.
func TestNewURLResolverNonNil(t *testing.T) {
	cfg := DefaultURLVarsConfig()
	r := NewURLResolver(cfg)
	if r == nil {
		t.Fatal("NewURLResolver returned nil")
	}
	if r.config != cfg {
		t.Error("NewURLResolver: stored config does not match supplied config")
	}
}

// The observations map must be initialised so callers do not panic on first
// call to GetURLVars.
func TestNewURLResolverObservationsInitialised(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	if r.observations == nil {
		t.Error("NewURLResolver: observations map is nil")
	}
}

// --- SetLogger ---

// SetLogger must not panic when called with a valid logger function.
func TestSetLoggerNoPanic(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	r.SetLogger(func(format string, args ...interface{}) {})
}

// SetLogger must not panic when called with nil (clearing the logger).
func TestSetLoggerNilNoPanic(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	r.SetLogger(func(format string, args ...interface{}) {})
	r.SetLogger(nil)
}

// The logger function must actually be invoked when a base-domain change is
// detected, confirming that SetLogger wires it up correctly.
func TestSetLoggerIsInvoked(t *testing.T) {
	cfg := DefaultURLVarsConfig()
	cfg.MinSamples = 1
	r := NewURLResolver(cfg)

	called := false
	r.SetLogger(func(format string, args ...interface{}) {
		called = true
	})

	// Trigger inferPatterns by recording an observation directly.
	r.recordObservation("api.example.com")

	if !called {
		t.Error("logger was never called after a domain change")
	}
}

// --- resolveProto (via GetURLVars) ---

// X-Forwarded-Proto header takes priority and its value is lowercased.
func TestResolveProtoXForwardedProto(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	// Loopback is always a trusted proxy — header must be honored
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "HTTPS")

	proto, _, _ := r.GetURLVars(req)
	if proto != "https" {
		t.Errorf("proto = %q, want %q", proto, "https")
	}
}

// X-Forwarded-Ssl: on must be treated as https.
func TestResolveProtoXForwardedSslOn(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Ssl", "on")

	proto, _, _ := r.GetURLVars(req)
	if proto != "https" {
		t.Errorf("proto = %q, want https", proto)
	}
}

// X-Forwarded-Ssl values other than "on" must not resolve to https.
func TestResolveProtoXForwardedSslOffIgnored(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Ssl", "off")

	proto, _, _ := r.GetURLVars(req)
	if proto == "https" {
		t.Errorf("proto = %q with X-Forwarded-Ssl: off, want http", proto)
	}
}

// X-Url-Scheme is the third priority after X-Forwarded-Proto and X-Forwarded-Ssl.
func TestResolveProtoXUrlScheme(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Url-Scheme", "https")

	proto, _, _ := r.GetURLVars(req)
	if proto != "https" {
		t.Errorf("proto = %q, want https", proto)
	}
}

func TestResolveProtoFrontEndHttps(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Front-End-Https", "On")

	proto, _, _ := r.GetURLVars(req)
	if proto != "https" {
		t.Errorf("proto = %q, want https", proto)
	}
}

// req.TLS != nil must resolve to "https" when no proxy headers are present.
func TestResolveProtoTLSConnection(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.TLS = &tls.ConnectionState{}
	req.Host = "example.com"

	proto, _, _ := r.GetURLVars(req)
	if proto != "https" {
		t.Errorf("proto = %q with req.TLS set, want https", proto)
	}
}

// No proxy headers and no TLS must resolve to the default "http".
func TestResolveProtoDefaultHttp(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)

	proto, _, _ := r.GetURLVars(req)
	if proto != "http" {
		t.Errorf("proto = %q, want http", proto)
	}
}

// X-Forwarded-Proto must beat X-Forwarded-Ssl when both are set.
func TestResolveProtoXForwardedProtoBeatsXForwardedSsl(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Ssl", "on")

	proto, _, _ := r.GetURLVars(req)
	if proto != "http" {
		t.Errorf("proto = %q; X-Forwarded-Proto must win over X-Forwarded-Ssl", proto)
	}
}

// --- resolveFQDN (via GetURLVars) ---

// X-Forwarded-Host without a port must be returned verbatim.
func TestResolveFQDNXForwardedHost(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "example.com")

	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "example.com" {
		t.Errorf("fqdn = %q, want example.com", fqdn)
	}
}

// X-Forwarded-Host with a port must have the port stripped.
func TestResolveFQDNXForwardedHostStripsPort(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "example.com:8080")

	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "example.com" {
		t.Errorf("fqdn = %q with port in X-Forwarded-Host, want example.com", fqdn)
	}
}

// X-Real-Host is used when X-Forwarded-Host is absent.
func TestResolveFQDNXRealHost(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Real-Host", "real.example.com")

	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "real.example.com" {
		t.Errorf("fqdn = %q, want real.example.com", fqdn)
	}
}

// X-Original-Host is used when neither X-Forwarded-Host nor X-Real-Host is set.
func TestResolveFQDNXOriginalHost(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Original-Host", "original.example.com")

	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "original.example.com" {
		t.Errorf("fqdn = %q, want original.example.com", fqdn)
	}
}

// DOMAIN env var must supply the FQDN when no proxy headers are present.
func TestResolveFQDNDomainEnvVar(t *testing.T) {
	t.Setenv("DOMAIN", "env.example.com")

	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)

	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "env.example.com" {
		t.Errorf("fqdn = %q, want env.example.com", fqdn)
	}
}

// DOMAIN env var with multiple comma-separated entries must return only the first,
// with leading/trailing whitespace trimmed.
func TestResolveFQDNDomainEnvVarMultipleUsesFirst(t *testing.T) {
	t.Setenv("DOMAIN", "  first.example.com , second.example.com")

	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)

	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "first.example.com" {
		t.Errorf("fqdn = %q, want first.example.com", fqdn)
	}
}

func TestResolveFQDNNormalizesAndDeduplicatesConfiguredDomains(t *testing.T) {
	t.Setenv("DOMAIN", "https://First.Example.com:8443/path, first.example.com., second.example.com:8080/ignored")

	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "first.example.com" {
		t.Errorf("fqdn = %q, want normalized primary domain", fqdn)
	}
	if got, want := GetAllDomains(), []string{"first.example.com", "second.example.com"}; !reflect.DeepEqual(got, want) {
		t.Errorf("GetAllDomains() = %q, want %q", got, want)
	}
}

func TestRequestHostAllowedUsesNormalizedConfiguredDomainsAndWildcard(t *testing.T) {
	t.Setenv("DOMAIN", "https://primary.example.com:8443/path, secondary.example.com.")
	r := NewURLResolver(DefaultURLVarsConfig())

	if !r.requestHostAllowed("secondary.example.com") {
		t.Fatal("normalized secondary DOMAIN entry was not allowed")
	}
	if !r.requestHostAllowed("unlisted.example.com") {
		t.Fatal("host matching the inferred DOMAIN wildcard was rejected")
	}
	if r.requestHostAllowed("unlisted.example.net") {
		t.Fatal("request host outside the inferred DOMAIN wildcard was allowed")
	}
}

func TestRequestHostAllowedUsesOwnOriginTrust(t *testing.T) {
	t.Setenv("DOMAIN", "")
	r := NewURLResolver(DefaultURLVarsConfig())
	if r.requestHostAllowed("evil.example") {
		t.Fatal("unconfigured request host was trusted with DOMAIN unset")
	}
	if !r.requestHostAllowed("localhost") || !r.requestHostAllowed("127.0.0.1") {
		t.Fatal("loopback node identity was not trusted with DOMAIN unset")
	}

	for range 3 {
		req := httptest.NewRequest("GET", "http://internal/", nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-Host", "learned.example.com")
		req.Header.Set("X-Forwarded-Proto", "https")
		r.GetURLVars(req)
	}
	if !r.requestHostAllowed("learned.example.com") {
		t.Fatal("host learned through a trusted proxy was not trusted")
	}
}

func TestRequestHostAllowedRequiresExposedOverlay(t *testing.T) {
	t.Setenv("DOMAIN", "")
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Tor.OnionAddress = "exampleonion.onion"
	r := NewURLResolver(DefaultURLVarsConfig())
	r.SetAppConfig(appConfig)
	if r.requestHostAllowed("exampleonion.onion") {
		t.Fatal("unexposed Tor hostname was trusted")
	}
	appConfig.Server.Tor.Expose = true
	r.SetAppConfig(appConfig)
	if !r.requestHostAllowed("exampleonion.onion") {
		t.Fatal("exposed Tor hostname was not trusted")
	}
}

// X-Forwarded-Host must beat the DOMAIN env var.
func TestResolveFQDNHeaderBeatsDomainEnv(t *testing.T) {
	t.Setenv("DOMAIN", "env.example.com")

	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "header.example.com")

	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "header.example.com" {
		t.Errorf("fqdn = %q; X-Forwarded-Host must beat DOMAIN env var", fqdn)
	}
}

// A valid request Host is preferred only when DOMAIN establishes it as own.
func TestResolveFQDNFallbackNonEmpty(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")

	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)

	_, fqdn, _ := r.GetURLVars(req)
	if fqdn != "example.com" {
		t.Errorf("fqdn = %q, want own request Host example.com", fqdn)
	}
}

// --- resolvePort (via GetURLVars) ---

// X-Forwarded-Port header must be used as the port.
func TestResolvePortXForwardedPort(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "8080")

	_, _, port := r.GetURLVars(req)
	if port != "8080" {
		t.Errorf("port = %q, want 8080", port)
	}
}

func TestResolvePortXRealPort(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Real-Port", "8081")

	_, _, port := r.GetURLVars(req)
	if port != "8081" {
		t.Errorf("port = %q, want 8081", port)
	}
}

// Port 80 must be stripped (returned as empty string).
func TestResolvePortStrips80(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "80")

	_, _, port := r.GetURLVars(req)
	if port != "" {
		t.Errorf("port = %q for port 80, want empty string", port)
	}
}

// Port 443 must be stripped (returned as empty string).
func TestResolvePortStrips443(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "443")

	_, _, port := r.GetURLVars(req)
	if port != "" {
		t.Errorf("port = %q for port 443, want empty string", port)
	}
}

// A non-standard port embedded in the Host header must be extracted.
func TestResolvePortFromHostHeader(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "example.com:9090"

	_, _, port := r.GetURLVars(req)
	if port != "9090" {
		t.Errorf("port = %q from Host header, want 9090", port)
	}
}

// When Host header contains port 80 that port must be stripped.
func TestResolvePortFromHostHeaderStrips80(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "example.com:80"

	_, _, port := r.GetURLVars(req)
	if port != "" {
		t.Errorf("port = %q from Host header with :80, want empty string", port)
	}
}

func TestResolvePortIgnoresUntrustedHostPort(t *testing.T) {
	t.Setenv("DOMAIN", "configured.example.com")
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "attacker.example:9090"
	_, _, port := r.GetURLVars(req)
	if port != "" {
		t.Fatalf("port = %q from untrusted Host, want no forged port", port)
	}
}

// --- extractBaseDomain ---

// Three-part hostname must strip the leading subdomain.
func TestExtractBaseDomainThreeParts(t *testing.T) {
	got := extractBaseDomain("www.example.com")
	if got != "example.com" {
		t.Errorf("extractBaseDomain(www.example.com) = %q, want example.com", got)
	}
}

// Two-part hostname must be returned unchanged.
func TestExtractBaseDomainTwoParts(t *testing.T) {
	got := extractBaseDomain("example.com")
	if got != "example.com" {
		t.Errorf("extractBaseDomain(example.com) = %q, want example.com", got)
	}
}

// Single label (no dots) must be returned unchanged.
func TestExtractBaseDomainSingleLabel(t *testing.T) {
	got := extractBaseDomain("localhost")
	if got != "localhost" {
		t.Errorf("extractBaseDomain(localhost) = %q, want localhost", got)
	}
}

// A multi-part public suffix returns its registrable domain.
func TestExtractBaseDomainFourParts(t *testing.T) {
	got := extractBaseDomain("sub.example.co.uk")
	if got != "example.co.uk" {
		t.Errorf("extractBaseDomain(sub.example.co.uk) = %q, want example.co.uk", got)
	}
}

// Empty string input must not panic and returns empty string.
func TestExtractBaseDomainEmpty(t *testing.T) {
	got := extractBaseDomain("")
	if got != "" {
		t.Errorf("extractBaseDomain('') = %q, want empty string", got)
	}
}

// --- BuildURL ---

// Non-standard port must appear in the URL.
func TestBuildURLWithPort(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/path", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "8080")

	got := r.BuildURL(req, "/path")
	want := "http://example.com:8080/path"
	if got != want {
		t.Errorf("BuildURL = %q, want %q", got, want)
	}
}

// Port 80 must be omitted from the built URL.
func TestBuildURLPort80Omitted(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/page", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "80")

	got := r.BuildURL(req, "/page")
	want := "http://example.com/page"
	if got != want {
		t.Errorf("BuildURL (port 80) = %q, want %q", got, want)
	}
}

// Port 443 must be omitted from the built URL.
func TestBuildURLPort443Omitted(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/secure", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "443")

	got := r.BuildURL(req, "/secure")
	want := "https://example.com/secure"
	if got != want {
		t.Errorf("BuildURL (port 443) = %q, want %q", got, want)
	}
}

// An empty path must produce a URL ending at the FQDN.
func TestBuildURLEmptyPath(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "80")

	got := r.BuildURL(req, "")
	want := "http://example.com"
	if got != want {
		t.Errorf("BuildURL (empty path) = %q, want %q", got, want)
	}
}

func TestBuildURLReturnsBarePathWhenHostCannotResolve(t *testing.T) {
	t.Setenv("DOMAIN", "")
	t.Setenv("HOSTNAME", "")
	r := NewURLResolver(DefaultURLVarsConfig())
	r.SetAppConfig(config.DefaultAppConfig())
	req := httptest.NewRequest("GET", "http://untrusted.example/path", nil)
	req.RemoteAddr = "192.0.2.1:1234"

	if got := r.BuildURL(req, "/server/privacy"); got != "/server/privacy" {
		t.Fatalf("BuildURL() without a resolved host = %q, want bare path", got)
	}
	if got, ok := r.BuildAbsoluteURL(req, "/server/privacy"); ok || got != "" {
		t.Fatalf("BuildAbsoluteURL() without a resolved host = (%q, %t), want empty and false", got, ok)
	}
}

// --- GetBaseDomain / GetWildcardDomain ---

// A freshly created resolver must return empty strings for both.
func TestGetBaseDomainInitiallyEmpty(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	if got := r.GetBaseDomain(); got != "" {
		t.Errorf("GetBaseDomain() initially = %q, want empty string", got)
	}
	if got := r.GetWildcardDomain(); got != "" {
		t.Errorf("GetWildcardDomain() initially = %q, want empty string", got)
	}
}

// After recording enough distinct subdomains of the same base the wildcard
// must be inferred and the base domain set.
func TestGetBaseDomainAndWildcardAfterLearning(t *testing.T) {
	// MinSamples=1 so patterns are inferred after the first unique domain.
	// We need at least 2 distinct subdomains to trigger wildcard detection.
	cfg := DefaultURLVarsConfig()
	cfg.MinSamples = 1
	r := NewURLResolver(cfg)

	// Record three distinct subdomains under the same base.
	r.recordObservation("api.example.com")
	r.recordObservation("www.example.com")
	r.recordObservation("mail.example.com")

	base := r.GetBaseDomain()
	if base != "example.com" {
		t.Errorf("GetBaseDomain() = %q after learning, want example.com", base)
	}

	wildcard := r.GetWildcardDomain()
	if wildcard != "*.example.com" {
		t.Errorf("GetWildcardDomain() = %q after learning, want *.example.com", wildcard)
	}
}

// Fewer than two subdomains of the same base must not produce a wildcard.
func TestGetWildcardDomainNotSetWithOneSubdomain(t *testing.T) {
	cfg := DefaultURLVarsConfig()
	cfg.MinSamples = 1
	r := NewURLResolver(cfg)

	r.recordObservation("api.example.com")

	wildcard := r.GetWildcardDomain()
	if wildcard != "" {
		t.Errorf("GetWildcardDomain() = %q with only one subdomain, want empty string", wildcard)
	}
}

// --- GetAllDomains ---

// Empty DOMAIN env var must return nil.
func TestGetAllDomainsEmptyEnv(t *testing.T) {
	t.Setenv("DOMAIN", "")
	got := GetAllDomains()
	if got != nil {
		t.Errorf("GetAllDomains() = %v, want nil", got)
	}
}

// A single domain must return a one-element slice.
func TestGetAllDomainsSingle(t *testing.T) {
	t.Setenv("DOMAIN", "a.com")
	got := GetAllDomains()
	if len(got) != 1 || got[0] != "a.com" {
		t.Errorf("GetAllDomains() = %v, want [a.com]", got)
	}
}

// Multiple comma-separated domains must all be returned.
func TestGetAllDomainsMultiple(t *testing.T) {
	t.Setenv("DOMAIN", "a.com,b.com")
	got := GetAllDomains()
	if len(got) != 2 || got[0] != "a.com" || got[1] != "b.com" {
		t.Errorf("GetAllDomains() = %v, want [a.com b.com]", got)
	}
}

// Whitespace around domain entries must be trimmed.
func TestGetAllDomainsTrimsWhitespace(t *testing.T) {
	t.Setenv("DOMAIN", "  a.com , b.com  ")
	got := GetAllDomains()
	if len(got) != 2 || got[0] != "a.com" || got[1] != "b.com" {
		t.Errorf("GetAllDomains() = %v, want [a.com b.com]", got)
	}
}

// An entry that is only whitespace must be skipped.
func TestGetAllDomainsSkipsBlankEntries(t *testing.T) {
	t.Setenv("DOMAIN", "a.com,   ,b.com")
	got := GetAllDomains()
	if len(got) != 2 {
		t.Errorf("GetAllDomains() = %v, want exactly 2 entries", got)
	}
}

// --- Middleware ---

// The middleware must set X-Resolved-Proto and X-Resolved-Host on the request.
func TestMiddlewareSetsResolvedProtoAndHost(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())

	var capturedProto, capturedHost string
	inner := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		capturedProto = req.Header.Get("X-Resolved-Proto")
		capturedHost = req.Header.Get("X-Resolved-Host")
	})

	handler := r.Middleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "middleware.example.com")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if capturedProto != "https" {
		t.Errorf("X-Resolved-Proto = %q, want https", capturedProto)
	}
	if capturedHost != "middleware.example.com" {
		t.Errorf("X-Resolved-Host = %q, want middleware.example.com", capturedHost)
	}
}

// The middleware must set X-Resolved-BaseURL.
func TestMiddlewareSetsBaseURL(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())

	var capturedBaseURL string
	inner := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		capturedBaseURL = req.Header.Get("X-Resolved-BaseURL")
	})

	handler := r.Middleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "80")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if capturedBaseURL != "http://example.com" {
		t.Errorf("X-Resolved-BaseURL = %q, want http://example.com", capturedBaseURL)
	}
}

// The middleware must set X-Resolved-Port when the port is non-standard.
func TestMiddlewareSetsPortWhenNonStandard(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())

	var capturedPort string
	inner := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		capturedPort = req.Header.Get("X-Resolved-Port")
	})

	handler := r.Middleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "8080")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if capturedPort != "8080" {
		t.Errorf("X-Resolved-Port = %q, want 8080", capturedPort)
	}
}

// The middleware must NOT set X-Resolved-Port for port 80.
func TestMiddlewareOmitsPortFor80(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())

	var capturedPort string
	inner := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		capturedPort = req.Header.Get("X-Resolved-Port")
	})

	handler := r.Middleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "80")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if capturedPort != "" {
		t.Errorf("X-Resolved-Port = %q for port 80, want empty string", capturedPort)
	}
}

// The middleware must call the next handler.
func TestMiddlewareCallsNext(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())

	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	handler := r.Middleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !called {
		t.Error("Middleware did not call the next handler")
	}
}

// The X-Resolved-BaseURL must include the port when the port is non-standard.
func TestMiddlewareBaseURLIncludesNonStandardPort(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())

	var capturedBaseURL string
	inner := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		capturedBaseURL = req.Header.Get("X-Resolved-BaseURL")
	})

	handler := r.Middleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Port", "9000")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	want := "http://example.com:9000"
	if capturedBaseURL != want {
		t.Errorf("X-Resolved-BaseURL = %q, want %q", capturedBaseURL, want)
	}
}

// --- GlobalResolver ---

// GlobalResolver must return a non-nil resolver.
func TestGlobalResolverNonNil(t *testing.T) {
	if GlobalResolver() == nil {
		t.Error("GlobalResolver() returned nil")
	}
}

// GlobalResolver must return the same instance on every call (singleton).
func TestGlobalResolverSameInstance(t *testing.T) {
	first := GlobalResolver()
	second := GlobalResolver()
	if first != second {
		t.Error("GlobalResolver() returned different instances on successive calls")
	}
}

// --- Package-level convenience functions ---

// Package-level GetURLVars must delegate to GlobalResolver and return sensible values.
func TestPackageGetURLVars(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "pkg.example.com")
	req.Header.Set("X-Forwarded-Port", "443")

	proto, fqdn, port := GetURLVars(req)
	if proto != "https" {
		t.Errorf("GetURLVars proto = %q, want https", proto)
	}
	if fqdn != "pkg.example.com" {
		t.Errorf("GetURLVars fqdn = %q, want pkg.example.com", fqdn)
	}
	if port != "" {
		t.Errorf("GetURLVars port = %q for port 443, want empty string", port)
	}
}

// Package-level BuildURL must delegate to GlobalResolver.
func TestPackageBuildURL(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "pkg.example.com")
	req.Header.Set("X-Forwarded-Port", "80")

	got := BuildURL(req, "/test")
	want := "http://pkg.example.com/test"
	if got != want {
		t.Errorf("BuildURL = %q, want %q", got, want)
	}
}

func TestBuildPageURLFallsBackToBarePathWithoutRequest(t *testing.T) {
	if got := BuildPageURL(nil, "/server/help"); got != "/server/help" {
		t.Fatalf("BuildPageURL(nil, path) = %q, want bare path", got)
	}
	if got := BuildPageURL(nil, ""); got != "/" {
		t.Fatalf("BuildPageURL(nil, empty path) = %q, want /", got)
	}
}

// Package-level GetBaseDomain must not panic and must return a string.
func TestPackageGetBaseDomain(t *testing.T) {
	// Just ensure the function delegates without panicking; the value depends
	// on prior observations recorded against the global resolver.
	_ = GetBaseDomain()
}

// Package-level GetWildcardDomain must not panic and must return a string.
func TestPackageGetWildcardDomain(t *testing.T) {
	_ = GetWildcardDomain()
}

// --- Learning / recordObservation idempotency ---

// Calling GetURLVars multiple times with the same FQDN must not panic.
func TestGetURLVarsIdempotent(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "idempotent.example.com")

	for i := 0; i < 10; i++ {
		proto, fqdn, _ := r.GetURLVars(req)
		if proto == "" {
			t.Errorf("call %d: proto is empty", i)
		}
		if fqdn != "idempotent.example.com" {
			t.Errorf("call %d: fqdn = %q, want idempotent.example.com", i, fqdn)
		}
	}
}

// "localhost" must not be recorded as an observation (privacy / noise reduction).
func TestLocalhostNotRecorded(t *testing.T) {
	cfg := DefaultURLVarsConfig()
	cfg.MinSamples = 1
	r := NewURLResolver(cfg)

	// Drive enough requests that localhost would trigger pattern inference if
	// it were being recorded.
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest("GET", "/", nil)
		r.GetURLVars(req)
	}

	r.mu.RLock()
	_, found := r.observations["localhost"]
	r.mu.RUnlock()

	if found {
		t.Error("'localhost' was recorded as an observation; it must be excluded")
	}
}

// --- Learning disabled ---

// Recording the same domain twice must increment the count, not duplicate the entry.
func TestRecordObservationDuplicateIncrementsCount(t *testing.T) {
	cfg := DefaultURLVarsConfig()
	cfg.MinSamples = 10
	r := NewURLResolver(cfg)

	r.recordObservation("repeat.example.com")
	r.recordObservation("repeat.example.com")

	r.mu.RLock()
	obs, ok := r.observations["repeat.example.com"]
	r.mu.RUnlock()

	if !ok {
		t.Fatal("observation for repeat.example.com not found")
	}
	if obs.count != 2 {
		t.Errorf("obs.count = %d after two recordings, want 2", obs.count)
	}
}

// When Learning is disabled no observations must be stored.
func TestLearningDisabledSkipsObservations(t *testing.T) {
	cfg := DefaultURLVarsConfig()
	cfg.Learning = false
	r := NewURLResolver(cfg)

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Forwarded-Host", "learn.example.com")

	for i := 0; i < 5; i++ {
		r.GetURLVars(req)
	}

	r.mu.RLock()
	count := len(r.observations)
	r.mu.RUnlock()

	if count != 0 {
		t.Errorf("observations len = %d with Learning=false, want 0", count)
	}
}

// ── resolveFQDN — port-stripping paths for X-Forwarded-Host etc. ─────────────

func TestResolveFQDN_XForwardedHostWithPort_StripsPort(t *testing.T) {
	resolver := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Host", "example.com:8443")

	fqdn := resolver.resolveFQDN(req)
	if fqdn != "example.com" {
		t.Errorf("resolveFQDN(X-Forwarded-Host:port): got %q, want example.com", fqdn)
	}
}

func TestResolveFQDN_XRealHostWithPort_StripsPort(t *testing.T) {
	resolver := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Real-Host", "real.example.com:9000")

	fqdn := resolver.resolveFQDN(req)
	if fqdn != "real.example.com" {
		t.Errorf("resolveFQDN(X-Real-Host:port): got %q, want real.example.com", fqdn)
	}
}

func TestResolveFQDN_XOriginalHostWithPort_StripsPort(t *testing.T) {
	resolver := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Original-Host", "orig.example.com:7777")

	fqdn := resolver.resolveFQDN(req)
	if fqdn != "orig.example.com" {
		t.Errorf("resolveFQDN(X-Original-Host:port): got %q, want orig.example.com", fqdn)
	}
}

// ── getPublicIP — basic smoke test ────────────────────────────────────────────

func TestGetPublicIP_ReturnsStringOrEmpty(t *testing.T) {
	ip := getPublicIP()
	// May be empty in Docker/CI; just verify it doesn't panic
	_ = ip
}

func TestRefreshPublicIPUpdatesCachedValue(t *testing.T) {
	previousIPv4Lookup := externalPublicIPv4Lookup
	previousIPv6Lookup := externalPublicIPv6Lookup
	externalPublicIPv4Lookup = func() string { return "8.8.4.4" }
	externalPublicIPv6Lookup = func() string { return "2001:4860:4860::8888" }
	t.Cleanup(func() {
		externalPublicIPv4Lookup = previousIPv4Lookup
		externalPublicIPv6Lookup = previousIPv6Lookup
	})
	refreshed := RefreshPublicIP()
	if cached := getPublicIP(); cached != refreshed {
		t.Fatalf("getPublicIP() = %q after refresh, want %q", cached, refreshed)
	}
	if refreshed != "2001:4860:4860::8888" {
		t.Fatalf("RefreshPublicIP() = %q, want external IPv6 preferred", refreshed)
	}
	if got := GetPublicIPv4(); got != "8.8.4.4" {
		t.Fatalf("GetPublicIPv4() = %q, want externally detected IPv4", got)
	}
}

func TestLookupPublicIPWithFallsBackAfterInvalidResponse(t *testing.T) {
	type attempt struct{ endpoint, network string }
	var attempts []attempt
	got := lookupPublicIPWith("tcp4", func(endpoint, network string) string {
		attempts = append(attempts, attempt{endpoint, network})
		if endpoint == "http://ifcfg.us/" {
			return "2604:2dc0:100:90a::2"
		}
		return "8.8.4.4\n"
	})
	if got != "8.8.4.4" {
		t.Fatalf("lookupPublicIPWith() = %q, want valid fallback IPv4", got)
	}
	if len(attempts) != 2 || attempts[0] != (attempt{"http://ifcfg.us/", "tcp4"}) || attempts[1] != (attempt{"http://ifconfig.co/ip", "tcp4"}) {
		t.Fatalf("lookup attempts = %v, want primary then first fallback over IPv4", attempts)
	}
}

func TestLookupPublicIPWithUsesIPv6Family(t *testing.T) {
	var family string
	got := lookupPublicIPWith("tcp6", func(endpoint, network string) string {
		family = network
		return "2606:4700:4700::1111"
	})
	if got != "2606:4700:4700::1111" || family != "tcp6" {
		t.Fatalf("IPv6 lookup = (%q, %q), want public IPv6 over tcp6", got, family)
	}
}

func TestLookupPublicIPWithExhaustsProviders(t *testing.T) {
	var endpoints []string
	got := lookupPublicIPWith("tcp4", func(endpoint, network string) string {
		endpoints = append(endpoints, endpoint)
		return "not-an-ip"
	})
	if got != "" {
		t.Fatalf("lookupPublicIPWith() = %q, want empty after failures", got)
	}
	if len(endpoints) != 6 || endpoints[0] != "http://ifcfg.us/" || endpoints[5] != "http://checkip.amazonaws.com" {
		t.Fatalf("lookup endpoints = %v, want all six providers in order", endpoints)
	}
}

// ── SetAppConfig ──────────────────────────────────────────────────────────────

func TestSetAppConfig_StoresConfig(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	r.SetAppConfig(cfg)
	r.mu.RLock()
	got := r.appCfg
	r.mu.RUnlock()
	if got != cfg {
		t.Error("SetAppConfig: stored pointer does not match supplied config")
	}
}

func TestSetAppConfig_OverwritesPrevious(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	first := &config.AppConfig{}
	second := &config.AppConfig{}
	r.SetAppConfig(first)
	r.SetAppConfig(second)
	r.mu.RLock()
	got := r.appCfg
	r.mu.RUnlock()
	if got != second {
		t.Error("SetAppConfig: expected second config to overwrite first")
	}
}

func TestSetAppConfig_NilClears(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	r.SetAppConfig(&config.AppConfig{})
	r.SetAppConfig(nil)
	r.mu.RLock()
	got := r.appCfg
	r.mu.RUnlock()
	if got != nil {
		t.Error("SetAppConfig(nil): expected appCfg to be nil")
	}
}

// ── cidrContains ──────────────────────────────────────────────────────────────

func TestCIDRContains_CIDRMatch(t *testing.T) {
	ip := net.ParseIP("192.168.1.50")
	if !cidrContains("192.168.1.0/24", ip) {
		t.Error("cidrContains: 192.168.1.50 should be inside 192.168.1.0/24")
	}
}

func TestCIDRContains_CIDRNoMatch(t *testing.T) {
	ip := net.ParseIP("10.0.0.1")
	if cidrContains("192.168.1.0/24", ip) {
		t.Error("cidrContains: 10.0.0.1 should NOT be inside 192.168.1.0/24")
	}
}

func TestCIDRContains_ExactIPMatch(t *testing.T) {
	ip := net.ParseIP("203.0.113.42")
	if !cidrContains("203.0.113.42", ip) {
		t.Error("cidrContains: exact IP match should return true")
	}
}

func TestCIDRContains_ExactIPNoMatch(t *testing.T) {
	ip := net.ParseIP("203.0.113.42")
	if cidrContains("203.0.113.99", ip) {
		t.Error("cidrContains: different exact IP should return false")
	}
}

func TestCIDRContains_InvalidCIDR(t *testing.T) {
	ip := net.ParseIP("192.168.1.1")
	if cidrContains("not-a-cidr/99", ip) {
		t.Error("cidrContains: invalid CIDR should return false")
	}
}

func TestCIDRContains_InvalidExactIP(t *testing.T) {
	ip := net.ParseIP("192.168.1.1")
	if cidrContains("not-an-ip", ip) {
		t.Error("cidrContains: unparseable plain IP should return false")
	}
}

func TestCIDRContains_IPv6CIDR(t *testing.T) {
	ip := net.ParseIP("2001:db8::1")
	if !cidrContains("2001:db8::/32", ip) {
		t.Error("cidrContains: 2001:db8::1 should be inside 2001:db8::/32")
	}
}

// ── isTorRequest ─────────────────────────────────────────────────────────────

func TestIsTorRequest_NilConfig(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "abc123.onion"
	if r.isTorRequest(req) {
		t.Error("isTorRequest: nil config should return false")
	}
}

func TestIsTorRequest_EmptyOnionAddress(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.Tor.OnionAddress = ""
	r.SetAppConfig(cfg)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "abc123.onion"
	if r.isTorRequest(req) {
		t.Error("isTorRequest: empty onion address should return false")
	}
}

func TestIsTorRequest_MatchesOnionAddress(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.Tor.OnionAddress = "abc123fake.onion"
	r.SetAppConfig(cfg)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "abc123fake.onion"
	if !r.isTorRequest(req) {
		t.Error("isTorRequest: matching onion host should return true")
	}
}

func TestIsTorRequest_MatchesOnionAddressWithPort(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.Tor.OnionAddress = "abc123fake.onion"
	r.SetAppConfig(cfg)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "abc123fake.onion:8080"
	if !r.isTorRequest(req) {
		t.Error("isTorRequest: onion host with port should still match")
	}
}

func TestIsTorRequest_DifferentHost(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.Tor.OnionAddress = "abc123fake.onion"
	r.SetAppConfig(cfg)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "other.onion"
	if r.isTorRequest(req) {
		t.Error("isTorRequest: non-matching host should return false")
	}
}

func TestIsTorRequest_RequiresConfiguredOnionMatch(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.Tor.OnionAddress = "abc123fake.onion"
	r.SetAppConfig(cfg)

	for _, host := range []string{"other.onion", "abc123fake.onion.example.com"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		if r.isTorRequest(req) {
			t.Errorf("isTorRequest(%q) = true, want false", host)
		}
	}
}

func TestIsTorRequest_MatchesConfiguredOnionCaseInsensitively(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.Tor.OnionAddress = "abc123fake.onion"
	r.SetAppConfig(cfg)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "ABC123FAKE.ONION"
	if !r.isTorRequest(req) {
		t.Error("isTorRequest should match DNS host names case-insensitively")
	}
}

func TestTorClientLabelUsesOnlyLow32BitsOfIPv6Source(t *testing.T) {
	for _, remoteAddr := range []string{
		"[2001:db8:abcd:1234:5678:9abc:1234:abcd]:8080",
		"[fd00:1:2:3:4:5:1234:abcd]:8080",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://example.onion/", nil)
		req.RemoteAddr = remoteAddr
		if got := TorClientLabel(req); got != "tor:1234abcd" {
			t.Errorf("TorClientLabel(%q) = %q, want tor:1234abcd", remoteAddr, got)
		}
	}
}

func TestTorClientLabelUsesSentinelWithoutIPv6CircuitAddress(t *testing.T) {
	for _, remoteAddr := range []string{"127.0.0.1:8080", "not-an-address"} {
		req := httptest.NewRequest(http.MethodGet, "http://example.onion/", nil)
		req.RemoteAddr = remoteAddr
		if got := TorClientLabel(req); got != "tor" {
			t.Errorf("TorClientLabel(%q) = %q, want tor", remoteAddr, got)
		}
	}
}

func TestClientLogLabelMarksTorWithoutExposingDaemonAddress(t *testing.T) {
	resolver := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.Tor.OnionAddress = "configured-hidden-service.onion"
	resolver.SetAppConfig(cfg)
	req := httptest.NewRequest(http.MethodGet, "http://configured-hidden-service.onion/", nil)
	req.RemoteAddr = "127.0.0.1:4321"
	if got := resolver.ClientLogLabel(req); got != "tor" {
		t.Fatalf("ClientLogLabel(Tor request) = %q, want tor", got)
	}
	req.RemoteAddr = "[2001:db8:1:2:3:4:5:6]:4321"
	if got := resolver.ClientLogLabel(req); got != "tor:00050006" {
		t.Fatalf("ClientLogLabel(Tor circuit) = %q, want tor:00050006", got)
	}
}

func TestSecureCookieRequestFollowsHTTPSAndOverlayRules(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := config.DefaultAppConfig()
	cfg.Server.Tor.OnionAddress = "abc123fake.onion"
	cfg.Server.I2P.Enabled = true
	cfg.Server.I2P.Address = "abcdefgh.b32.i2p"
	r.SetAppConfig(cfg)

	cases := []struct {
		name string
		url  string
		host string
		want bool
	}{
		{name: "https", url: "https://example.com/", host: "example.com", want: true},
		{name: "http", url: "http://example.com/", host: "example.com", want: false},
		{name: "tor", url: "http://abc123fake.onion/", host: "abc123fake.onion", want: true},
		{name: "i2p", url: "http://abcdefgh.b32.i2p/", host: "abcdefgh.b32.i2p", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			req.Host = tc.host
			if got := r.SecureCookieRequest(req); got != tc.want {
				t.Fatalf("SecureCookieRequest() = %t, want %t", got, tc.want)
			}
		})
	}
}

// ── isTrustedProxy additional CIDR path ──────────────────────────────────────

func TestIsTrustedProxy_AdditionalCIDR_Matches(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.TrustedProxies.Additional = []string{"203.0.113.0/24"}
	r.SetAppConfig(cfg)
	if !r.isTrustedProxy("203.0.113.42:9999") {
		t.Error("isTrustedProxy: 203.0.113.42 should be trusted via additional CIDR")
	}
}

func TestIsTrustedProxy_AdditionalCIDR_NoMatch(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	cfg := &config.AppConfig{}
	cfg.Server.TrustedProxies.Additional = []string{"203.0.113.0/24"}
	r.SetAppConfig(cfg)
	if r.isTrustedProxy("198.51.100.1:9999") {
		t.Error("isTrustedProxy: 198.51.100.1 should NOT be trusted via additional CIDR")
	}
}

func TestIsTrustedProxy_InvalidAddr(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	if r.isTrustedProxy("not-an-ip") {
		t.Error("isTrustedProxy: invalid address should return false")
	}
}

func TestNormalizePathPrefix(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty stays root", "", "/"},
		{"trailing slash trimmed", "/foo/", "/foo"},
		{"root stays root", "/", "/"},
		{"missing leading slash added", "foo/bar", "/foo/bar"},
		{"already normalized", "/foo/bar", "/foo/bar"},
		{"multiple trailing slashes trimmed", "/foo//", "/foo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizePathPrefix(tt.in); got != tt.want {
				t.Errorf("normalizePathPrefix(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestURLResolver_GetPathPrefix(t *testing.T) {
	r := NewURLResolver(DefaultURLVarsConfig())
	req := httptest.NewRequest("GET", "http://example.com/", nil)
	req.RemoteAddr = "203.0.113.5:1234"
	if got := r.GetPathPrefix(req); got != "/" {
		t.Errorf("GetPathPrefix: with no baseurl configured = %q, want /", got)
	}
}

func TestGetPathPrefix_PackageLevel(t *testing.T) {
	req := httptest.NewRequest("GET", "http://example.com/", nil)
	req.RemoteAddr = "203.0.113.5:1234"
	if got := GetPathPrefix(req); got == "" {
		t.Error("GetPathPrefix (package-level): expected non-empty prefix")
	}
}

func TestURLResolverGetLearnedDomainsRequiresSamplesAndSorts(t *testing.T) {
	cfg := DefaultURLVarsConfig()
	cfg.MinSamples = 2
	cfg.LogChanges = false
	r := NewURLResolver(cfg)
	r.recordObservation("z.example.com")
	r.recordObservation("a.example.com")
	r.recordObservation("z.example.com")
	r.recordObservation("a.example.com")
	got := r.GetLearnedDomains()
	if len(got) != 2 || got[0] != "a.example.com" || got[1] != "z.example.com" {
		t.Fatalf("GetLearnedDomains() = %v, want [a.example.com z.example.com]", got)
	}
}
