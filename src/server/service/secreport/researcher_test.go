// SPDX-License-Identifier: MIT
// AI.md PART 11: Security Reports — unit tests for researcher GPG key resolution.
package secreport

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

type researcherKeyRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip researcherKeyRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestResolveResearcherKey_EmptyReturnsNil(t *testing.T) {
	key, err := ResolveResearcherKey("")
	if err != nil {
		t.Fatalf("ResolveResearcherKey: unexpected error %v", err)
	}
	if key != nil {
		t.Fatalf("ResolveResearcherKey: want nil key for empty input, got %q", key)
	}

	key, err = ResolveResearcherKey("   ")
	if err != nil {
		t.Fatalf("ResolveResearcherKey: unexpected error %v", err)
	}
	if key != nil {
		t.Fatalf("ResolveResearcherKey: want nil key for whitespace-only input, got %q", key)
	}
}

func TestResolveResearcherKey_PastedBlockPassthrough(t *testing.T) {
	block := "-----BEGIN PGP PUBLIC KEY BLOCK-----\n...\n-----END PGP PUBLIC KEY BLOCK-----"
	key, err := ResolveResearcherKey(block)
	if err != nil {
		t.Fatalf("ResolveResearcherKey: unexpected error %v", err)
	}
	if string(key) != block {
		t.Fatalf("ResolveResearcherKey: want passthrough of pasted block, got %q", key)
	}
}

func TestResolveResearcherKey_RejectsNonHTTPS(t *testing.T) {
	if _, err := ResolveResearcherKey("http://keys.openpgp.org/vks/v1/by-fingerprint/ABC"); err == nil {
		t.Fatalf("ResolveResearcherKey: expected error for non-https URL")
	}
}

func TestResolveResearcherKey_RejectsMalformedURL(t *testing.T) {
	if _, err := ResolveResearcherKey("ht!tp://[not a url"); err == nil {
		t.Fatalf("ResolveResearcherKey: expected error for malformed URL")
	}
}

func TestResolveResearcherKey_AcceptsAnyHTTPSHost(t *testing.T) {
	const armored = "-----BEGIN PGP PUBLIC KEY BLOCK-----\nfixture\n-----END PGP PUBLIC KEY BLOCK-----"
	var gotURL string
	client := &http.Client{Transport: researcherKeyRoundTripper(func(request *http.Request) (*http.Response, error) {
		gotURL = request.URL.String()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(armored)), Header: make(http.Header)}, nil
	})}
	got, err := resolveResearcherKey("https://keys.example.net/keys/researcher.asc", client)
	if err != nil {
		t.Fatalf("resolveResearcherKey: %v", err)
	}
	if string(got) != armored || gotURL != "https://keys.example.net/keys/researcher.asc" {
		t.Fatalf("resolved key/url = (%q, %q), want requested armored key and arbitrary HTTPS URL", got, gotURL)
	}
}

func TestValidateResearcherKeyIPsRejectsPrivateAndLocalAddresses(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "10.0.0.1", "169.254.1.1", "::1", "fc00::1"} {
		if err := validateResearcherKeyIPs([]net.IP{net.ParseIP(address)}); err == nil {
			t.Errorf("validateResearcherKeyIPs(%q) accepted a private/local address", address)
		}
	}
	if err := validateResearcherKeyIPs([]net.IP{net.ParseIP("8.8.8.8")}); err != nil {
		t.Errorf("validateResearcherKeyIPs(public address): %v", err)
	}
}

func TestResearcherKeyDialRejectsLoopbackBeforeConnecting(t *testing.T) {
	for _, address := range []string{"127.0.0.1:443", "localhost:443"} {
		if _, err := dialPublicResearcherKeyHost(context.Background(), "tcp", address); err == nil {
			t.Errorf("dialPublicResearcherKeyHost(%q) accepted a loopback destination", address)
		}
	}
}
