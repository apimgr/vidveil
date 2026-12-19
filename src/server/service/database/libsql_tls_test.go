// SPDX-License-Identifier: MIT
package database

import (
	"crypto/tls"
	"net/http"
	"net/url"
	"testing"
)

func TestLibSQLTLSEndpointUsesNormalizedHostAndPort(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{name: "implicit TLS port", url: "libsql://DB.Example.invalid", want: "db.example.invalid:443"},
		{name: "explicit TLS port", url: "https://DB.Example.invalid:8443/path", want: "db.example.invalid:8443"},
		{name: "plain HTTP port", url: "http://DB.Example.invalid", want: "db.example.invalid:80"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := url.Parse(test.url)
			if err != nil {
				t.Fatal(err)
			}
			if got := libSQLTLSEndpoint(parsed); got != test.want {
				t.Errorf("endpoint key = %q, want %q", got, test.want)
			}
		})
	}
}

func TestLibSQLTLSConfigDefaultsToRequiredUnverifiedTLS(t *testing.T) {
	configuration, err := libSQLTLSConfig("db.example.invalid", DatabaseConfig{})
	if err != nil {
		t.Fatalf("libSQLTLSConfig() error: %v", err)
	}
	if configuration.MinVersion != tls.VersionTLS12 {
		t.Fatalf("TLS minimum version = %d, want TLS 1.2", configuration.MinVersion)
	}
	if !configuration.InsecureSkipVerify {
		t.Fatal("default require mode must leave the certificate unverified per AI.md")
	}
	if configuration.ServerName != "db.example.invalid" {
		t.Fatalf("TLS server name = %q, want db.example.invalid", configuration.ServerName)
	}
}

func TestLibSQLTLSConfigVerifiesCAAndUsesClientCertificate(t *testing.T) {
	certificatePath, keyPath := writeTestClientCertificate(t)
	configuration, err := libSQLTLSConfig("db.example.invalid", DatabaseConfig{
		SSLMode: "verify-full",
		SSLCert: certificatePath,
		SSLKey:  keyPath,
	})
	if err != nil {
		t.Fatalf("libSQLTLSConfig() error: %v", err)
	}
	if configuration.InsecureSkipVerify {
		t.Fatal("verify-full mode must verify the certificate chain and hostname")
	}
	if configuration.RootCAs != nil {
		t.Fatal("verify-full mode must use the system trust store for libSQL")
	}
	if len(configuration.Certificates) != 1 {
		t.Fatalf("client certificates = %d, want 1", len(configuration.Certificates))
	}
}

func TestLibSQLTLSConfigVerifyCAModeChecksChainWithoutHostname(t *testing.T) {
	configuration, err := libSQLTLSConfig("db.example.invalid", DatabaseConfig{SSLMode: "verify-ca"})
	if err != nil {
		t.Fatalf("libSQLTLSConfig() error: %v", err)
	}
	if !configuration.InsecureSkipVerify || configuration.VerifyConnection == nil {
		t.Fatal("verify-ca mode must check the chain while skipping hostname verification")
	}
	if configuration.RootCAs != nil {
		t.Fatal("verify-ca mode must use the system trust store for libSQL")
	}
}

func TestRegisterLibSQLTLSLeavesPlainHTTPUnchanged(t *testing.T) {
	original := http.DefaultClient.Transport
	if err := registerLibSQLTLS("http://127.0.0.1:8080", DatabaseConfig{}); err != nil {
		t.Fatalf("registerLibSQLTLS() error: %v", err)
	}
	if got := http.DefaultClient.Transport; got != original {
		t.Fatal("plain HTTP libSQL URL unexpectedly changed the default HTTP transport")
	}
}
