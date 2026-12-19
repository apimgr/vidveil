// SPDX-License-Identifier: MIT
package cve

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

type nvdTestRoundTripper func(*http.Request) (*http.Response, error)

func (f nvdTestRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func newCVEServiceForTest(t *testing.T, cfg *config.AppConfig) *CVEService {
	t.Helper()
	cfg.Runtime.DataDir = t.TempDir()
	cfg.Runtime.TestMode = true
	service := NewCVEService(cfg)
	if err := service.Initialize(); err != nil {
		t.Fatalf("initialize CVE service: %v", err)
	}
	return service
}

func nvdTestClient(server *httptest.Server) *http.Client {
	base, _ := url.Parse(server.URL)
	return &http.Client{Timeout: 5 * time.Minute, Transport: nvdTestRoundTripper(func(request *http.Request) (*http.Response, error) {
		clone := request.Clone(request.Context())
		target := *request.URL
		target.Scheme = base.Scheme
		target.Host = base.Host
		clone.URL = &target
		return http.DefaultTransport.RoundTrip(clone)
	})}
}

func nvdTestRecord(id string) string {
	return fmt.Sprintf(`{"id":%q,"published":"2024-01-01T00:00:00Z","lastModified":"2024-01-02T00:00:00Z","descriptions":[{"lang":"en","value":"test vulnerability"}],"metrics":{"cvssMetricV31":[{"cvssData":{"baseScore":7.5}}]},"references":[{"url":"https://example.test/%s"}],"configurations":[{"nodes":[{"cpeMatch":[{"criteria":"cpe:2.3:a:example:product:*:*:*:*:*:*:*:*"}]}]}]}`, id, id)
}

func TestParseNVDRecordAcceptsTimestampWithoutZone(t *testing.T) {
	record := nvdTestRecord("CVE-2024-0001")
	record = strings.ReplaceAll(record, `"2024-01-01T00:00:00Z"`, `"2024-01-01T00:00:00.000"`)
	record = strings.ReplaceAll(record, `"2024-01-02T00:00:00Z"`, `"2024-01-02T00:00:00.000"`)
	item, err := parseNVDRecord(json.RawMessage(record))
	if err != nil {
		t.Fatalf("parseNVDRecord() error = %v", err)
	}
	if item.Published.Location() != time.UTC || item.Modified.Location() != time.UTC {
		t.Fatalf("parsed timestamps are not UTC: published=%s modified=%s", item.Published.Location(), item.Modified.Location())
	}
}

func TestParseNVDRecordAcceptsTimestampOffset(t *testing.T) {
	record := nvdTestRecord("CVE-2024-0001")
	record = strings.ReplaceAll(record, `"2024-01-01T00:00:00Z"`, `"2024-01-01T01:00:00+01:00"`)
	item, err := parseNVDRecord(json.RawMessage(record))
	if err != nil {
		t.Fatalf("parseNVDRecord() error = %v", err)
	}
	want := time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC)
	if !item.Published.Equal(want) {
		t.Fatalf("Published = %s, want %s", item.Published, want)
	}
}

func writeNVDTestFile(t *testing.T, svc *CVEService, records ...string) []byte {
	t.Helper()
	content := []byte("[" + records[0])
	for _, record := range records[1:] {
		content = append(content, ',')
		content = append(content, record...)
	}
	content = append(content, ']')
	if err := os.MkdirAll(svc.dataDir, 0o755); err != nil {
		t.Fatalf("create CVE data directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(svc.dataDir, "nvd.json"), content, 0o600); err != nil {
		t.Fatalf("write cached NVD data: %v", err)
	}
	return content
}

func TestNVDUpdatePaginatesAndStoresRawCVEObjects(t *testing.T) {
	first, second := nvdTestRecord("CVE-2024-0001"), nvdTestRecord("CVE-2024-0002")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("resultsPerPage") != "2000" {
			t.Errorf("resultsPerPage = %q, want 2000", r.URL.Query().Get("resultsPerPage"))
		}
		if r.URL.Query().Has("lastModStartDate") || r.URL.Query().Has("lastModEndDate") {
			t.Errorf("first run unexpectedly sent incremental filters: %s", r.URL.RawQuery)
		}
		start, err := strconv.Atoi(r.URL.Query().Get("startIndex"))
		if err != nil {
			t.Errorf("invalid startIndex: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if start == 0 {
			_, _ = fmt.Fprintf(w, `{"resultsPerPage":2000,"startIndex":0,"totalResults":2,"vulnerabilities":[{"cve":%s}]}`, first)
			return
		}
		if start == 1 {
			_, _ = fmt.Fprintf(w, `{"resultsPerPage":2000,"startIndex":1,"totalResults":2,"vulnerabilities":[{"cve":%s}]}`, second)
			return
		}
		t.Errorf("unexpected startIndex %d", start)
	}))
	defer server.Close()

	cfg := config.DefaultAppConfig()
	svc := newCVEServiceForTest(t, cfg)
	svc.httpClient = nvdTestClient(server)
	svc.requestInterval = time.Nanosecond
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("Update(): %v", err)
	}
	if _, ok := svc.GetCVE("CVE-2024-0001"); !ok {
		t.Fatal("first NVD record is not searchable")
	}
	if item, ok := svc.GetCVE("CVE-2024-0002"); !ok || item.Severity != "HIGH" || len(item.CPEs) != 1 {
		t.Fatalf("second NVD record = %+v, present=%t", item, ok)
	}
	stored, err := os.ReadFile(filepath.Join(svc.dataDir, "nvd.json"))
	if err != nil {
		t.Fatalf("read stored NVD array: %v", err)
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(stored, &raw); err != nil || len(raw) != 2 {
		t.Fatalf("stored NVD data is not a two-record raw CVE array: len=%d err=%v", len(raw), err)
	}
	if !svc.LastUpdate().After(time.Now().Add(-time.Minute)) {
		t.Fatalf("successful update marker is missing or stale: %s", svc.LastUpdate())
	}
}

func TestNVDUpdateSkipsInvalidRecordsWhenPageHasValidRecords(t *testing.T) {
	valid := nvdTestRecord("CVE-2024-0001")
	invalid := strings.ReplaceAll(nvdTestRecord("CVE-2024-0002"), "2024-01-01T00:00:00Z", "invalid")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"resultsPerPage":2000,"startIndex":0,"totalResults":2,"vulnerabilities":[{"cve":%s},{"cve":%s}]}`, valid, invalid)
	}))
	defer server.Close()

	cfg := config.DefaultAppConfig()
	svc := newCVEServiceForTest(t, cfg)
	svc.httpClient = nvdTestClient(server)
	svc.requestInterval = time.Nanosecond
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if _, ok := svc.GetCVE("CVE-2024-0001"); !ok {
		t.Fatal("valid record was not loaded")
	}
	if _, ok := svc.GetCVE("CVE-2024-0002"); ok {
		t.Fatal("invalid record was stored")
	}
}

func TestNVDUpdateUsesAPIKeyAndIncrementalWindow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("apiKey") != "test-key" {
			t.Errorf("NVD apiKey header = %q", r.Header.Get("apiKey"))
		}
		if r.URL.Query().Get("lastModStartDate") == "" || r.URL.Query().Get("lastModEndDate") == "" {
			t.Errorf("incremental NVD filters missing: %s", r.URL.RawQuery)
		}
		_, _ = fmt.Fprintf(w, `{"resultsPerPage":2000,"startIndex":0,"totalResults":0,"vulnerabilities":[]}`)
	}))
	defer server.Close()

	cfg := config.DefaultAppConfig()
	cfg.Data.CVE.APIKey = "test-key"
	svc := newCVEServiceForTest(t, cfg)
	svc.httpClient = nvdTestClient(server)
	svc.requestInterval = time.Nanosecond
	writeNVDTestFile(t, svc, nvdTestRecord("CVE-2024-0100"))
	if err := os.WriteFile(filepath.Join(svc.dataDir, ".last_updated"), []byte(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)), 0o600); err != nil {
		t.Fatalf("write prior update marker: %v", err)
	}
	if err := svc.loadCVEData(filepath.Join(svc.dataDir, "nvd.json")); err != nil {
		t.Fatalf("load prior NVD cache: %v", err)
	}
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("incremental Update(): %v", err)
	}
	if _, ok := svc.GetCVE("CVE-2024-0100"); !ok {
		t.Fatal("incremental update discarded an unchanged CVE")
	}
}

func TestNVDUpdateFailurePreservesLastKnownGoodData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	cfg := config.DefaultAppConfig()
	svc := newCVEServiceForTest(t, cfg)
	svc.httpClient = nvdTestClient(server)
	original := writeNVDTestFile(t, svc, nvdTestRecord("CVE-2024-0200"))
	oldMarker := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	if err := os.WriteFile(filepath.Join(svc.dataDir, ".last_updated"), []byte(oldMarker.Format(time.RFC3339)), 0o600); err != nil {
		t.Fatalf("write prior marker: %v", err)
	}
	if err := svc.loadCVEData(filepath.Join(svc.dataDir, "nvd.json")); err != nil {
		t.Fatalf("load prior dataset: %v", err)
	}
	if err := svc.Update(context.Background()); err == nil {
		t.Fatal("Update() succeeded after NVD returned 503")
	}
	got, err := os.ReadFile(filepath.Join(svc.dataDir, "nvd.json"))
	if err != nil || string(got) != string(original) {
		t.Fatalf("failed update changed nvd.json: err=%v", err)
	}
	if !svc.updateFailed {
		t.Fatal("failed update did not degrade dataset health")
	}
	if _, ok := svc.GetCVE("CVE-2024-0200"); !ok {
		t.Fatal("failed update discarded the last-known-good in-memory record")
	}
	if !svc.LastUpdate().Equal(oldMarker) {
		t.Fatalf("failed update changed marker to %s, want %s", svc.LastUpdate(), oldMarker)
	}
}

func TestNVDPaginationFailureDoesNotInstallPartialData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.Atoi(r.URL.Query().Get("startIndex"))
		if start == 0 {
			_, _ = fmt.Fprintf(w, `{"resultsPerPage":2000,"startIndex":0,"totalResults":2,"vulnerabilities":[{"cve":%s}]}`, nvdTestRecord("CVE-2024-0300"))
			return
		}
		_, _ = fmt.Fprint(w, `{"resultsPerPage":2000,"startIndex":1,"totalResults":2,"vulnerabilities":[]}`)
	}))
	defer server.Close()
	cfg := config.DefaultAppConfig()
	svc := newCVEServiceForTest(t, cfg)
	svc.httpClient = nvdTestClient(server)
	svc.requestInterval = time.Nanosecond
	if err := svc.Update(context.Background()); err == nil {
		t.Fatal("Update() accepted incomplete pagination")
	}
	if _, err := os.Stat(filepath.Join(svc.dataDir, "nvd.json")); !os.IsNotExist(err) {
		t.Fatalf("partial NVD data was installed: stat error=%v", err)
	}
}
