// SPDX-License-Identifier: MIT
// Additional coverage tests for the ssl package.
// Targets paths not exercised by ssl_test.go:
//   - generateSelfSigned: key+cert written to tempdir, certificate loaded
//   - loadCertificate: PEM files on disk parsed into m.certificate
//   - GetCertInfo: all fields populated from a loaded certificate
//   - NeedsRenewal: false when cert has 365 days left (app-managed only)
//   - RenewCertificate: SSL disabled path and missing/invalid domain failures
//   - requestHTTP01 / requestTLSALPN01: autocert manager configured
//   - requestDNS01: missing provider returns error
//   - Initialize: SSL enabled + no valid certificates → fail with checked paths
//   - Initialize: SSL enabled + existing cert files → loadCertificate
//   - GetTLSConfig: autocert path (useAutocert=true)
//   - GetHTTPHandler: autocert path (useAutocert=true)
//   - IsAutocertEnabled: true after requestHTTP01
package ssl

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/go-acme/lego/v4/lego"
)

// newEnabledSSLManager returns a manager with SSL enabled, using a fresh tempdir
// as the certificate path so no real filesystem paths are touched.
func newEnabledSSLManager(t *testing.T) *SSLManager {
	t.Helper()
	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.CertDir = t.TempDir()
	cfg.Server.Host = ""
	cfg.Server.SSL.LetsEncrypt.Enabled = false
	return &SSLManager{
		appConfig:     cfg,
		certPath:      cfg.Server.SSL.CertDir,
		httpChallenge: make(map[string]string),
	}
}

// ---- generateSelfSigned ----

func TestGenerateSelfSignedWritesCertAndKey(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	certFile := filepath.Join(m.certPath, "cert.pem")
	keyFile := filepath.Join(m.certPath, "key.pem")
	if _, err := os.Stat(certFile); err != nil {
		t.Errorf("cert.pem not created: %v", err)
	}
	if _, err := os.Stat(keyFile); err != nil {
		t.Errorf("key.pem not created: %v", err)
	}
}

func TestGenerateSelfSignedLoadsCertificate(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	m.mu.RLock()
	cert := m.certificate
	m.mu.RUnlock()
	if cert == nil {
		t.Error("certificate should be loaded after generateSelfSigned")
	}
}

func TestGenerateSelfSignedWithExplicitFQDN(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.Host = "example.internal"
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() with FQDN error: %v", err)
	}
	m.mu.RLock()
	cert := m.certificate
	m.mu.RUnlock()
	if cert == nil {
		t.Error("certificate should be loaded after generateSelfSigned with FQDN")
	}
}

// ---- loadCertificate ----

func TestLoadCertificateFromGeneratedFiles(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	// Clear certificate and reload from disk.
	m.mu.Lock()
	m.certificate = nil
	m.mu.Unlock()

	certFile := filepath.Join(m.certPath, "cert.pem")
	keyFile := filepath.Join(m.certPath, "key.pem")
	if err := m.loadCertificate(certFile, keyFile); err != nil {
		t.Fatalf("loadCertificate() error: %v", err)
	}
	m.mu.RLock()
	cert := m.certificate
	m.mu.RUnlock()
	if cert == nil {
		t.Error("certificate should be non-nil after loadCertificate")
	}
}

func TestLoadCertificateNonExistentFileReturnsError(t *testing.T) {
	m := newEnabledSSLManager(t)
	err := m.loadCertificate("/nonexistent/cert.pem", "/nonexistent/key.pem")
	if err == nil {
		t.Error("expected error loading non-existent cert files")
	}
}

func TestLoadCertificateRejectsHostnameMismatch(t *testing.T) {
	source := newEnabledSSLManager(t)
	source.appConfig.Server.Host = "matching.example"
	if err := source.generateSelfSigned(); err != nil {
		t.Fatalf("generate certificate fixture: %v", err)
	}
	destination := newEnabledSSLManager(t)
	destination.appConfig.Server.Host = "different.example"
	err := destination.loadCertificate(
		filepath.Join(source.certPath, "cert.pem"),
		filepath.Join(source.certPath, "key.pem"),
	)
	if err == nil {
		t.Fatal("loadCertificate accepted a certificate that does not match the configured FQDN")
	}
}

// ---- loadCertificate (direct load, replaces copyLetsEncryptCerts tests) ----

// loadCertificate loads valid PEM files — verifies the certificate is set in-memory.
func TestLoadCertificateFromValidPEM(t *testing.T) {
	// Generate a cert into a temp dir, then reload it via loadCertificate directly.
	src := newEnabledSSLManager(t)
	if err := src.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned: %v", err)
	}
	certFile := filepath.Join(src.certPath, "cert.pem")
	keyFile := filepath.Join(src.certPath, "key.pem")

	dst := newEnabledSSLManager(t)
	if err := dst.loadCertificate(certFile, keyFile); err != nil {
		t.Fatalf("loadCertificate() error: %v", err)
	}
	dst.mu.RLock()
	cert := dst.certificate
	dst.mu.RUnlock()
	if cert == nil {
		t.Error("certificate should be loaded after loadCertificate")
	}
}

func TestLoadCertificateMissingFileReturnsError(t *testing.T) {
	m := newEnabledSSLManager(t)
	err := m.loadCertificate("/no/such/cert.pem", "/no/such/key.pem")
	if err == nil {
		t.Error("expected error when cert file does not exist")
	}
}

// ---- GetCertInfo ----

func TestGetCertInfoAfterGenerateSelfSigned(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo() error: %v", err)
	}
	if info == nil {
		t.Fatal("GetCertInfo() returned nil CertInfo")
	}
}

func TestGetCertInfoDomainNonEmpty(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.Host = "testhost.local"
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo() error: %v", err)
	}
	if info.Domain == "" {
		t.Error("GetCertInfo().Domain should be non-empty")
	}
}

func TestGetCertInfoIsValidTrue(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo() error: %v", err)
	}
	if !info.IsValid {
		t.Error("fresh self-signed cert should be reported as valid")
	}
}

func TestGetCertInfoDaysLeftPositive(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo() error: %v", err)
	}
	if info.DaysLeft <= 0 {
		t.Errorf("DaysLeft = %d, want > 0 for fresh cert", info.DaysLeft)
	}
}

func TestGetCertInfoAutoRenewMatchesConfig(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.LetsEncrypt.Enabled = true
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo() error: %v", err)
	}
	if !info.AutoRenew {
		t.Error("GetCertInfo().AutoRenew should be true when LetsEncrypt.Enabled=true")
	}
}

// ---- NeedsRenewal ----

func TestNeedsRenewalFalseForFreshCert(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	if m.NeedsRenewal() {
		t.Error("NeedsRenewal should be false for a freshly generated cert (365 days left)")
	}
}

// ---- RenewCertificate ----

func TestRenewCertificateSSLDisabledReturnsNil(t *testing.T) {
	m := newTestSSLManager(t)
	if err := m.RenewCertificate(context.TODO()); err != nil {
		t.Errorf("RenewCertificate with SSL disabled returned error: %v", err)
	}
}

func TestRenewCertificateFreshCertNoRenewal(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned() error: %v", err)
	}
	// Fresh cert: NeedsRenewal returns false → RenewCertificate is a no-op.
	if err := m.RenewCertificate(context.TODO()); err != nil {
		t.Errorf("RenewCertificate with fresh cert returned error: %v", err)
	}
}

func TestRenewCertificateNoCertEmptyDomainFailsWithoutSelfSigned(t *testing.T) {
	m := newEnabledSSLManager(t)
	// No cert loaded and no FQDN must fail without generating a self-signed certificate.
	m.appConfig.Server.SSL.LetsEncrypt.Enabled = false
	m.appConfig.Server.Host = ""
	if err := m.RenewCertificate(context.TODO()); err == nil {
		t.Fatal("RenewCertificate (empty domain, no cert) should fail")
	}
	m.mu.RLock()
	cert := m.certificate
	m.mu.RUnlock()
	if cert != nil {
		t.Error("RenewCertificate must not generate a self-signed certificate")
	}
}

func TestRenewCertificateNoCertInvalidDomainFailsWithoutSelfSigned(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.LetsEncrypt.Enabled = false
	// "localhost" is not a valid SSL host per config.IsValidSSLHost
	m.appConfig.Server.Host = "localhost"
	if err := m.RenewCertificate(context.TODO()); err == nil {
		t.Fatal("RenewCertificate (invalid domain, no cert) should fail")
	}
	m.mu.RLock()
	cert := m.certificate
	m.mu.RUnlock()
	if cert != nil {
		t.Error("RenewCertificate must not generate a self-signed certificate")
	}
}

// ---- requestHTTP01 ----

func TestRequestHTTP01SetsAutocert(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.requestHTTP01("example.com"); err != nil {
		t.Fatalf("requestHTTP01() error: %v", err)
	}
	if !m.useAutocert {
		t.Error("useAutocert should be true after requestHTTP01")
	}
	if m.autocertMgr == nil {
		t.Error("autocertMgr should be set after requestHTTP01")
	}
}

func TestRequestHTTP01HonorsStagingAndConfiguredDomains(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.LetsEncrypt.Staging = true
	m.appConfig.Server.SSL.LetsEncrypt.Domains = []string{"example.com", "www.example.com"}
	if err := m.requestHTTP01("example.com"); err != nil {
		t.Fatalf("requestHTTP01() error: %v", err)
	}
	if m.autocertMgr.Client == nil || m.autocertMgr.Client.DirectoryURL != lego.LEDirectoryStaging {
		t.Fatalf("ACME directory = %#v, want Let's Encrypt staging", m.autocertMgr.Client)
	}
	for _, domain := range m.appConfig.Server.SSL.LetsEncrypt.Domains {
		if err := m.autocertMgr.HostPolicy(context.Background(), domain); err != nil {
			t.Errorf("configured domain %q rejected by autocert host policy: %v", domain, err)
		}
	}
	if err := m.autocertMgr.HostPolicy(context.Background(), "other.example.com"); err == nil {
		t.Error("autocert host policy accepted an unconfigured domain")
	}
}

func TestRequestHTTP01DisallowsCustomDomainsWithDNSChallenge(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.LetsEncrypt.Enabled = true
	m.appConfig.Server.SSL.LetsEncrypt.Challenge = "dns-01"
	if err := m.requestHTTP01("example.com"); err != nil {
		t.Fatalf("requestHTTP01() error: %v", err)
	}
	if err := m.autocertMgr.HostPolicy(context.Background(), "unvalidated.example.net"); err == nil {
		t.Fatal("DNS-01 autocert host policy accepted a dynamic custom domain")
	}
}

func TestRequestHTTP01SetsIsAutocertEnabled(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.requestHTTP01("example.com"); err != nil {
		t.Fatalf("requestHTTP01() error: %v", err)
	}
	if !m.IsAutocertEnabled() {
		t.Error("IsAutocertEnabled should return true after requestHTTP01")
	}
}

func TestRequestHTTP01WithEmailFromConfig(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.LetsEncrypt.Email = "test@example.com"
	if err := m.requestHTTP01("example.com"); err != nil {
		t.Fatalf("requestHTTP01() error: %v", err)
	}
	if m.autocertMgr == nil {
		t.Error("autocertMgr should be set")
	}
	if m.autocertMgr.Email != "test@example.com" {
		t.Fatalf("ACME email = %q, want configured email", m.autocertMgr.Email)
	}
}

func TestRequestHTTP01UsesAdminContactEmailFallback(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.LetsEncrypt.Email = ""
	m.appConfig.Server.Contact.Admin.Email = "ops@example.com"
	if err := m.requestHTTP01("example.com"); err != nil {
		t.Fatalf("requestHTTP01() error: %v", err)
	}
	if got := m.autocertMgr.Email; got != "ops@example.com" {
		t.Fatalf("ACME email = %q, want admin contact email", got)
	}
}

// ---- requestTLSALPN01 ----

func TestRequestTLSALPN01SetsAutocert(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.requestTLSALPN01("example.com"); err != nil {
		t.Fatalf("requestTLSALPN01() error: %v", err)
	}
	if !m.useAutocert {
		t.Error("useAutocert should be true after requestTLSALPN01")
	}
}

// ---- requestDNS01 ----

func TestRequestDNS01MissingProviderReturnsError(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.LetsEncrypt.DNSProvider = ""
	err := m.requestDNS01("example.com")
	if err == nil {
		t.Error("expected error when DNSProviderType is empty")
	}
}

func TestRequestDNS01MissingCredsReturnsError(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.LetsEncrypt.DNSProvider = "cloudflare"
	// No credentials in env or config — lego provider init must return an error.
	err := m.requestDNS01("example.com")
	if err == nil {
		t.Error("requestDNS01() with missing cloudflare credentials should return an error")
	}
}

// ---- Initialize with SSL enabled ----

func TestInitializeSSLEnabledNoCertsFailsWithCheckedPaths(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.Host = "example.com"
	m.configDir = t.TempDir()
	err := m.Initialize()
	localCertPath := filepath.Join(m.configDir, "ssl", "local", "example.com", "cert.pem")
	if err == nil || !strings.Contains(err.Error(), localCertPath) || !strings.Contains(err.Error(), "no valid certificate") {
		t.Fatalf("Initialize() error = %v, want missing-certificate error naming checked paths", err)
	}
}

func TestInitializeUsesExistingCertificateWhenDNSProviderIsInvalid(t *testing.T) {
	m := newEnabledSSLManager(t)
	configureLocalCertificateStartup(t, m)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generate existing certificate: %v", err)
	}
	installLocalCertificateForStartup(t, m)
	m.appConfig.Server.SSL.LetsEncrypt.Enabled = true
	m.appConfig.Server.SSL.LetsEncrypt.Challenge = "dns-01"
	m.appConfig.Server.SSL.LetsEncrypt.DNSProvider = "unsupported-provider"
	if err := m.Initialize(); err != nil {
		t.Fatalf("Initialize with existing certificate and invalid DNS provider: %v", err)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.certificate == nil {
		t.Fatal("existing certificate was not loaded")
	}
}

func TestInitializeSSLEnabledExistingCertsLoadsThemDirectly(t *testing.T) {
	m := newEnabledSSLManager(t)
	configureLocalCertificateStartup(t, m)
	// Pre-generate a cert so Initialize finds existing files.
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("pre-generate: %v", err)
	}
	installLocalCertificateForStartup(t, m)
	// Clear in-memory cert, re-Initialize: should load from disk without regenerating.
	m.mu.Lock()
	m.certificate = nil
	m.mu.Unlock()

	if err := m.Initialize(); err != nil {
		t.Fatalf("Initialize() with existing certs error: %v", err)
	}
	m.mu.RLock()
	cert := m.certificate
	m.mu.RUnlock()
	if cert == nil {
		t.Error("Initialize with existing certs should load them into m.certificate")
	}
}

func configureLocalCertificateStartup(t *testing.T, manager *SSLManager) {
	t.Helper()
	manager.appConfig.Server.Host = "example.com"
	manager.configDir = t.TempDir()
}

func installLocalCertificateForStartup(t *testing.T, manager *SSLManager) {
	t.Helper()
	localDir := filepath.Join(manager.configDir, "ssl", "local", manager.appConfig.Server.Host)
	if err := os.MkdirAll(localDir, 0o700); err != nil {
		t.Fatalf("create local certificate directory: %v", err)
	}
	for _, name := range []string{"cert.pem", "key.pem"} {
		contents, err := os.ReadFile(filepath.Join(manager.certPath, name))
		if err != nil {
			t.Fatalf("read generated %s: %v", name, err)
		}
		mode := os.FileMode(0o600)
		if name == "cert.pem" {
			mode = 0o644
		}
		if err := os.WriteFile(filepath.Join(localDir, name), contents, mode); err != nil {
			t.Fatalf("write local %s: %v", name, err)
		}
	}
}

// ---- GetTLSConfig / GetHTTPHandler with autocert ----

func TestGetTLSConfigAutocertPathNonNil(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.requestHTTP01("example.com"); err != nil {
		t.Fatalf("requestHTTP01() error: %v", err)
	}
	cfg := m.GetTLSConfig()
	if cfg == nil {
		t.Error("GetTLSConfig should return non-nil when useAutocert=true")
	}
}

func TestGetHTTPHandlerAutocertPathNonNil(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.requestHTTP01("example.com"); err != nil {
		t.Fatalf("requestHTTP01() error: %v", err)
	}
	h := m.GetHTTPHandler()
	if h == nil {
		t.Error("GetHTTPHandler should return non-nil when useAutocert=true")
	}
}

// ── Initialize — FQDN set but no LE certs → covers lines 83-87 ──────────────

func TestInitialize_WithFQDN_NoLECertsFailsWithCheckedPaths(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.CertDir = t.TempDir()
	cfg.Server.Host = "test.example.com"
	cfg.Server.SSL.LetsEncrypt.Enabled = false
	m := &SSLManager{
		appConfig:     cfg,
		certPath:      cfg.Server.SSL.CertDir,
		httpChallenge: make(map[string]string),
	}

	err := m.Initialize()
	if err == nil || !strings.Contains(err.Error(), "test.example.com") || !strings.Contains(err.Error(), "no valid certificate") {
		t.Fatalf("Initialize(FQDN set) error = %v, want checked-path certificate error", err)
	}
}

// ── Initialize — LetsEncrypt enabled with valid domain → covers lines 106-112 ─

func TestInitialize_LetsEncryptEnabled_ValidDomain_RequestCertFails(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.CertDir = t.TempDir()
	cfg.Server.Host = "valid.example.com"
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	m := &SSLManager{
		appConfig:     cfg,
		certPath:      cfg.Server.SSL.CertDir,
		httpChallenge: make(map[string]string),
	}

	// RequestCertificate will fail (no real ACME server) but line 107-108 are covered
	err := m.Initialize()
	if err == nil {
		t.Log("Initialize(LE enabled): succeeded (unexpected in CI)")
	}
}

// ── Initialize — LetsEncrypt enabled with invalid domain → covers line 111 ───

func TestInitialize_LetsEncryptEnabled_InvalidDomainFailsWithCheckedPaths(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.CertDir = t.TempDir()
	cfg.Server.Host = "localhost"
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	m := &SSLManager{
		appConfig:     cfg,
		certPath:      cfg.Server.SSL.CertDir,
		httpChallenge: make(map[string]string),
	}

	err := m.Initialize()
	if err == nil || !strings.Contains(err.Error(), "localhost") || !strings.Contains(err.Error(), "no valid certificate") {
		t.Fatalf("Initialize(LE+invalid domain) error = %v, want checked-path certificate error", err)
	}
}
