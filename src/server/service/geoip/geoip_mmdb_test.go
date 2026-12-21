// SPDX-License-Identifier: MIT
package geoip

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/health"
)

func TestCountryRecordUsesIPLocationDBFields(t *testing.T) {
	field, ok := reflect.TypeOf(countryRecord{}).FieldByName("Country")
	if !ok || field.Tag.Get("maxminddb") != "country" {
		t.Fatalf("countryRecord.Country field missing correct tag")
	}
	isoCode, ok := field.Type.FieldByName("ISOCode")
	if !ok || isoCode.Tag.Get("maxminddb") != "iso_code" {
		t.Fatalf("countryRecord.Country.ISOCode field missing correct tag")
	}
	if _, ok := reflect.TypeOf(countryRecord{}).FieldByName("CountryCode"); ok {
		t.Fatal("countryRecord must not read the deprecated top-level country_code field")
	}

	result := &GeoIPResult{}
	applyCountryRecord(result, countryRecord{Country: struct {
		ISOCode string `maxminddb:"iso_code"`
	}{ISOCode: "GB"}})
	if result.CountryCode != "GB" {
		t.Errorf("CountryCode = %q, want GB", result.CountryCode)
	}
	applyCountryRecord(result, countryRecord{})
	if result.CountryCode != "" {
		t.Errorf("missing country.iso_code produced CountryCode = %q, want empty", result.CountryCode)
	}
}

func TestGeoIPDatabaseSourcesMatchAIMD(t *testing.T) {
	if ASNURL != "https://github.com/sapics/ip-location-db/releases/download/latest/origin-asn.mmdb" {
		t.Errorf("ASNURL = %q", ASNURL)
	}
	if CountryURL != "https://github.com/sapics/ip-location-db/releases/download/latest/user-country.mmdb" {
		t.Errorf("CountryURL = %q", CountryURL)
	}
	if CityURL != "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv4.mmdb" {
		t.Errorf("CityURL = %q", CityURL)
	}
	if CityURLv6 != "https://github.com/sapics/ip-location-db/releases/download/latest/dbip-city-ipv6.mmdb" {
		t.Errorf("CityURLv6 = %q", CityURLv6)
	}

	tests := []struct {
		path         string
		databaseType string
		address      string
	}{
		{"origin-asn.mmdb", "ASN (compat=GeoLite2-ASN)", "8.8.8.8"},
		{"user-country.mmdb", "Country (compat=GeoLite2-Country)", "8.8.8.8"},
		{"dbip-city-ipv4.mmdb", "city ipv4", "8.8.8.8"},
		{"dbip-city-ipv6.mmdb", "city ipv6", "2001:4860:4860::8888"},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			got, err := databaseValidationForPath(test.path + ".next")
			if err != nil {
				t.Fatalf("databaseValidationForPath() error = %v", err)
			}
			if got.databaseType != test.databaseType || got.address != test.address {
				t.Fatalf("databaseValidationForPath() = %+v, want type %q and address %q", got, test.databaseType, test.address)
			}
		})
	}
	for _, legacyPath := range []string{"iptoasn-asn.mmdb", "iptoasn-country.mmdb"} {
		if _, err := databaseValidationForPath(legacyPath); err == nil {
			t.Errorf("databaseValidationForPath(%q) accepted a non-canonical database", legacyPath)
		}
	}
}

func TestGeoIPLastUpdateUsesCanonicalDatabaseIDs(t *testing.T) {
	service := newTestService(t)
	if err := os.MkdirAll(service.dataDir, 0o755); err != nil {
		t.Fatalf("create GeoIP data directory: %v", err)
	}
	want := time.Now().UTC().Add(-time.Second).Truncate(time.Second)
	for _, database := range []string{"asn", "country", "city_ipv4", "city_ipv6"} {
		if err := writeLastUpdated(service.dataDir, database, want); err != nil {
			t.Fatalf("writeLastUpdated(%q): %v", database, err)
		}
	}
	if got := service.LastUpdate(); got.Before(want) {
		t.Fatalf("LastUpdate() = %s, want at or after %s", got, want)
	}
}

func TestMissingGeoIPSourceDegradesOnlyItsHealthCheck(t *testing.T) {
	service := newTestService(t)
	service.setSourceGone("country", true)
	registry := health.NewRegistry()
	service.RegisterHealthChecks(registry)
	registry.Refresh()

	for _, check := range registry.Snapshot() {
		if check.Key == "geoip_country" {
			if check.Status != health.StatusDegraded {
				t.Fatalf("missing source health = %q, want %q", check.Status, health.StatusDegraded)
			}
			return
		}
	}
	t.Fatal("geoip_country health check was not registered")
}

func TestRecoveredGeoIPSourceClearsDegradedState(t *testing.T) {
	service := newTestService(t)
	service.setUpdateFailed("country", true)
	service.setSourceGone("country", true)

	service.setDatabaseAvailable("country")

	service.mu.RLock()
	defer service.mu.RUnlock()
	if service.updateFailed["country"] || service.sourceGone["country"] {
		t.Fatalf("recovered country source retained failure state: updateFailed=%t sourceGone=%t", service.updateFailed["country"], service.sourceGone["country"])
	}
}

func TestGeoIPUpstreamDownloads(t *testing.T) {
	if os.Getenv("VIDVEIL_TEST_GEOIP_UPSTREAM") != "1" {
		t.Skip("set VIDVEIL_TEST_GEOIP_UPSTREAM=1 to verify live GeoIP release downloads")
	}
	projectTempDir := os.Getenv("PROJECT_TMP_DIR")
	if projectTempDir == "" {
		t.Fatal("PROJECT_TMP_DIR must be set to the project-scoped temporary directory")
	}
	runsDir := filepath.Join(projectTempDir, "runs")
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		t.Fatalf("create project test runs directory: %v", err)
	}
	root, err := os.MkdirTemp(runsDir, "geoip-upstream-")
	if err != nil {
		t.Fatalf("create project temp directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove project temp directory: %v", err)
		}
	})

	cfg := config.DefaultAppConfig()
	cfg.Runtime.DataDir = filepath.Join(root, "data")
	cfg.Runtime.TestMode = false
	service := NewGeoIPService(cfg)
	if err := service.Initialize(); err != nil {
		t.Fatalf("Initialize() with upstream datasets: %v", err)
	}
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Errorf("close GeoIP readers: %v", err)
		}
	})
	if service.asnDB == nil || service.countryDB == nil || service.cityDB == nil || service.cityDBv6 == nil {
		t.Fatalf("upstream databases are unavailable: ASN=%t Country=%t CityIPv4=%t CityIPv6=%t", service.asnDB != nil, service.countryDB != nil, service.cityDB != nil, service.cityDBv6 != nil)
	}
	for _, database := range []string{"asn", "country", "city_ipv4", "city_ipv6"} {
		if _, err := lastUpdated(service.dataDir, database); err != nil {
			t.Errorf("missing %s update marker: %v", database, err)
		}
	}
}

func TestCityRecordUsesIPLocationDBFlatFields(t *testing.T) {
	type expectedField struct {
		name string
		tag  string
	}
	fields := []expectedField{
		{"City", "city"},
		{"CountryCode", "country_code"},
		{"State1", "state1"},
		{"State2", "state2"},
		{"Postcode", "postcode"},
		{"Latitude", "latitude"},
		{"Longitude", "longitude"},
		{"Timezone", "timezone"},
	}
	typ := reflect.TypeOf(cityRecord{})
	for _, expected := range fields {
		field, ok := typ.FieldByName(expected.name)
		if !ok {
			t.Errorf("cityRecord is missing %s", expected.name)
			continue
		}
		if got := field.Tag.Get("maxminddb"); got != expected.tag {
			t.Errorf("cityRecord.%s tag = %q, want %q", expected.name, got, expected.tag)
		}
	}
}

func TestApplyCityRecordMapsFlatFields(t *testing.T) {
	result := &GeoIPResult{}
	applyCityRecord(result, cityRecord{
		City:        "London",
		CountryCode: "GB",
		State1:      "England",
		State2:      "Greater London",
		Postcode:    "SW1A",
		Latitude:    51.501,
		Longitude:   -0.142,
		Timezone:    "Europe/London",
	})

	want := GeoIPResult{
		CountryCode: "GB",
		City:        "London",
		Region:      "England",
		Postal:      "SW1A",
		Latitude:    51.501,
		Longitude:   -0.142,
		Timezone:    "Europe/London",
	}
	if *result != want {
		t.Errorf("mapped GeoIPResult = %+v, want %+v", *result, want)
	}
}

func TestApplyCityRecordUsesSecondStateWhenFirstIsEmpty(t *testing.T) {
	result := &GeoIPResult{}
	applyCityRecord(result, cityRecord{State2: "Region"})
	if result.Region != "Region" {
		t.Errorf("Region = %q, want Region", result.Region)
	}
}
