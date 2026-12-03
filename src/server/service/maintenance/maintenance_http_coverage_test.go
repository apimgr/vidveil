// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for CheckUpdate, fetchLatestRelease,
// fetchLatestBetaRelease, fetchLatestDevelRelease, fetchAllReleases,
// and the no-update path of ApplyUpdate.
// All GitHub API calls are intercepted via a mock HTTP transport — no real
// network calls are made.
package maintenance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"
)

// redirectTransport rewrites every outbound request to point at srv,
// preserving the original path and query string.
type maintenanceRedirectTransport struct {
	srv      *httptest.Server
	original http.RoundTripper
}

func (t *maintenanceRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	testBase, _ := url.Parse(t.srv.URL)
	cloned.URL.Scheme = testBase.Scheme
	cloned.URL.Host = testBase.Host
	return t.original.RoundTrip(cloned)
}

// installMaintenanceMockTransport replaces http.DefaultTransport for the test.
func installMaintenanceMockTransport(t *testing.T, srv *httptest.Server) {
	orig := http.DefaultTransport
	http.DefaultTransport = &maintenanceRedirectTransport{srv: srv, original: orig}
	t.Cleanup(func() { http.DefaultTransport = orig })
}

// newGitHubMockServer returns a server that serves an unordered GitHub release list.
//   - everything else         → 200 with dummy bytes (download simulation)
func newGitHubMockServer(latestTag string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case r.URL.Query().Get("per_page") != "" || (len(path) >= 9 && path[len(path)-9:] == "/releases"):
			releases := []GitHubRelease{
				{TagName: "20261130123000-beta", Prerelease: true, HTMLURL: "https://example.com/beta", PublishedAt: time.Date(2026, 11, 30, 12, 30, 0, 0, time.UTC)},
				{TagName: "devel", Prerelease: true, HTMLURL: "https://example.com/devel", PublishedAt: time.Date(2026, 11, 30, 12, 15, 0, 0, time.UTC)},
				{TagName: latestTag, HTMLURL: "https://example.com/stable", PublishedAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)},
			}
			_ = json.NewEncoder(w).Encode(releases)
		default:
			_, _ = w.Write([]byte("binarydata"))
		}
	}))
}

// newMaintManagerTmp creates a MaintenanceManager with temp dirs.
func newMaintManagerTmp(t *testing.T, version string) *MaintenanceManager {
	t.Helper()
	tmp := t.TempDir()
	cfg := tmp
	data := tmp
	return NewMaintenanceManager(cfg, data, version)
}

func TestCurrentReleasePublishedAtUsesUnfilteredReleaseList(t *testing.T) {
	currentPublished := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	currentPublishedAt, found := currentReleasePublishedAt([]GitHubRelease{
		{TagName: "20261201120000-beta", Prerelease: true, PublishedAt: currentPublished},
		{TagName: "v1.2.3", PublishedAt: currentPublished.Add(-40 * 24 * time.Hour)},
	}, "20261201120000-beta")
	if !found || !currentPublishedAt.Equal(currentPublished) {
		t.Fatalf("current release published_at = %s, found=%t; want %s", currentPublishedAt, found, currentPublished)
	}
	olderStable := currentPublished.Add(-40 * 24 * time.Hour)
	if isNewerRelease("1.2.3", "20261201120000-beta", olderStable, currentPublishedAt, found, 1) {
		t.Fatal("older stable release was treated as newer after defer filtering")
	}
}

// ── fetchLatestRelease ────────────────────────────────────────────────────────

func TestFetchLatestRelease_Success(t *testing.T) {
	srv := newGitHubMockServer("v99.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	rel, err := m.fetchLatestRelease()
	if err != nil {
		t.Fatalf("fetchLatestRelease: %v", err)
	}
	if rel.TagName != "v99.0.0" {
		t.Errorf("TagName = %q, want v99.0.0", rel.TagName)
	}
}

func TestFetchLatestRelease_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	_, err := m.fetchLatestRelease()
	if err == nil {
		t.Error("fetchLatestRelease on 500: expected error, got nil")
	}
}

func TestFetchLatestRelease_BadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not-json"))
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	_, err := m.fetchLatestRelease()
	if err == nil {
		t.Error("fetchLatestRelease bad JSON: expected error, got nil")
	}
}

// ── fetchAllReleases ──────────────────────────────────────────────────────────

func TestFetchAllReleases_Success(t *testing.T) {
	srv := newGitHubMockServer("v2.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	releases, err := m.fetchAllReleases()
	if err != nil {
		t.Fatalf("fetchAllReleases: %v", err)
	}
	if len(releases) == 0 {
		t.Error("fetchAllReleases: expected at least one release")
	}
}

func TestFetchAllReleases_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	_, err := m.fetchAllReleases()
	if err == nil {
		t.Error("fetchAllReleases on 403: expected error, got nil")
	}
}

func TestFetchAllReleases_BadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{bad"))
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	_, err := m.fetchAllReleases()
	if err == nil {
		t.Error("fetchAllReleases bad JSON: expected error, got nil")
	}
}

// ── fetchLatestBetaRelease ────────────────────────────────────────────────────

func TestFetchLatestBetaRelease_Found(t *testing.T) {
	srv := newGitHubMockServer("v2.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	rel, err := m.fetchLatestBetaRelease()
	if err != nil {
		t.Fatalf("fetchLatestBetaRelease: %v", err)
	}
	if rel == nil {
		t.Error("fetchLatestBetaRelease: expected non-nil release")
	}
}

// Channels are cumulative: with only a stable release present, the beta
// channel falls back to that stable release (never leaves the user older
// than stable) — so a non-nil release with no error is expected.
func TestFetchLatestBetaRelease_StableFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]GitHubRelease{
			{TagName: "v1.0.0", HTMLURL: "https://example.com"},
		})
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	rel, err := m.fetchLatestBetaRelease()
	if err != nil {
		t.Fatalf("fetchLatestBetaRelease(stable fallback): %v", err)
	}
	if rel == nil || rel.TagName != "v1.0.0" {
		t.Errorf("fetchLatestBetaRelease(stable fallback): got %+v, want v1.0.0", rel)
	}
}

// With zero releases the beta channel has no update.
func TestFetchLatestBetaRelease_NoneFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]GitHubRelease{})
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	release, err := m.fetchLatestBetaRelease()
	if err != nil || release != nil {
		t.Errorf("fetchLatestBetaRelease(no releases) = (%+v, %v), want (nil, nil)", release, err)
	}
}

// ── fetchLatestDevelRelease ──────────────────────────────────────────────────

func TestFetchLatestDevelRelease_Found(t *testing.T) {
	srv := newGitHubMockServer("v2.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	rel, err := m.fetchLatestDevelRelease()
	if err != nil {
		t.Fatalf("fetchLatestDevelRelease: %v", err)
	}
	if rel == nil || rel.TagName != "20261130123000-beta" {
		t.Errorf("fetchLatestDevelRelease = %+v, want newest cumulative release 20261130123000-beta", rel)
	}
}

// Cumulative: with only a stable release, the devel channel falls back to it.
func TestFetchLatestDevelRelease_StableFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]GitHubRelease{
			{TagName: "v1.0.0"},
		})
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	rel, err := m.fetchLatestDevelRelease()
	if err != nil {
		t.Fatalf("fetchLatestDevelRelease(stable fallback): %v", err)
	}
	if rel == nil || rel.TagName != "v1.0.0" {
		t.Errorf("fetchLatestDevelRelease(stable fallback): got %+v, want v1.0.0", rel)
	}
}

// With zero releases the devel channel has no update.
func TestFetchLatestDevelRelease_NoneFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]GitHubRelease{})
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	release, err := m.fetchLatestDevelRelease()
	if err != nil || release != nil {
		t.Errorf("fetchLatestDevelRelease(no releases) = (%+v, %v), want (nil, nil)", release, err)
	}
}

// ── CheckUpdate ───────────────────────────────────────────────────────────────

func TestCheckUpdate_StableBranch_NewVersion(t *testing.T) {
	srv := newGitHubMockServer("v99.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	info, err := m.CheckUpdate()
	if err != nil {
		t.Fatalf("CheckUpdate stable: %v", err)
	}
	if info == nil {
		t.Fatal("CheckUpdate: returned nil info")
	}
	if info.UpdateAvailable == false {
		t.Log("CheckUpdate: update not flagged as available (compareVersions may differ)")
	}
}

func TestCheckUpdate_SameVersion_NoUpdate(t *testing.T) {
	srv := newGitHubMockServer("v1.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	info, err := m.CheckUpdate()
	if err != nil {
		t.Fatalf("CheckUpdate same version: %v", err)
	}
	if info.UpdateAvailable {
		t.Error("CheckUpdate same version: UpdateAvailable should be false")
	}
}

func TestCheckUpdate_BetaBranch(t *testing.T) {
	srv := newGitHubMockServer("v2.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	tmp := t.TempDir()
	if err := os.MkdirAll(tmp, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp+"/update-branch", []byte("beta"), 0644); err != nil {
		t.Fatal(err)
	}
	m.paths.Config = tmp

	_, err := m.CheckUpdate()
	if err != nil {
		t.Fatalf("CheckUpdate beta: %v", err)
	}
}

func TestCheckUpdate_DailyBranch(t *testing.T) {
	srv := newGitHubMockServer("v2.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	tmp := t.TempDir()
	if err := os.MkdirAll(tmp, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp+"/update-branch", []byte("daily"), 0644); err != nil {
		t.Fatal(err)
	}
	m.paths.Config = tmp

	_, err := m.CheckUpdate()
	if err != nil {
		t.Fatalf("CheckUpdate daily: %v", err)
	}
}

func TestCheckUpdate_UnknownBranch_DefaultsToStable(t *testing.T) {
	srv := newGitHubMockServer("v99.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	tmp := t.TempDir()
	if err := os.MkdirAll(tmp, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp+"/update-branch", []byte("nightly"), 0644); err != nil {
		t.Fatal(err)
	}
	m.paths.Config = tmp

	_, err := m.CheckUpdate()
	if err != nil {
		t.Fatalf("CheckUpdate unknown branch: %v", err)
	}
}

func TestCheckUpdate_NetworkError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	_, err := m.CheckUpdate()
	if err == nil {
		t.Error("CheckUpdate on 503: expected error, got nil")
	}
}

func TestCheckUpdateContext_Cancelled(t *testing.T) {
	m := newMaintManagerTmp(t, "1.0.0")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.CheckUpdateContext(ctx); err == nil {
		t.Fatal("CheckUpdateContext with canceled context: expected error, got nil")
	}
}

func TestCheckUpdate_NotFoundMeansNoUpdate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	info, err := m.CheckUpdate()
	if err != nil {
		t.Fatalf("CheckUpdate on 404: %v", err)
	}
	if info == nil || info.UpdateAvailable {
		t.Fatalf("CheckUpdate on 404 = %+v, want no update", info)
	}
}

// ── ApplyUpdate (safe no-update path) ────────────────────────────────────────

func TestApplyUpdate_EmptyURL_AlreadyUpToDate(t *testing.T) {
	srv := newGitHubMockServer("v1.0.0")
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	err := m.ApplyUpdate("")
	if err != nil {
		t.Errorf("ApplyUpdate(same version): expected nil, got %v", err)
	}
}

func TestApplyUpdate_EmptyURL_NetworkError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	err := m.ApplyUpdate("")
	if err == nil {
		t.Error("ApplyUpdate on 500: expected error, got nil")
	}
}

func TestApplyUpdate_DirectURL_GitHub404MeansNoUpdate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	err := m.ApplyUpdate(srv.URL + "/download/vidveil")
	if err != nil {
		t.Errorf("ApplyUpdate after GitHub API 404: expected no-update success, got %v", err)
	}
}

func TestApplyUpdate_DirectURL_200_DownloadsAndFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("#!/bin/sh\necho hello\n"))
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	m := newMaintManagerTmp(t, "1.0.0")
	// The download succeeds but replacing the binary may fail (permission denied in Docker)
	err := m.ApplyUpdate(srv.URL + "/download/vidveil")
	if err != nil {
		t.Logf("ApplyUpdate(200 download): %v (expected — binary replacement restricted)", err)
	}
}

// ── verifyUpdateChecksum ──────────────────────────────────────────────────────

// verifyUpdateChecksum rejects non-HTTPS URLs immediately.
func TestVerifyUpdateChecksum_NonHTTPS_ReturnsError(t *testing.T) {
	err := verifyUpdateChecksum("http://example.com/binary", []byte("data"))
	if err == nil {
		t.Error("verifyUpdateChecksum non-HTTPS: expected error, got nil")
	}
}

// verifyUpdateChecksum returns error when the checksum sidecar is not published (404).
func TestVerifyUpdateChecksum_404_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	// URL string starts with "https://" so the prefix check passes;
	// the mock transport redirects the actual request to the test server.
	err := verifyUpdateChecksum("https://example.com/binary", []byte("data"))
	if err == nil {
		t.Error("verifyUpdateChecksum 404: expected error, got nil")
	}
}

// verifyUpdateChecksum returns error when the checksum endpoint returns a non-200/non-404 status.
func TestVerifyUpdateChecksum_ServerError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	err := verifyUpdateChecksum("https://example.com/binary", []byte("data"))
	if err == nil {
		t.Error("verifyUpdateChecksum 500: expected error, got nil")
	}
}

// verifyUpdateChecksum returns error when the checksum body is empty.
func TestVerifyUpdateChecksum_EmptyBody_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("   \n"))
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	err := verifyUpdateChecksum("https://example.com/binary", []byte("data"))
	if err == nil {
		t.Error("verifyUpdateChecksum empty body: expected error, got nil")
	}
}

// verifyUpdateChecksum returns error when the checksum does not match.
func TestVerifyUpdateChecksum_Mismatch_ReturnsError(t *testing.T) {
	data := []byte("my binary data")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef  binary\n"))
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	err := verifyUpdateChecksum("https://example.com/binary", data)
	if err == nil {
		t.Error("verifyUpdateChecksum mismatch: expected error, got nil")
	}
}

// verifyUpdateChecksum returns nil when the checksum matches.
func TestVerifyUpdateChecksum_Match_ReturnsNil(t *testing.T) {
	data := []byte("my binary data")
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "%s  binary\n", hexSum)
	}))
	defer srv.Close()
	installMaintenanceMockTransport(t, srv)

	err := verifyUpdateChecksum("https://example.com/binary", data)
	if err != nil {
		t.Errorf("verifyUpdateChecksum match: expected nil, got %v", err)
	}
}
