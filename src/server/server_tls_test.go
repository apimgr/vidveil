// SPDX-License-Identifier: MIT
// AI.md PART 15: Coverage tests for the TLS/ACME serving wiring —
// SetSSLManager, ServeTLSOn, ServeHTTPRedirectOn, and httpRedirectHandler.
package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
)

// fakeTLSProvider is a minimal TLSProvider for exercising the serve wiring.
type fakeTLSProvider struct {
	cert    tls.Certificate
	acmeHit *bool
}

func (f *fakeTLSProvider) GetTLSConfig() *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{f.cert}}
}

func (f *fakeTLSProvider) GetHTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.acmeHit != nil {
			*f.acmeHit = true
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "acme-ok")
	})
}

// newSelfSignedCert builds a throwaway self-signed certificate for TLS serving.
func newSelfSignedCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestSetSSLManager_Attaches(t *testing.T) {
	s := newTestServer(t)
	if s.tlsProvider != nil {
		t.Fatal("tlsProvider should be nil before SetSSLManager")
	}
	p := &fakeTLSProvider{}
	s.SetSSLManager(p)
	if s.tlsProvider == nil {
		t.Fatal("SetSSLManager did not attach the provider")
	}
}

func TestServeTLSOn_NilProviderReturnsServerClosed(t *testing.T) {
	s := newTestServer(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	if err := s.ServeTLSOn(ln); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("expected ErrServerClosed with nil provider, got %v", err)
	}
}

func TestServeTLSOn_ServesHTTPS(t *testing.T) {
	s := newTestServer(t)
	s.SetSSLManager(&fakeTLSProvider{cert: newSelfSignedCert(t)})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	go func() { _ = s.ServeTLSOn(ln) }()
	defer func() { _ = s.Shutdown(context.Background()) }()

	addr := ln.Addr().String()
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}
	var resp *http.Response
	for i := 0; i < 20; i++ {
		resp, err = client.Get("https://" + addr + "/health")
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("HTTPS GET failed: %v", err)
	}
	_ = resp.Body.Close()
}

func TestServeTLSOnNegotiatesHybridAndClassicalKeyExchange(t *testing.T) {
	s := newTestServer(t)
	s.SetSSLManager(&fakeTLSProvider{cert: newSelfSignedCert(t)})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for TLS: %v", err)
	}
	go func() { _ = s.ServeTLSOn(listener) }()
	defer func() { _ = s.Shutdown(context.Background()) }()

	for _, curve := range []tls.CurveID{tls.X25519MLKEM768, tls.X25519} {
		transport := &http.Transport{TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS13,
			MaxVersion:         tls.VersionTLS13,
			CurvePreferences:   []tls.CurveID{curve},
			InsecureSkipVerify: true,
		}}
		client := &http.Client{Timeout: 3 * time.Second, Transport: transport}
		response, err := client.Get("https://" + listener.Addr().String() + "/health")
		if err != nil {
			transport.CloseIdleConnections()
			t.Fatalf("TLS handshake offering curve %v: %v", curve, err)
		}
		var negotiated tls.CurveID
		if response.TLS != nil {
			negotiated = response.TLS.CurveID
		}
		if negotiated != curve {
			_ = response.Body.Close()
			transport.CloseIdleConnections()
			t.Errorf("negotiated TLS curve = %v, want %v", negotiated, curve)
		} else {
			_ = response.Body.Close()
		}
		transport.CloseIdleConnections()
	}
}

func TestHTTPRedirectHandler_RedirectsToHTTPS(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	s.SetSSLManager(&fakeTLSProvider{})
	h := s.httpRedirectHandler("443")

	req := httptest.NewRequest("GET", "http://example.com:80/search?q=x", nil)
	req.Host = "example.com:80"
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusPermanentRedirect {
		t.Fatalf("expected 308, got %d", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if loc != "https://example.com/search?q=x" {
		t.Fatalf("unexpected redirect target (should strip :443): %q", loc)
	}
}

func TestHTTPRedirectHandler_CustomHTTPSPort(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	h := s.httpRedirectHandler("8443")

	req := httptest.NewRequest("GET", "http://example.com/", nil)
	req.Host = "example.com"
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	loc := rr.Header().Get("Location")
	if loc != "https://example.com:8443/" {
		t.Fatalf("expected custom https port in target, got %q", loc)
	}
}

func TestHTTPRedirectHandler_UnresolvedHostUsesLocalizedError(t *testing.T) {
	t.Setenv("DOMAIN", "")
	s := newTestServer(t)
	h := s.httpRedirectHandler("443")
	req := httptest.NewRequest(http.MethodGet, "http://", nil)
	req.Host = ""
	req.RemoteAddr = "203.0.113.10:12345"
	req.Header.Set("Accept-Language", "es")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, req)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("unresolved host status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
	want := i18n.Translate(i18n.DetectLocale(req), "error.server")
	if strings.TrimSpace(response.Body.String()) != want {
		t.Fatalf("unresolved host body = %q, want localized %q", response.Body.String(), want)
	}
}

func TestHTTPRedirectHandler_PreservesNonGetMethodWithPermanentRedirect(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	h := s.httpRedirectHandler("8443")
	req := httptest.NewRequest(http.MethodPost, "http://example.com/search?q=x", strings.NewReader("request-body"))
	req.Host = "example.com"
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPermanentRedirect {
		t.Fatalf("POST redirect status = %d, want 308", rr.Code)
	}
	if got := rr.Header().Get("Location"); got != "https://example.com:8443/search?q=x" {
		t.Fatalf("POST redirect location = %q", got)
	}
}

func TestHTTPRedirectHandlerServesLoopbackHealthWithoutRedirect(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	h := s.httpRedirectHandler("443")
	req := httptest.NewRequest(http.MethodGet, "http://example.com/server/healthz", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code == http.StatusPermanentRedirect {
		t.Fatalf("loopback health request redirected to %q", rr.Header().Get("Location"))
	}
}

func TestHTTPRedirectHandler_DoesNotRedirectTor(t *testing.T) {
	s := newTestServer(t)
	s.appConfig.Server.Tor.OnionAddress = "vidveil-example.onion"
	h := s.httpRedirectHandler("443")

	req := httptest.NewRequest("GET", "http://vidveil-example.onion/", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code == http.StatusPermanentRedirect {
		t.Fatalf("Tor request redirected to HTTPS: %q", rr.Header().Get("Location"))
	}
}

func TestHTTPRedirectHandler_DoesNotRedirectI2P(t *testing.T) {
	s := newTestServer(t)
	s.appConfig.Server.I2P.Enabled = true
	s.appConfig.Server.I2P.Address = "vidveil-example.b32.i2p"
	h := s.httpRedirectHandler("443")
	req := httptest.NewRequest("GET", "http://vidveil-example.b32.i2p/", nil)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, req)
	if response.Code == http.StatusPermanentRedirect {
		t.Fatalf("I2P request redirected to HTTPS: %q", response.Header().Get("Location"))
	}
}

func TestHTTPRedirectHandler_IgnoresUntrustedHost(t *testing.T) {
	t.Setenv("DOMAIN", "configured.example.com")
	s := newTestServer(t)
	h := s.httpRedirectHandler("443")

	req := httptest.NewRequest("GET", "http://attacker.example/", nil)
	req.Host = "attacker.example"
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if got := rr.Header().Get("Location"); got != "https://configured.example.com/" {
		t.Fatalf("redirect location = %q, want configured host", got)
	}
}

func TestHTTPRedirectHandler_RoutesACMEChallenge(t *testing.T) {
	s := newTestServer(t)
	hit := false
	s.SetSSLManager(&fakeTLSProvider{acmeHit: &hit})
	h := s.httpRedirectHandler("443")

	req := httptest.NewRequest("GET", "http://example.com/.well-known/acme-challenge/tok", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if !hit {
		t.Fatal("ACME challenge was not routed to the TLS provider's HTTP handler")
	}
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 from ACME handler, got %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "acme-ok") {
		t.Fatalf("unexpected ACME body: %q", rr.Body.String())
	}
}

func TestHTTPRedirectServerHandlerLimitsAndInstruments(t *testing.T) {
	s := newTestServer(t)
	s.maxActiveRequests.Store(1)
	s.activeRequests.Store(1)
	before := s.metrics.GetRequestsTotal()
	request := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	request.Host = "example.com"
	response := httptest.NewRecorder()
	s.httpRedirectServerHandler("443").ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("over-limit redirect response = %d, Retry-After %q; want 503 and 1", response.Code, response.Header().Get("Retry-After"))
	}
	if got := s.metrics.GetRequestsTotal(); got != before+1 {
		t.Fatalf("redirect request total = %d, want %d", got, before+1)
	}
}

func TestHTTPRedirectServerHandlerRoutesTorThroughSingleLimit(t *testing.T) {
	s := newTestServer(t)
	s.appConfig.Server.Tor.OnionAddress = "vidveil-example.onion"
	s.maxActiveRequests.Store(1)
	request := httptest.NewRequest(http.MethodGet, "http://vidveil-example.onion/", nil)
	request.Host = "vidveil-example.onion"
	response := httptest.NewRecorder()
	s.httpRedirectServerHandler("443").ServeHTTP(response, request)
	if response.Code == http.StatusServiceUnavailable {
		t.Fatal("Tor request was rejected after being counted twice")
	}
	if got := s.activeRequests.Load(); got != 0 {
		t.Fatalf("active request count after Tor handoff = %d, want 0", got)
	}
}

func TestServeHTTPRedirectOnKeepsLoopbackRequestsOnHTTP(t *testing.T) {
	s := newTestServer(t)
	s.SetSSLManager(&fakeTLSProvider{})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	srvErr := make(chan error, 1)
	go func() { srvErr <- s.ServeHTTPRedirectOn(ln, "443") }()

	addr := ln.Addr().String()
	client := &http.Client{
		Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	var resp *http.Response
	for i := 0; i < 20; i++ {
		resp, err = client.Get("http://" + addr + "/foo")
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		_ = ln.Close()
		t.Fatalf("HTTP GET failed: %v", err)
	}
	if resp.StatusCode == http.StatusPermanentRedirect {
		t.Fatalf("loopback request redirected to %q", resp.Header.Get("Location"))
	}
	_ = resp.Body.Close()
	_ = ln.Close()
	if err := <-srvErr; err != nil && !errors.Is(err, net.ErrClosed) {
		t.Errorf("TLS server: %v", err)
	}
}
