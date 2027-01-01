// SPDX-License-Identifier: MIT
package cmd

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/client/api"
	"github.com/apimgr/vidveil/src/common/display"
)

func TestCLIMinimumVersionError(t *testing.T) {
	tests := []struct {
		name               string
		current            string
		minimum            string
		wantError          bool
		wantMessageVersion string
	}{
		{name: "minimum unset", current: "1.0.0", wantError: false},
		{name: "at minimum", current: "1.2.0", minimum: "1.2.0", wantError: false},
		{name: "above minimum", current: "1.3.0", minimum: "1.2.0", wantError: false},
		{name: "below minimum", current: "1.1.9", minimum: "v1.2.0", wantError: true, wantMessageVersion: "1.2.0"},
		{name: "devel build below stable minimum", current: "f623b09", minimum: "1.2.0", wantError: true, wantMessageVersion: "1.2.0"},
		{name: "devel minimum exact match", current: "f623b09", minimum: "f623b09", wantError: false},
		{name: "different devel minimum", current: "f623b09", minimum: "c72bff5", wantError: true, wantMessageVersion: "c72bff5"},
		{name: "stable CLI with devel minimum", current: "1.2.0", minimum: "c72bff5", wantError: true, wantMessageVersion: "c72bff5"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := cliMinimumVersionError(test.current, test.minimum)
			if (err != nil) != test.wantError {
				t.Fatalf("cliMinimumVersionError() = %v, want error %t", err, test.wantError)
			}
			if err != nil && (!strings.Contains(err.Error(), test.wantMessageVersion) || !strings.Contains(err.Error(), "--update yes")) {
				t.Fatalf("minimum-version message does not include required version and upgrade command: %v", err)
			}
		})
	}
}

func TestShouldAutoUpdateCLI(t *testing.T) {
	if !shouldAutoUpdateCLI(true, true, false) {
		t.Fatal("non-interactive opted-in update should install automatically")
	}
	if shouldAutoUpdateCLI(true, false, false) {
		t.Fatal("non-interactive update should not install without opt-in")
	}
	if shouldAutoUpdateCLI(true, true, true) {
		t.Fatal("interactive update should prompt instead of silently installing")
	}
	if shouldAutoUpdateCLI(false, true, false) {
		t.Fatal("current CLI should not update")
	}
}

func TestShouldInstallCLIUpdateConsentPolicy(t *testing.T) {
	tests := []struct {
		name        string
		auto        bool
		explicit    bool
		interactive bool
		want        bool
	}{
		{name: "automatic noninteractive", auto: true, want: true},
		{name: "automatic interactive prompts", auto: true, interactive: true, want: false},
		{name: "explicit interactive consent", explicit: true, interactive: true, want: true},
		{name: "no consent", interactive: true, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldInstallCLIUpdate(true, test.auto, test.explicit, test.interactive); got != test.want {
				t.Fatalf("shouldInstallCLIUpdate() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestCLIUpdateCheckInteractionDetection(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		displayEnv  display.DisplayEnv
		interactive bool
	}{
		{name: "GUI-only no-command startup does not read terminal input", displayEnv: display.DisplayEnv{HasDisplay: true}},
		{name: "terminal no-command startup", displayEnv: display.DisplayEnv{IsTerminal: true}, interactive: true},
		{name: "GUI-only command stays noninteractive", args: []string{"search", "query"}, displayEnv: display.DisplayEnv{HasDisplay: true}},
		{name: "headless no-command startup", interactive: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := cliUpdateCheckIsInteractive(test.args, test.displayEnv); got != test.interactive {
				t.Fatalf("cliUpdateCheckIsInteractive() = %t, want %t", got, test.interactive)
			}
		})
	}
}

func TestCompareCLIBetaVersions(t *testing.T) {
	if got := compareCLIVersions("20261130123000-beta", "20261130122959-beta"); got != 1 {
		t.Fatalf("later beta timestamp comparison = %d, want 1", got)
	}
	if got := compareCLIVersions("20261130122959-beta", "20261130123000-beta"); got != -1 {
		t.Fatalf("earlier beta timestamp comparison = %d, want -1", got)
	}
	for _, malformed := range []string{"2026113012300-beta", "20261130123000-beta.1", "20260230000000-beta", "20261130123000-beta-extra"} {
		t.Run(malformed, func(t *testing.T) {
			if _, valid, invalidBeta := parseCLIBetaVersion(malformed); !invalidBeta || valid {
				t.Fatalf("parseCLIBetaVersion() = valid %t, malformed %t", valid, invalidBeta)
			}
			if got := compareCLIVersions(malformed, "20261130123000-beta"); got != 0 {
				t.Fatalf("malformed beta comparison = %d, want incomparable (0)", got)
			}
		})
	}
}

func TestCompareCLIVersionFormats(t *testing.T) {
	tests := []struct {
		name string
		new  string
		old  string
		want int
	}{
		{name: "stable semver order", new: "1.2.4", old: "1.2.3", want: 1},
		{name: "stable to beta requires artifact", new: "20261130123000-beta", old: "1.2.3", want: 1},
		{name: "beta to stable requires artifact", new: "1.2.3", old: "20261130123000-beta", want: 1},
		{name: "different devel commit requires artifact", new: "c72bff5", old: "f623b09", want: 1},
		{name: "same devel commit is current", new: "c72bff5", old: "c72bff5", want: 0},
		{name: "invalid candidate does not order", new: "2", old: "1.2.3", want: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := compareCLIVersions(test.new, test.old); got != test.want {
				t.Fatalf("compareCLIVersions(%q, %q) = %d, want %d", test.new, test.old, got, test.want)
			}
		})
	}
}

func TestLogCLIUpdateAuditWritesToFileAndStderr(t *testing.T) {
	logFile, err := os.CreateTemp(t.TempDir(), "cli-update-audit-")
	if err != nil {
		t.Fatal(err)
	}
	previousLogFile := cliLogOutputFile
	cliLogOutputFile = logFile
	t.Cleanup(func() {
		cliLogOutputFile = previousLogFile
		_ = logFile.Close()
	})
	previousStderr := os.Stderr
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = stderrWriter
	logCLIUpdateAudit("cli.update_completed", "old_version=1.0.0 new_version=1.1.0 os_arch=linux-amd64")
	_ = stderrWriter.Close()
	os.Stderr = previousStderr
	stderrOutput, err := io.ReadAll(stderrReader)
	_ = stderrReader.Close()
	if err != nil {
		t.Fatalf("read stderr audit entry: %v", err)
	}
	if err := logFile.Sync(); err != nil {
		t.Fatalf("sync CLI log: %v", err)
	}
	fileOutput, err := os.ReadFile(logFile.Name())
	if err != nil {
		t.Fatalf("read CLI log: %v", err)
	}
	if string(stderrOutput) != string(fileOutput) || !strings.Contains(string(fileOutput), "event=cli.update_completed old_version=1.0.0 new_version=1.1.0 os_arch=linux-amd64") {
		t.Fatalf("audit outputs differ or omit required fields: stderr=%q file=%q", stderrOutput, fileOutput)
	}
}

func TestUpdatePermissionDetection(t *testing.T) {
	wrappedPermissionError := errors.Join(errors.New("move failed"), os.ErrPermission)
	if !isCLIBinaryPermissionError(wrappedPermissionError) {
		t.Fatal("wrapped access-denied error should be recognized as a permission failure")
	}
}

func TestPromptForCLIUpdate(t *testing.T) {
	accepted, err := promptForCLIUpdate(strings.NewReader("yes\n"), &strings.Builder{})
	if err != nil || !accepted {
		t.Fatalf("yes response = (%t, %v), want accepted", accepted, err)
	}
	accepted, err = promptForCLIUpdate(strings.NewReader("no\n"), &strings.Builder{})
	if err != nil || accepted {
		t.Fatalf("no response = (%t, %v), want declined", accepted, err)
	}
}

func TestCheckCLIUpdateBeforeRequestsBlocksBelowMinimum(t *testing.T) {
	previousVersion := Version
	Version = "1.0.0"
	t.Cleanup(func() { Version = previousVersion })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/autodiscover" || r.URL.Query().Has("channel") {
			t.Errorf("unexpected bootstrap request: %s", r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"name":"vidveil","cli_min_version":"2.0.0","cli_versions":{}}}`))
	}))
	defer server.Close()

	previousClient, previousConfig := apiClient, cliConfig
	apiClient = api.NewAPIClient(server.URL, "", 5, "v1")
	cliConfig = &CLIConfig{Server: CLIServerConfig{Address: server.URL}}
	t.Cleanup(func() { apiClient, cliConfig = previousClient, previousConfig })

	err := checkCLIUpdateBeforeRequests(false)
	if err == nil || !strings.Contains(err.Error(), "requires 2.0.0") {
		t.Fatalf("checkCLIUpdateBeforeRequests() = %v, want minimum-version error", err)
	}
}
