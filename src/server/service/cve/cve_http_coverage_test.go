// SPDX-License-Identifier: MIT
package cve

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

type nvdTestRoundTripper func(*http.Request) (*http.Response, error)

func (f nvdTestRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func newCVEServiceForTest(t *testing.T, cfg *config.AppConfig) *CVEService {
	t.Helper()
	cfg.Runtime.DataDir = t.TempDir()
	cfg.Runtime.CacheDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfg.Runtime.CacheDir, "tmp"), 0o700); err != nil {
		t.Fatalf("create cache temporary directory: %v", err)
	}
	cfg.Runtime.TestMode = true
	service := NewCVEService(cfg)
	if err := service.Initialize(); err != nil {
		t.Fatalf("initialize CVE service: %v", err)
	}
	return service
}

func nvdTestClient(server *httptest.Server) *http.Client {
	base, _ := url.Parse(server.URL)
	return &http.Client{Timeout: nvdFeedTimeout, Transport: nvdTestRoundTripper(func(request *http.Request) (*http.Response, error) {
		clone := request.Clone(request.Context())
		target := *request.URL
		target.Scheme, target.Host = base.Scheme, base.Host
		clone.URL = &target
		return http.DefaultTransport.RoundTrip(clone)
	})}
}

func nvdTestRecord(id string) string {
	return fmt.Sprintf(`{"id":%q,"published":"2024-01-01T00:00:00Z","lastModified":"2024-01-02T00:00:00Z","descriptions":[{"lang":"en","value":"test vulnerability"}],"metrics":{"cvssMetricV31":[{"cvssData":{"baseScore":7.5}}]},"references":[{"url":"https://example.test/%s"}],"configurations":[{"nodes":[{"cpeMatch":[{"criteria":"cpe:2.3:a:example:product:*:*:*:*:*:*:*:*"}]}]}]}`, id, id)
}

func nvdTestFeed(t *testing.T, records ...string) ([]byte, string) {
	t.Helper()
	items := make([]json.RawMessage, 0, len(records))
	for _, record := range records {
		items = append(items, json.RawMessage(`{"cve":`+record+`}`))
	}
	data, err := json.Marshal(struct {
		Format          string            `json:"format"`
		Version         string            `json:"version"`
		Vulnerabilities []json.RawMessage `json:"vulnerabilities"`
	}{Format: "NVD_CVE", Version: "2.0", Vulnerabilities: items})
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	return compressed.Bytes(), hex.EncodeToString(digest[:])
}

func nvdFeedServer(t *testing.T, feeds map[string][]byte, failMeta *string) (*httptest.Server, *sync.Map) {
	t.Helper()
	counts := &sync.Map{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Header.Get("apiKey") != "" {
			t.Errorf("NVD feed request unexpectedly sent an API key")
		}
		base := filepath.Base(request.URL.Path)
		name := strings.TrimSuffix(strings.TrimPrefix(base, "nvdcve-2.0-"), ".json.gz")
		suffix := ".gz"
		if strings.HasSuffix(base, ".meta") {
			name = strings.TrimSuffix(strings.TrimPrefix(base, "nvdcve-2.0-"), ".meta")
			suffix = ".meta"
		}
		key := name + suffix
		value, _ := counts.LoadOrStore(key, new(int))
		counter := value.(*int)
		*counter++
		if suffix == ".meta" && failMeta != nil && *failMeta == name {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		compressed, exists := feeds[name]
		if !exists {
			compressed, exists = feeds["default"]
		}
		if !exists {
			http.NotFound(w, request)
			return
		}
		if suffix == ".gz" {
			_, _ = w.Write(compressed)
			return
		}
		reader, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			t.Errorf("open generated test feed: %v", err)
			return
		}
		data, err := io.ReadAll(reader)
		_ = reader.Close()
		if err != nil {
			t.Errorf("read generated test feed: %v", err)
			return
		}
		digest := sha256.Sum256(data)
		_, _ = fmt.Fprintf(w, "lastModifiedDate: 2026-12-24T00:00:00Z\nsize: %d\ngzSize: %d\nsha256: %s\n", len(data), len(compressed), hex.EncodeToString(digest[:]))
	}))
	return server, counts
}

func nvdRequestCount(counts *sync.Map, key string) int {
	value, ok := counts.Load(key)
	if !ok {
		return 0
	}
	return *value.(*int)
}

func TestParseNVDRecordAcceptsNVDTimestamps(t *testing.T) {
	withoutZone := strings.ReplaceAll(nvdTestRecord("CVE-2024-0001"), `"2024-01-01T00:00:00Z"`, `"2024-01-01T00:00:00.000"`)
	item, err := parseNVDRecord(json.RawMessage(withoutZone))
	if err != nil || item.Published.Location() != time.UTC {
		t.Fatalf("parse NVD timestamp without zone: item=%+v err=%v", item, err)
	}
	withOffset := strings.ReplaceAll(nvdTestRecord("CVE-2024-0001"), `"2024-01-01T00:00:00Z"`, `"2024-01-01T01:00:00+01:00"`)
	item, err = parseNVDRecord(json.RawMessage(withOffset))
	if err != nil || !item.Published.Equal(time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("parse NVD timestamp with offset: item=%+v err=%v", item, err)
	}
}

func TestNVDUpdateDownloadsAndCachesVerifiedJSON20Feeds(t *testing.T) {
	compressed, _ := nvdTestFeed(t, nvdTestRecord("CVE-2024-0001"))
	server, _ := nvdFeedServer(t, map[string][]byte{"default": compressed, "modified": compressed}, nil)
	defer server.Close()
	svc := newCVEServiceForTest(t, config.DefaultAppConfig())
	svc.httpClient = nvdTestClient(server)
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("Update(): %v", err)
	}
	if item, ok := svc.GetCVE("CVE-2024-0001"); !ok || item.Severity != "HIGH" || len(item.CPEs) != 1 {
		t.Fatalf("loaded CVE = %+v, present=%t", item, ok)
	}
	for _, path := range []string{
		filepath.Join(svc.dataDir, "nvd.json"),
		filepath.Join(svc.dataDir, ".modified.sha256"),
		filepath.Join(svc.dataDir, "feeds", "2002.json.gz"),
		filepath.Join(svc.dataDir, "feeds", "modified.json.gz"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected verified output %s: %v", path, err)
		}
	}
	if !svc.LastUpdate().After(time.Now().Add(-time.Minute)) {
		t.Fatalf("successful update marker is missing or stale: %s", svc.LastUpdate())
	}
}

func TestNVDUpdateMergesModifiedFeedAndSkipsUnchangedDownload(t *testing.T) {
	first, _ := nvdTestFeed(t, nvdTestRecord("CVE-2024-0001"))
	feeds := map[string][]byte{"default": first, "modified": first}
	server, counts := nvdFeedServer(t, feeds, nil)
	defer server.Close()
	svc := newCVEServiceForTest(t, config.DefaultAppConfig())
	svc.httpClient = nvdTestClient(server)
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("initial Update(): %v", err)
	}
	second, _ := nvdTestFeed(t, nvdTestRecord("CVE-2024-0002"))
	feeds["modified"] = second
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("modified Update(): %v", err)
	}
	if _, ok := svc.GetCVE("CVE-2024-0001"); !ok {
		t.Fatal("modified update discarded an unchanged CVE")
	}
	if _, ok := svc.GetCVE("CVE-2024-0002"); !ok {
		data, _ := os.ReadFile(filepath.Join(svc.dataDir, "nvd.json"))
		hash, _ := os.ReadFile(filepath.Join(svc.dataDir, ".modified.sha256"))
		t.Fatalf("modified feed CVE was not merged: nvd=%s applied_hash=%q", data, hash)
	}
	before := nvdRequestCount(counts, "modified.gz")
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("unchanged Update(): %v", err)
	}
	after := nvdRequestCount(counts, "modified.gz")
	if after != before {
		t.Fatalf("unchanged modified feed was downloaded: before=%d after=%d", before, after)
	}
}

func TestNVDUpdateRecoversYearFeedAfterSevenDayGap(t *testing.T) {
	first, _ := nvdTestFeed(t, nvdTestRecord("CVE-2024-0001"))
	feeds := map[string][]byte{"default": first, "modified": first}
	server, counts := nvdFeedServer(t, feeds, nil)
	defer server.Close()
	svc := newCVEServiceForTest(t, config.DefaultAppConfig())
	svc.httpClient = nvdTestClient(server)
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("initial Update(): %v", err)
	}
	initialYearDownloads := nvdRequestCount(counts, "2002.gz")
	initialOtherYearDownloads := nvdRequestCount(counts, "2003.gz")
	second, _ := nvdTestFeed(t, nvdTestRecord("CVE-2024-0002"))
	feeds["2002"] = second
	stale := time.Now().UTC().Add(-8 * 24 * time.Hour).Format(time.RFC3339)
	if err := os.WriteFile(filepath.Join(svc.dataDir, ".last_updated"), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.Update(context.Background()); err != nil {
		t.Fatalf("gap recovery Update(): %v", err)
	}
	if _, ok := svc.GetCVE("CVE-2024-0002"); !ok {
		t.Fatal("changed year feed was not loaded during gap recovery")
	}
	updatedYearDownloads := nvdRequestCount(counts, "2002.gz")
	updatedOtherYearDownloads := nvdRequestCount(counts, "2003.gz")
	if updatedYearDownloads != initialYearDownloads+1 {
		t.Fatalf("changed year feed downloads = %d, want %d", updatedYearDownloads, initialYearDownloads+1)
	}
	if updatedOtherYearDownloads != initialOtherYearDownloads {
		t.Fatalf("unchanged year feed downloads = %d, want %d", updatedOtherYearDownloads, initialOtherYearDownloads)
	}
}

func TestNVDUpdateFailurePreservesLastKnownGoodData(t *testing.T) {
	compressed, _ := nvdTestFeed(t, nvdTestRecord("CVE-2024-0001"))
	fail := "modified"
	server, counts := nvdFeedServer(t, map[string][]byte{"default": compressed, "modified": compressed}, &fail)
	defer server.Close()
	svc := newCVEServiceForTest(t, config.DefaultAppConfig())
	svc.httpClient = nvdTestClient(server)
	original := []byte("[{\"id\":\"CVE-2024-0001\",\"published\":\"2024-01-01T00:00:00Z\",\"lastModified\":\"2024-01-02T00:00:00Z\"}]")
	if err := os.WriteFile(filepath.Join(svc.dataDir, "nvd.json"), original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svc.dataDir, ".last_updated"), []byte(time.Now().UTC().Format(time.RFC3339)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.loadCVEData(filepath.Join(svc.dataDir, "nvd.json")); err != nil {
		t.Fatal(err)
	}
	if err := svc.Update(context.Background()); err == nil {
		count, _ := counts.Load("modified.meta")
		t.Fatalf("Update() succeeded after NVD returned 503; metadata requests=%v", count)
	}
	got, err := os.ReadFile(filepath.Join(svc.dataDir, "nvd.json"))
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("failed update changed nvd.json: err=%v", err)
	}
}

func TestNVDUpdateRejectsBadFeedChecksum(t *testing.T) {
	compressed, digest := nvdTestFeed(t, nvdTestRecord("CVE-2024-0001"))
	corrupt := append([]byte(nil), compressed...)
	corrupt[len(corrupt)-1] ^= 0xff
	if err := verifyNVDGzipBytes(corrupt, digest); err == nil {
		t.Fatal("verifyNVDGzipBytes accepted a corrupt gzip feed")
	}
}

func TestNVDFetchMarksPermanentHTTPFailures(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusMethodNotAllowed, http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(status)
			}))
			defer server.Close()
			svc := newCVEServiceForTest(t, config.DefaultAppConfig())
			_, err := svc.fetchNVDURL(context.Background(), server.Client(), server.URL, 0)
			var permanent *nvdPermanentFailure
			var statusErr *nvdHTTPError
			if !errors.As(err, &permanent) || !errors.As(err, &statusErr) || statusErr.statusCode != status {
				t.Fatalf("fetchNVDURL() error = %v, want permanent HTTP %d", err, status)
			}
		})
	}
}

func TestNVDFetchRetriesRetryableHTTPStatuses(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) < 3 {
			writer.Header().Set("Retry-After", "0")
			writer.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = writer.Write([]byte("ready"))
	}))
	defer server.Close()
	svc := newCVEServiceForTest(t, config.DefaultAppConfig())
	got, err := svc.fetchNVDURL(context.Background(), server.Client(), server.URL, 0)
	if err != nil || string(got) != "ready" || requests.Load() != 3 {
		t.Fatalf("fetchNVDURL() = (%q, %v), requests=%d; want ready after 3 requests", got, err, requests.Load())
	}
}

func TestParseNVDRetryAfterDistinguishesMissingFromZero(t *testing.T) {
	if got, ok := parseNVDRetryAfter(""); ok || got != 0 {
		t.Fatalf("parseNVDRetryAfter(empty) = (%s, %t), want (0, false)", got, ok)
	}
	if got, ok := parseNVDRetryAfter("0"); !ok || got != 0 {
		t.Fatalf("parseNVDRetryAfter(0) = (%s, %t), want (0, true)", got, ok)
	}
}

func TestNVDTransientFailureClearsPriorPermanentHealthState(t *testing.T) {
	service := newCVEServiceForTest(t, config.DefaultAppConfig())
	service.sourceGone = true
	service.httpClient = &http.Client{Transport: nvdTestRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("failure"))}, nil
	})}
	if err := service.Update(context.Background()); err == nil {
		t.Fatal("Update() succeeded after a transient NVD failure")
	}
	service.mu.RLock()
	defer service.mu.RUnlock()
	if service.sourceGone || !service.updateFailed {
		t.Fatalf("NVD health flags after transient failure: sourceGone=%t updateFailed=%t; want false/true", service.sourceGone, service.updateFailed)
	}
}

func TestNVDModifiedMarkerFailureRestoresLastGoodDataAndTimestamp(t *testing.T) {
	dir := t.TempDir()
	filename := filepath.Join(dir, "nvd.json")
	previousData := []byte("[]\n")
	previousTimestamp := "2026-01-02T03:04:05Z\n"
	if err := os.WriteFile(filename, previousData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".last_updated"), []byte(previousTimestamp), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".modified.sha256"), 0o700); err != nil {
		t.Fatal(err)
	}
	record := json.RawMessage(nvdTestRecord("CVE-2024-0001"))
	state := nvdUpdateState{records: map[string]json.RawMessage{"CVE-2024-0001": record}, previousData: previousData, hadPreviousData: true}
	svc := newCVEServiceForTest(t, config.DefaultAppConfig())
	svc.dataDir = dir
	err := svc.persistNVDUpdate(filename, time.Now().UTC(), state, "new-hash", &nvdSkippedRecords{})
	if err == nil {
		t.Fatal("persistNVDUpdate() succeeded with a directory at the modified hash path")
	}
	gotData, readErr := os.ReadFile(filename)
	if readErr != nil || !bytes.Equal(gotData, previousData) {
		t.Fatalf("nvd.json after marker failure = (%q, %v), want previous data", gotData, readErr)
	}
	gotTimestamp, readErr := os.ReadFile(filepath.Join(dir, ".last_updated"))
	if readErr != nil || string(gotTimestamp) != previousTimestamp {
		t.Fatalf(".last_updated after marker failure = (%q, %v), want previous timestamp", gotTimestamp, readErr)
	}
}

func TestDefaultTrivyRegistrySource(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", "ghcr.io:443"); err != nil {
		t.Skipf("Trivy registry source check skipped: network unavailable: %v", err)
	}
	ref, err := name.ParseReference(config.DefaultAppConfig().Data.Trivy.Source, name.WeakValidation)
	if err != nil {
		t.Fatalf("parse default Trivy source: %v", err)
	}
	if _, err := remote.Image(ref, remote.WithContext(ctx)); err != nil {
		var registryErr *transport.Error
		if errors.As(err, &registryErr) {
			switch registryErr.StatusCode {
			case http.StatusNotFound, http.StatusGone:
				t.Fatalf("default Trivy source is permanently unavailable: HTTP %d for %s", registryErr.StatusCode, ref.Name())
			case http.StatusUnauthorized, http.StatusForbidden:
				t.Skipf("Trivy registry source check skipped: registry credentials are unavailable (HTTP %d)", registryErr.StatusCode)
			case http.StatusMethodNotAllowed, http.StatusNotImplemented:
				t.Skipf("Trivy registry source check skipped: registry does not support the runtime OCI read method (HTTP %d)", registryErr.StatusCode)
			}
		}
		t.Fatalf("read default Trivy registry manifest: %v", err)
	}
}
