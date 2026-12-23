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

func TestLibSQLTLSConfigUsesSystemVerification(t *testing.T) {
	configuration, err := libSQLTLSConfig("db.example.invalid", DatabaseConfig{})
	if err != nil {
		t.Fatalf("libSQLTLSConfig() error: %v", err)
	}
	if configuration.MinVersion != tls.VersionTLS12 {
		t.Fatalf("TLS minimum version = %d, want TLS 1.2", configuration.MinVersion)
	}
	if configuration.InsecureSkipVerify {
		t.Fatal("libSQL TLS must verify the certificate with system roots")
	}
	if configuration.ServerName != "db.example.invalid" {
		t.Fatalf("TLS server name = %q, want db.example.invalid", configuration.ServerName)
	}
}

func TestLibSQLTLSConfigIgnoresDatabaseTLSSettings(t *testing.T) {
	configuration, err := libSQLTLSConfig("db.example.invalid", DatabaseConfig{
		SSLMode: "disable",
		SSLCA:   "missing-ca.pem",
		SSLCert: "missing-client.pem",
		SSLKey:  "missing-client.key",
	})
	if err != nil {
		t.Fatalf("libSQLTLSConfig() error: %v", err)
	}
	if configuration.RootCAs != nil {
		t.Fatal("verify-full mode must use the system trust store for libSQL")
	}
	if len(configuration.Certificates) != 0 {
		t.Fatalf("client certificates = %d, want none", len(configuration.Certificates))
	}
}

func TestLibSQLTLSConfigIgnoresInvalidMode(t *testing.T) {
	configuration, err := libSQLTLSConfig("db.example.invalid", DatabaseConfig{SSLMode: "invalid"})
	if err != nil {
		t.Fatalf("libSQLTLSConfig() error: %v", err)
	}
	if configuration.InsecureSkipVerify || configuration.VerifyConnection != nil {
		t.Fatal("libSQL TLS must use the standard system and hostname verification")
	}
	if configuration.RootCAs != nil {
		t.Fatal("libSQL TLS must use the system trust store")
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
