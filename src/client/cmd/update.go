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
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("update.channel_managed")))
	default:
		fmt.Fprintln(os.Stderr, translateCLIMessage("update.unknown_command", "command", cmd))
		printCLIUpdateHelp()
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("update.unknown_command", "command", cmd)))
	}
}

// printCLIUpdateHelp prints --update help and exits successfully per AI.md PART 8.
func printCLIUpdateHelp() {
	fmt.Println(translateCLIMessage("help.update", "binary", BinaryName))
}

func runCLIUpdateCheck() error {
	fmt.Println(translateCLIMessage("update.checking"))
	fmt.Println(translateCLIMessage("update.current_version", "version", Version))

	info, err := CheckCLIUpdate()
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.check_failed"), err)
	}

	fmt.Println(translateCLIMessage("update.latest_version", "version", info.LatestVersion))
	if info.UpdateAvailable {
		fmt.Println(translateCLIMessage("update.available_plain"))
		fmt.Println(translateCLIMessage("update.release", "url", info.ReleaseURL))
		fmt.Println(translateCLIMessage("update.install_hint", "binary", BinaryName))
	} else {
		fmt.Println(cliUpdateAvailabilityMessage(info))
	}
	return nil
}

func runCLIUpdateApply() error {
	fmt.Println(translateCLIMessage("update.checking"))
	fmt.Println(translateCLIMessage("update.current_version", "version", Version))
	info, err := checkCLIUpdateForApply()
	if err != nil || info == nil || !info.UpdateAvailable {
		return err
	}
	if info.DownloadURL == "" {
		return fmt.Errorf("%s", translateCLIMessage("update.no_asset", "os", runtime.GOOS, "arch", runtime.GOARCH))
	}
	return downloadAndInstallCLIUpdate(info)
}

func checkCLIUpdateForApply() (*CLIUpdateInfo, error) {
	info, err := CheckCLIUpdate()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.check_failed"), err)
	}
	fmt.Println(translateCLIMessage("update.latest_version", "version", info.LatestVersion))
	if !info.UpdateAvailable {
		fmt.Println(cliUpdateAvailabilityMessage(info))
	}
	return info, nil
}

func cliUpdateAvailabilityMessage(info *CLIUpdateInfo) string {
	if info == nil || info.DownloadURL == "" {
		return translateCLIMessage("update.none_available")
	}
	return translateCLIMessage("update.current")
}

func downloadAndInstallCLIUpdate(info *CLIUpdateInfo) error {
	fmt.Println()
	fmt.Println(translateCLIMessage("update.downloading"))
	tmpPath, err := downloadCLIBinary(info.DownloadURL, cliUpdateToken())
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.download_failed"), err)
	}
	defer func() {
		if err := removeCLIUpdateTemp(tmpPath); err != nil {
			fmt.Fprintln(os.Stderr, translateCLIMessage("update.cleanup_warning", "error", err))
		}
	}()
	return installDownloadedCLIUpdate(info, tmpPath)
}

func installDownloadedCLIUpdate(info *CLIUpdateInfo, tmpPath string) error {
	fmt.Println(translateCLIMessage("update.verifying"))
	if err := verifyCLIBinaryChecksum(tmpPath, info.Checksum); err != nil {
		logCLIUpdateAudit("cli.update_checksum_invalid", fmt.Sprintf("current_version=%s new_version=%s os_arch=%s", info.CurrentVersion, info.LatestVersion, runtime.GOOS+"-"+runtime.GOARCH))
		return fmt.Errorf("%s: %w", translateCLIMessage("update.checksum_failed"), err)
	}
	execPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	stagedPath, err := stageCLIBinary(execPath, tmpPath)
	if err != nil {
		return reportCLIUpdateReplacementFailure(execPath, err)
	}
	defer func() {
		if err := os.Remove(stagedPath); err != nil && !os.IsNotExist(err) {
			fmt.Fprintln(os.Stderr, translateCLIMessage("update.cleanup_warning", "error", err))
		}
	}()
	if err := os.Setenv(cliUpdateOldVersionEnv, info.CurrentVersion); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	if err := replaceCLIBinary(execPath, stagedPath); err != nil {
		return reportCLIUpdateReplacementFailure(execPath, err)
	}
	fmt.Println(translateCLIMessage("update.installed"))
	if err := restartCLI(execPath); err != nil {
		_ = os.Unsetenv(cliUpdateOldVersionEnv)
		return fmt.Errorf("%s: %w", translateCLIMessage("update.restart_failed"), err)
	}
	return nil
}

func stageCLIBinary(execPath, verifiedPath string) (string, error) {
	installed, err := os.Stat(execPath)
	if err != nil {
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	source, err := os.Open(verifiedPath)
	if err != nil {
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	defer func() { _ = source.Close() }()

	stagedPath := filepath.Join(filepath.Dir(execPath), "."+filepath.Base(execPath)+".new")
	staged, err := os.OpenFile(stagedPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	cleanup := func(cause error) (string, error) {
		closeErr := staged.Close()
		removeErr := os.Remove(stagedPath)
		if os.IsNotExist(removeErr) {
			removeErr = nil
		}
		return "", errors.Join(cause, closeErr, removeErr)
	}
	if _, err := io.Copy(staged, source); err != nil {
		return cleanup(fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err))
	}
	if err := staged.Sync(); err != nil {
		return cleanup(fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err))
	}
	if err := staged.Chmod(installed.Mode().Perm()); err != nil {
		return cleanup(fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err))
	}
	if err := staged.Close(); err != nil {
		removeErr := os.Remove(stagedPath)
		if os.IsNotExist(removeErr) {
			removeErr = nil
		}
		return "", errors.Join(fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err), removeErr)
	}
	return stagedPath, nil
}

func reportCLIUpdateReplacementFailure(execPath string, err error) error {
	_ = os.Unsetenv(cliUpdateOldVersionEnv)
	if isCLIBinaryPermissionError(err) {
		return fmt.Errorf("%s", translateCLIMessage("update.permission", "path", execPath))
	}
	return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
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
	return fmt.Errorf("%s", translateCLIMessage("update.channel_managed"))
}

// SetCLIUpdateBranch rejects client-side channel configuration.
func SetCLIUpdateBranch(branch string) error {
	return fmt.Errorf("%s", translateCLIMessage("update.channel_managed"))
}

// GetCLIUpdateBranch returns the configured update channel (defaulting to stable).
func GetCLIUpdateBranch() string {
	return "stable"
}

// CheckCLIUpdate reads release metadata from the configured server's autodiscover API.
func CheckCLIUpdate() (*CLIUpdateInfo, error) {
	client, err := configuredCLIUpdateClient()
	if err != nil {
		return nil, err
	}
	return discoverCLIUpdateInfo(client)
}

func configuredCLIUpdateClient() (*api.APIClient, error) {
	if apiClient != nil {
		return apiClient, nil
	}
	candidates, err := cliServerAddressCandidates()
	if err != nil {
		return nil, err
	}
	for _, candidate := range candidates {
		if err := verifyCLIServerAddress(candidate.address); err != nil {
			if candidate.explicit {
				return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.server_discovery_failed", "source", candidate.source, "address", candidate.address), err)
			}
			continue
		}
		client := api.NewAPIClient(candidate.address, cliUpdateToken(), 30, "v1")
		client.SetLanguage(resolveCLILanguage())
		if cliConfig != nil {
			client.SetRetryPolicy(cliConfig.Server.Retry, time.Duration(cliConfig.Server.RetryDelay)*time.Second)
		}
		return client, nil
	}
	return nil, fmt.Errorf("%s", translateCLIMessage("update.server_missing"))
}

func cliUpdateToken() string {
	token := ""
	if cliConfig != nil {
		token = cliConfig.Server.Token
	}
	if envToken := getCLIAuthTokenFromEnv(); envToken != "" {
		token = envToken
	}
	return token
}

func discoverCLIUpdateInfo(client *api.APIClient) (*CLIUpdateInfo, error) {
	discovery, err := client.Autodiscover()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.discovery_failed"), err)
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	versionInfo, ok := discovery.CLIVersions[platform]
	currentVersion := strings.TrimPrefix(Version, "v")
	if len(discovery.CLIVersions) == 0 {
		baseURL := strings.TrimRight(client.GetBaseURL(), "/")
		return &CLIUpdateInfo{CurrentVersion: currentVersion, LatestVersion: currentVersion, UpdateAvailable: false, ReleaseURL: baseURL}, nil
	}
	if !ok || versionInfo.Version == "" {
		return &CLIUpdateInfo{CurrentVersion: currentVersion, LatestVersion: currentVersion}, nil
	}
	latestVersion := strings.TrimPrefix(versionInfo.Version, "v")
	filename := paths.InternalName() + "-cli-" + platform
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}
	return &CLIUpdateInfo{
		CurrentVersion:  currentVersion,
		LatestVersion:   latestVersion,
		UpdateAvailable: compareCLIVersions(latestVersion, currentVersion) > 0,
		ReleaseURL:      strings.TrimRight(client.GetBaseURL(), "/"),
		DownloadURL:     client.GetAPIBaseURL() + "/cli/binaries/" + url.PathEscape(filename),
		AssetName:       filename,
		Checksum:        strings.ToLower(versionInfo.SHA256),
	}, nil
}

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
	return fmt.Errorf("%s", translateCLIMessage("update.too_old", "version", minimumVersion, "binary", BinaryName))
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
	if _, err := fmt.Fprint(writer, translateCLIMessage("update.prompt")); err != nil {
		return false, err
	}
	answer, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("%s: %w", translateCLIMessage("update.confirm_read"), err)
	}
	return setupConfirmationIsYes(strings.ToLower(strings.TrimSpace(answer)), resolveCLILanguage()), nil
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
		fmt.Fprintln(os.Stderr, translateCLIMessage("update.check_warning", "error", err))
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
	fmt.Fprintln(os.Stderr, translateCLIMessage("update.available_notice", "version", latestVersion, "binary", BinaryName))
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
		return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s", translateCLIMessage("update.http_status", "status", resp.StatusCode))
	}
	var release CLIGitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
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
		return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s", translateCLIMessage("update.http_status", "status", resp.StatusCode))
	}
	var releases []CLIGitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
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
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	request.Header.Set("Accept", "application/octet-stream")
	request.Header.Set("User-Agent", paths.InternalName()+"-cli/"+Version)
	if len(tokenValues) > 0 && strings.TrimSpace(tokenValues[0]) != "" {
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(tokenValues[0]))
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s", translateCLIMessage("update.http_status", "status", resp.StatusCode))
	}

	tmpDir, err := projecttemp.NewProjectRunDir("cli-update")
	if err != nil {
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	tmpPath := filepath.Join(tmpDir, "cli.update.tmp")
	tmpFile, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if cleanupErr := removeCLIUpdateTemp(tmpPath); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), cleanupErr))
		}
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	if _, err := io.Copy(tmpFile, resp.Body); err != nil {
		closeErr := tmpFile.Close()
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), errors.Join(err, closeErr, removeCLIUpdateTemp(tmpPath)))
	}
	if err := tmpFile.Close(); err != nil {
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), errors.Join(err, removeCLIUpdateTemp(tmpPath)))
	}
	if err := os.Chmod(tmpPath, 0755); err != nil {
		return "", fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), errors.Join(err, removeCLIUpdateTemp(tmpPath)))
	}
	return tmpPath, nil
}

// removeCLIUpdateTemp removes the downloaded update and its empty private dir.
func removeCLIUpdateTemp(tmpPath string) error {
	var cleanupErr error
	if err := os.Remove(tmpPath); err != nil && !os.IsNotExist(err) {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err))
	}
	if err := os.Remove(filepath.Join(filepath.Dir(tmpPath), ".owner.pid")); err != nil && !os.IsNotExist(err) {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err))
	}
	if err := os.Remove(filepath.Dir(tmpPath)); err != nil && !os.IsNotExist(err) {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err))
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
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", translateCLIMessage("update.http_status", "status", resp.StatusCode))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	// sha256.txt has one "{sha256}  {filename}" line per asset
	var expected string
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == assetName {
			expected = strings.ToLower(fields[0])
			break
		}
	}
	if expected == "" {
		return fmt.Errorf("%s", translateCLIMessage("update.checksum.no_entry", "asset", assetName))
	}

	binaryFile, err := os.Open(binaryPath)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	defer func() { _ = binaryFile.Close() }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, binaryFile); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != expected {
		return fmt.Errorf("%s", translateCLIMessage("update.checksum.mismatch", "expected", expected, "actual", actual))
	}
	return nil
}

func verifyCLIBinaryChecksum(binaryPath, expected string) error {
	if len(expected) != sha256.Size*2 {
		return fmt.Errorf("%s", translateCLIMessage("update.checksum.invalid"))
	}
	binaryFile, err := os.Open(binaryPath)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	defer func() { _ = binaryFile.Close() }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, binaryFile); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.operation_failed"), err)
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actual, expected) {
		return fmt.Errorf("%s", translateCLIMessage("update.checksum.mismatch", "expected", expected, "actual", actual))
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
