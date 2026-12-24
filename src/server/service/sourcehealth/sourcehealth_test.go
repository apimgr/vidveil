// SPDX-License-Identifier: MIT
package sourcehealth

import (
	"context"
	"net"
	"net/http"
	"os"
	"testing"
	"time"
)

type sourceProbe struct {
	id            string
	url           string
	method        string
	auth          string
	credentialEnv string
}

func TestReporterLogsPermanentGoneOncePerDay(t *testing.T) {
	var reporter Reporter
	now := time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
	var messages []string
	warn := func(message string, _ map[string]interface{}) { messages = append(messages, message) }

	if reporter.ReportGone("feed", "https://example.test/feed", 503, now, warn) {
		t.Fatal("transient response was logged as permanently gone")
	}
	if !reporter.ReportGone("feed", "https://example.test/feed", 404, now, warn) {
		t.Fatal("first permanent response was not logged")
	}
	if reporter.ReportGone("feed", "https://example.test/feed", 410, now.Add(time.Hour), warn) {
		t.Fatal("repeat permanent response was logged within one day")
	}
	if !reporter.ReportGone("feed", "https://example.test/feed", 410, now.Add(24*time.Hour), warn) {
		t.Fatal("permanent response was not logged after one day")
	}
	if !reporter.ReportGone("other", "https://example.test/other", 404, now, warn) {
		t.Fatal("different source was incorrectly suppressed")
	}
	if len(messages) != 3 || messages[0] != "Data source feed is gone: HTTP 404 for https://example.test/feed" {
		t.Fatalf("warning messages = %#v", messages)
	}
}

func TestHTTPStatusError(t *testing.T) {
	err := (&HTTPStatusError{StatusCode: 410}).Error()
	if err != "upstream returned HTTP 410" {
		t.Fatalf("error = %q, want upstream HTTP status", err)
	}
}

func TestDefaultRemoteSourceURLs(t *testing.T) {
	sources := []sourceProbe{
		{id: "geoip_asn", url: "https://github.com/sapics/ip-location-db/releases/download/latest/origin-asn.mmdb", method: http.MethodGet, auth: "none"},
		{id: "geoip_country", url: "https://github.com/sapics/ip-location-db/releases/download/latest/user-country.mmdb", method: http.MethodGet, auth: "none"},
		{id: "geoip_city_ipv4", url: "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv4.mmdb", method: http.MethodGet, auth: "none"},
		{id: "geoip_city_ipv6", url: "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv6.mmdb", method: http.MethodGet, auth: "none"},
		{id: "firehol_level1", url: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset", method: http.MethodGet, auth: "none"},
		{id: "cve_nvd", url: "https://nvd.nist.gov/feeds/json/cve/2.0/nvdcve-2.0-modified.meta", method: http.MethodGet, auth: "none"},
		{id: "updates", url: "https://api.github.com/repos/apimgr/vidveil/releases?per_page=1", method: http.MethodGet, auth: "none"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", "example.com:443"); err != nil {
		t.Skipf("network unavailable; skipping remote source URL checks: %v", err)
	}

	client := &http.Client{Timeout: 8 * time.Second}
	for _, source := range sources {
		t.Run(source.id, func(t *testing.T) {
			if source.method == "" || source.auth == "" {
				t.Fatalf("source probe %s must declare its runtime method and authentication", source.id)
			}
			if source.credentialEnv != "" && os.Getenv(source.credentialEnv) == "" {
				t.Skipf("source check skipped: required credential %s is unavailable", source.credentialEnv)
			}
			status := requestSourceStatus(client, source.url, http.MethodHead)
			if status < 200 || status >= 300 {
				status = requestSourceStatus(client, source.url, source.method)
			}
			switch status {
			case http.StatusNotFound, http.StatusGone:
				t.Errorf("source %s is permanently unavailable: HTTP %d for %s", source.id, status, source.url)
			case http.StatusUnauthorized, http.StatusForbidden:
				t.Skipf("source check skipped: %s rejected the available probe credentials with HTTP %d", source.id, status)
			case http.StatusMethodNotAllowed, http.StatusNotImplemented:
				t.Skipf("source check skipped: %s does not support the declared read-only probe method %s (HTTP %d)", source.id, source.method, status)
			case 0:
				t.Logf("temporary source check failure for %s; runtime retries remain enabled", source.id)
			}
		})
	}
}

func requestSourceStatus(client *http.Client, sourceURL, method string) int {
	request, err := http.NewRequest(method, sourceURL, nil)
	if err != nil {
		return 0
	}
	request.Header.Set("Range", "bytes=0-0")
	request.Header.Set("User-Agent", "vidveil-source-check/1.0")
	response, err := client.Do(request)
	if err != nil {
		return 0
	}
	if method == http.MethodGet {
		buffer := make([]byte, 1)
		_, _ = response.Body.Read(buffer)
	}
	_ = response.Body.Close()
	return response.StatusCode
}
