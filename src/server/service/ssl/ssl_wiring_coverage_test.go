// SPDX-License-Identifier: MIT
// AI.md PART 15: Additional coverage for SSL manager construction and the
// certificate-source branches exercised by the TLS serving wiring.
package ssl

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

// writeCertPair generates a throwaway self-signed cert+key PEM pair into dir
// under the given filenames, creating dir if needed.
func writeCertPair(t *testing.T, dir, certName, keyName, cn string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", dir, err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(365 * 24 * time.Hour),
		DNSNames:     []string{cn},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(filepath.Join(dir, certName), certPEM, 0o644); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(filepath.Join(dir, keyName), keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
}

// newFQDNManager builds an enabled manager with a fixed FQDN and temp cert/config
// dirs so the app-managed and user-managed certificate priority branches in
// Initialize are exercisable without touching /etc/letsencrypt.
func newFQDNManager(t *testing.T, fqdn string) *SSLManager {
	t.Helper()
	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.Host = fqdn
	cfg.Server.SSL.LetsEncrypt.Enabled = false
	return &SSLManager{
		appConfig:     cfg,
		certPath:      t.TempDir(),
		configDir:     t.TempDir(),
		httpChallenge: make(map[string]string),
	}
}

// ---- NewSSLManager ----

func TestNewSSLManager_DefaultCertPathUnderConfigDir(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.CertDir = ""
	dir := t.TempDir()
	m := NewSSLManager(cfg, dir)
	if m == nil {
		t.Fatal("NewSSLManager returned nil")
	}
	want := filepath.Join(dir, "ssl")
	if m.certPath != want {
		t.Fatalf("certPath = %q, want %q", m.certPath, want)
	}
}

func TestNewSSLManager_ExplicitCertPathHonored(t *testing.T) {
	cfg := config.DefaultAppConfig()
	custom := t.TempDir()
	cfg.Server.SSL.CertDir = custom
	m := NewSSLManager(cfg, t.TempDir())
	if m.certPath != custom {
		t.Fatalf("certPath = %q, want explicit %q", m.certPath, custom)
	}
}

func TestInitialize_ManualCertificateOverridesAutoDetectedCertificate(t *testing.T) {
	const hostname = "manual.example.test"
	manager := newFQDNManager(t, hostname)
	manualDir := t.TempDir()
	writeCertPair(t, manualDir, "cert.pem", "key.pem", hostname)
	certificatePath := filepath.Join(manualDir, "bundle.pem")
	certificate, err := os.ReadFile(filepath.Join(manualDir, "cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(manualDir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certificatePath, bytes.Join([][]byte{certificate, key}, []byte("\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	manager.appConfig.Server.SSL.Cert = certificatePath

	autoDir := filepath.Join(manager.configDir, "ssl", "local", hostname)
	writeCertPair(t, autoDir, "cert.pem", "key.pem", hostname)
	autoCert, err := tls.LoadX509KeyPair(filepath.Join(autoDir, "cert.pem"), filepath.Join(autoDir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	manualCert, err := tls.LoadX509KeyPair(certificatePath, certificatePath)
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.Initialize(); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	manager.mu.RLock()
	loaded := manager.certificate
	userManaged := manager.userCert
	manager.mu.RUnlock()
	if loaded == nil || !bytes.Equal(loaded.Certificate[0], manualCert.Certificate[0]) {
		t.Fatal("manual certificate was not selected ahead of automatic detection")
	}
	if bytes.Equal(loaded.Certificate[0], autoCert.Certificate[0]) {
		t.Fatal("automatic certificate was selected instead of the manual certificate")
	}
	if !userManaged {
		t.Fatal("manual certificate was not marked user-managed")
	}
}

func TestInitialize_InvalidManualCertificateFallsBackToAutoDetection(t *testing.T) {
	const hostname = "manual-fallback.example.test"
	manager := newFQDNManager(t, hostname)
	manager.appConfig.Server.SSL.Cert = filepath.Join(t.TempDir(), "missing-cert.pem")

	autoDir := filepath.Join(manager.configDir, "ssl", "local", hostname)
	writeCertPair(t, autoDir, "cert.pem", "key.pem", hostname)
	autoCert, err := tls.LoadX509KeyPair(filepath.Join(autoDir, "cert.pem"), filepath.Join(autoDir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.Initialize(); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	manager.mu.RLock()
	loaded := manager.certificate
	userManaged := manager.userCert
	manager.mu.RUnlock()
	if loaded == nil || !bytes.Equal(loaded.Certificate[0], autoCert.Certificate[0]) {
		t.Fatal("automatic certificate was not selected after the manual certificate failed to load")
	}
	if !userManaged {
		t.Fatal("automatically detected local certificate was not marked user-managed")
	}
}

func TestInitializeACMECacheRestoresSecondaryConfiguredDomain(t *testing.T) {
	const primary = "primary.example.com"
	const secondary = "secondary.example.com"
	configDir := t.TempDir()
	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Enabled = true
	cfg.Server.SSL.LetsEncrypt.Challenge = "http-01"
	cfg.Server.SSL.LetsEncrypt.Email = "ops@example.com"
	cfg.Server.SSL.LetsEncrypt.Domains = []string{primary, secondary}
	cfg.Server.Host = primary
	cfg.Server.Port = "443"

	certDir := t.TempDir()
	writeCertPair(t, certDir, "cert.pem", "key.pem", secondary)
	privateKey, err := os.ReadFile(filepath.Join(certDir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := os.ReadFile(filepath.Join(certDir, "cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	cache := newManagedACMECache(configDir, primary, secondary)
	if err := cache.Put(context.Background(), secondary, append(privateKey, certificate...)); err != nil {
		t.Fatalf("cache secondary certificate: %v", err)
	}

	manager := NewSSLManager(cfg, configDir)
	if err := manager.Initialize(); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	if err := manager.autocertMgr.HostPolicy(context.Background(), secondary); err != nil {
		t.Fatalf("secondary domain rejected by host policy: %v", err)
	}
	if !manager.useAutocert || manager.autocertMgr == nil {
		t.Fatal("restart did not restore the autocert manager for configured domains")
	}
	_, err = manager.autocertMgr.Cache.Get(context.Background(), secondary)
	if err != nil {
		t.Fatalf("secondary certificate is not available from the restarted manager cache: %v", err)
	}
}

func TestInitializeLoadsManagedCertificateFromConfiguredAlternateDomain(t *testing.T) {
	const hostname = "primary.example.com"
	const configured = "certificate.example.com"
	manager := newFQDNManager(t, hostname)
	manager.appConfig.Server.SSL.LetsEncrypt.Enabled = true
	manager.appConfig.Server.SSL.LetsEncrypt.Challenge = "dns-01"
	manager.appConfig.Server.SSL.LetsEncrypt.Domains = []string{configured, hostname}
	managedDir := filepath.Join(manager.configDir, "ssl", "letsencrypt", configured)
	writeCertPair(t, managedDir, "fullchain.pem", "privkey.pem", hostname)

	if err := manager.Initialize(); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	manager.mu.RLock()
	loaded := manager.certificate
	manager.mu.RUnlock()
	if loaded == nil {
		t.Fatal("managed certificate was not loaded from the configured alternate domain")
	}
	if manager.useAutocert {
		t.Fatal("DNS-01 startup configured an autocert manager instead of loading the saved certificate")
	}
}

// ---- Initialize: legacy flat cert fallback ----

func TestInitialize_LoadsLegacyFlatCert(t *testing.T) {
	// Generate a self-signed cert into a dir, then a fresh manager pointed at that
	// same dir must load it via the legacy flat-path fallback in Initialize.
	src := newEnabledSSLManager(t)
	if err := src.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(src.certPath, "cert.pem")); err != nil {
		t.Fatalf("expected cert.pem in %s: %v", src.certPath, err)
	}

	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.Enabled = true
	cfg.Server.SSL.CertDir = src.certPath
	cfg.Server.Host = ""
	cfg.Server.SSL.LetsEncrypt.Enabled = false
	m := &SSLManager{
		appConfig:     cfg,
		certPath:      src.certPath,
		configDir:     t.TempDir(),
		httpChallenge: make(map[string]string),
	}
	if err := m.Initialize(); err != nil {
		t.Fatalf("Initialize with legacy cert error: %v", err)
	}
	m.mu.RLock()
	loaded := m.certificate
	m.mu.RUnlock()
	if loaded == nil {
		t.Error("Initialize should have loaded the legacy flat certificate")
	}
}

func TestInitialize_DisabledReturnsNilImmediately(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.SSL.Enabled = false
	m := NewSSLManager(cfg, t.TempDir())
	if err := m.Initialize(); err != nil {
		t.Fatalf("Initialize with SSL disabled should be a no-op, got: %v", err)
	}
}

func TestInitialize_Port443WithoutSSLFlagLoadsCertificate(t *testing.T) {
	const hostname = "https-only.example.test"
	manager := newFQDNManager(t, hostname)
	manager.appConfig.Server.Port = "443"
	manager.appConfig.Server.SSL.Enabled = false
	localDir := filepath.Join(manager.configDir, "ssl", "local", hostname)
	writeCertPair(t, localDir, "cert.pem", "key.pem", hostname)

	if err := manager.Initialize(); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	manager.mu.RLock()
	loaded := manager.certificate
	manager.mu.RUnlock()
	if loaded == nil {
		t.Fatal("HTTPS-only port did not load the configured local certificate")
	}
}

func TestInitialize_Port443WithoutCertificateFails(t *testing.T) {
	manager := newFQDNManager(t, "https-only.example.test")
	manager.appConfig.Server.Port = "443"
	manager.appConfig.Server.SSL.Enabled = false

	if err := manager.Initialize(); err == nil {
		t.Fatal("Initialize() succeeded without a certificate for an HTTPS-only listener")
	}
}

// ---- NeedsRenewal: system/user cert branches ----

func TestNeedsRenewal_SystemCertNeverRenews(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.systemCert = true
	if m.NeedsRenewal() {
		t.Error("system-managed certs must never be flagged for renewal")
	}
}

func TestNeedsRenewal_UserCertNeverRenews(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.userCert = true
	if m.NeedsRenewal() {
		t.Error("user-managed certs must never be flagged for renewal")
	}
}

// ---- GetCertificate: returns loaded cert ----

func TestGetCertificate_ReturnsLoadedCert(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned: %v", err)
	}
	cert, err := m.GetCertificate(nil)
	if err != nil {
		t.Fatalf("GetCertificate error: %v", err)
	}
	if cert == nil {
		t.Error("GetCertificate returned nil for a loaded certificate")
	}
}

// ---- Initialize: app-managed and user-managed priority branches ----

func TestInitialize_LoadsAppManagedLetsEncryptCert(t *testing.T) {
	// Priority 3: {config_dir}/ssl/letsencrypt/{fqdn}/ fullchain.pem + privkey.pem.
	// Loaded cert must NOT be flagged system or user managed (it auto-renews).
	if certExists("/etc/letsencrypt/live/domain", "fullchain.pem", "privkey.pem") {
		t.Skip("higher-priority host certificate takes precedence")
	}
	fqdn := "app.example.test"
	m := newFQDNManager(t, fqdn)
	dir := filepath.Join(m.configDir, "ssl", "letsencrypt", fqdn)
	writeCertPair(t, dir, "fullchain.pem", "privkey.pem", fqdn)

	if err := m.Initialize(); err != nil {
		t.Fatalf("Initialize error: %v", err)
	}
	m.mu.RLock()
	loaded := m.certificate
	m.mu.RUnlock()
	if loaded == nil {
		t.Fatal("Initialize should have loaded the app-managed Let's Encrypt cert")
	}
	if m.systemCert {
		t.Error("app-managed cert must not be flagged systemCert")
	}
	if m.userCert {
		t.Error("app-managed cert must not be flagged userCert")
	}
}

func TestInitializePrefersAppManagedCertificateOverLocalCertificate(t *testing.T) {
	const fqdn = "priority.example.test"
	if certExists("/etc/letsencrypt/live/domain", "fullchain.pem", "privkey.pem") || certExists(filepath.Join("/etc/letsencrypt/live", fqdn), "fullchain.pem", "privkey.pem") {
		t.Skip("higher-priority system certificate takes precedence")
	}
	manager := newFQDNManager(t, fqdn)
	managedDir := filepath.Join(manager.configDir, "ssl", "letsencrypt", fqdn)
	localDir := filepath.Join(manager.configDir, "ssl", "local", fqdn)
	writeCertPair(t, managedDir, "fullchain.pem", "privkey.pem", fqdn)
	writeCertPair(t, localDir, "cert.pem", "key.pem", fqdn)
	managed, err := tls.LoadX509KeyPair(filepath.Join(managedDir, "fullchain.pem"), filepath.Join(managedDir, "privkey.pem"))
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.Initialize(); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	manager.mu.RLock()
	loaded := manager.certificate
	manager.mu.RUnlock()
	if loaded == nil || !bytes.Equal(loaded.Certificate[0], managed.Certificate[0]) {
		t.Fatal("user-managed local certificate took precedence over the app-managed certificate")
	}
	if manager.userCert {
		t.Fatal("app-managed certificate was marked as user-managed")
	}
}

func TestInitialize_LoadsUserManagedLocalCert(t *testing.T) {
	// Priority 4: {config_dir}/ssl/local/{fqdn}/ cert.pem + key.pem sets userCert=true.
	if certExists("/etc/letsencrypt/live/domain", "fullchain.pem", "privkey.pem") {
		t.Skip("higher-priority host certificate takes precedence")
	}
	fqdn := "user.example.test"
	m := newFQDNManager(t, fqdn)
	dir := filepath.Join(m.configDir, "ssl", "local", fqdn)
	writeCertPair(t, dir, "cert.pem", "key.pem", fqdn)

	if err := m.Initialize(); err != nil {
		t.Fatalf("Initialize error: %v", err)
	}
	m.mu.RLock()
	loaded := m.certificate
	m.mu.RUnlock()
	if loaded == nil {
		t.Fatal("Initialize should have loaded the user-managed local cert")
	}
	if !m.userCert {
		t.Error("user-managed local cert must set userCert=true")
	}
	if m.NeedsRenewal() {
		t.Error("user-managed cert must never be flagged for renewal")
	}
}

// ---- GetCertInfo ----

func TestGetCertInfo_HappyPath(t *testing.T) {
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned: %v", err)
	}
	info, err := m.GetCertInfo()
	if err != nil {
		t.Fatalf("GetCertInfo error: %v", err)
	}
	if info.Domain == "" {
		t.Error("GetCertInfo returned empty domain")
	}
	if info.DaysLeft <= 0 {
		t.Errorf("GetCertInfo DaysLeft = %d, want > 0 for a fresh cert", info.DaysLeft)
	}
	if !info.IsValid {
		t.Error("a freshly generated cert should report IsValid=true")
	}
}

func TestGetCertInfo_NoCertLoaded(t *testing.T) {
	m := newEnabledSSLManager(t)
	if _, err := m.GetCertInfo(); err == nil {
		t.Error("GetCertInfo should error when no certificate is loaded")
	}
}

// ---- RenewCertificate ----

func TestRenewCertificate_DisabledIsNoOp(t *testing.T) {
	m := newEnabledSSLManager(t)
	m.appConfig.Server.SSL.Enabled = false
	if err := m.RenewCertificate(context.Background()); err != nil {
		t.Fatalf("RenewCertificate with SSL disabled should be a no-op, got: %v", err)
	}
}

func TestRenewCertificate_FreshCertNoOp(t *testing.T) {
	// A freshly generated self-signed cert has ~365 days left, so NeedsRenewal
	// is false and RenewCertificate returns nil without regenerating.
	m := newEnabledSSLManager(t)
	if err := m.generateSelfSigned(); err != nil {
		t.Fatalf("generateSelfSigned: %v", err)
	}
	if err := m.RenewCertificate(context.Background()); err != nil {
		t.Fatalf("RenewCertificate on a fresh cert should be a no-op, got: %v", err)
	}
}

func TestRenewCertificateWithoutLetsEncryptFailsWhenNoCert(t *testing.T) {
	// No app-managed certificate can be renewed when Let's Encrypt is disabled.
	m := newEnabledSSLManager(t)
	m.appConfig.Server.Host = ""
	m.appConfig.Server.SSL.LetsEncrypt.Enabled = false
	if err := m.RenewCertificate(context.Background()); err == nil {
		t.Fatal("RenewCertificate without a host and Let's Encrypt should fail")
	}
	m.mu.RLock()
	loaded := m.certificate
	m.mu.RUnlock()
	if loaded != nil {
		t.Error("RenewCertificate must not generate a self-signed certificate")
	}
}
