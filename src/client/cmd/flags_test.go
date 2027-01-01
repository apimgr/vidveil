// SPDX-License-Identifier: MIT
package cmd

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	paths "github.com/apimgr/vidveil/src/client/paths"
	"gopkg.in/yaml.v3"
)

func TestParseCLILongFlagArgument(t *testing.T) {
	testCases := []struct {
		name         string
		argument     string
		wantFlagName string
		wantValue    string
		wantHasValue bool
	}{
		{
			name:         "space syntax",
			argument:     "--server",
			wantFlagName: "--server",
			wantValue:    "",
			wantHasValue: false,
		},
		{
			name:         "equals syntax",
			argument:     "--server=https://x.scour.li",
			wantFlagName: "--server",
			wantValue:    "https://x.scour.li",
			wantHasValue: true,
		},
		{
			name:         "non flag argument",
			argument:     "search",
			wantFlagName: "search",
			wantValue:    "",
			wantHasValue: false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			gotFlagName, gotValue, gotHasValue := parseCLILongFlagArgument(testCase.argument)
			if gotFlagName != testCase.wantFlagName {
				t.Fatalf("flag name = %q, want %q", gotFlagName, testCase.wantFlagName)
			}
			if gotValue != testCase.wantValue {
				t.Fatalf("flag value = %q, want %q", gotValue, testCase.wantValue)
			}
			if gotHasValue != testCase.wantHasValue {
				t.Fatalf("has value = %t, want %t", gotHasValue, testCase.wantHasValue)
			}
		})
	}
}

func TestReadCLILongFlagValue(t *testing.T) {
	testCases := []struct {
		name          string
		args          []string
		index         int
		wantValue     string
		wantNextIndex int
		wantHasValue  bool
	}{
		{
			name:          "reads equals syntax",
			args:          []string{"--token=abc123"},
			index:         0,
			wantValue:     "abc123",
			wantNextIndex: 0,
			wantHasValue:  true,
		},
		{
			name:          "reads following argument",
			args:          []string{"--token", "abc123"},
			index:         0,
			wantValue:     "abc123",
			wantNextIndex: 1,
			wantHasValue:  true,
		},
		{
			name:          "missing value",
			args:          []string{"--token"},
			index:         0,
			wantValue:     "",
			wantNextIndex: 0,
			wantHasValue:  false,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			gotValue, gotNextIndex, gotHasValue := readCLILongFlagValue(testCase.args, testCase.index)
			if gotValue != testCase.wantValue {
				t.Fatalf("flag value = %q, want %q", gotValue, testCase.wantValue)
			}
			if gotNextIndex != testCase.wantNextIndex {
				t.Fatalf("next index = %d, want %d", gotNextIndex, testCase.wantNextIndex)
			}
			if gotHasValue != testCase.wantHasValue {
				t.Fatalf("has value = %t, want %t", gotHasValue, testCase.wantHasValue)
			}
		})
	}
}

func TestParseCLIGlobalFlagsSupportsEqualsSyntax(t *testing.T) {
	cliConfigFilePath = ""
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	remainingArgs := ParseCLIGlobalFlags([]string{
		"--server=https://x.scour.li",
		"--token=abc123",
		"--token-file=/tmp/token",
		"--format=json",
		"--config=/tmp/cli.yml",
		"--color=no",
		"--debug",
		"search",
		"demo",
	})

	if serverAddressFlag != "https://x.scour.li" {
		t.Fatalf("server address = %q, want %q", serverAddressFlag, "https://x.scour.li")
	}
	if apiTokenFlag != "abc123" {
		t.Fatalf("API token = %q, want %q", apiTokenFlag, "abc123")
	}
	if tokenFilePath != "/tmp/token" {
		t.Fatalf("token file = %q, want %q", tokenFilePath, "/tmp/token")
	}
	if outputFormatFlag != "json" {
		t.Fatalf("output format = %q, want %q", outputFormatFlag, "json")
	}
	if cliConfigFilePath != "/tmp/cli.yml" {
		t.Fatalf("config file = %q, want %q", cliConfigFilePath, "/tmp/cli.yml")
	}
	if colorFlag != "no" {
		t.Fatalf("color flag = %q, want %q", colorFlag, "no")
	}
	if !debugModeEnabled {
		t.Fatal("debug mode = false, want true")
	}
	if len(remainingArgs) != 2 || remainingArgs[0] != "search" || remainingArgs[1] != "demo" {
		t.Fatalf("remaining args = %#v, want [search demo]", remainingArgs)
	}
}

func TestParseCLIGlobalFlagsRejectsNoncanonicalOutputFormats(t *testing.T) {
	for _, format := range []string{"yaml", "csv"} {
		t.Run(format, func(t *testing.T) {
			outputFormatFlag = ""
			cliFlagParseError = nil
			ParseCLIGlobalFlags([]string{"--format", format})
			if cliFlagParseError == nil {
				t.Fatalf("--format %s was accepted", format)
			}
			if !strings.Contains(cliFlagParseError.Error(), "use table, json, or plain") {
				t.Fatalf("error = %q, want supported-format guidance", cliFlagParseError)
			}
		})
	}
}

func TestParseCLIGlobalFlagsPreservesSearchSeparator(t *testing.T) {
	for _, args := range [][]string{
		{"--", "search"},
		{"--format", "json", "--", "engines", "--all"},
	} {
		remaining := ParseCLIGlobalFlags(args)
		separatorIndex := slices.Index(remaining, "--")
		if separatorIndex < 0 {
			t.Fatalf("ParseCLIGlobalFlags(%q) = %q, missing search separator", args, remaining)
		}
		if separatorIndex+1 >= len(remaining) {
			t.Fatalf("ParseCLIGlobalFlags(%q) = %q, missing search term", args, remaining)
		}
	}
}

func TestParseCLIGlobalFlagsDefersLeadingVersionFlag(t *testing.T) {
	versionFlagRequested = false
	remainingArgs := ParseCLIGlobalFlags([]string{"--version", "search", "example"})
	if !versionFlagRequested {
		t.Fatal("leading --version did not request version output")
	}
	if len(remainingArgs) != 0 {
		t.Fatalf("remaining arguments = %q, want none after leading --version", remainingArgs)
	}
}

func TestPrepareCLIInvocationVersionSkipsMalformedConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	configDir := filepath.Join(homeDir, ".config", "apimgr", "vidveil")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(configDir, "cli.yml")
	if err := os.WriteFile(configFile, nil, 0600); err != nil {
		t.Fatal(err)
	}

	args := []string{"--version"}
	if _, err := prepareCLIInvocation(&args); err != nil {
		t.Fatalf("prepareCLIInvocation(--version) with an empty config returned error: %v", err)
	}
}

func TestParseCLIGlobalFlagsSupportsGlobalFlagsAfterCommand(t *testing.T) {
	cliConfigFilePath = ""
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	remainingArgs := ParseCLIGlobalFlags([]string{
		"engines",
		"--all",
		"--format",
		"json",
		"--color=no",
	})

	if outputFormatFlag != "json" {
		t.Fatalf("output format after command = %q, want %q", outputFormatFlag, "json")
	}
	if colorFlag != "no" {
		t.Fatalf("color flag after command = %q, want %q", colorFlag, "no")
	}
	if len(remainingArgs) != 2 || remainingArgs[0] != "engines" || remainingArgs[1] != "--all" {
		t.Fatalf("remaining args after command = %#v, want [engines --all]", remainingArgs)
	}
}

func TestParseCLIGlobalFlagsAcceptsUpdateConsentWithCommand(t *testing.T) {
	for _, args := range [][]string{
		{"--update", "yes", "search", "demo"},
		{"search", "demo", "--update", "yes"},
	} {
		updateConsentProvided = false
		remaining := ParseCLIGlobalFlags(args)
		if !updateConsentProvided {
			t.Errorf("ParseCLIGlobalFlags(%q) did not record update consent", args)
		}
		if len(remaining) == 0 || remaining[0] != "search" {
			t.Errorf("ParseCLIGlobalFlags(%q) = %q, want search command retained", args, remaining)
		}
	}
}

func TestParseCLIGlobalFlagsResolvesNamedConfigFiles(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))

	cliConfigFilePath = ""
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	remainingArgs := ParseCLIGlobalFlags([]string{"--config", "test", "search", "demo"})
	wantConfigFilePath := filepath.Join(paths.ConfigDir(), "test.yml")

	if cliConfigFilePath != wantConfigFilePath {
		t.Fatalf("config file = %q, want %q", cliConfigFilePath, wantConfigFilePath)
	}
	if len(remainingArgs) != 2 || remainingArgs[0] != "search" || remainingArgs[1] != "demo" {
		t.Fatalf("remaining args = %#v, want [search demo]", remainingArgs)
	}
}

func TestGetCLIAuthTokenFromEnv(t *testing.T) {
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "ignored-compatibility-alias")
	t.Setenv("TOKEN", "")

	if gotToken := getCLIAuthTokenFromEnv(); gotToken != "" {
		t.Fatalf("token with no env = %q, want empty", gotToken)
	}

	t.Setenv("TOKEN", "fallback-token")
	if gotToken := getCLIAuthTokenFromEnv(); gotToken != "fallback-token" {
		t.Fatalf("fallback token = %q, want %q", gotToken, "fallback-token")
	}

	t.Setenv("VIDVEIL_TOKEN", "canonical-token")
	if gotToken := getCLIAuthTokenFromEnv(); gotToken != "canonical-token" {
		t.Fatalf("canonical token = %q, want %q", gotToken, "canonical-token")
	}
}

func TestGetCLIServerAddressFromEnv(t *testing.T) {
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "ignored-compatibility-alias")

	if gotServerAddress := getCLIServerAddressFromEnv(); gotServerAddress != "" {
		t.Fatalf("server address with no env = %q, want empty", gotServerAddress)
	}

	if gotServerAddress := getCLIServerAddressFromEnv(); gotServerAddress != "" {
		t.Fatalf("compatibility alias address = %q, want empty", gotServerAddress)
	}

	t.Setenv("VIDVEIL_SERVER_URL", "https://canonical.example.com")
	if gotServerAddress := getCLIServerAddressFromEnv(); gotServerAddress != "https://canonical.example.com" {
		t.Fatalf("canonical server address = %q, want %q", gotServerAddress, "https://canonical.example.com")
	}
}

func TestDomainEnvironmentServerAddress(t *testing.T) {
	testCases := []struct {
		name    string
		domain  string
		port    string
		want    string
		wantSet bool
		wantErr bool
	}{
		{name: "domain uses HTTPS by default", domain: "example.com", want: "https://example.com", wantSet: true},
		{name: "port 80 uses HTTP", domain: "example.com", port: "80", want: "http://example.com:80", wantSet: true},
		{name: "other port uses HTTPS", domain: "example.com", port: "8443", want: "https://example.com:8443", wantSet: true},
		{name: "full URL ignores port", domain: "https://example.com/path", port: "80", want: "https://example.com/path", wantSet: true},
		{name: "invalid port fails", domain: "example.com", port: "bad", wantErr: true},
		{name: "unset domain", wantSet: false},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv("DOMAIN", testCase.domain)
			t.Setenv("PORT", testCase.port)
			got, gotSet, err := domainEnvironmentServerAddress()
			if (err != nil) != testCase.wantErr {
				t.Fatalf("error = %v, wantErr = %t", err, testCase.wantErr)
			}
			if gotSet != testCase.wantSet || got != testCase.want {
				t.Fatalf("server address = (%q, %t), want (%q, %t)", got, gotSet, testCase.want, testCase.wantSet)
			}
		})
	}
}

func TestVerifyCLIServerAddressRequiresProjectDiscovery(t *testing.T) {
	originalCLIConfig := cliConfig
	cliConfig = &CLIConfig{}
	cliConfig.Server.Timeout = 2
	cliConfig.Server.APIVersion = "v1"
	t.Cleanup(func() { cliConfig = originalCLIConfig })

	for _, testCase := range []struct {
		name    string
		project string
		wantErr bool
	}{
		{name: "matching project", project: ProjectName},
		{name: "different project", project: "another-project", wantErr: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if request.URL.Path != "/api/autodiscover" {
					t.Errorf("request path = %q, want /api/autodiscover", request.URL.Path)
				}
				writer.Header().Set("Content-Type", "application/json")
				_, _ = writer.Write([]byte(`{"ok":true,"data":{"name":"` + testCase.project + `"}}`))
			}))
			defer server.Close()
			if err := verifyCLIServerAddress(server.URL); (err != nil) != testCase.wantErr {
				t.Fatalf("verifyCLIServerAddress() error = %v, wantErr = %t", err, testCase.wantErr)
			}
		})
	}
}

func TestLoadCLIConfigFromFileWritesServerURLWhenConfigEmpty(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	server := newVidveilAutodiscoverTestServer(t)
	serverAddressFlag = server.URL
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}
	if err := resolveCLIServerAddress([]string{"--server"}, false); err != nil {
		t.Fatalf("resolving verified server: %v", err)
	}

	if cliConfig.Server.Address != server.URL {
		t.Fatalf("server address = %q, want %q", cliConfig.Server.Address, server.URL)
	}

	configData, err := os.ReadFile(cliConfigFilePath)
	if err != nil {
		t.Fatalf("reading config file: %v", err)
	}
	configText := string(configData)
	if !strings.Contains(configText, "url: "+server.URL) {
		t.Fatalf("config file missing server.url entry:\n%s", configText)
	}
	if strings.Contains(configText, "address:") {
		t.Fatalf("config file should not write legacy server.address entry:\n%s", configText)
	}
}

func TestLoadCLIConfigFromFilePreservesExistingServerURL(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = "https://session-only.example.com"
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte("server:\n  url: https://configured.example.com\n  timeout: 30\n"), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Server.Address != "https://session-only.example.com" {
		t.Fatalf("server address = %q, want %q", cliConfig.Server.Address, "https://session-only.example.com")
	}

	configData, err := os.ReadFile(cliConfigFilePath)
	if err != nil {
		t.Fatalf("reading config file: %v", err)
	}
	if strings.Contains(string(configData), "session-only.example.com") {
		t.Fatalf("config file should keep the original saved server:\n%s", string(configData))
	}
}

func TestLoadCLIConfigFromFileSkipsInvalidServerWithoutSavingOfficialSite(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	server := newVidveilAutodiscoverTestServer(t)
	originalOfficialSite := OfficialSite
	t.Cleanup(func() { OfficialSite = originalOfficialSite })
	OfficialSite = server.URL
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte("server:\n  url: invalid-url\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}
	if err := resolveCLIServerAddress([]string{"list"}, false); err != nil {
		t.Fatalf("resolving valid fallback server: %v", err)
	}
	if cliConfig.Server.Address != server.URL {
		t.Fatalf("resolved address = %q, want OfficialSite %q", cliConfig.Server.Address, server.URL)
	}
	contents, err := os.ReadFile(cliConfigFilePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "url: invalid-url") {
		t.Fatalf("OfficialSite fallback overwrote saved config:\n%s", contents)
	}
}

func TestLoadCLIConfigRejectsInvalidDisplayMode(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte("display:\n  mode: fullscreen\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err := LoadCLIConfigFromFile()
	if ExitCodeForError(err) != ExitConfig {
		t.Fatalf("invalid display.mode error code = %d, want %d (error %v)", ExitCodeForError(err), ExitConfig, err)
	}
}

func TestCheckCLITokenValidityDistinguishesUnauthorizedFromIndeterminate(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		status    int
		wantValid bool
		wantKnown bool
	}{
		{name: "valid", status: http.StatusOK, wantValid: true, wantKnown: true},
		{name: "unauthorized", status: http.StatusUnauthorized, wantKnown: true},
		{name: "server error", status: http.StatusServiceUnavailable},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/server/auth/check" {
					t.Errorf("auth check path = %q", r.URL.Path)
				}
				w.WriteHeader(testCase.status)
				if testCase.status == http.StatusOK {
					_, _ = w.Write([]byte(`{"ok":true,"data":{"kind":"owner"}}`))
				}
			}))
			defer server.Close()
			valid, known := checkCLITokenValidity(server.URL, "test-token")
			if valid != testCase.wantValid || known != testCase.wantKnown {
				t.Fatalf("validity = (%t, %t), want (%t, %t)", valid, known, testCase.wantValid, testCase.wantKnown)
			}
		})
	}
}

// TestLoadCLIConfigFromFileRejectsInsecureConfigPermissions verifies that when
// cli.yml has world/group-readable permissions the CLI returns an error and writes
// a warning to stderr — it must NOT silently chmod the file (AI.md PART 32).
func TestLoadCLIConfigFromFileRejectsInsecureConfigPermissions(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	// Write with insecure (world-readable) permissions
	if err := os.WriteFile(cliConfigFilePath, []byte("server:\n  url: https://configured.example.com\n"), 0644); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	// Per AI.md PART 32: must return an error, not silently fix the file
	if err := LoadCLIConfigFromFile(); err == nil {
		t.Fatal("expected LoadCLIConfigFromFile to return an error for insecure config permissions, got nil")
	}

	// File must still have the original insecure permissions — never silently fixed
	fileInfo, err := os.Stat(cliConfigFilePath)
	if err != nil {
		t.Fatalf("stating config file: %v", err)
	}
	if fileInfo.Mode().Perm()&0o077 == 0 {
		t.Fatal("EnsureCLIConfigFilePermissions must NOT silently chmod the file; permissions were changed")
	}
}

func TestLoadCLIConfigFromFileReadsTopLevelToken(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte("server:\n  url: https://configured.example.com\n  timeout: 30s\nauth:\n  token: cfg-token\n"), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Server.Token != "cfg-token" {
		t.Fatalf("config token = %q, want %q", cliConfig.Server.Token, "cfg-token")
	}
}

func TestLoadCLIConfigFromFileAutoCreatesMissingConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	originalOfficialSite := OfficialSite
	t.Cleanup(func() {
		OfficialSite = originalOfficialSite
	})
	OfficialSite = ""

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	configData, err := os.ReadFile(cliConfigFilePath)
	if err != nil {
		t.Fatalf("reading created config file: %v", err)
	}
	configText := string(configData)
	if !strings.Contains(configText, "timeout: 30s") {
		t.Fatalf("config file missing default timeout:\n%s", configText)
	}
	if !strings.Contains(configText, "api_version: v1") {
		t.Fatalf("config file missing default server.api_version:\n%s", configText)
	}
	if !strings.Contains(configText, "retry: 3") {
		t.Fatalf("config file missing default server.retry:\n%s", configText)
	}
	if !strings.Contains(configText, "retry_delay: 1s") {
		t.Fatalf("config file missing default server.retry_delay:\n%s", configText)
	}
	if !strings.Contains(configText, "auth:") {
		t.Fatalf("config file missing auth section:\n%s", configText)
	}
	if !strings.Contains(configText, "token_file: \"\"") {
		t.Fatalf("config file missing default auth.token_file entry:\n%s", configText)
	}
	if !strings.Contains(configText, "format: table") {
		t.Fatalf("config file missing default output format:\n%s", configText)
	}
	if !strings.Contains(configText, "color: auto") {
		t.Fatalf("config file missing default color mode:\n%s", configText)
	}
	if strings.Contains(configText, "emoji:") {
		t.Fatalf("config file should leave terminal.emoji unset for automatic behavior:\n%s", configText)
	}
	if !strings.Contains(configText, "pager: auto") {
		t.Fatalf("config file missing default output pager:\n%s", configText)
	}
	if !strings.Contains(configText, "quiet: false") {
		t.Fatalf("config file missing default output quiet setting:\n%s", configText)
	}
	if !strings.Contains(configText, "verbose: false") {
		t.Fatalf("config file missing default output verbose setting:\n%s", configText)
	}
	if !strings.Contains(configText, "logging:") || strings.Contains(configText, "log:") {
		t.Fatalf("config file does not use the canonical logging section:\n%s", configText)
	}
	if !strings.Contains(configText, "level: warn") {
		t.Fatalf("config file missing default logging level:\n%s", configText)
	}
	if !strings.Contains(configText, "rotate: weekly,50MB") {
		t.Fatalf("config file missing default logging rotation:\n%s", configText)
	}
	if !strings.Contains(configText, "retention: none") {
		t.Fatalf("config file missing default logging retention:\n%s", configText)
	}
	if !strings.Contains(configText, "lang: auto") || !strings.Contains(configText, "auto_install: false") {
		t.Fatalf("config file is missing canonical language/update defaults:\n%s", configText)
	}
	if strings.Contains(configText, "check_interval:") || strings.Contains(configText, "\nlang:") {
		t.Fatalf("config file contains unsupported CLI keys:\n%s", configText)
	}
	if !strings.Contains(configText, "cache:") {
		t.Fatalf("config file missing cache section:\n%s", configText)
	}
	if !strings.Contains(configText, "response_expiry: 5m") {
		t.Fatalf("config file missing default cache response expiry:\n%s", configText)
	}
	if !strings.Contains(configText, "max_size: 100MB") {
		t.Fatalf("config file missing default cache max size:\n%s", configText)
	}
	if !strings.Contains(configText, "enabled: true") {
		t.Fatalf("config file missing default tui.enabled:\n%s", configText)
	}
	if !strings.Contains(configText, "theme: dark") {
		t.Fatalf("config file missing default theme:\n%s", configText)
	}
	if !strings.Contains(configText, "mouse: true") {
		t.Fatalf("config file missing default tui.mouse:\n%s", configText)
	}
	if !strings.Contains(configText, "unicode: true") {
		t.Fatalf("config file missing default tui.unicode:\n%s", configText)
	}
	if !strings.Contains(configText, "debug: false") {
		t.Fatalf("config file missing default debug setting:\n%s", configText)
	}
}

func TestCLITerminalConfigParsesFlexibleBooleanYAML(t *testing.T) {
	var terminalConfig CLITerminalConfig
	if err := yaml.Unmarshal([]byte("color: enabled\nemoji: true\n"), &terminalConfig); err != nil {
		t.Fatalf("unmarshal CLI terminal config: %v", err)
	}
	if terminalConfig.Color != "on" || terminalConfig.Emoji != "yes" {
		t.Fatalf("truthy terminal settings = color %q, emoji %q; want on/yes", terminalConfig.Color, terminalConfig.Emoji)
	}
	if err := yaml.Unmarshal([]byte("color: disabled\nemoji: false\n"), &terminalConfig); err != nil {
		t.Fatalf("unmarshal falsey CLI terminal config: %v", err)
	}
	if terminalConfig.Color != "off" || terminalConfig.Emoji != "no" {
		t.Fatalf("falsey terminal settings = color %q, emoji %q; want off/no", terminalConfig.Color, terminalConfig.Emoji)
	}
}

func TestWriteCLIConfigFilePersistsCanonicalAuthToken(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))

	configFilePath := filepath.Join(paths.ConfigDir(), "cli.yml")
	fileCLIConfig := CLIConfig{}
	fileCLIConfig.Server.Address = "https://configured.example.com"
	fileCLIConfig.Auth.Token = "cfg-token"
	fileCLIConfig.Server.Timeout = 30
	fileCLIConfig.Output.Format = "table"
	fileCLIConfig.Terminal.Color = "auto"

	if err := writeCLIConfigFile(fileCLIConfig, configFilePath); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	configData, err := os.ReadFile(configFilePath)
	if err != nil {
		t.Fatalf("reading config file: %v", err)
	}
	configText := string(configData)
	if !strings.Contains(configText, "auth:\n    token: cfg-token") {
		t.Fatalf("config file missing auth.token entry:\n%s", configText)
	}
	if strings.Contains(configText, "\ntoken: cfg-token\n") {
		t.Fatalf("config file should not write legacy top-level token entry:\n%s", configText)
	}
}

func TestLoadCLIConfigFromFileEnvironmentOverridesConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "https://env.example.com")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "env-token")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "json")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "no")
	t.Setenv("VIDVEIL_OUTPUT_EMOJI", "enabled")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "45")
	t.Setenv("VIDVEIL_DEBUG", "enabled")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "server:\n  url: https://configured.example.com\n  timeout: 30s\ntoken: cfg-token\noutput:\n  format: table\n  color: auto\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Server.Address != "https://env.example.com" {
		t.Fatalf("server address = %q, want %q", cliConfig.Server.Address, "https://env.example.com")
	}
	if cliConfig.Server.Token != "env-token" {
		t.Fatalf("token = %q, want %q", cliConfig.Server.Token, "env-token")
	}
	if cliConfig.Output.Format != "json" {
		t.Fatalf("output format = %q, want %q", cliConfig.Output.Format, "json")
	}
	if cliConfig.Terminal.Color != "off" {
		t.Fatalf("output color = %q, want %q", cliConfig.Terminal.Color, "off")
	}
	if cliConfig.Terminal.Emoji != "yes" {
		t.Fatalf("output emoji = %q, want %q", cliConfig.Terminal.Emoji, "yes")
	}
	if cliConfig.Server.Timeout != 45 {
		t.Fatalf("timeout = %d, want %d", cliConfig.Server.Timeout, 45)
	}
	if !debugModeEnabled {
		t.Fatal("debug mode = false, want true")
	}
}

func TestApplyCLIEnvironmentOverridesInvalidDebugUsesConfigValue(t *testing.T) {
	for _, key := range []string{
		"VIDVEIL_SERVER_URL", "VIDVEIL_SERVER", "VIDVEIL_TOKEN", "VIDVEIL_CLI_TOKEN",
		"VIDVEIL_OUTPUT_FORMAT", "VIDVEIL_OUTPUT_COLOR", "VIDVEIL_OUTPUT_EMOJI", "VIDVEIL_SERVER_TIMEOUT",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("VIDVEIL_DEBUG", "invalid")
	cliConfig = &CLIConfig{Debug: true}
	debugModeEnabled = true
	if err := applyCLIEnvironmentOverrides(); err != nil {
		t.Fatalf("applyCLIEnvironmentOverrides: %v", err)
	}
	if !debugModeEnabled {
		t.Fatal("invalid VIDVEIL_DEBUG overrode the enabled cli.yml value")
	}
}

func TestLoadCLIConfigFromFileTokenFileFlagOverridesEnvironment(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "env-token")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")
	t.Setenv("LANG", "")
	t.Setenv("LC_ALL", "")

	tokenFilePath = filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFilePath, []byte("flag-file-token\n"), 0600); err != nil {
		t.Fatalf("writing token file: %v", err)
	}

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Server.Token != "flag-file-token" {
		t.Fatalf("token = %q, want %q", cliConfig.Server.Token, "flag-file-token")
	}
}

// TestLoadCLIConfigFromFileRejectsInsecureTokenFilePermissions verifies that when
// the default token file has world/group-readable permissions the CLI returns an error
// and must NOT silently chmod the file (AI.md PART 32).
func TestLoadCLIConfigFromFileRejectsInsecureTokenFilePermissions(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	defaultTokenFilePath := paths.TokenFile()
	if err := os.MkdirAll(filepath.Dir(defaultTokenFilePath), 0700); err != nil {
		t.Fatalf("creating token dir: %v", err)
	}
	// Write with insecure (world-readable) permissions
	if err := os.WriteFile(defaultTokenFilePath, []byte("default-token\n"), 0644); err != nil {
		t.Fatalf("writing token file: %v", err)
	}

	// Per AI.md PART 32: must return an error, not silently fix the file
	if err := LoadCLIConfigFromFile(); err == nil {
		t.Fatal("expected LoadCLIConfigFromFile to return an error for insecure token permissions, got nil")
	}

	// File must still have the original insecure permissions — never silently fixed
	fileInfo, err := os.Stat(defaultTokenFilePath)
	if err != nil {
		t.Fatalf("stating token file: %v", err)
	}
	if fileInfo.Mode().Perm()&0o077 == 0 {
		t.Fatal("EnsureCLIDefaultTokenFilePermissions must NOT silently chmod the file; permissions were changed")
	}
}

func TestWriteCLIDefaultTokenFileUsesRestrictedPermissions(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))

	if err := writeCLIDefaultTokenFile("saved-token"); err != nil {
		t.Fatalf("writing default token file: %v", err)
	}

	defaultTokenFilePath := paths.TokenFile()
	tokenData, err := os.ReadFile(defaultTokenFilePath)
	if err != nil {
		t.Fatalf("reading token file: %v", err)
	}
	if string(tokenData) != "saved-token" {
		t.Fatalf("token file contents = %q, want %q", string(tokenData), "saved-token")
	}

	fileInfo, err := os.Stat(defaultTokenFilePath)
	if err != nil {
		t.Fatalf("stating token file: %v", err)
	}
	if fileInfo.Mode().Perm() != 0600 {
		t.Fatalf("token file permissions = %v, want %v", fileInfo.Mode().Perm(), os.FileMode(0600))
	}
	if err := paths.EnsurePathOwnership(defaultTokenFilePath); err != nil {
		t.Fatalf("verifying token ownership: %v", err)
	}
}

func TestPersistCLIOwnerTokenUsesSelectedProfileConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	previousConfig, previousConfigPath, previousTokenPath := cliConfig, cliConfigFilePath, tokenFilePath
	previousNotice := ownerTokenNoticeShown
	t.Cleanup(func() {
		cliConfig = previousConfig
		cliConfigFilePath = previousConfigPath
		tokenFilePath = previousTokenPath
		ownerTokenNoticeShown = previousNotice
	})
	cliConfigFilePath = filepath.Join(homeDir, ".config", "apimgr", "vidveil", "profiles", "work.yml")
	tokenFilePath = ""
	cliConfig = &CLIConfig{}

	profileToken := "own_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
	if err := persistCLIOwnerToken(profileToken); err != nil {
		t.Fatalf("persisting profile owner token: %v", err)
	}
	profileData, err := os.ReadFile(cliConfigFilePath)
	if err != nil {
		t.Fatalf("reading selected profile: %v", err)
	}
	if !strings.Contains(string(profileData), "token: "+profileToken) {
		t.Fatalf("selected profile did not receive the token: %s", profileData)
	}

	cliConfig.Auth.TokenFile = filepath.Join(homeDir, ".config", "apimgr", "vidveil", "profile-token")
	fileToken := "own_1234567890ABCDEFGHIJKLMNOPQRSTUV"
	if err := persistCLIOwnerToken(fileToken); err != nil {
		t.Fatalf("persisting owner token to config: %v", err)
	}
	fileData, err := os.ReadFile(cliConfigFilePath)
	if err != nil {
		t.Fatalf("reading selected profile: %v", err)
	}
	if !strings.Contains(string(fileData), "token: "+profileToken) || strings.Contains(string(fileData), fileToken) {
		t.Fatalf("selected profile owner token changed unexpectedly: %s", fileData)
	}
}

func TestLoadCLIConfigFromFileReadsAuthTokenFromConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "server:\n  url: https://configured.example.com\nauth:\n  token: auth-token\n  token_file: \"\"\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Server.Token != "auth-token" {
		t.Fatalf("token = %q, want %q", cliConfig.Server.Token, "auth-token")
	}
}

func TestLoadCLIConfigFromFileReadsAuthTokenFileFromConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	configTokenFilePath := filepath.Join(t.TempDir(), "config-token")
	if err := os.WriteFile(configTokenFilePath, []byte("config-file-token\n"), 0600); err != nil {
		t.Fatalf("writing config token file: %v", err)
	}

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "server:\n  url: https://configured.example.com\nauth:\n  token: auth-token\n  token_file: " + configTokenFilePath + "\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Server.Token != "config-file-token" {
		t.Fatalf("token = %q, want %q", cliConfig.Server.Token, "config-file-token")
	}
}

func TestLoadCLIConfigFromFileReadsOutputVerboseFromConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "server:\n  url: https://configured.example.com\noutput:\n  format: table\n  quiet: false\n  verbose: true\nterminal:\n  color: auto\n  pager: auto\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if !cliConfig.Output.Verbose {
		t.Fatal("expected output.verbose config to enable verbose output")
	}
}

func TestLoadCLIConfigFromFileDefersInvalidOutputColorToOutputPolicy(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	for _, key := range []string{
		"VIDVEIL_SERVER_URL", "VIDVEIL_SERVER", "VIDVEIL_TOKEN", "VIDVEIL_CLI_TOKEN",
		"VIDVEIL_OUTPUT_FORMAT", "VIDVEIL_OUTPUT_COLOR", "VIDVEIL_OUTPUT_EMOJI", "VIDVEIL_SERVER_TIMEOUT", "VIDVEIL_DEBUG",
	} {
		t.Setenv(key, "")
	}
	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	configYAML := "terminal:\n  color: invalid\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}
	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config with invalid terminal.color: %v", err)
	}
	if cliConfig.Terminal.Color != "invalid" {
		t.Fatalf("terminal.color = %q, want invalid value retained for fallback", cliConfig.Terminal.Color)
	}
	if _, err := cliOutputColorMode(cliConfig.Terminal.Color); err == nil {
		t.Fatal("invalid terminal.color unexpectedly validated")
	}
}

func TestApplyCLIEnvironmentOverridesInvalidColorFallsThroughToConfig(t *testing.T) {
	for _, key := range []string{
		"VIDVEIL_SERVER_URL", "VIDVEIL_SERVER", "VIDVEIL_TOKEN", "VIDVEIL_CLI_TOKEN",
		"VIDVEIL_OUTPUT_FORMAT", "VIDVEIL_OUTPUT_EMOJI", "VIDVEIL_SERVER_TIMEOUT", "VIDVEIL_DEBUG",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "invalid")
	cliConfig = &CLIConfig{}
	cliConfig.Terminal.Color = "off"
	if err := applyCLIEnvironmentOverrides(); err != nil {
		t.Fatalf("applying invalid color environment override: %v", err)
	}
	if cliConfig.Terminal.Color != "off" {
		t.Fatalf("terminal.color = %q, want lower config value off", cliConfig.Terminal.Color)
	}
}

func TestLoadCLIConfigFromFileReadsLogAndCacheFromConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("LC_ALL", "")
	t.Setenv("LANG", "")
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "server:\n  url: https://configured.example.com\nlogging:\n  level: debug\n  file: /tmp/vidveil-cli.log\n  rotate: daily,20MB\n  retention: 7\ncache:\n  response_expiry: 10m\n  max_size: 200MB\ntui:\n  mouse: yes\ndefaults:\n  lang: es\nupdate:\n  auto_install: false\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Logging.Level != "debug" {
		t.Fatalf("logging level = %q, want %q", cliConfig.Logging.Level, "debug")
	}
	if cliConfig.Logging.File != "/tmp/vidveil-cli.log" {
		t.Fatalf("logging file = %q, want %q", cliConfig.Logging.File, "/tmp/vidveil-cli.log")
	}
	if cliConfig.Logging.Rotate != "daily,20MB" {
		t.Fatalf("logging rotation = %q, want %q", cliConfig.Logging.Rotate, "daily,20MB")
	}
	if cliConfig.Logging.Retention != "7" {
		t.Fatalf("logging retention = %q, want %q", cliConfig.Logging.Retention, "7")
	}
	if cliConfig.Defaults.Lang != "es" || resolveCLILanguage() != "es" {
		t.Fatalf("configured defaults.lang = %q, resolved language = %q, want es", cliConfig.Defaults.Lang, resolveCLILanguage())
	}
	previousLanguageFlag := cliLanguageFlag
	cliLanguageFlag = "xx"
	if got := resolveCLILanguage(); got != "en" {
		cliLanguageFlag = previousLanguageFlag
		t.Fatalf("unsupported --lang resolved to %q, want English en", got)
	}
	cliLanguageFlag = previousLanguageFlag
	if !cliConfig.TUI.Mouse {
		t.Fatal("expected tui.mouse to accept the shared truthy boolean syntax")
	}
	if cliConfig.Cache.ResponseExpiry != "10m" {
		t.Fatalf("cache response expiry = %q, want %q", cliConfig.Cache.ResponseExpiry, "10m")
	}
	if cliConfig.Cache.MaxSize != "200MB" {
		t.Fatalf("cache max size = %q, want %q", cliConfig.Cache.MaxSize, "200MB")
	}
}

func TestLoadCLIConfigDoesNotCreateMissingExternalConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	selectedConfigDir := filepath.Join(homeDir, "outside")
	previousConfigPath := cliConfigFilePath
	cliConfigFilePath = filepath.Join(selectedConfigDir, "selected.yml")
	t.Cleanup(func() { cliConfigFilePath = previousConfigPath })

	err := LoadCLIConfigFromFile()
	if ExitCodeForError(err) != ExitConfig {
		t.Fatalf("LoadCLIConfigFromFile() error = %v, want config exit code %d", err, ExitConfig)
	}
	if _, statErr := os.Stat(selectedConfigDir); !os.IsNotExist(statErr) {
		t.Fatalf("selected external config directory stat error = %v, want directory to remain absent", statErr)
	}
}

func TestWriteCLIConfigFileRejectsExternalPathWithoutCreatingIt(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	externalConfigPath := filepath.Join(homeDir, "external", "selected.yml")
	if err := writeCLIConfigFile(CLIConfig{}, externalConfigPath); err == nil {
		t.Fatal("expected external config path write to be rejected")
	}
	if _, err := os.Stat(filepath.Dir(externalConfigPath)); !os.IsNotExist(err) {
		t.Fatalf("external config directory stat error = %v, want directory to remain absent", err)
	}
}

func TestWriteCLIConfigFileRejectsConfigSymlinkEscapingConfigDirectory(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	configDirectoryPath := paths.ConfigDir()
	if err := os.MkdirAll(configDirectoryPath, 0700); err != nil {
		t.Fatalf("creating config directory: %v", err)
	}
	externalConfigPath := filepath.Join(homeDir, "external.yml")
	if err := os.WriteFile(externalConfigPath, []byte("server:\n  url: https://example.test\n"), 0600); err != nil {
		t.Fatalf("creating external config: %v", err)
	}
	symlinkConfigPath := filepath.Join(configDirectoryPath, "selected.yml")
	if err := os.Symlink(externalConfigPath, symlinkConfigPath); err != nil {
		t.Skipf("creating symlink is unavailable: %v", err)
	}
	if err := writeCLIConfigFile(CLIConfig{}, symlinkConfigPath); err == nil {
		t.Fatal("expected config symlink escaping config directory to be rejected")
	}
	data, err := os.ReadFile(externalConfigPath)
	if err != nil {
		t.Fatalf("reading external config: %v", err)
	}
	if string(data) != "server:\n  url: https://example.test\n" {
		t.Fatalf("external config content changed through symlink: %q", data)
	}
}

func TestInitializeCLILoggingUsesConfiguredLogFile(t *testing.T) {
	originalCLIConfig := cliConfig
	originalLogWriter := log.Writer()
	originalLogFlags := log.Flags()
	t.Cleanup(func() {
		closeCLILogging()
		log.SetOutput(originalLogWriter)
		log.SetFlags(originalLogFlags)
		cliConfig = originalCLIConfig
	})

	customLogFilePath := filepath.Join(t.TempDir(), "custom", "vidveil-cli.log")
	if err := os.MkdirAll(filepath.Dir(customLogFilePath), 0700); err != nil {
		t.Fatalf("creating custom log directory: %v", err)
	}
	cliConfig = &CLIConfig{}
	cliConfig.Logging.File = customLogFilePath

	if err := initializeCLILogging(); err != nil {
		t.Fatalf("initializing cli logging: %v", err)
	}

	log.Print("configured log entry")
	closeCLILogging()

	logData, err := os.ReadFile(customLogFilePath)
	if err != nil {
		t.Fatalf("reading configured log file: %v", err)
	}
	if !strings.Contains(string(logData), "configured log entry") {
		t.Fatalf("configured log file missing log entry:\n%s", string(logData))
	}
}

func TestInitializeCLILoggingUsesDefaultLogFile(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))

	originalCLIConfig := cliConfig
	originalLogWriter := log.Writer()
	originalLogFlags := log.Flags()
	t.Cleanup(func() {
		closeCLILogging()
		log.SetOutput(originalLogWriter)
		log.SetFlags(originalLogFlags)
		cliConfig = originalCLIConfig
	})

	cliConfig = &CLIConfig{}

	if err := initializeCLILogging(); err != nil {
		t.Fatalf("initializing cli logging: %v", err)
	}

	defaultLogFilePath := paths.LogFile()
	fileInfo, err := os.Stat(defaultLogFilePath)
	if err != nil {
		t.Fatalf("stating default log file: %v", err)
	}
	if fileInfo.Mode().Perm() != 0600 {
		t.Fatalf("default log file permissions = %v, want %v", fileInfo.Mode().Perm(), os.FileMode(0600))
	}
	if err := paths.EnsurePathOwnership(defaultLogFilePath); err != nil {
		t.Fatalf("verifying default log ownership: %v", err)
	}
}

func TestExecuteCLIHelpDoesNotInitializeClientDirs(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	originalArgs := os.Args
	originalCLIConfigFilePath := cliConfigFilePath
	originalServerAddressFlag := serverAddressFlag
	originalAPITokenFlag := apiTokenFlag
	originalTokenFilePath := tokenFilePath
	originalOutputFormatFlag := outputFormatFlag
	originalColorFlag := colorFlag
	originalDebugModeEnabled := debugModeEnabled
	originalDebugFlagProvided := debugFlagProvided
	originalOfficialSite := OfficialSite
	t.Cleanup(func() {
		closeCLILogging()
		os.Args = originalArgs
		cliConfigFilePath = originalCLIConfigFilePath
		serverAddressFlag = originalServerAddressFlag
		apiTokenFlag = originalAPITokenFlag
		tokenFilePath = originalTokenFilePath
		outputFormatFlag = originalOutputFormatFlag
		colorFlag = originalColorFlag
		debugModeEnabled = originalDebugModeEnabled
		debugFlagProvided = originalDebugFlagProvided
		OfficialSite = originalOfficialSite
	})

	OfficialSite = ""
	cliConfigFilePath = ""
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false
	os.Args = []string{"vidveil-cli", "login", "--help"}

	if err := ExecuteCLI(); err != nil {
		t.Fatalf("executing cli: %v", err)
	}

	expectedDirs := []string{
		paths.ConfigDir(),
		paths.DataDir(),
		paths.CacheDir(),
		paths.LogDir(),
	}
	for _, expectedDir := range expectedDirs {
		if _, err := os.Stat(expectedDir); !os.IsNotExist(err) {
			t.Fatalf("help initialized client path %q; stat error = %v", expectedDir, err)
		}
	}
}

func TestRunProbeCommandUsesOutputVerboseFromConfig(t *testing.T) {
	originalCLIConfig := cliConfig
	t.Cleanup(func() {
		cliConfig = originalCLIConfig
		probeVerboseMode = false
	})

	cliConfig = &CLIConfig{}
	cliConfig.Output.Verbose = true

	err := RunProbeCommand(nil)
	if err == nil {
		t.Fatal("expected probe command to require engine selection")
	}
	if !probeVerboseMode {
		t.Fatal("expected output.verbose config to enable probe verbose mode")
	}
}

func TestLoadCLIConfigFromFileUsesOfficialSiteAsServerDefault(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	originalOfficialSite := OfficialSite
	t.Cleanup(func() {
		OfficialSite = originalOfficialSite
	})
	server := newVidveilAutodiscoverTestServer(t)
	OfficialSite = server.URL

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Server.Address != "" {
		t.Fatalf("server address after loading = %q, want unresolved", cliConfig.Server.Address)
	}
	if err := resolveCLIServerAddress([]string{"list"}, false); err != nil {
		t.Fatalf("resolving OfficialSite: %v", err)
	}
	if cliConfig.Server.Address != server.URL {
		t.Fatalf("server address = %q, want verified OfficialSite %q", cliConfig.Server.Address, server.URL)
	}
}

func TestIsServerConfiguredUsesOfficialSiteDefault(t *testing.T) {
	originalCLIConfig := cliConfig
	originalCLIConfigHasSavedServerAddress := cliConfigHasSavedServerAddress
	originalOfficialSite := OfficialSite
	originalResolved := cliServerAddressResolved
	t.Cleanup(func() {
		cliConfig = originalCLIConfig
		cliConfigHasSavedServerAddress = originalCLIConfigHasSavedServerAddress
		OfficialSite = originalOfficialSite
		cliServerAddressResolved = originalResolved
	})

	cliConfig = &CLIConfig{}
	cliConfigHasSavedServerAddress = false
	cliServerAddressResolved = false
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("DOMAIN", "")
	OfficialSite = "https://x.scour.li"

	if IsServerConfigured() {
		t.Fatal("unverified OfficialSite counted as a resolved server")
	}
	cliConfig.Server.Address = "https://verified.example"
	cliServerAddressResolved = true
	if !IsServerConfigured() {
		t.Fatal("verified OfficialSite server was not reported as configured")
	}
}

func TestIsServerConfiguredUsesSavedConfigServer(t *testing.T) {
	originalCLIConfig := cliConfig
	originalCLIConfigHasSavedServerAddress := cliConfigHasSavedServerAddress
	originalOfficialSite := OfficialSite
	originalResolved := cliServerAddressResolved
	t.Cleanup(func() {
		cliConfig = originalCLIConfig
		cliConfigHasSavedServerAddress = originalCLIConfigHasSavedServerAddress
		OfficialSite = originalOfficialSite
		cliServerAddressResolved = originalResolved
	})

	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("DOMAIN", "")
	cliConfig = &CLIConfig{}
	cliConfigHasSavedServerAddress = true
	cliServerAddressResolved = false
	OfficialSite = "https://x.scour.li"

	if !IsServerConfigured() {
		t.Fatal("expected saved config server to count as configured")
	}
}

func TestPrintCLIHelpMessageUsesOfficialSiteAsServerDefault(t *testing.T) {
	originalBinaryName := BinaryName
	originalVersion := Version
	originalOfficialSite := OfficialSite
	t.Cleanup(func() {
		BinaryName = originalBinaryName
		Version = originalVersion
		OfficialSite = originalOfficialSite
	})

	BinaryName = "vidveil-cli"
	Version = "dev"
	OfficialSite = "https://x.scour.li"

	originalStdout := os.Stdout
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatalf("creating stdout pipe: %v", err)
	}

	os.Stdout = writePipe
	printCLIHelpMessage()
	if err := writePipe.Close(); err != nil {
		t.Fatalf("closing stdout pipe: %v", err)
	}
	os.Stdout = originalStdout

	var outputBuffer bytes.Buffer
	if _, err := outputBuffer.ReadFrom(readPipe); err != nil {
		t.Fatalf("reading help output: %v", err)
	}

	helpOutput := outputBuffer.String()
	if !strings.Contains(helpOutput, "--server URL") || !strings.Contains(helpOutput, "default: https://x.scour.li") {
		t.Fatalf("help output missing official server default:\n%s", helpOutput)
	}
	if !strings.Contains(helpOutput, "--format") || !strings.Contains(helpOutput, "table, json, or plain") {
		t.Fatalf("help output missing canonical output formats:\n%s", helpOutput)
	}
	if !strings.Contains(helpOutput, "Exit Codes (0 success, 1 error, 2 usage; the codes above 2 this binary can return):") ||
		!strings.Contains(helpOutput, "69  server unreachable") || !strings.Contains(helpOutput, "74  I/O error") ||
		!strings.Contains(helpOutput, "75  temporary failure, retry") || !strings.Contains(helpOutput, "77  permission denied or invalid token") ||
		!strings.Contains(helpOutput, "78  configuration cannot be used") {
		t.Fatalf("help output missing documented client exit codes:\n%s", helpOutput)
	}
	if !strings.HasSuffix(strings.TrimSpace(helpOutput), "78  configuration cannot be used") {
		t.Fatalf("client exit-code block must end the help text:\n%s", helpOutput)
	}
}

func TestSupportedCLIOutputFormats(t *testing.T) {
	for _, format := range []string{"table", "json", "plain"} {
		if !isSupportedCLIOutputFormat(format) {
			t.Errorf("format %q should be supported", format)
		}
	}
	for _, format := range []string{"yaml", "csv", "", "xml"} {
		if isSupportedCLIOutputFormat(format) {
			t.Errorf("format %q should not be supported", format)
		}
	}
}

func TestOfficialSiteServerDefaultAcceptsProjectRepositoryURL(t *testing.T) {
	originalOfficialSite := OfficialSite
	t.Cleanup(func() { OfficialSite = originalOfficialSite })
	OfficialSite = "https://github.com/apimgr/vidveil"
	if got := officialSiteServerDefault(); got != OfficialSite {
		t.Fatalf("officialSiteServerDefault() = %q, want %q", got, OfficialSite)
	}
	OfficialSite = "file:///tmp/site"
	if got := officialSiteServerDefault(); got != "" {
		t.Fatalf("officialSiteServerDefault() = %q for non-HTTP URL, want empty", got)
	}
}

func TestLoadCLIConfigFromFileReadsTUIEnabledFalse(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "server:\n  url: https://configured.example.com\n  timeout: 30s\ntui:\n  enabled: false\n  theme: dark\n  mouse: true\n  unicode: true\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if IsCLITUIEnabled() {
		t.Fatal("expected tui.enabled=false to disable interactive TUI autostart")
	}
}

func TestLoadCLIConfigFromFileIgnoresLegacyTUIShowHintsKey(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "# Keep this client setting note.\napp:\n  spec_version: \"202701010808\"\nserver:\n  url: https://configured.example.com\n  timeout: 30s\ntui:\n  enabled: true\n  theme: dark\n  show_hints: true\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if !cliConfig.TUI.Mouse {
		t.Fatal("expected legacy tui.show_hints config to leave default tui.mouse enabled")
	}
	if !cliConfig.TUI.Unicode {
		t.Fatal("expected legacy tui.show_hints config to leave default tui.unicode enabled")
	}
	backup, err := os.ReadFile(cliConfigFilePath + ".bak")
	if err != nil {
		t.Fatalf("read original client config backup: %v", err)
	}
	if string(backup) != configYAML {
		t.Fatalf("client config backup = %q, want original bytes %q", backup, configYAML)
	}
	backupInfo, err := os.Stat(cliConfigFilePath + ".bak")
	if err != nil {
		t.Fatalf("stat original client config backup: %v", err)
	}
	if backupInfo.Mode().Perm() != 0600 {
		t.Fatalf("client config backup mode = %04o, want 0600", backupInfo.Mode().Perm())
	}
	cleaned, err := os.ReadFile(cliConfigFilePath)
	if err != nil {
		t.Fatalf("read cleaned client config: %v", err)
	}
	if strings.Contains(string(cleaned), "show_hints") || !strings.Contains(string(cleaned), "# Keep this client setting note.") {
		t.Fatalf("client cleanup did not remove the unknown key and retain comments: %s", cleaned)
	}
}

func TestLoadCLIConfigFromFileReadsDurationTimeoutString(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "server:\n  url: https://configured.example.com\n  timeout: 45s\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if cliConfig.Server.Timeout != 45 {
		t.Fatalf("timeout = %d, want %d", cliConfig.Server.Timeout, 45)
	}
}

func TestLoadCLIConfigFromFileReadsDebugFromConfig(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))
	t.Setenv("VIDVEIL_SERVER_URL", "")
	t.Setenv("VIDVEIL_SERVER", "")
	t.Setenv("VIDVEIL_TOKEN", "")
	t.Setenv("VIDVEIL_CLI_TOKEN", "")
	t.Setenv("VIDVEIL_OUTPUT_FORMAT", "")
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "")
	t.Setenv("VIDVEIL_SERVER_TIMEOUT", "")
	t.Setenv("VIDVEIL_DEBUG", "")

	cliConfigFilePath = filepath.Join(paths.ConfigDir(), "cli.yml")
	serverAddressFlag = ""
	apiTokenFlag = ""
	tokenFilePath = ""
	outputFormatFlag = ""
	colorFlag = ""
	debugModeEnabled = false
	debugFlagProvided = false

	configYAML := "server:\n  url: https://configured.example.com\n  timeout: 30s\ndebug: true\n"
	if err := os.MkdirAll(filepath.Dir(cliConfigFilePath), 0700); err != nil {
		t.Fatalf("creating config dir: %v", err)
	}
	if err := os.WriteFile(cliConfigFilePath, []byte(configYAML), 0600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	if err := LoadCLIConfigFromFile(); err != nil {
		t.Fatalf("loading config: %v", err)
	}

	if !debugModeEnabled {
		t.Fatal("expected debug config to enable debug mode")
	}
}

func TestInitAPIClientUsesConfiguredAPIVersion(t *testing.T) {
	originalCLIConfig := cliConfig
	originalAPIClient := apiClient
	t.Cleanup(func() {
		cliConfig = originalCLIConfig
		apiClient = originalAPIClient
	})

	cliConfig = &CLIConfig{}
	cliConfig.Server.Address = "https://configured.example.com"
	cliConfig.Server.Token = "cfg-token"
	cliConfig.Server.Timeout = 30
	cliConfig.Server.APIVersion = "v2"

	initAPIClient()

	if apiClient.GetAPIBaseURL() != "https://configured.example.com/api/v2" {
		t.Fatalf("api base URL = %q, want %q", apiClient.GetAPIBaseURL(), "https://configured.example.com/api/v2")
	}
}

func TestWriteCLIConfigFileWritesDurationTimeoutString(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", filepath.Join(homeDir, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(homeDir, "AppData", "Local"))

	configFilePath := filepath.Join(paths.ConfigDir(), "cli.yml")
	fileCLIConfig := CLIConfig{}
	fileCLIConfig.Server.Address = "https://configured.example.com"
	fileCLIConfig.Server.Timeout = 45

	if err := writeCLIConfigFile(fileCLIConfig, configFilePath); err != nil {
		t.Fatalf("writing config file: %v", err)
	}

	configData, err := os.ReadFile(configFilePath)
	if err != nil {
		t.Fatalf("reading config file: %v", err)
	}

	if !strings.Contains(string(configData), "timeout: 45s") {
		t.Fatalf("config file missing duration timeout:\n%s", string(configData))
	}
}

func TestTUIQuestionMarkTogglesShortcutsHelp(t *testing.T) {
	model := createInitialTUIModel()
	model.activeView = TUICommandSearch

	updatedModel, command := model.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if command != nil {
		t.Fatal("expected no command when toggling shortcuts help")
	}

	tuiModel, ok := updatedModel.(TUIModel)
	if !ok {
		t.Fatalf("updated model type = %T, want TUIModel", updatedModel)
	}
	if !tuiModel.showShortcutsHelp {
		t.Fatal("expected shortcuts help to be shown after pressing ?")
	}

	updatedModel, command = tuiModel.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if command != nil {
		t.Fatal("expected no command when closing shortcuts help")
	}

	tuiModel, ok = updatedModel.(TUIModel)
	if !ok {
		t.Fatalf("updated model type after esc = %T, want TUIModel", updatedModel)
	}
	if tuiModel.showShortcutsHelp {
		t.Fatal("expected shortcuts help to close after pressing esc")
	}
}

func TestTUIViewShowsShortcutsHelp(t *testing.T) {
	model := createInitialTUIModel()
	model.activeView = TUICommandSearch
	model.showShortcutsHelp = true

	viewOutput := model.View().Content
	if !strings.Contains(viewOutput, tuiTranslate(model.language, "shortcuts")) {
		t.Fatalf("view missing shortcuts heading:\n%s", viewOutput)
	}
	if !strings.Contains(viewOutput, "  ?      "+tuiTranslate(model.language, "shortcut_toggle_help")) {
		t.Fatalf("view missing shortcuts help line:\n%s", viewOutput)
	}
}
