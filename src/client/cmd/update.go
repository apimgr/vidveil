// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Auto-Update
package cmd

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/client/api"
	paths "github.com/apimgr/vidveil/src/client/paths"
	projecttemp "github.com/apimgr/vidveil/src/paths"
	"golang.org/x/mod/semver"
)

// CLIUpdateValidBranches enumerates branches per AI.md PART 22.
var CLIUpdateValidBranches = map[string]bool{
	"stable":      true,
	"beta":        true,
	"devel":       true,
	"daily":       true,
	"rolling":     true,
	"dev":         true,
	"development": true,
}

const cliUpdateRestartedEnv = "VIDVEIL_CLI_UPDATE_RESTARTED"
const cliUpdateOldVersionEnv = "VIDVEIL_CLI_UPDATE_OLD_VERSION"

const cliUpdateHTTPTimeout = 30 * time.Second

func cliUpdateContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, cliUpdateHTTPTimeout)
}

// CLIGitHubRelease mirrors the fields from the GitHub releases API used for self-update.
type CLIGitHubRelease struct {
	TagName     string           `json:"tag_name"`
	HTMLURL     string           `json:"html_url"`
	Body        string           `json:"body"`
	Prerelease  bool             `json:"prerelease"`
	PublishedAt time.Time        `json:"published_at"`
	Assets      []CLIGitHubAsset `json:"assets"`
}

// CLIGitHubAsset is one downloadable artifact attached to a release.
type CLIGitHubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// CLIUpdateInfo summarizes a self-update check result.
type CLIUpdateInfo struct {
	CurrentVersion  string
	LatestVersion   string
	UpdateAvailable bool
	ReleaseURL      string
	DownloadURL     string
	ChecksumURL     string
	AssetName       string
	Checksum        string
}

// RunCLIUpdateCommand handles --update [check|yes|branch <name>|--help] per AI.md PART 32.
func RunCLIUpdateCommand(args []string) error {
	cmd := "yes"
	if len(args) > 0 {
		cmd = args[0]
	}

	switch cmd {
	case "--help", "help", "-h":
		printCLIUpdateHelp()
		return nil
	case "check":
		return runCLIUpdateCheck()
	case "yes", "":
		return runCLIUpdateApply()
	case "branch":
		return NewExitError(ExitUsage, fmt.Errorf("update channels are selected by the server and cannot be set by the CLI"))
	default:
		fmt.Fprintf(os.Stderr, "unknown update command: %s\n", cmd)
		printCLIUpdateHelp()
		return NewExitError(ExitUsage, fmt.Errorf("unknown update command: %s", cmd))
	}
}

// printCLIUpdateHelp prints --update help and exits successfully per AI.md PART 8.
func printCLIUpdateHelp() {
	fmt.Printf(`Update Commands:
  %s --update              Check and perform in-place update with re-exec
  %s --update yes          Same as --update (default)
  %s --update check        Check for updates without installing
`, BinaryName, BinaryName, BinaryName)
}

func runCLIUpdateCheck() error {
	fmt.Println("Checking for updates...")
	fmt.Printf("Current version: %s\n", Version)

	info, err := CheckCLIUpdate()
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			fmt.Println("Already up to date (no newer release found)")
			return nil
		}
		fmt.Fprintf(os.Stderr, "Update check failed: %v\n", err)
		return err
	}

	fmt.Printf("Latest version:  %s\n", info.LatestVersion)
	if info.UpdateAvailable {
		fmt.Println()
		fmt.Println("Update available.")
		fmt.Printf("   Release: %s\n", info.ReleaseURL)
		fmt.Printf("\n   Run '%s --update yes' to download and install\n", BinaryName)
	} else {
		fmt.Println("Already up to date")
	}
	return nil
}

func runCLIUpdateApply() error {
	fmt.Println("Checking for updates...")
	fmt.Printf("Current version: %s\n", Version)

	info, err := CheckCLIUpdate()
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			fmt.Println("Already up to date")
			return nil
		}
		fmt.Fprintf(os.Stderr, "Update check failed: %v\n", err)
		return err
	}

	fmt.Printf("Latest version:  %s\n", info.LatestVersion)
	if !info.UpdateAvailable {
		fmt.Println("Already up to date")
		return nil
	}
	if info.DownloadURL == "" {
		return fmt.Errorf("no download asset for %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	fmt.Println()
	fmt.Println("Downloading update...")
	token := ""
	if cliConfig != nil {
		token = cliConfig.Server.Token
	}
	if envToken := getCLIAuthTokenFromEnv(); envToken != "" {
		token = envToken
	}
	tmpPath, err := downloadCLIBinary(info.DownloadURL, token)
	if err != nil {
		return fmt.Errorf("download failed: %w", err)
	}
	defer func() {
		if err := removeCLIUpdateTemp(tmpPath); err != nil {
			fmt.Fprintf(os.Stderr, "warning: clean up update temporary file: %v\n", err)
		}
	}()

	fmt.Println("Verifying SHA-256 checksum...")
	if err := verifyCLIBinaryChecksum(tmpPath, info.Checksum); err != nil {
		logCLIUpdateAudit("cli.update_checksum_invalid", fmt.Sprintf("current_version=%s new_version=%s os_arch=%s", info.CurrentVersion, info.LatestVersion, runtime.GOOS+"-"+runtime.GOARCH))
		return fmt.Errorf("checksum verification failed: %w", err)
	}

	execPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolving executable path: %w", err)
	}

	if err := os.Setenv(cliUpdateOldVersionEnv, info.CurrentVersion); err != nil {
		return fmt.Errorf("recording update version: %w", err)
	}
	if err := replaceCLIBinary(execPath, tmpPath); err != nil {
		_ = os.Unsetenv(cliUpdateOldVersionEnv)
		if isCLIBinaryPermissionError(err) {
			fmt.Fprintf(os.Stderr, "you do not have permission to update %s; ask your admin or move the binary to a writable path\n", execPath)
			return err
		}
		return fmt.Errorf("installing update: %w", err)
	}

	fmt.Println("Update installed; re-executing...")
	if err := restartCLI(execPath); err != nil {
		_ = os.Unsetenv(cliUpdateOldVersionEnv)
		fmt.Fprintf(os.Stderr, "re-exec failed; please rerun the command manually: %v\n", err)
		return err
	}
	return nil
}

func isCLIBinaryPermissionError(err error) bool {
	return os.IsPermission(err) || errors.Is(err, fs.ErrPermission)
}

// logCLIUpdateCompletionIfRestarted records completion in the newly started
// process so Unix exec replacement and Windows child restart share one event.
func logCLIUpdateCompletionIfRestarted() {
	if os.Getenv(cliUpdateRestartedEnv) != "1" {
		return
	}
	_ = os.Unsetenv(cliUpdateRestartedEnv)
	oldVersion := os.Getenv(cliUpdateOldVersionEnv)
	_ = os.Unsetenv(cliUpdateOldVersionEnv)
	logCLIUpdateAudit("cli.update_completed", fmt.Sprintf("old_version=%s new_version=%s os_arch=%s", oldVersion, strings.TrimPrefix(Version, "v"), runtime.GOOS+"-"+runtime.GOARCH))
}

func logCLIUpdateAudit(event, fields string) {
	writers := []io.Writer{os.Stderr}
	if cliLogOutputFile != nil {
		writers = []io.Writer{cliLogOutputFile, os.Stderr}
	}
	logger := log.New(io.MultiWriter(writers...), "", log.LstdFlags|log.LUTC)
	logger.Printf("event=%s %s", event, fields)
}

func runCLIUpdateBranch(branch string) error {
	return fmt.Errorf("update channels are selected by the server and cannot be set by the CLI")
}

// SetCLIUpdateBranch rejects client-side channel configuration.
func SetCLIUpdateBranch(branch string) error {
	return fmt.Errorf("update channels are selected by the server and cannot be set by the CLI: %q", branch)
}

// GetCLIUpdateBranch returns the configured update channel (defaulting to stable).
func GetCLIUpdateBranch() string {
	return "stable"
}

// CheckCLIUpdate reads release metadata from the configured server's autodiscover API.
func CheckCLIUpdate() (*CLIUpdateInfo, error) {
	client := apiClient
	if client == nil {
		serverAddress := ""
		if cliConfig != nil {
			serverAddress = cliConfig.Server.Address
		}
		if serverAddress == "" {
			serverAddress = getCLIServerAddressFromEnv()
		}
		if serverAddress == "" {
			return nil, fmt.Errorf("server is not configured; set --server or cli.yml server.primary")
		}
		token := ""
		if cliConfig != nil {
			token = cliConfig.Server.Token
		}
		if envToken := getCLIAuthTokenFromEnv(); envToken != "" {
			token = envToken
		}
		client = api.NewAPIClient(serverAddress, token, 30, "v1")
	}
	discovery, err := client.Autodiscover()
	if err != nil {
		return nil, fmt.Errorf("discovering CLI update: %w", err)
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	versionInfo, ok := discovery.CLIVersions[platform]
	if len(discovery.CLIVersions) == 0 {
		currentVersion := strings.TrimPrefix(Version, "v")
		baseURL := strings.TrimRight(client.GetBaseURL(), "/")
		return &CLIUpdateInfo{
			CurrentVersion:  currentVersion,
			LatestVersion:   currentVersion,
			UpdateAvailable: false,
			ReleaseURL:      baseURL,
		}, nil
	}
	if !ok || versionInfo.Version == "" {
		currentVersion := strings.TrimPrefix(Version, "v")
		return &CLIUpdateInfo{CurrentVersion: currentVersion, LatestVersion: currentVersion}, nil
	}
	currentVersion := strings.TrimPrefix(Version, "v")
	latestVersion := strings.TrimPrefix(versionInfo.Version, "v")
	filename := paths.InternalName() + "-cli-" + platform
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}
	baseURL := strings.TrimRight(client.GetBaseURL(), "/")
	info := &CLIUpdateInfo{
		CurrentVersion:  currentVersion,
		LatestVersion:   latestVersion,
		UpdateAvailable: compareCLIVersions(latestVersion, currentVersion) > 0,
		ReleaseURL:      baseURL,
		DownloadURL:     client.GetAPIBaseURL() + "/cli/binaries/" + url.PathEscape(filename),
		AssetName:       filename,
		Checksum:        strings.ToLower(versionInfo.SHA256),
	}
	return info, nil
}

// cliMinimumVersionError blocks normal CLI requests when a server requires a
// newer client. An empty minimum means the server has not configured a floor.
func cliMinimumVersionError(currentVersion, minimumVersion string) error {
	minimumVersion = strings.TrimPrefix(strings.TrimSpace(minimumVersion), "v")
	if minimumVersion == "" {
		return nil
	}
	currentFormat, currentValid := cliVersionFormat(currentVersion)
	minimumFormat, minimumValid := cliVersionFormat(minimumVersion)
	if !minimumValid {
		return nil
	}
	if currentValid && currentFormat == minimumFormat {
		if currentFormat == "devel" && currentVersion == minimumVersion || currentFormat != "devel" && compareCLIVersions(currentVersion, minimumVersion) >= 0 {
			return nil
		}
	}
	return fmt.Errorf("this CLI is too old; the server requires %s — run '%s --update yes' to upgrade", minimumVersion, BinaryName)
}

// shouldAutoUpdateCLI decides whether a newer version is installed silently.
func shouldAutoUpdateCLI(updateAvailable, autoUpdateEnabled, interactive bool) bool {
	return updateAvailable && autoUpdateEnabled && !interactive
}

func shouldInstallCLIUpdate(updateAvailable, autoUpdateEnabled, explicitConsent, interactive bool) bool {
	return updateAvailable && (explicitConsent || shouldAutoUpdateCLI(updateAvailable, autoUpdateEnabled, interactive))
}

// promptForCLIUpdate asks an interactive user whether to install an available
// update before the requested CLI operation proceeds.
func promptForCLIUpdate(reader io.Reader, writer io.Writer) (bool, error) {
	if _, err := fmt.Fprintf(writer, "A CLI update is available. Install it now? [y/N] "); err != nil {
		return false, err
	}
	answer, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("reading update confirmation: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// checkCLIUpdateBeforeRequests checks the server's update policy before the
// command makes any ordinary API requests. Autodiscover remains available to
// clients below the configured minimum so they can upgrade.
func checkCLIUpdateBeforeRequests(interactive bool) error {
	if apiClient == nil || cliConfig == nil || strings.TrimSpace(cliConfig.Server.Address) == "" {
		return nil
	}
	discovery, err := apiClient.Autodiscover()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: CLI update check failed: %v\n", err)
		return nil
	}
	if err := cliMinimumVersionError(Version, discovery.CLIMinVersion); err != nil {
		logCLIUpdateAudit("cli.update_forced", fmt.Sprintf("current_version=%s minimum_version=%s", strings.TrimPrefix(Version, "v"), strings.TrimPrefix(discovery.CLIMinVersion, "v")))
		fmt.Fprintln(os.Stderr, err)
		return err
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	versionInfo, ok := discovery.CLIVersions[platform]
	if !ok || versionInfo.Version == "" {
		return nil
	}
	currentVersion := strings.TrimPrefix(Version, "v")
	latestVersion := strings.TrimPrefix(versionInfo.Version, "v")
	if compareCLIVersions(latestVersion, currentVersion) <= 0 {
		return nil
	}

	install := shouldInstallCLIUpdate(true, cliConfig.Update.Auto, updateConsentProvided, interactive)
	if interactive && !updateConsentProvided {
		install, err = promptForCLIUpdate(os.Stdin, os.Stderr)
		if err != nil {
			return err
		}
	}
	if install {
		return runCLIUpdateApply()
	}
	fmt.Fprintf(os.Stderr, "CLI update %s is available; run '%s --update yes' to install it\n", latestVersion, BinaryName)
	return nil
}

func cliReleaseBinaryName() string {
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	return fmt.Sprintf("%s-%s-%s%s", BinaryName, runtime.GOOS, runtime.GOARCH, suffix)
}

func fetchLatestCLIStableRelease() (*CLIGitHubRelease, error) {
	ctx, cancel := cliUpdateContext(context.Background())
	defer cancel()
	return fetchLatestCLIStableReleaseContext(ctx)
}

func fetchLatestCLIStableReleaseContext(ctx context.Context) (*CLIGitHubRelease, error) {
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/latest", paths.GitHubOrg(), paths.GitHubRepo())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating latest release request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching latest release: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}
	var release CLIGitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, fmt.Errorf("parsing release: %w", err)
	}
	return &release, nil
}

func fetchAllCLIReleases() ([]CLIGitHubRelease, error) {
	ctx, cancel := cliUpdateContext(context.Background())
	defer cancel()
	return fetchAllCLIReleasesContext(ctx)
}

func fetchAllCLIReleasesContext(ctx context.Context) ([]CLIGitHubRelease, error) {
	apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases?per_page=50", paths.GitHubOrg(), paths.GitHubRepo())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating release list request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching releases: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}
	var releases []CLIGitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, fmt.Errorf("parsing releases: %w", err)
	}
	return releases, nil
}

// matchesCLIBranch implements cumulative update channels per AI.md PART 22:
// stable matches every channel; beta = {stable, beta}; devel = {stable, beta,
// devel}.
func matchesCLIBranch(r CLIGitHubRelease, branch string) bool {
	if !r.Prerelease {
		return true
	}
	isBeta := strings.HasSuffix(r.TagName, "-beta")
	isDevel := r.TagName == "devel"
	switch branch {
	case "beta":
		return isBeta
	case "devel":
		return isBeta || isDevel
	default:
		return false
	}
}

// fetchLatestCLIBetaRelease returns the newest of {stable, beta}. Releases are
// returned newest-first, so the first match wins.
func fetchLatestCLIBetaRelease() (*CLIGitHubRelease, error) {
	ctx, cancel := cliUpdateContext(context.Background())
	defer cancel()
	return fetchLatestCLIBetaReleaseContext(ctx)
}

func fetchLatestCLIBetaReleaseContext(ctx context.Context) (*CLIGitHubRelease, error) {
	releases, err := fetchAllCLIReleasesContext(ctx)
	if err != nil {
		return nil, err
	}
	for i := range releases {
		if matchesCLIBranch(releases[i], "beta") {
			return &releases[i], nil
		}
	}
	return nil, nil
}

// fetchLatestCLIDevelRelease returns the newest of {stable, beta, devel}.
// Releases are returned newest-first, so the first match wins.
func fetchLatestCLIDevelRelease() (*CLIGitHubRelease, error) {
	ctx, cancel := cliUpdateContext(context.Background())
	defer cancel()
	return fetchLatestCLIDevelReleaseContext(ctx)
}

func fetchLatestCLIDevelReleaseContext(ctx context.Context) (*CLIGitHubRelease, error) {
	releases, err := fetchAllCLIReleasesContext(ctx)
	if err != nil {
		return nil, err
	}
	for i := range releases {
		if matchesCLIBranch(releases[i], "devel") {
			return &releases[i], nil
		}
	}
	return nil, nil
}

func downloadCLIBinary(downloadURL string, tokenValues ...string) (string, error) {
	ctx, cancel := cliUpdateContext(context.Background())
	defer cancel()
	return downloadCLIBinaryContext(ctx, downloadURL, tokenValues...)
}

func downloadCLIBinaryContext(ctx context.Context, downloadURL string, tokenValues ...string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", fmt.Errorf("creating download request: %w", err)
	}
	request.Header.Set("Accept", "application/octet-stream")
	request.Header.Set("User-Agent", paths.InternalName()+"-cli/"+Version)
	if len(tokenValues) > 0 && strings.TrimSpace(tokenValues[0]) != "" {
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(tokenValues[0]))
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("downloading binary: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download status %d", resp.StatusCode)
	}

	tmpDir, err := projecttemp.NewProjectRunDir("cli-update")
	if err != nil {
		return "", fmt.Errorf("creating temp dir: %w", err)
	}
	tmpPath := filepath.Join(tmpDir, "cli.update.tmp")
	tmpFile, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if cleanupErr := removeCLIUpdateTemp(tmpPath); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("remove temp directory: %w", cleanupErr))
		}
		return "", fmt.Errorf("creating temp file: %w", err)
	}
	if _, err := io.Copy(tmpFile, resp.Body); err != nil {
		closeErr := tmpFile.Close()
		return "", fmt.Errorf("writing temp file: %w", errors.Join(err, closeErr, removeCLIUpdateTemp(tmpPath)))
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("closing temp file: %w", errors.Join(err, removeCLIUpdateTemp(tmpPath)))
	}
	if err := os.Chmod(tmpPath, 0755); err != nil {
		return "", fmt.Errorf("chmod temp file: %w", errors.Join(err, removeCLIUpdateTemp(tmpPath)))
	}
	return tmpPath, nil
}

// removeCLIUpdateTemp removes the downloaded update and its empty private dir.
func removeCLIUpdateTemp(tmpPath string) error {
	var cleanupErr error
	if err := os.Remove(tmpPath); err != nil && !os.IsNotExist(err) {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove temporary file: %w", err))
	}
	if err := os.Remove(filepath.Join(filepath.Dir(tmpPath), ".owner.pid")); err != nil && !os.IsNotExist(err) {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove temporary owner marker: %w", err))
	}
	if err := os.Remove(filepath.Dir(tmpPath)); err != nil && !os.IsNotExist(err) {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove temporary directory: %w", err))
	}
	return cleanupErr
}

func verifyCLIChecksum(binaryPath, checksumURL, assetName string) error {
	ctx, cancel := cliUpdateContext(context.Background())
	defer cancel()
	return verifyCLIChecksumContext(ctx, binaryPath, checksumURL, assetName)
}

func verifyCLIChecksumContext(ctx context.Context, binaryPath, checksumURL, assetName string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumURL, nil)
	if err != nil {
		return fmt.Errorf("creating checksum request: %w", err)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("downloading checksum: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("checksum download status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading checksum: %w", err)
	}
	// checksums.txt has one "{sha256}  {filename}" line per asset
	var expected string
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == assetName {
			expected = strings.ToLower(fields[0])
			break
		}
	}
	if expected == "" {
		return fmt.Errorf("no checksum entry for %s in checksums.txt", assetName)
	}

	binaryFile, err := os.Open(binaryPath)
	if err != nil {
		return fmt.Errorf("opening downloaded binary: %w", err)
	}
	defer func() { _ = binaryFile.Close() }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, binaryFile); err != nil {
		return fmt.Errorf("hashing downloaded binary: %w", err)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != expected {
		return fmt.Errorf("sha-256 mismatch (expected %s, got %s)", expected, actual)
	}
	return nil
}

func verifyCLIBinaryChecksum(binaryPath, expected string) error {
	if len(expected) != sha256.Size*2 {
		return fmt.Errorf("invalid expected SHA-256 checksum")
	}
	binaryFile, err := os.Open(binaryPath)
	if err != nil {
		return fmt.Errorf("opening downloaded binary: %w", err)
	}
	defer func() { _ = binaryFile.Close() }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, binaryFile); err != nil {
		return fmt.Errorf("hashing downloaded binary: %w", err)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actual, expected) {
		return fmt.Errorf("sha-256 mismatch (expected %s, got %s)", expected, actual)
	}
	return nil
}

func compareCLIVersions(a, b string) int {
	a = strings.TrimPrefix(strings.TrimSpace(a), "v")
	b = strings.TrimPrefix(strings.TrimSpace(b), "v")
	aFormat, aValid := cliVersionFormat(a)
	bFormat, bValid := cliVersionFormat(b)
	if !aValid || !bValid {
		return 0
	}
	if aFormat != bFormat {
		return 1
	}
	switch aFormat {
	case "stable":
		return semver.Compare("v"+a, "v"+b)
	case "beta":
		aBeta, _, _ := parseCLIBetaVersion(a)
		bBeta, _, _ := parseCLIBetaVersion(b)
		return aBeta.Compare(bBeta)
	case "devel":
		if a == b {
			return 0
		}
		return 1
	}
	return 0
}

func cliVersionFormat(version string) (string, bool) {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if _, isBeta, malformedBeta := parseCLIBetaVersion(version); malformedBeta {
		return "", false
	} else if isBeta {
		return "beta", true
	}
	if strings.Count(version, ".") == 2 && semver.IsValid("v"+version) && semver.Prerelease("v"+version) == "" && semver.Build("v"+version) == "" {
		return "stable", true
	}
	if isCLICommitID(version) {
		return "devel", true
	}
	return "", false
}

func isCLICommitID(version string) bool {
	if len(version) < 7 || len(version) >= 40 {
		return false
	}
	for _, character := range version {
		if !strings.ContainsRune("0123456789abcdef", character) {
			return false
		}
	}
	return true
}

func parseCLIBetaVersion(version string) (time.Time, bool, bool) {
	if !strings.Contains(version, "beta") {
		return time.Time{}, false, false
	}
	stamp, suffix, found := strings.Cut(version, "-")
	if !found || suffix != "beta" || len(stamp) != 14 || !allVersionDigits(stamp) {
		return time.Time{}, false, true
	}
	parsed, err := time.Parse("20060102150405", stamp)
	if err != nil || parsed.Format("20060102150405") != stamp {
		return time.Time{}, false, true
	}
	return parsed, true, false
}

func allVersionDigits(value string) bool {
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return value != ""
}
