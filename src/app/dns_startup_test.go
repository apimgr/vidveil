// SPDX-License-Identifier: MIT
package app

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestApplyStartupDNSCredentialImportUpdatesExpectedKeys(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{
		"DNSUPDATE_TSIG_KEY":   "old-key",
		"DNSUPDATE_NAMESERVER": "operator.example.test:5300",
	}
	imported := map[string]string{
		"DNSUPDATE_TSIG_KEY":       "acme-key",
		"DNSUPDATE_TSIG_SECRET":    "c2VjcmV0",
		"DNSUPDATE_TSIG_ALGORITHM": "hmac-sha512.",
		"DNSUPDATE_NAMESERVER":     "file.example.test:53",
	}
	changed := applyStartupDNSCredentialImport(appConfig, imported)
	wantChanged := []string{
		"ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_KEY",
		"ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_SECRET",
		"ssl.letsencrypt.dns_credentials.DNSUPDATE_TSIG_ALGORITHM",
	}
	if !reflect.DeepEqual(changed, wantChanged) {
		t.Fatalf("changed keys = %#v, want %#v", changed, wantChanged)
	}
	credentials := appConfig.Server.SSL.LetsEncrypt.DNSCredentials
	if credentials["DNSUPDATE_TSIG_KEY"] != "acme-key" || credentials["DNSUPDATE_TSIG_SECRET"] != "c2VjcmV0" || credentials["DNSUPDATE_TSIG_ALGORITHM"] != "hmac-sha512." || credentials["DNSUPDATE_NAMESERVER"] != "operator.example.test:5300" {
		t.Fatalf("imported credentials = %#v", credentials)
	}
	if changed := applyStartupDNSCredentialImport(appConfig, imported); len(changed) != 0 {
		t.Fatalf("unchanged import reported updates: %#v", changed)
	}
}

func TestReadStartupDNSCredentialsReadsRootPrivateFileWithoutMutation(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(sslDir, "dns.conf")
	contents := "dns_rfc2136_server = ns.example.test\n" +
		"dns_rfc2136_name = acme.example.\n" +
		"dns_rfc2136_secret = c2VjcmV0\n" +
		"dns_rfc2136_algorithm = HMAC-SHA256\n"
	if err := os.WriteFile(keyFile, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyFile, 0600); err != nil {
		t.Fatal(err)
	}
	credentials := readStartupDNSCredentials(configDir, "dns.conf")
	if credentials["DNSUPDATE_TSIG_KEY"] != "acme.example." || credentials["DNSUPDATE_TSIG_SECRET"] != "c2VjcmV0" || credentials["DNSUPDATE_NAMESERVER"] != "ns.example.test:53" {
		t.Fatalf("startup credentials = %#v", credentials)
	}
	readBack, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(readBack, []byte(contents)) {
		t.Fatal("startup credential import changed the key file")
	}
}

func TestStartupDNSCredentialImportDefersUserModeFileReadUntilFullConfig(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(sslDir, "dns.conf")
	content := `key "user-mode-key" {
	algorithm hmac-sha256.;
	secret "c2VjcmV0";
};
`
	if err := os.WriteFile(keyFile, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	appConfig := config.DefaultAppConfig()
	appConfig.Server.SSL.LetsEncrypt.DNSCredentials = map[string]string{"DNSUPDATE_TSIG_FILE": "dns.conf"}
	imported := startupDNSCredentialImport(configDir, appConfig, false, nil)
	if imported["DNSUPDATE_TSIG_KEY"] != "user-mode-key" || imported["DNSUPDATE_TSIG_SECRET"] != "c2VjcmV0" {
		t.Fatalf("user-mode import = %#v", imported)
	}
	earlyImport := map[string]string{"DNSUPDATE_TSIG_KEY": "early-system-key"}
	if got := startupDNSCredentialImport(configDir, appConfig, true, earlyImport); got["DNSUPDATE_TSIG_KEY"] != "early-system-key" {
		t.Fatalf("system-mode import = %#v, want early import", got)
	}
}
