// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for update.go functions.
// Uses a mock http.RoundTripper to intercept http.Get calls so that
// fetchLatestCLIStableRelease, fetchAllCLIReleases, downloadCLIBinary,
// and verifyCLIChecksum can be exercised without real network access.
// Tests also cover SetCLIUpdateBranch, GetCLIUpdateBranch, runCLIUpdateBranch,
// CheckCLIUpdate, runCLIUpdateCheck, runCLIUpdateApply, and replaceCLIBinary.
package cmd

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
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/client/api"
)

// ── mock transport ────────────────────────────────────────────────────────────

// redirectTransport redirects all outbound HTTP requests to a local httptest.Server.
type redirectTransport struct {
	srv      *httptest.Server
	original http.RoundTripper
}

func (t *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	testBase, _ := url.Parse(t.srv.URL)
	cloned.URL.Scheme = testBase.Scheme
	cloned.URL.Host = testBase.Host
	return t.original.RoundTrip(cloned)
}

// installMockTransport replaces http.DefaultTransport for the duration of the test.
func installMockTransport(t *testing.T, srv *httptest.Server) {
	t.Helper()
	prepareCLIUpdateConfig(t)
	orig := http.DefaultTransport
	http.DefaultTransport = &redirectTransport{srv: srv, original: orig}
	t.Cleanup(func() { http.DefaultTransport = orig })
	originalClient := apiClient
	apiClient = api.NewAPIClient(srv.URL, "", 30, "v1")
	t.Cleanup(func() { apiClient = originalClient })
}

func writeAutodiscoverResponse(w http.ResponseWriter, data map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": data})
}

// ── GitHub API mock servers ───────────────────────────────────────────────────

func TestFetchLatestCLIStableReleaseContext_Cancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fetchLatestCLIStableReleaseContext(ctx); err == nil {
		t.Fatal("fetchLatestCLIStableReleaseContext with canceled context: expected error, got nil")
	}
}

const mockLatestReleaseJSON = `{
  "tag_name": "v99.0.0",
  "html_url": "https://github.com/apimgr/vidveil/releases/tag/v99.0.0",
  "body": "Test release",
  "published_at": "2024-01-01T00:00:00Z",
  "assets": []
}`

const mockLatestReleaseSameVersionJSON = `{
  "tag_name": "dev",
  "html_url": "https://github.com/apimgr/vidveil/releases/tag/dev",
  "body": "Same version",
  "published_at": "2024-01-01T00:00:00Z",
  "assets": []
}`

const mockAllReleasesJSON = `[
  {
    "tag_name": "v1.0.0-beta",
    "html_url": "https://github.com/apimgr/vidveil/releases/tag/v1.0.0-beta",
    "body": "Beta release",
    "published_at": "2024-01-02T00:00:00Z",
    "prerelease": true,
    "assets": []
  },
  {
    "tag_name": "devel",
    "html_url": "https://github.com/apimgr/vidveil/releases/tag/devel",
    "body": "Devel release",
    "published_at": "2024-01-01T00:00:00Z",
    "prerelease": true,
    "assets": []
  },
  {
    "tag_name": "v1.0.0",
    "html_url": "https://github.com/apimgr/vidveil/releases/tag/v1.0.0",
    "body": "Stable release",
    "published_at": "2024-01-01T00:00:00Z",
    "prerelease": false,
    "assets": []
  }
]`

func newGitHubMockServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/autodiscover"):
			versionInfo := map[string]map[string]string{
				runtime.GOOS + "-" + runtime.GOARCH: {"version": "99.0.0", "sha256": strings.Repeat("0", 64)},
			}
			writeAutodiscoverResponse(w, map[string]any{"name": "vidveil", "cli_versions": versionInfo})
		case strings.HasSuffix(r.URL.Path, "/releases/latest"):
			_, _ = w.Write([]byte(mockLatestReleaseJSON))
		case strings.HasSuffix(r.URL.Path, "/releases"):
			_, _ = w.Write([]byte(mockAllReleasesJSON))
		default:
			// serve a tiny binary for download tests
			_, _ = w.Write([]byte("binarydata"))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newSameVersionGitHubServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/api/autodiscover") {
			versionInfo := map[string]map[string]string{
				runtime.GOOS + "-" + runtime.GOARCH: {"version": Version, "sha256": mockBinaryChecksum()},
			}
			writeAutodiscoverResponse(w, map[string]any{"name": "vidveil", "cli_versions": versionInfo})
			return
		}
		_, _ = w.Write([]byte(mockLatestReleaseSameVersionJSON))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func mockBinaryChecksum() string {
	digest := sha256.Sum256([]byte("binarydata"))
	return hex.EncodeToString(digest[:])
}

// ── fetchLatestCLIStableRelease ───────────────────────────────────────────────

func TestFetchLatestCLIStableRelease_Success(t *testing.T) {
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)

	release, err := fetchLatestCLIStableRelease()
	if err != nil {
		t.Fatalf("fetchLatestCLIStableRelease: %v", err)
	}
	if release.TagName == "" {
		t.Error("fetchLatestCLIStableRelease: empty TagName")
	}
}

func TestFetchLatestCLIStableRelease_404MeansNoUpdate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	release, err := fetchLatestCLIStableRelease()
	if err != nil || release != nil {
		t.Fatalf("fetchLatestCLIStableRelease() = (%+v, %v), want (nil, nil)", release, err)
	}
}

func TestFetchLatestCLIStableRelease_ServerError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	if _, err := fetchLatestCLIStableRelease(); err == nil {
		t.Error("fetchLatestCLIStableRelease server error: expected error")
	}
}

func TestFetchLatestCLIStableRelease_BadJSON_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	if _, err := fetchLatestCLIStableRelease(); err == nil {
		t.Error("fetchLatestCLIStableRelease bad JSON: expected error")
	}
}

// ── fetchAllCLIReleases ───────────────────────────────────────────────────────

func TestFetchAllCLIReleases_Success(t *testing.T) {
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)

	releases, err := fetchAllCLIReleases()
	if err != nil {
		t.Fatalf("fetchAllCLIReleases: %v", err)
	}
	if len(releases) == 0 {
		t.Error("fetchAllCLIReleases: expected releases")
	}
}

func TestFetchAllCLIReleases_ServerError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	if _, err := fetchAllCLIReleases(); err == nil {
		t.Error("fetchAllCLIReleases server error: expected error")
	}
}

// ── fetchLatestCLIBetaRelease ─────────────────────────────────────────────────

func TestFetchLatestCLIBetaRelease_Success(t *testing.T) {
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)

	release, err := fetchLatestCLIBetaRelease()
	if err != nil {
		t.Fatalf("fetchLatestCLIBetaRelease: %v", err)
	}
	if !strings.Contains(strings.ToLower(release.TagName), "-beta") {
		t.Errorf("fetchLatestCLIBetaRelease: TagName %q does not contain -beta", release.TagName)
	}
}

// Cumulative: with only a stable release, the beta channel falls back to it.
func TestFetchLatestCLIBetaRelease_StableFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.0.0","html_url":"","assets":[]}]`))
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	rel, err := fetchLatestCLIBetaRelease()
	if err != nil {
		t.Fatalf("fetchLatestCLIBetaRelease(stable fallback): %v", err)
	}
	if rel == nil || rel.TagName != "v1.0.0" {
		t.Errorf("fetchLatestCLIBetaRelease(stable fallback): got %+v, want v1.0.0", rel)
	}
}

// With zero releases the beta channel has no update.
func TestFetchLatestCLIBetaRelease_NoReleases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	if release, err := fetchLatestCLIBetaRelease(); err != nil || release != nil {
		t.Errorf("fetchLatestCLIBetaRelease no-releases = (%+v, %v), want (nil, nil)", release, err)
	}
}

// ── fetchLatestCLIDevelRelease ────────────────────────────────────────────────

func TestFetchLatestCLIDevelRelease_Success(t *testing.T) {
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)

	release, err := fetchLatestCLIDevelRelease()
	if err != nil {
		t.Fatalf("fetchLatestCLIDevelRelease: %v", err)
	}
	// Cumulative: the devel channel returns the newest of {devel, beta, stable}.
	// The beta release is newest, so it is selected.
	if release == nil || release.TagName != "v1.0.0-beta" {
		t.Errorf("fetchLatestCLIDevelRelease: got %+v, want v1.0.0-beta (newest overall)", release)
	}
}

// Cumulative: with only a stable release, the devel channel falls back to it.
func TestFetchLatestCLIDevelRelease_StableFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v1.0.0","html_url":"","assets":[]}]`))
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	rel, err := fetchLatestCLIDevelRelease()
	if err != nil {
		t.Fatalf("fetchLatestCLIDevelRelease(stable fallback): %v", err)
	}
	if rel == nil || rel.TagName != "v1.0.0" {
		t.Errorf("fetchLatestCLIDevelRelease(stable fallback): got %+v, want v1.0.0", rel)
	}
}

// With zero releases the devel channel has no update.
func TestFetchLatestCLIDevelRelease_NoReleases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	if release, err := fetchLatestCLIDevelRelease(); err != nil || release != nil {
		t.Errorf("fetchLatestCLIDevelRelease no-releases = (%+v, %v), want (nil, nil)", release, err)
	}
}

// ── downloadCLIBinary ─────────────────────────────────────────────────────────

func TestDownloadCLIBinary_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fake binary content"))
	}))
	defer srv.Close()

	tmpPath, err := downloadCLIBinary(srv.URL + "/fake-binary")
	if err != nil {
		t.Fatalf("downloadCLIBinary: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Remove(tmpPath); err != nil {
			t.Errorf("remove temporary downloaded binary: %v", err)
		}
	})

	if _, err := os.Stat(tmpPath); err != nil {
		t.Errorf("downloadCLIBinary: temp file not found: %v", err)
	}
}

func TestDownloadCLIBinary_ServerError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer srv.Close()

	if _, err := downloadCLIBinary(srv.URL + "/nope"); err == nil {
		t.Error("downloadCLIBinary server error: expected error")
	}
}

// ── verifyCLIChecksum ─────────────────────────────────────────────────────────

func TestVerifyCLIChecksum_CorrectChecksum_NoPanic(t *testing.T) {
	// Create a temp file with known content
	tmp := t.TempDir()
	binaryPath := filepath.Join(tmp, "fake-binary")
	content := []byte("fake binary content for checksum test")
	if err := os.WriteFile(binaryPath, content, 0644); err != nil {
		t.Fatal(err)
	}

	// Compute the expected SHA-256
	sum := sha256.Sum256(content)
	expected := hex.EncodeToString(sum[:])

	// Serve the checksum file
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  fake-binary\n", expected)
	}))
	defer srv.Close()

	if err := verifyCLIChecksum(binaryPath, srv.URL+"/checksum", "fake-binary"); err != nil {
		t.Errorf("verifyCLIChecksum correct checksum: %v", err)
	}
}

func TestVerifyCLIChecksum_WrongChecksum_ReturnsError(t *testing.T) {
	tmp := t.TempDir()
	binaryPath := filepath.Join(tmp, "fake-binary")
	if err := os.WriteFile(binaryPath, []byte("content"), 0644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "0000000000000000000000000000000000000000000000000000000000000000  binary\n")
	}))
	defer srv.Close()

	if err := verifyCLIChecksum(binaryPath, srv.URL+"/checksum", "binary"); err == nil {
		t.Error("verifyCLIChecksum wrong checksum: expected error")
	}
}

func TestVerifyCLIChecksum_ServerError_ReturnsError(t *testing.T) {
	tmp := t.TempDir()
	binaryPath := filepath.Join(tmp, "fake-binary")
	if err := os.WriteFile(binaryPath, []byte("content"), 0644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	if err := verifyCLIChecksum(binaryPath, srv.URL+"/checksum", "binary"); err == nil {
		t.Error("verifyCLIChecksum server error: expected error")
	}
}

// ── replaceCLIBinary ──────────────────────────────────────────────────────────

func TestStageCLIBinaryUsesInstalledDirectoryAndMode(t *testing.T) {
	installDir := t.TempDir()
	downloadDir := t.TempDir()
	execPath := filepath.Join(installDir, "vidveil-cli")
	downloadPath := filepath.Join(downloadDir, "downloaded-cli")
	if err := os.WriteFile(execPath, []byte("old"), 0751); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(downloadPath, []byte("verified update"), 0600); err != nil {
		t.Fatal(err)
	}

	stagedPath, err := stageCLIBinary(execPath, downloadPath)
	if err != nil {
		t.Fatalf("stageCLIBinary: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(stagedPath) })
	if want := filepath.Join(installDir, ".vidveil-cli.new"); stagedPath != want {
		t.Fatalf("staged path = %q, want %q", stagedPath, want)
	}
	if filepath.Dir(stagedPath) != filepath.Dir(execPath) {
		t.Fatalf("staged binary directory = %q, target directory = %q", filepath.Dir(stagedPath), filepath.Dir(execPath))
	}
	content, err := os.ReadFile(stagedPath)
	if err != nil {
		t.Fatalf("read staged binary: %v", err)
	}
	if string(content) != "verified update" {
		t.Fatalf("staged contents = %q, want verified update", content)
	}
	info, err := os.Stat(stagedPath)
	if err != nil {
		t.Fatalf("stat staged binary: %v", err)
	}
	if info.Mode().Perm() != 0751 {
		t.Fatalf("staged mode = %04o, want %04o", info.Mode().Perm(), 0751)
	}
}

func TestReplaceCLIBinary_Success(t *testing.T) {
	tmp := t.TempDir()
	execPath := filepath.Join(tmp, "current-binary")
	newBinaryPath := filepath.Join(tmp, "new-binary")

	if err := os.WriteFile(execPath, []byte("old"), 0701); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newBinaryPath, []byte("new"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := replaceCLIBinary(execPath, newBinaryPath); err != nil {
		t.Errorf("replaceCLIBinary: %v", err)
	}

	content, err := os.ReadFile(execPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "new" {
		t.Errorf("replaceCLIBinary: content = %q, want %q", content, "new")
	}
	info, err := os.Stat(execPath)
	if err != nil {
		t.Fatalf("stat replaced binary: %v", err)
	}
	if info.Mode().Perm() != 0701 {
		t.Errorf("replacement mode = %04o, want %04o", info.Mode().Perm(), 0701)
	}
}

func TestReplaceCLIBinary_MissingTarget_ReturnsError(t *testing.T) {
	tmp := t.TempDir()
	execPath := filepath.Join(tmp, "nonexistent-binary")
	newBinaryPath := filepath.Join(tmp, "new-binary")
	if err := os.WriteFile(newBinaryPath, []byte("new"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := replaceCLIBinary(execPath, newBinaryPath); err == nil {
		t.Error("replaceCLIBinary missing target: expected error")
	}
}

// ── SetCLIUpdateBranch / GetCLIUpdateBranch ───────────────────────────────────

func TestSetCLIUpdateBranch_IsRejected(t *testing.T) {
	if err := SetCLIUpdateBranch("stable"); err == nil {
		t.Fatal("SetCLIUpdateBranch should reject client-side channel configuration")
	}
}

func TestGetCLIUpdateBranch_AlwaysUsesServerChannel(t *testing.T) {
	if got := GetCLIUpdateBranch(); got != "stable" {
		t.Errorf("GetCLIUpdateBranch() = %q, want compatibility default stable", got)
	}
}

func TestGetCLIUpdateBranch_MissingFile_ReturnsStable(t *testing.T) {
	prepareCLIUpdateConfig(t)
	got := GetCLIUpdateBranch()
	if got != "stable" {
		t.Errorf("GetCLIUpdateBranch no file = %q, want stable", got)
	}
}

func prepareCLIUpdateConfig(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", home)
	cliConfig = nil
	cliConfigFilePath = ""
	t.Cleanup(func() {
		cliConfig = nil
		cliConfigFilePath = ""
	})
}

// ── runCLIUpdateBranch ────────────────────────────────────────────────────────

func TestRunCLIUpdateBranch_ValidBranch_NoPanic(t *testing.T) {
	if err := runCLIUpdateBranch("daily"); err == nil {
		t.Error("runCLIUpdateBranch should reject client-side channel configuration")
	}
}

func TestRunCLIUpdateBranch_InvalidBranch_ReturnsError(t *testing.T) {
	prepareCLIUpdateConfig(t)
	if err := runCLIUpdateBranch("invalid-branch"); err == nil {
		t.Error("runCLIUpdateBranch invalid: expected error")
	}
}

func TestRunCLIUpdateBranch_EmptyBranch_ReturnsError(t *testing.T) {
	prepareCLIUpdateConfig(t)
	if err := runCLIUpdateBranch(""); err == nil {
		t.Error("runCLIUpdateBranch empty: expected error")
	}
}

// ── CheckCLIUpdate ────────────────────────────────────────────────────────────

func TestCheckCLIUpdate_SameVersion_UpdateNotAvailable(t *testing.T) {
	srv := newSameVersionGitHubServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	info, err := CheckCLIUpdate()
	if err != nil {
		t.Fatalf("CheckCLIUpdate same version: %v", err)
	}
	if info.UpdateAvailable {
		t.Error("CheckCLIUpdate same version: UpdateAvailable should be false")
	}
}

func TestConfiguredCLIUpdateClientUsesDomainCandidate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/api/autodiscover") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"ok":true,"name":"vidveil"}}`))
	}))
	defer srv.Close()
	installMockTransport(t, srv)
	apiClient = nil
	cliConfig = &CLIConfig{}
	previousSavedAddress := configuredServerAddressOnDisk
	previousServerFlag := serverAddressFlag
	t.Cleanup(func() {
		configuredServerAddressOnDisk = previousSavedAddress
		serverAddressFlag = previousServerFlag
	})
	configuredServerAddressOnDisk = ""
	serverAddressFlag = ""
	t.Setenv("VIDVEIL_SERVER_PRIMARY", "")
	t.Setenv("DOMAIN", "vidveil.example")
	t.Setenv("PORT", "")

	client, err := configuredCLIUpdateClient()
	if err != nil {
		t.Fatalf("configuredCLIUpdateClient() error = %v", err)
	}
	if client == nil {
		t.Fatal("configuredCLIUpdateClient() returned nil client")
	}
}

func TestCheckCLIUpdate_NoReleaseMeansNoUpdate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/api/autodiscover") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeAutodiscoverResponse(w, map[string]any{"name": "vidveil", "cli_versions": map[string]any{}})
	}))
	defer srv.Close()
	installMockTransport(t, srv)

	info, err := CheckCLIUpdate()
	if err != nil {
		t.Fatalf("CheckCLIUpdate() error = %v, want no update", err)
	}
	if info.UpdateAvailable || info.LatestVersion != strings.TrimPrefix(Version, "v") {
		t.Fatalf("CheckCLIUpdate() = %+v, want current version with no update", info)
	}
}

func TestCheckCLIUpdate_NewVersion_UpdateAvailable(t *testing.T) {
	previousVersion := Version
	Version = "1.0.0"
	t.Cleanup(func() { Version = previousVersion })
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	info, err := CheckCLIUpdate()
	if err != nil {
		t.Fatalf("CheckCLIUpdate new version: %v", err)
	}
	if !info.UpdateAvailable {
		t.Errorf("CheckCLIUpdate new version: UpdateAvailable = false, want true (latest=%s, current=%s)", info.LatestVersion, info.CurrentVersion)
	}
}

func TestCheckCLIUpdate_BetaBranch_NoPanic(t *testing.T) {
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("beta")
	t.Cleanup(func() { _ = SetCLIUpdateBranch("stable") })

	_, err := CheckCLIUpdate()
	if err != nil {
		t.Logf("CheckCLIUpdate beta: error (acceptable): %v", err)
	}
}

func TestCheckCLIUpdate_DailyBranch_NoPanic(t *testing.T) {
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("daily")
	t.Cleanup(func() { _ = SetCLIUpdateBranch("stable") })

	_, err := CheckCLIUpdate()
	if err != nil {
		t.Logf("CheckCLIUpdate daily: error (acceptable): %v", err)
	}
}

// ── runCLIUpdateCheck ─────────────────────────────────────────────────────────

func TestRunCLIUpdateCheck_SameVersion_NoPanic(t *testing.T) {
	srv := newSameVersionGitHubServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	if err := runCLIUpdateCheck(); err != nil {
		t.Errorf("runCLIUpdateCheck same version: %v", err)
	}
}

func TestRunCLIUpdateCheck_NewVersion_NoPanic(t *testing.T) {
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	if err := runCLIUpdateCheck(); err != nil {
		t.Errorf("runCLIUpdateCheck new version: %v", err)
	}
}

func TestRunCLIUpdateCheck_ServerError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "server error", http.StatusInternalServerError)
	}))
	defer srv.Close()
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	if err := runCLIUpdateCheck(); err == nil {
		t.Error("runCLIUpdateCheck server error: expected error")
	}
}

func TestRunCLIUpdateCheck_404_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	if err := runCLIUpdateCheck(); err == nil {
		t.Error("runCLIUpdateCheck 404: expected server discovery error")
	}
}

// ── runCLIUpdateApply ─────────────────────────────────────────────────────────

func TestRunCLIUpdateApply_SameVersion_AlreadyUpToDate(t *testing.T) {
	srv := newSameVersionGitHubServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	if err := runCLIUpdateApply(); err != nil {
		t.Errorf("runCLIUpdateApply same version: %v", err)
	}
}

func TestRunCLIUpdateApply_NewVersionBadChecksum_ReturnsError(t *testing.T) {
	// Reject the update before replacing the running test executable.
	previousVersion := Version
	Version = "1.0.0"
	t.Cleanup(func() { Version = previousVersion })
	srv := newGitHubMockServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	err := runCLIUpdateApply()
	if err == nil || !strings.Contains(err.Error(), "Checksum verification failed") {
		t.Errorf("runCLIUpdateApply bad checksum error = %v, want checksum verification failure", err)
	}
}

func TestRunCLIUpdateApply_404_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	if err := runCLIUpdateApply(); err == nil {
		t.Error("runCLIUpdateApply 404: expected server discovery error")
	}
}

func TestCLIUpdateAvailabilityMessageDistinguishesMissingArtifacts(t *testing.T) {
	if got := cliUpdateAvailabilityMessage(&CLIUpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "1.0.0"}); got != "No CLI update is available for this platform." {
		t.Fatalf("missing platform message = %q", got)
	}
	if got := cliUpdateAvailabilityMessage(&CLIUpdateInfo{CurrentVersion: "1.0.0", LatestVersion: "1.0.0", DownloadURL: "https://example.invalid/cli"}); got != "The latest version is already installed." {
		t.Fatalf("same-version message = %q", got)
	}
}

// ── RunCLIUpdateCommand ───────────────────────────────────────────────────────

func TestRunCLIUpdateCommand_BranchStable_IsRejected(t *testing.T) {
	if err := RunCLIUpdateCommand([]string{"branch", "stable"}); err == nil {
		t.Error("RunCLIUpdateCommand branch should reject client-side channel configuration")
	}
}

func TestRunCLIUpdateCommand_BranchBeta_IsRejected(t *testing.T) {
	if err := RunCLIUpdateCommand([]string{"branch", "beta"}); err == nil {
		t.Error("RunCLIUpdateCommand branch should reject client-side channel configuration")
	}
}

func TestRunCLIUpdateCommand_BranchInvalid_ReturnsError(t *testing.T) {
	if err := RunCLIUpdateCommand([]string{"branch", "invalid"}); err == nil {
		t.Error("RunCLIUpdateCommand branch invalid: expected error")
	}
}

func TestRunCLIUpdateCommand_Check_NoPanic(t *testing.T) {
	srv := newSameVersionGitHubServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	if err := RunCLIUpdateCommand([]string{"check"}); err != nil {
		t.Errorf("RunCLIUpdateCommand check: %v", err)
	}
}

func TestRunCLIUpdateCommand_Yes_SameVersion_NoPanic(t *testing.T) {
	srv := newSameVersionGitHubServer(t)
	installMockTransport(t, srv)
	_ = SetCLIUpdateBranch("stable")

	if err := RunCLIUpdateCommand([]string{"yes"}); err != nil {
		t.Errorf("RunCLIUpdateCommand yes same version: %v", err)
	}
}

func TestRunCLIUpdateCommand_Unknown_ReturnsError(t *testing.T) {
	if err := RunCLIUpdateCommand([]string{"bogus"}); err == nil {
		t.Error("RunCLIUpdateCommand bogus: expected error")
	}
}
