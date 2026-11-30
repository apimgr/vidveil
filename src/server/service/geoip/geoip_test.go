// SPDX-License-Identifier: MIT
package geoip

import (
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
	service.appConfig.Server.GeoIP.UnknownBehavior = "deny"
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
	service.appConfig.Server.GeoIP.UnknownBehavior = "deny"
	service.appConfig.Server.GeoIP.TorBehavior = "deny"
	if service.IsBlockedForRequest("8.8.8.8", false) {
		t.Fatal("country policy blocked request without Country database")
	}
	if service.IsBlockedForRequest("8.8.8.8", true) {
		t.Fatal("Tor policy blocked request without Country database")
	}
}

func TestGeoIPContentRestrictionRequiresCountryDatabase(t *testing.T) {
	service := newTestService(t)
	service.appConfig.Server.GeoIP.ContentRestrictions = map[string][]string{
		"US": {"result-us"}, "UNKNOWN": {"result-unknown"}, "TOR": {"result-tor"},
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
