// SPDX-License-Identifier: MIT
package geoip

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func newTestService(t *testing.T) *GeoIPService {
	t.Helper()
	cfg := config.DefaultAppConfig()
	cfg.Runtime.DataDir = t.TempDir()
	service := NewGeoIPService(cfg)
	service.dataDir = filepath.Join(cfg.Runtime.DataDir, "security", "geoip")
	return service
}

func TestGeoIPAlwaysActiveWithoutDatabase(t *testing.T) {
	service := newTestService(t)
	if !service.IsEnabled() {
		t.Fatal("GeoIP must always be active")
	}
	if service.IsBlockedForRequest("8.8.8.8", false) {
		t.Fatal("missing Country database must fail open")
	}
	if got := service.RestrictedContentIDs("8.8.8.8", true); len(got) != 0 {
		t.Fatalf("missing Country database applied TOR restrictions: %v", got)
	}
}

func TestGeoIPPrivateAddressesAreNeverCountryBlocked(t *testing.T) {
	service := newTestService(t)
	service.appConfig.Server.GeoIP.DenyCountries = []string{"US"}
	service.appConfig.Server.GeoIP.UnknownBehavior = "block"
	for _, address := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "::1", "fd00::1", "fe80::1"} {
		if service.IsBlockedForRequest(address, false) {
			t.Errorf("private address %q was blocked", address)
		}
	}
}

func TestGeoIPEmptyPolicyAllowsRequests(t *testing.T) {
	service := newTestService(t)
	service.appConfig.Server.GeoIP.UnknownBehavior = "allow"
	service.appConfig.Server.GeoIP.TorBehavior = "allow"
	if service.IsBlockedForRequest("8.8.8.8", true) {
		t.Fatal("empty policy blocked a Tor request")
	}
}

func TestGeoIPCountryPoliciesFailOpenWithoutCountryDatabase(t *testing.T) {
	service := newTestService(t)
	service.appConfig.Server.GeoIP.DenyCountries = []string{"US"}
	service.appConfig.Server.GeoIP.AllowCountries = []string{"GB"}
	service.appConfig.Server.GeoIP.UnknownBehavior = "block"
	service.appConfig.Server.GeoIP.TorBehavior = "block"
	if service.IsBlockedForRequest("8.8.8.8", false) {
		t.Fatal("country policy blocked request without Country database")
	}
	if !service.IsBlockedForRequest("8.8.8.8", true) {
		t.Fatal("explicit Tor deny was skipped without Country database")
	}
}

func TestGeoIPTorPolicyDoesNotRequireCountryDatabase(t *testing.T) {
	for _, test := range []struct {
		behavior string
		blocked  bool
	}{
		{behavior: "allow", blocked: false},
		{behavior: "block", blocked: true},
	} {
		t.Run(test.behavior, func(t *testing.T) {
			service := newTestService(t)
			service.appConfig.Server.GeoIP.TorBehavior = test.behavior
			if got := service.IsBlockedForRequest("8.8.8.8", true); got != test.blocked {
				t.Fatalf("IsBlockedForRequest(Tor) = %t, want %t", got, test.blocked)
			}
		})
	}
}

func TestGeoIPNeverAppliesRestrictionsToTransientSearchResults(t *testing.T) {
	service := newTestService(t)
	service.appConfig.Server.GeoIP.ContentRestrictions = map[string][]string{
		"US": {"video:0123456789abcdef"}, "UNKNOWN": {"video:1111111111111111"}, "TOR": {"video:2222222222222222"},
	}
	if got := service.RestrictedContentIDs("8.8.8.8", false); len(got) != 0 {
		t.Fatalf("missing database applied country restrictions: %v", got)
	}
	if got := service.RestrictedContentIDs("8.8.8.8", true); len(got) != 0 {
		t.Fatalf("missing database applied Tor restrictions: %v", got)
	}
}

func TestNewGeoIPServiceUsesConfiguredDataDirectory(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Runtime.DataDir = filepath.Join(t.TempDir(), "data")
	service := NewGeoIPService(cfg)
	want := filepath.Join(cfg.Runtime.DataDir, "security", "geoip")
	if service.dataDir != want {
		t.Fatalf("dataDir = %q, want %q", service.dataDir, want)
	}
}

func TestGeoIPStartupRefreshesInvalidExistingDatabase(t *testing.T) {
	service := newTestService(t)
	path := filepath.Join(service.dataDir, "user-country.mmdb")
	if err := os.MkdirAll(service.dataDir, 0o755); err != nil {
		t.Fatalf("create GeoIP data directory: %v", err)
	}
	if err := os.WriteFile(path, []byte("invalid MMDB"), 0o600); err != nil {
		t.Fatalf("write invalid database: %v", err)
	}
	markerPath := filepath.Join(service.dataDir, "country.last_updated")
	marker := []byte("2026-01-02T03:04:05Z\n")
	if err := os.WriteFile(markerPath, marker, 0o600); err != nil {
		t.Fatalf("write prior freshness marker: %v", err)
	}

	attemptedCountry := false
	wantErr := errors.New("upstream unavailable")
	err := service.downloadIfMissingWith(func(url, destination string) error {
		if url == CountryURL && destination == path+".next" {
			attemptedCountry = true
		}
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("downloadIfMissingWith() error = %v, want %v", err, wantErr)
	}
	if !attemptedCountry {
		t.Fatalf("refresh did not attempt invalid Country database at %q", path)
	}
	if !service.updateFailed["country"] {
		t.Fatal("failed repair did not mark the Country database update as failed")
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "invalid MMDB" {
		t.Fatalf("failed repair changed the existing database: content=%q err=%v", content, err)
	}
	if content, err := os.ReadFile(markerPath); err != nil || string(content) != string(marker) {
		t.Fatalf("failed repair changed the existing freshness marker: content=%q err=%v", content, err)
	}
}
