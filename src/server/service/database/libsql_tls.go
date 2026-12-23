// SPDX-License-Identifier: MIT
package database

import (
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

type libSQLTLSRoundTripper struct {
	mu         sync.RWMutex
	fallback   http.RoundTripper
	transports map[string]libSQLTLSRoute
}

type libSQLTLSRoute struct {
	identity  [32]byte
	transport *http.Transport
}

var libSQLTLSInstallMu sync.Mutex
var libSQLTLSRouter *libSQLTLSRoundTripper

func (t *libSQLTLSRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if request == nil || request.URL == nil {
		return nil, fmt.Errorf("invalid libSQL HTTP request")
	}
	endpoint := libSQLTLSEndpoint(request.URL)
	t.mu.RLock()
	route, ok := t.transports[endpoint]
	fallback := t.fallback
	t.mu.RUnlock()
	if ok {
		return route.transport.RoundTrip(request)
	}
	return fallback.RoundTrip(request)
}

func registerLibSQLTLS(databaseURL string, cfg DatabaseConfig) error {
	parsed, err := url.Parse(databaseURL)
	if err != nil || parsed.Hostname() == "" {
		return fmt.Errorf("invalid libSQL TLS URL")
	}
	if strings.EqualFold(parsed.Scheme, "http") {
		return nil
	}
	if !strings.EqualFold(parsed.Scheme, "libsql") && !strings.EqualFold(parsed.Scheme, "https") {
		return fmt.Errorf("libSQL TLS requires a libsql:// or https:// URL")
	}
	endpoint := libSQLTLSEndpoint(parsed)
	tlsConfig, err := libSQLTLSConfig(parsed.Hostname(), cfg)
	if err != nil {
		return err
	}
	transport, err := newLibSQLTLSTransport(tlsConfig)
	if err != nil {
		return err
	}
	identity := sha256.Sum256([]byte(strings.ToLower(parsed.Hostname())))
	router := ensureLibSQLTLSRouter()
	installLibSQLTLSRoute(router, endpoint, libSQLTLSRoute{identity: identity, transport: transport})
	return nil
}

func newLibSQLTLSTransport(tlsConfig *tls.Config) (*http.Transport, error) {
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("default HTTP transport cannot be configured for libSQL TLS")
	}
	transport := defaultTransport.Clone()
	transport.TLSClientConfig = tlsConfig
	return transport, nil
}

func ensureLibSQLTLSRouter() *libSQLTLSRoundTripper {
	libSQLTLSInstallMu.Lock()
	defer libSQLTLSInstallMu.Unlock()
	router := libSQLTLSRouter
	if router == nil {
		fallback := http.DefaultClient.Transport
		if fallback == nil {
			fallback = http.DefaultTransport
		}
		router = &libSQLTLSRoundTripper{
			fallback:   fallback,
			transports: make(map[string]libSQLTLSRoute),
		}
		libSQLTLSRouter = router
		http.DefaultClient.Transport = router
	} else if http.DefaultClient.Transport != router {
		fallback := http.DefaultClient.Transport
		if fallback == nil {
			fallback = http.DefaultTransport
		}
		router.mu.Lock()
		router.fallback = fallback
		router.mu.Unlock()
		http.DefaultClient.Transport = router
	}
	return router
}

func installLibSQLTLSRoute(router *libSQLTLSRoundTripper, endpoint string, route libSQLTLSRoute) {
	router.mu.Lock()
	if existing, exists := router.transports[endpoint]; exists && existing.identity == route.identity {
		router.mu.Unlock()
		route.transport.CloseIdleConnections()
		return
	}
	old := router.transports[endpoint].transport
	router.transports[endpoint] = route
	router.mu.Unlock()
	if old != nil {
		old.CloseIdleConnections()
	}
}

func libSQLTLSEndpoint(endpoint *url.URL) string {
	if endpoint == nil {
		return ""
	}
	host := strings.ToLower(endpoint.Hostname())
	port := endpoint.Port()
	if port == "" {
		port = "443"
		if strings.EqualFold(endpoint.Scheme, "http") {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

func libSQLTLSConfig(host string, _ DatabaseConfig) (*tls.Config, error) {
	return &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}, nil
}
