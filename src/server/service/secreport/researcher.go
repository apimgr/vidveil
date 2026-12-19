// SPDX-License-Identifier: MIT
// AI.md PART 11: Security Reports — researcher-supplied GPG key resolution.
package secreport

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ResolveResearcherKey accepts either a pasted ASCII-armored public key block
// or an https:// URL pointing at a public host, and returns
// the raw armored key bytes. Empty input returns nil, nil (no key supplied —
// the acknowledgment email falls back to plaintext).
func ResolveResearcherKey(raw string) ([]byte, error) {
	return resolveResearcherKey(raw, newResearcherKeyHTTPClient())
}

func resolveResearcherKey(raw string, client *http.Client) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if strings.Contains(raw, "BEGIN PGP PUBLIC KEY") {
		return []byte(raw), nil
	}

	parsed, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Hostname() == "" || parsed.User != nil {
		return nil, fmt.Errorf("researcher key must be a pasted PGP public key block or an https:// keyserver URL")
	}
	resp, err := client.Get(parsed.String())
	if err != nil {
		return nil, fmt.Errorf("fetch researcher key: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch researcher key: unexpected status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("read researcher key response: %w", err)
	}
	if len(body) > 1<<20 {
		return nil, fmt.Errorf("researcher key response exceeds 1 MiB")
	}
	return body, nil
}

func newResearcherKeyHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: nil,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
		DisableCompression: true,
		DialContext:        dialPublicResearcherKeyHost,
	}
	return &http.Client{
		Timeout:   5 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !strings.EqualFold(req.URL.Scheme, "https") || req.URL.Hostname() == "" || req.URL.User != nil {
				return fmt.Errorf("researcher key redirect must use a public https URL")
			}
			return nil
		},
	}
}

func dialPublicResearcherKeyHost(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("invalid researcher key host")
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return nil, fmt.Errorf("invalid researcher key port")
	}
	ips := make([]net.IP, 0, 1)
	if ip := net.ParseIP(host); ip != nil {
		ips = append(ips, ip)
	} else {
		resolved, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("resolve researcher key host: %w", err)
		}
		for _, entry := range resolved {
			ips = append(ips, entry.IP)
		}
	}
	if err := validateResearcherKeyIPs(ips); err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("connect to researcher key host: %w", lastErr)
}

func validateResearcherKeyIPs(ips []net.IP) error {
	if len(ips) == 0 {
		return fmt.Errorf("researcher key host has no addresses")
	}
	for _, ip := range ips {
		if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("researcher key URL resolves to a private or local address")
		}
	}
	return nil
}
