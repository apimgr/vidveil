// SPDX-License-Identifier: MIT
// AI.md PART 15: SSL/TLS & Let's Encrypt Support
package ssl

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-acme/lego/v4/lego"
	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

// SSLManager handles SSL/TLS certificates including Let's Encrypt
type SSLManager struct {
	appConfig *config.AppConfig
	db        *database.AppDatabase
	// certPath is retained for internal certificate fixture and compatibility helpers.
	certPath string
	// configDir is the config root used to build spec-compliant subdirectory paths
	configDir string
	mu        sync.RWMutex
	// certificate currently loaded into TLS config
	certificate *tls.Certificate
	// token -> keyAuth for HTTP-01 challenges
	httpChallenge map[string]string
	// autocertMgr is the ACME autocert manager (HTTP-01/TLS-ALPN-01)
	autocertMgr *autocert.Manager
	// useAutocert selects the autocert code path for GetTLSConfig/GetHTTPHandler
	useAutocert bool
	// systemCert is true when the loaded cert is under /etc/letsencrypt — never auto-renewed
	systemCert bool
	// userCert is true when the loaded cert is under {config_dir}/ssl/local — never auto-renewed
	userCert bool
}

// SetDatabase enables persistence of DNS provider validation state.
func (m *SSLManager) SetDatabase(db *database.AppDatabase) { m.db = db }

func (m *SSLManager) dnsConfigFingerprint() (string, error) {
	le := m.appConfig.Server.SSL.LetsEncrypt
	payload, err := json.Marshal(struct {
		Provider    string            `json:"provider"`
		Credentials map[string]string `json:"credentials"`
	}{le.DNSProvider, le.DNSCredentials})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}

func syncDNSConfigStateTx(ctx context.Context, tx *sql.Tx, fingerprint string) error {
	var old string
	err := tx.QueryRowContext(ctx, "SELECT value FROM app_secrets WHERE name = ?", "dns_config_fingerprint").Scan(&old)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if old != "" && old != fingerprint {
		if _, err := tx.ExecContext(ctx, "DELETE FROM app_secrets WHERE name = ?", "dns_validated_at"); err != nil {
			return err
		}
	}
	return writeDNSSecretRow(ctx, tx, "dns_config_fingerprint", fingerprint)
}

func writeDNSSecretRow(ctx context.Context, tx *sql.Tx, name, value string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_secrets WHERE name = ?`, name).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		_, err := tx.ExecContext(ctx, `UPDATE app_secrets SET value = ?, updated_at = ? WHERE name = ?`, value, now, name)
		return err
	}
	legacyKey, err := dbstore.ApplicationSecretsUseLegacyKey(ctx, tx)
	if err != nil {
		return fmt.Errorf("inspect application-secret columns: %w", err)
	}
	return dbstore.InsertApplicationSecretRow(ctx, tx, legacyKey, name, value, now, false)
}

func (m *SSLManager) syncDNSConfigState() error {
	if m.db == nil {
		return nil
	}
	fingerprint, err := m.dnsConfigFingerprint()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return m.db.Write(ctx, func(tx *sql.Tx) error {
		return syncDNSConfigStateTx(ctx, tx, fingerprint)
	})
}

func (m *SSLManager) recordDNSValidation() error {
	if m.db == nil {
		return nil
	}
	fingerprint, err := m.dnsConfigFingerprint()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return m.db.Write(ctx, func(tx *sql.Tx) error {
		if err := syncDNSConfigStateTx(ctx, tx, fingerprint); err != nil {
			return err
		}
		return writeDNSSecretRow(ctx, tx, "dns_validated_at", time.Now().UTC().Format(time.RFC3339))
	})
}

// CertInfo contains certificate information
type CertInfo struct {
	Domain      string    `json:"domain"`
	Issuer      string    `json:"issuer"`
	NotBefore   time.Time `json:"not_before"`
	NotAfter    time.Time `json:"not_after"`
	DaysLeft    int       `json:"days_left"`
	IsValid     bool      `json:"is_valid"`
	AutoRenew   bool      `json:"auto_renew"`
	ChallenType string    `json:"challenge_type"`
}

// NewSSLManager creates a new SSL manager.
// configDir is the OS-appropriate config root (e.g. /etc/apimgr/vidveil on Linux).
// Pass "" to auto-detect via GetAppPaths.
func NewSSLManager(appConfig *config.AppConfig, configDir string) *SSLManager {
	if configDir == "" {
		paths := config.GetAppPaths("", "")
		configDir = paths.Config
	}

	certPath := appConfig.Server.SSL.CertDir
	if certPath == "" {
		// Per AI.md PART 15: cert base dir is {config_dir}/ssl/
		certPath = filepath.Join(configDir, "ssl")
	}

	return &SSLManager{
		appConfig:     appConfig,
		certPath:      certPath,
		configDir:     configDir,
		httpChallenge: make(map[string]string),
	}
}

// Initialize sets up SSL if enabled.
// Certificate lookup follows AI.md PART 15 priority order:
//  1. /etc/letsencrypt/live/domain/    (literal "domain" dir — system certbot setup)
//  2. /etc/letsencrypt/live/{fqdn}/    (FQDN-named system certbot dir)
//  3. {config_dir}/ssl/letsencrypt/{fqdn}/  (app-managed, auto-renews at 30 days)
//  4. {config_dir}/ssl/local/{fqdn}/   (user-managed, no auto-renewal)
func (m *SSLManager) Initialize() error {
	if !config.HasHTTPSListener(m.appConfig) {
		return nil
	}
	if m.appConfig.Server.SSL.LetsEncrypt.Enabled {
		if err := m.syncDNSConfigState(); err != nil {
			return fmt.Errorf("sync DNS provider state: %w", err)
		}
	}
	if m.appConfig.Server.SSL.LetsEncrypt.Enabled && strings.EqualFold(m.appConfig.Server.SSL.LetsEncrypt.Challenge, "dns-01") {
		// Validation logs the failure; existing certificates can still be loaded.
		_ = m.ValidateDNSProvider()
	}
	if m.loadManualCertificate() {
		return nil
	}
	fqdn := m.appConfig.Server.Host
	if m.loadSystemCertificate(fqdn) || m.loadManagedCertificate(fqdn) || m.loadLocalCertificate(fqdn) {
		return nil
	}
	if m.appConfig.Server.SSL.LetsEncrypt.Enabled && fqdn != "" && !strings.EqualFold(m.appConfig.Server.SSL.LetsEncrypt.Challenge, "dns-01") {
		domains := m.certificateDomains(fqdn)
		if len(domains) > 0 {
			return m.RequestCertificate(domains[0])
		}
	}
	if m.appConfig.Server.SSL.LetsEncrypt.Enabled && fqdn != "" {
		domains := m.certificateDomains(fqdn)
		if len(domains) > 0 {
			return m.RequestCertificate(domains[0])
		}
	}
	return m.noCertificateError(fqdn)
}

func (m *SSLManager) loadManualCertificate() bool {
	manualCert := strings.TrimSpace(m.appConfig.Server.SSL.Cert)
	manualKey := strings.TrimSpace(m.appConfig.Server.SSL.Key)
	if manualCert == "" && manualKey != "" {
		log.Printf("WARN: ssl.key is ignored because ssl.cert is empty")
	}
	if manualCert == "" {
		return false
	}
	keyPath := manualKey
	if keyPath == "" {
		keyPath = manualCert
	}
	if err := m.loadCertificate(manualCert, keyPath); err == nil {
		m.userCert = true
		return true
	}
	log.Printf("WARN: configured manual TLS certificate pair could not be loaded; automatic certificate discovery will be used")
	return false
}

func (m *SSLManager) loadSystemCertificate(fqdn string) bool {
	if fqdn == "" {
		return false
	}
	paths := []string{"/etc/letsencrypt/live/domain", filepath.Join("/etc/letsencrypt/live", fqdn)}
	for _, dir := range paths {
		if !certExists(dir, "fullchain.pem", "privkey.pem") {
			continue
		}
		if err := m.loadCertificate(filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")); err != nil {
			continue
		}
		m.systemCert = true
		return true
	}
	return false
}

func (m *SSLManager) loadManagedCertificate(fqdn string) bool {
	if fqdn == "" {
		return false
	}
	domains := append([]string{fqdn}, m.certificateDomains(fqdn)...)
	seen := make(map[string]struct{}, len(domains))
	for _, domain := range domains {
		if _, found := seen[domain]; found {
			continue
		}
		seen[domain] = struct{}{}
		dir := filepath.Join(m.configDir, "ssl", "letsencrypt", domain)
		if m.loadCertificateFromDirectory(dir, "fullchain.pem", "privkey.pem") {
			return true
		}
	}
	return false
}

func (m *SSLManager) loadLocalCertificate(fqdn string) bool {
	if fqdn == "" {
		return false
	}
	dir := filepath.Join(m.configDir, "ssl", "local", fqdn)
	if !m.loadCertificateFromDirectory(dir, "cert.pem", "key.pem") {
		return false
	}
	m.userCert = true
	return true
}

func (m *SSLManager) loadCertificateFromDirectory(dir, certName, keyName string) bool {
	if !certExists(dir, certName, keyName) {
		return false
	}
	if err := m.loadCertificate(filepath.Join(dir, certName), filepath.Join(dir, keyName)); err != nil {
		return false
	}
	return true
}

func (m *SSLManager) noCertificateError(fqdn string) error {
	paths := []string{
		"/etc/letsencrypt/live/domain/fullchain.pem and /etc/letsencrypt/live/domain/privkey.pem",
	}
	if fqdn != "" {
		paths = append(paths,
			filepath.Join("/etc/letsencrypt/live", fqdn, "fullchain.pem")+" and "+filepath.Join("/etc/letsencrypt/live", fqdn, "privkey.pem"),
			filepath.Join(m.configDir, "ssl", "letsencrypt", fqdn, "fullchain.pem")+" and "+filepath.Join(m.configDir, "ssl", "letsencrypt", fqdn, "privkey.pem"),
			filepath.Join(m.configDir, "ssl", "local", fqdn, "cert.pem")+" and "+filepath.Join(m.configDir, "ssl", "local", fqdn, "key.pem"),
		)
	}
	return fmt.Errorf("HTTPS is enabled but no valid certificate was found; checked: %s", strings.Join(paths, "; "))
}

// certExists returns true when both files exist and are readable under dir.
func certExists(dir, certFile, keyFile string) bool {
	if _, err := os.Stat(filepath.Join(dir, certFile)); err != nil {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, keyFile))
	return err == nil
}

// loadCertificate loads an existing certificate
func (m *SSLManager) loadCertificate(certFile, keyFile string) error {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("failed to load certificate: %w", err)
	}
	if _, err := validateCertificate(&cert, m.appConfig.Server.Host); err != nil {
		return err
	}
	m.mu.Lock()
	m.certificate = &cert
	m.mu.Unlock()

	return nil
}

func validateCertificate(cert *tls.Certificate, hostname string) (*x509.Certificate, error) {
	if cert == nil || len(cert.Certificate) == 0 {
		return nil, fmt.Errorf("failed to load certificate: empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("failed to parse certificate: %w", err)
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return nil, fmt.Errorf("certificate is not currently valid")
	}
	if hostname = strings.TrimSpace(hostname); hostname != "" {
		if err := leaf.VerifyHostname(hostname); err != nil && !certificateCommonNameMatches(leaf.Subject.CommonName, hostname) {
			return nil, fmt.Errorf("certificate does not match configured hostname")
		}
	}
	cert.Leaf = leaf
	return leaf, nil
}

func certificateCommonNameMatches(commonName, hostname string) bool {
	commonName = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(commonName)), ".")
	hostname = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(hostname)), ".")
	if commonName == hostname {
		return true
	}
	if !strings.HasPrefix(commonName, "*.") || strings.Count(commonName, ".") != strings.Count(hostname, ".") {
		return false
	}
	return strings.HasSuffix(hostname, commonName[1:])
}

// generateSelfSigned generates a self-signed certificate
func (m *SSLManager) generateSelfSigned() error {
	domain := m.appConfig.Server.Host
	if domain == "" {
		domain, _ = os.Hostname()
	}
	certDER, keyBytes, err := createSelfSignedCertificate(domain)
	if err != nil {
		return err
	}
	certFile, keyFile, err := writeSelfSignedCertificate(m.certPath, certDER, keyBytes)
	if err != nil {
		return err
	}
	return m.loadCertificate(certFile, keyFile)
}

func createSelfSignedCertificate(domain string) ([]byte, []byte, error) {
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to generate private key: %w", err)
	}
	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to generate serial number: %w", err)
	}
	template := x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			Organization: []string{"Vidveil Self-Signed"},
			CommonName:   domain,
		},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{domain, "localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}

	certDER, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create certificate: %w", err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(privateKey)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal private key: %w", err)
	}
	return certDER, keyBytes, nil
}

func writeSelfSignedCertificate(certPath string, certDER, keyBytes []byte) (string, string, error) {
	certFile := filepath.Join(certPath, "cert.pem")
	certOut, err := os.Create(certFile)
	if err != nil {
		return "", "", fmt.Errorf("failed to create cert file: %w", err)
	}
	if err := pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: certDER}); err != nil {
		_ = certOut.Close()
		return "", "", fmt.Errorf("write certificate: %w", err)
	}
	if err := certOut.Close(); err != nil {
		return "", "", fmt.Errorf("close certificate: %w", err)
	}

	keyFile := filepath.Join(certPath, "key.pem")
	keyOut, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return "", "", fmt.Errorf("failed to create key file: %w", err)
	}
	if err := pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}); err != nil {
		_ = keyOut.Close()
		return "", "", fmt.Errorf("write private key: %w", err)
	}
	if err := keyOut.Close(); err != nil {
		return "", "", fmt.Errorf("close private key: %w", err)
	}
	return certFile, keyFile, nil
}

// RequestCertificate requests a certificate from Let's Encrypt
// Supports HTTP-01, TLS-ALPN-01, and DNS-01 challenges per AI.md PART 15
func (m *SSLManager) RequestCertificate(domain string) error {
	cleanedDomain, _ := config.NormalizeDomainEntry(domain)
	if cleanedDomain == "" {
		return fmt.Errorf("no valid certificate domain is configured")
	}
	domains := m.certificateDomains(cleanedDomain)
	if len(domains) == 0 {
		return fmt.Errorf("no valid certificate domain is configured")
	}
	domain = domains[0]

	challenge := strings.ToLower(m.appConfig.Server.SSL.LetsEncrypt.Challenge)
	if challenge == "dns-01" {
		if err := m.syncDNSConfigState(); err != nil {
			return fmt.Errorf("sync DNS provider state: %w", err)
		}
		if err := m.ValidateDNSProvider(); err != nil {
			return fmt.Errorf("DNS-01 provider validation failed: %w", err)
		}
	}

	switch challenge {
	case "http-01":
		return m.requestHTTP01(domain)
	case "tls-alpn-01":
		return m.requestTLSALPN01(domain)
	case "dns-01":
		return m.requestDNS01(domain)
	default:
		// Default to HTTP-01
		return m.requestHTTP01(domain)
	}
}

func (m *SSLManager) certificateDomains(fallback string) []string {
	configured := m.appConfig.Server.SSL.LetsEncrypt.Domains
	if len(configured) == 0 {
		configured = []string{fallback}
	}
	domains := make([]string, 0, len(configured))
	seen := make(map[string]struct{}, len(configured))
	for _, candidate := range configured {
		if !config.IsValidSSLHost(candidate) {
			continue
		}
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[candidate] = struct{}{}
		domains = append(domains, candidate)
	}
	return domains
}

func (m *SSLManager) autocertClient() *acme.Client {
	if m.appConfig.Server.SSL.LetsEncrypt.Staging {
		return &acme.Client{DirectoryURL: lego.LEDirectoryStaging}
	}
	return nil
}

func (m *SSLManager) acmeAccountEmail() string {
	if email := strings.TrimSpace(m.appConfig.Server.SSL.LetsEncrypt.Email); email != "" {
		return email
	}
	return strings.TrimSpace(m.appConfig.Server.Contact.Admin.Email)
}

// requestHTTP01 requests a certificate using HTTP-01 challenge via autocert
func (m *SSLManager) requestHTTP01(domain string) error {
	// HTTP-01 challenge requires port 80 to be accessible
	log.Printf("INFO: requesting Let's Encrypt certificate for %s using HTTP-01 challenge", domain)

	// Create autocert manager for HTTP-01 challenge
	m.autocertMgr = &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      newManagedACMECacheWithCustomDomains(m.configDir, m.customDomainsEnabled(), m.certificateDomains(domain)...),
		HostPolicy: m.autocertHostPolicy(domain),
		Email:      m.acmeAccountEmail(),
		Client:     m.autocertClient(),
	}
	m.useAutocert = true

	log.Printf("INFO: Let's Encrypt HTTP-01 manager configured for %s; certificate issuance begins on the first TLS handshake", domain)

	return nil
}

// requestTLSALPN01 requests a certificate using TLS-ALPN-01 challenge
// This challenge is handled automatically by autocert when using TLS
func (m *SSLManager) requestTLSALPN01(domain string) error {
	log.Printf("INFO: requesting Let's Encrypt certificate for %s using TLS-ALPN-01 challenge", domain)

	// TLS-ALPN-01 is the default challenge type in autocert
	// It works by responding to the challenge on the TLS port directly
	m.autocertMgr = &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      newManagedACMECacheWithCustomDomains(m.configDir, m.customDomainsEnabled(), m.certificateDomains(domain)...),
		HostPolicy: m.autocertHostPolicy(domain),
		Email:      m.acmeAccountEmail(),
		Client:     m.autocertClient(),
	}
	m.useAutocert = true

	log.Printf("INFO: Let's Encrypt TLS-ALPN-01 manager configured for %s; certificate issuance begins on the first TLS handshake", domain)

	return nil
}

func (m *SSLManager) customDomainsEnabled() bool {
	return m.appConfig != nil && m.appConfig.Web.CustomDomains.Enabled
}

func (m *SSLManager) autocertHostPolicy(fallback string) autocert.HostPolicy {
	configured := make(map[string]struct{})
	for _, domain := range m.certificateDomains(fallback) {
		configured[normalizeACMECacheKey(domain)] = struct{}{}
	}
	return func(_ context.Context, requested string) error {
		domain, _ := config.NormalizeDomainEntry(requested)
		if _, ok := configured[normalizeACMECacheKey(domain)]; ok && domain != "" {
			return nil
		}
		if strings.EqualFold(m.appConfig.Server.SSL.LetsEncrypt.Challenge, "dns-01") || !m.customDomainsEnabled() ||
			!urlvar.GlobalResolver().IsAcceptedCustomDomain(domain) {
			return fmt.Errorf("certificate host is not a configured or DNS-validated custom domain")
		}
		return nil
	}
}

// GetCertificate returns the current certificate for TLS config
func (m *SSLManager) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.certificate == nil {
		return nil, fmt.Errorf("no certificate available")
	}

	return m.certificate, nil
}

// GetTLSConfig returns a TLS configuration
func (m *SSLManager) GetTLSConfig() *tls.Config {
	// If using autocert, use its TLS config
	if m.useAutocert && m.autocertMgr != nil {
		cfg := m.autocertMgr.TLSConfig()
		cfg.MinVersion = minTLSVersion(m.appConfig.Server.SSL.MinVersion)
		return cfg
	}

	return &tls.Config{
		GetCertificate: m.GetCertificate,
		MinVersion:     minTLSVersion(m.appConfig.Server.SSL.MinVersion),
		CipherSuites: []uint16{
			tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		},
	}
}

func minTLSVersion(configured string) uint16 {
	if configured == "TLS1.3" {
		return tls.VersionTLS13
	}
	return tls.VersionTLS12
}

// GetHTTPHandler returns the HTTP handler for ACME challenges
// This should be used to handle HTTP-01 challenges on port 80
func (m *SSLManager) GetHTTPHandler() http.Handler {
	if m.useAutocert && m.autocertMgr != nil {
		return m.autocertMgr.HTTPHandler(nil)
	}
	return http.HandlerFunc(m.HTTP01Handler)
}

// IsAutocertEnabled returns whether autocert is being used
func (m *SSLManager) IsAutocertEnabled() bool {
	return m.useAutocert
}

// GetCertInfo returns information about the current certificate
func (m *SSLManager) GetCertInfo() (*CertInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.certificate == nil {
		return nil, fmt.Errorf("no certificate loaded")
	}

	if len(m.certificate.Certificate) == 0 {
		return nil, fmt.Errorf("empty certificate chain")
	}

	cert, err := x509.ParseCertificate(m.certificate.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("failed to parse certificate: %w", err)
	}

	daysLeft := int(time.Until(cert.NotAfter).Hours() / 24)

	domain := ""
	if len(cert.DNSNames) > 0 {
		domain = cert.DNSNames[0]
	} else {
		domain = cert.Subject.CommonName
	}

	return &CertInfo{
		Domain:      domain,
		Issuer:      cert.Issuer.CommonName,
		NotBefore:   cert.NotBefore,
		NotAfter:    cert.NotAfter,
		DaysLeft:    daysLeft,
		IsValid:     time.Now().Before(cert.NotAfter) && time.Now().After(cert.NotBefore),
		AutoRenew:   m.appConfig.Server.SSL.LetsEncrypt.Enabled,
		ChallenType: m.appConfig.Server.SSL.LetsEncrypt.Challenge,
	}, nil
}

// NeedsRenewal returns true when the app-managed cert expires within 30 days.
// Per AI.md PART 15: only {config_dir}/ssl/letsencrypt/{fqdn}/ certs are auto-renewed.
// System certs (/etc/letsencrypt/live/**) and user certs (ssl/local/**) are never renewed by the app.
func (m *SSLManager) NeedsRenewal() bool {
	if !config.HasHTTPSListener(m.appConfig) {
		return false
	}
	// System certs and user-managed certs are never renewed by the app
	if m.systemCert || m.userCert {
		return false
	}
	info, err := m.GetCertInfo()
	if err != nil {
		// No cert loaded — attempt renewal to get one
		return true
	}
	return time.Until(info.NotAfter) <= 30*24*time.Hour
}

// RenewCertificate renews the certificate if needed
func (m *SSLManager) RenewCertificate(ctx context.Context) error {
	if !config.HasHTTPSListener(m.appConfig) {
		return nil
	}

	if !m.NeedsRenewal() {
		return nil
	}

	domain := m.appConfig.Server.Host
	if domain == "" || !config.IsValidSSLHost(domain) {
		return fmt.Errorf("cannot renew TLS certificate without a valid server FQDN")
	}

	if m.appConfig.Server.SSL.LetsEncrypt.Enabled {
		if err := m.RequestCertificate(domain); err != nil {
			return err
		}
		if m.useAutocert && m.autocertMgr != nil {
			cert, err := m.autocertMgr.GetCertificate(&tls.ClientHelloInfo{ServerName: domain})
			if err != nil {
				return fmt.Errorf("renew Let's Encrypt certificate: %w", err)
			}
			m.mu.Lock()
			m.certificate = cert
			m.mu.Unlock()
		}
		return nil
	}

	return fmt.Errorf("cannot renew TLS certificate because Let's Encrypt is disabled")
}

// HTTP01Handler handles HTTP-01 ACME challenges
func (m *SSLManager) HTTP01Handler(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.URL.Path, "/.well-known/acme-challenge/")

	m.mu.RLock()
	keyAuth, ok := m.httpChallenge[token]
	m.mu.RUnlock()

	if !ok {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(keyAuth))
}

// SetHTTP01Challenge sets an HTTP-01 challenge response
func (m *SSLManager) SetHTTP01Challenge(token, keyAuth string) {
	m.mu.Lock()
	m.httpChallenge[token] = keyAuth
	m.mu.Unlock()
}

// ClearHTTP01Challenge clears an HTTP-01 challenge
func (m *SSLManager) ClearHTTP01Challenge(token string) {
	m.mu.Lock()
	delete(m.httpChallenge, token)
	m.mu.Unlock()
}
