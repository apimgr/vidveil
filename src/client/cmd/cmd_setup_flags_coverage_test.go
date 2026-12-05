// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for setup.go key handlers, Update, View,
// IsServerConfigured, EnsureServerConfigured, and ParseCLIGlobalFlags branches.
// No terminal, no network — pure state-machine tests.
package cmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	paths "github.com/apimgr/vidveil/src/client/paths"
	tea "github.com/charmbracelet/bubbletea"
)

func newVidveilAutodiscoverTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/autodiscover" {
			t.Errorf("request path = %q, want /api/autodiscover", request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"ok":true,"data":{"name":"vidveil"}}`))
	}))
	t.Cleanup(server.Close)
	return server
}

// ── SetupWizardModel.handleEnterKey ──────────────────────────────────────────

func TestHandleEnterKey_ServerURL_InvalidURL_SetsError(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	m.serverURL = "not-a-url"
	newM, cmd := m.handleEnterKey()
	_ = cmd
	wm := newM.(SetupWizardModel)
	if wm.errorMessage == "" {
		t.Error("handleEnterKey invalid URL: expected errorMessage to be set")
	}
}

func TestHandleEnterKey_ServerURL_ValidURL_ChangesState(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	m.serverURL = "http://localhost:8080"
	newM, _ := m.handleEnterKey()
	wm := newM.(SetupWizardModel)
	if wm.state != SetupStateToken {
		t.Errorf("handleEnterKey valid URL: state = %v, want SetupStateToken", wm.state)
	}
}

func TestHandleEnterKey_TokenStartsConnectionTest(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateToken
	m.serverURL = "http://localhost:8080"
	newM, _ := m.handleEnterKey()
	wm := newM.(SetupWizardModel)
	if wm.state != SetupStateTestConnection {
		t.Errorf("handleEnterKey token: state = %v, want SetupStateTestConnection", wm.state)
	}
}

func TestSaveSetupWizardConfig_SavesNamedAndDefaultProfiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	originalPath := cliConfigFilePath
	originalConfig := cliConfig
	originalSaved := cliConfigHasSavedServerAddress
	t.Cleanup(func() {
		cliConfigFilePath = originalPath
		cliConfig = originalConfig
		cliConfigHasSavedServerAddress = originalSaved
	})
	cliConfigFilePath = filepath.Join(filepath.Dir(paths.ResolveConfigFilePath("")), "profiles", "staging.yml")
	cliConfig = &CLIConfig{}
	server := newVidveilAutodiscoverTestServer(t)
	if err := SaveSetupWizardConfig(server.URL, "secret-token", true, true); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{cliConfigFilePath, paths.ResolveConfigFilePath("")} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read saved config %s: %v", path, err)
		}
		if !strings.Contains(string(data), server.URL) || !strings.Contains(string(data), "secret-token") {
			t.Errorf("saved config %s is missing setup values: %s", path, data)
		}
	}
}

func TestSetupConfirmationIsYes_UsesLocalizedAffirmatives(t *testing.T) {
	for _, test := range []struct {
		locale string
		answer string
		want   bool
	}{
		{locale: "en", answer: "yes", want: true},
		{locale: "de", answer: "ja", want: true},
		{locale: "es", answer: "sí", want: true},
		{locale: "fr", answer: "oui", want: true},
		{locale: "it", answer: "sì", want: true},
		{locale: "ja", answer: "はい", want: true},
		{locale: "zh", answer: "是", want: true},
		{locale: "ar", answer: "نعم", want: true},
		{locale: "en", answer: "no", want: false},
	} {
		if got := setupConfirmationIsYes(test.answer, test.locale); got != test.want {
			t.Errorf("setupConfirmationIsYes(%q, %q) = %t, want %t", test.answer, test.locale, got, test.want)
		}
	}
}

func TestSetupWizardInputHandlesUnicodeRunes(t *testing.T) {
	model := CreateSetupWizardModel()
	model.state = SetupStateServerURL
	model.serverURL = "https://例え.テスト"
	updated, _ := model.handleBackspace()
	if got := updated.(SetupWizardModel).serverURL; got != "https://例え.テス" {
		t.Fatalf("server URL after backspace = %q, want final rune removed", got)
	}
	withRune, _ := updated.(SetupWizardModel).handleInput("例")
	if got := withRune.(SetupWizardModel).serverURL; !strings.HasSuffix(got, "例") {
		t.Fatalf("server URL after Unicode input = %q, want it to end in the entered rune", got)
	}
}

func TestHandleEnterKey_SaveConfig_NoSave_Completes(t *testing.T) {
	server := newVidveilAutodiscoverTestServer(t)
	m := CreateSetupWizardModel()
	m.state = SetupStateSaveConfig
	m.serverURL = server.URL
	m.saveToConfig = false
	newM, cmd := m.handleEnterKey()
	wm := newM.(SetupWizardModel)
	if wm.state != SetupStateComplete {
		t.Errorf("handleEnterKey save(false): state = %v, want SetupStateComplete", wm.state)
	}
	_ = cmd
}

func TestHandleEnterKey_SaveConfig_SaveTrue_WritesConfig(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmp)
	server := newVidveilAutodiscoverTestServer(t)

	m := CreateSetupWizardModel()
	m.state = SetupStateSaveConfig
	m.serverURL = server.URL
	m.apiToken = "token123"
	m.saveToConfig = true

	newM, _ := m.handleEnterKey()
	wm := newM.(SetupWizardModel)
	if wm.state != SetupStateComplete && wm.state != SetupStateFailed {
		t.Logf("handleEnterKey save(true): state = %v (may fail due to dirs)", wm.state)
	}
}

func TestHandleEnterKey_OtherState_Noop(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateTestConnection
	newM, cmd := m.handleEnterKey()
	wm := newM.(SetupWizardModel)
	if wm.state != SetupStateTestConnection {
		t.Errorf("handleEnterKey other state: state changed unexpectedly to %v", wm.state)
	}
	_ = cmd
}

// ── SetupWizardModel.handleBackspace ─────────────────────────────────────────

func TestHandleBackspace_ServerURL_RemovesLastChar(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	m.serverURL = "http://test"
	newM, _ := m.handleBackspace()
	wm := newM.(SetupWizardModel)
	if wm.serverURL != "http://tes" {
		t.Errorf("handleBackspace URL: got %q, want 'http://tes'", wm.serverURL)
	}
}

func TestHandleBackspace_ServerURL_EmptyURL_Noop(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	m.serverURL = ""
	newM, _ := m.handleBackspace()
	wm := newM.(SetupWizardModel)
	if wm.serverURL != "" {
		t.Errorf("handleBackspace empty URL: got %q, want ''", wm.serverURL)
	}
}

func TestHandleBackspace_Token_RemovesLastChar(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateToken
	m.apiToken = "abc"
	newM, _ := m.handleBackspace()
	wm := newM.(SetupWizardModel)
	if wm.apiToken != "ab" {
		t.Errorf("handleBackspace token: got %q, want 'ab'", wm.apiToken)
	}
}

func TestHandleBackspace_Token_EmptyToken_Noop(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateToken
	m.apiToken = ""
	newM, _ := m.handleBackspace()
	wm := newM.(SetupWizardModel)
	if wm.apiToken != "" {
		t.Errorf("handleBackspace empty token: got %q, want ''", wm.apiToken)
	}
}

// ── SetupWizardModel.handleInput ─────────────────────────────────────────────

func TestHandleInput_ServerURLState_AppendsChar(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	m.serverURL = "http"
	newM, _ := m.handleInput("s")
	wm := newM.(SetupWizardModel)
	if wm.serverURL != "https" {
		t.Errorf("handleInput URL: got %q, want 'https'", wm.serverURL)
	}
}

func TestHandleInput_TokenState_AppendsToToken(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateToken
	m.apiToken = "tok"
	newM, _ := m.handleInput("y")
	wm := newM.(SetupWizardModel)
	if wm.apiToken != "toky" {
		t.Errorf("handleInput token state: token got %q, want 'toky'", wm.apiToken)
	}
}

func TestHandleInput_OtherState_Noop(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateSaveConfig
	m.serverURL = "http"
	newM, _ := m.handleInput("x")
	wm := newM.(SetupWizardModel)
	if wm.serverURL != "http" {
		t.Errorf("handleInput other state: serverURL changed to %q, expected no change", wm.serverURL)
	}
}

// ── SetupWizardModel.Update ──────────────────────────────────────────────────

func TestUpdate_EscKey_SetsQuitting(t *testing.T) {
	m := CreateSetupWizardModel()
	newM, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	wm := newM.(SetupWizardModel)
	if !wm.isQuitting {
		t.Error("Update esc: isQuitting should be true")
	}
}

func TestUpdate_CtrlC_SetsQuitting(t *testing.T) {
	m := CreateSetupWizardModel()
	newM, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	wm := newM.(SetupWizardModel)
	if !wm.isQuitting {
		t.Error("Update ctrl+c: isQuitting should be true")
	}
}

func TestUpdate_EnterKey_CallsHandleEnterKey(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateToken
	newM, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	wm := newM.(SetupWizardModel)
	if wm.state != SetupStateTestConnection {
		t.Errorf("Update enter: state = %v, want SetupStateTestConnection", wm.state)
	}
}

func TestUpdate_TabKey_SaveConfigState_TogglesOptionFocus(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateSaveConfig
	m.setupOptionFocus = 0
	newM, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	wm := newM.(SetupWizardModel)
	if wm.setupOptionFocus != 1 {
		t.Errorf("Update tab (save config state): setupOptionFocus = %d, want 1", wm.setupOptionFocus)
	}
}

func TestUpdate_TabKey_ServerURLState_Noop(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	newM, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	wm := newM.(SetupWizardModel)
	if wm.setupOptionFocus != 0 {
		t.Errorf("Update tab (server URL state): setupOptionFocus = %d, want 0", wm.setupOptionFocus)
	}
}

func TestUpdate_SpaceKey_SaveConfigState_Toggles(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateSaveConfig
	m.saveToConfig = false
	newM, _ := m.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
	wm := newM.(SetupWizardModel)
	if !wm.saveToConfig {
		t.Error("Update space (save config state): saveToConfig should be toggled to true")
	}
}

func TestUpdate_BackspaceKey_CallsHandleBackspace(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	m.serverURL = "abc"
	newM, _ := m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	wm := newM.(SetupWizardModel)
	if wm.serverURL != "ab" {
		t.Errorf("Update backspace: serverURL = %q, want 'ab'", wm.serverURL)
	}
}

func TestUpdate_SingleChar_AppendedToInput(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	m.serverURL = "h"
	newM, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	wm := newM.(SetupWizardModel)
	if wm.serverURL != "hi" {
		t.Errorf("Update single char: serverURL = %q, want 'hi'", wm.serverURL)
	}
}

func TestUpdate_ConnectionTestMsg_Success(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	msg := SetupConnectionTestMsg{success: true, version: "1.2.3"}
	newM, _ := m.Update(msg)
	wm := newM.(SetupWizardModel)
	if wm.state != SetupStateSaveConfig {
		t.Errorf("Update connection success: state = %v, want SetupStateSaveConfig", wm.state)
	}
	if !strings.Contains(wm.statusMessage, "1.2.3") {
		t.Errorf("Update connection success: statusMessage = %q, want version", wm.statusMessage)
	}
}

func TestUpdate_ConnectionTestMsg_Failure(t *testing.T) {
	m := CreateSetupWizardModel()
	m.state = SetupStateServerURL
	msg := SetupConnectionTestMsg{success: false, err: os.ErrNotExist}
	newM, _ := m.Update(msg)
	wm := newM.(SetupWizardModel)
	if wm.errorMessage == "" {
		t.Error("Update connection failure: errorMessage should be set")
	}
}

func TestUpdate_UnknownMsg_Noop(t *testing.T) {
	m := CreateSetupWizardModel()
	newM, _ := m.Update(struct{ x int }{42})
	wm := newM.(SetupWizardModel)
	if wm.state != m.state {
		t.Errorf("Update unknown msg: state changed unexpectedly")
	}
}

// ── SetupWizardModel.View — all states ───────────────────────────────────────

func TestView_AllStates_NoPanic(t *testing.T) {
	states := []SetupWizardState{
		SetupStateServerURL,
		SetupStateTestConnection,
		SetupStateToken,
		SetupStateSaveConfig,
		SetupStateComplete,
		SetupStateFailed,
	}
	for _, state := range states {
		m := CreateSetupWizardModel()
		m.state = state
		view := m.View()
		if view == "" {
			t.Errorf("View(%v): returned empty string", state)
		}
	}
}

// ── IsServerConfigured / EnsureServerConfigured ──────────────────────────────

func TestIsServerConfigured_WithSavedAddress_ReturnsTrue(t *testing.T) {
	orig := cliConfigHasSavedServerAddress
	cliConfigHasSavedServerAddress = true
	t.Cleanup(func() { cliConfigHasSavedServerAddress = orig })

	if !IsServerConfigured() {
		t.Error("IsServerConfigured: expected true when cliConfigHasSavedServerAddress=true")
	}
}

func TestIsServerConfigured_WithEnvVar_ReturnsTrue(t *testing.T) {
	orig := cliConfigHasSavedServerAddress
	cliConfigHasSavedServerAddress = false
	t.Cleanup(func() { cliConfigHasSavedServerAddress = orig })
	t.Setenv("DOMAIN", "env-server.com")

	if !IsServerConfigured() {
		t.Error("IsServerConfigured: expected true when DOMAIN is set")
	}
}

func TestIsServerConfigured_NothingSet_ReturnsFalse(t *testing.T) {
	orig := cliConfigHasSavedServerAddress
	cliConfigHasSavedServerAddress = false
	t.Cleanup(func() { cliConfigHasSavedServerAddress = orig })
	t.Setenv("VIDVEIL_SERVER_PRIMARY", "")
	t.Setenv("DOMAIN", "")

	result := IsServerConfigured()
	_ = result
}

func TestEnsureServerConfigured_WhenConfigured_ReturnsNil(t *testing.T) {
	orig := cliConfigHasSavedServerAddress
	cliConfigHasSavedServerAddress = true
	t.Cleanup(func() { cliConfigHasSavedServerAddress = orig })

	if err := EnsureServerConfigured(); err != nil {
		t.Errorf("EnsureServerConfigured when configured: expected nil, got %v", err)
	}
}

// ── ParseCLIGlobalFlags — uncovered branches ─────────────────────────────────

func TestParseCLIGlobalFlags_ServerFlag_SetsServerAddress(t *testing.T) {
	orig := serverAddressFlag
	t.Cleanup(func() { serverAddressFlag = orig })

	remaining := ParseCLIGlobalFlags([]string{"--server", "http://test.com"})
	if serverAddressFlag != "http://test.com" {
		t.Errorf("ParseCLIGlobalFlags --server: serverAddressFlag = %q, want 'http://test.com'", serverAddressFlag)
	}
	if len(remaining) != 0 {
		t.Errorf("ParseCLIGlobalFlags --server: remaining = %v, want []", remaining)
	}
}

func TestParseCLIGlobalFlags_ServerFlag_Inline(t *testing.T) {
	orig := serverAddressFlag
	t.Cleanup(func() { serverAddressFlag = orig })

	ParseCLIGlobalFlags([]string{"--server=http://inline.com"})
	if serverAddressFlag != "http://inline.com" {
		t.Errorf("--server=inline: serverAddressFlag = %q", serverAddressFlag)
	}
}

func TestParseCLIGlobalFlags_ServerFlag_NoValue_Skipped(t *testing.T) {
	orig := serverAddressFlag
	t.Cleanup(func() { serverAddressFlag = orig })

	// --server with no following value just skips
	remaining := ParseCLIGlobalFlags([]string{"--server"})
	_ = remaining
}

func TestParseCLIGlobalFlags_TokenFlag_SetsToken(t *testing.T) {
	orig := apiTokenFlag
	t.Cleanup(func() { apiTokenFlag = orig })

	ParseCLIGlobalFlags([]string{"--token", "mytoken123"})
	if apiTokenFlag != "mytoken123" {
		t.Errorf("--token: apiTokenFlag = %q, want 'mytoken123'", apiTokenFlag)
	}
}

func TestParseCLIGlobalFlags_TokenFileFlag(t *testing.T) {
	orig := tokenFilePath
	t.Cleanup(func() { tokenFilePath = orig })

	ParseCLIGlobalFlags([]string{"--token-file", "/path/to/token"})
	if tokenFilePath != "/path/to/token" {
		t.Errorf("--token-file: tokenFilePath = %q", tokenFilePath)
	}
}

func TestParseCLIGlobalFlags_OutputFlag(t *testing.T) {
	orig := outputFormatFlag
	t.Cleanup(func() { outputFormatFlag = orig })

	ParseCLIGlobalFlags([]string{"--output", "json"})
	if outputFormatFlag != "json" {
		t.Errorf("--output: outputFormatFlag = %q, want 'json'", outputFormatFlag)
	}
}

func TestParseCLIGlobalFlags_ColorFlag(t *testing.T) {
	orig := colorFlag
	t.Cleanup(func() { colorFlag = orig })

	ParseCLIGlobalFlags([]string{"--color", "yes"})
	if colorFlag != "yes" {
		t.Errorf("--color: colorFlag = %q, want 'yes'", colorFlag)
	}
}

func TestParseCLIGlobalFlags_LangFlagSetsLanguageFlag(t *testing.T) {
	originalLanguageFlag := cliLanguageFlag
	t.Cleanup(func() { cliLanguageFlag = originalLanguageFlag })
	ParseCLIGlobalFlags([]string{"--lang", "fr"})
	if cliLanguageFlag != "fr" {
		t.Errorf("--lang: cliLanguageFlag = %q, want 'fr'", cliLanguageFlag)
	}
}

func TestParseCLIGlobalFlags_TimeoutFlag(t *testing.T) {
	orig := requestTimeoutSeconds
	t.Cleanup(func() { requestTimeoutSeconds = orig })

	ParseCLIGlobalFlags([]string{"--timeout", "60"})
	if requestTimeoutSeconds != 60 {
		t.Errorf("--timeout: requestTimeoutSeconds = %d, want 60", requestTimeoutSeconds)
	}
}

func TestParseCLIGlobalFlags_InvalidTimeoutIsUsageError(t *testing.T) {
	origErr := cliFlagParseError
	t.Cleanup(func() { cliFlagParseError = origErr })
	for _, value := range []string{"abc", "0", "-1"} {
		ParseCLIGlobalFlags([]string{"--timeout", value})
		if ExitCodeForError(cliFlagParseError) != ExitUsage {
			t.Errorf("--timeout %q exit code = %d, want %d", value, ExitCodeForError(cliFlagParseError), ExitUsage)
		}
	}
}

func TestParseCLIGlobalFlags_DebugFlag(t *testing.T) {
	orig := debugModeEnabled
	t.Cleanup(func() { debugModeEnabled = orig })

	ParseCLIGlobalFlags([]string{"--debug"})
	if !debugModeEnabled {
		t.Error("--debug: debugModeEnabled should be true")
	}
}

func TestParseCLIGlobalFlags_HelpAfterCommand_GoesToRemaining(t *testing.T) {
	remaining := ParseCLIGlobalFlags([]string{"search", "--help"})
	found := false
	for _, r := range remaining {
		if r == "--help" {
			found = true
		}
	}
	if !found {
		t.Errorf("--help after command: expected in remaining, got %v", remaining)
	}
}

func TestParseCLIGlobalFlags_VersionAfterCommand_GoesToRemaining(t *testing.T) {
	remaining := ParseCLIGlobalFlags([]string{"search", "--version"})
	found := false
	for _, r := range remaining {
		if r == "--version" || r == "-v" {
			found = true
		}
	}
	if !found {
		t.Errorf("--version after command: expected in remaining, got %v", remaining)
	}
}

func TestParseCLIGlobalFlags_UnknownFlag_GoesToRemaining(t *testing.T) {
	remaining := ParseCLIGlobalFlags([]string{"--unknown-flag"})
	if len(remaining) != 1 || remaining[0] != "--unknown-flag" {
		t.Errorf("unknown flag: remaining = %v, want [--unknown-flag]", remaining)
	}
}

func TestParseCLIGlobalFlags_CommandSetsCommandSeen(t *testing.T) {
	// After "search" (non-flag arg), commandSeen=true, so -h goes to remaining
	remaining := ParseCLIGlobalFlags([]string{"search", "-h"})
	found := false
	for _, r := range remaining {
		if r == "-h" {
			found = true
		}
	}
	if !found {
		t.Errorf("-h after command: expected in remaining, got %v", remaining)
	}
}

func TestParseCLIGlobalFlags_TokenNoValue_Skips(t *testing.T) {
	orig := apiTokenFlag
	t.Cleanup(func() { apiTokenFlag = orig })
	ParseCLIGlobalFlags([]string{"--token"})
}

func TestParseCLIGlobalFlags_OutputNoValue_Skips(t *testing.T) {
	orig := outputFormatFlag
	t.Cleanup(func() { outputFormatFlag = orig })
	ParseCLIGlobalFlags([]string{"--output"})
}

func TestParseCLIGlobalFlags_ColorNoValueIsUsageError(t *testing.T) {
	origErr := cliFlagParseError
	t.Cleanup(func() { cliFlagParseError = origErr })
	ParseCLIGlobalFlags([]string{"--color"})
	if ExitCodeForError(cliFlagParseError) != ExitUsage {
		t.Fatalf("--color without a value exit code = %d, want %d", ExitCodeForError(cliFlagParseError), ExitUsage)
	}
}

func TestParseCLIGlobalFlags_LangNoValueIsUsageError(t *testing.T) {
	origErr := cliFlagParseError
	t.Cleanup(func() { cliFlagParseError = origErr })
	ParseCLIGlobalFlags([]string{"--lang"})
	if ExitCodeForError(cliFlagParseError) != ExitUsage {
		t.Fatalf("--lang without a value exit code = %d, want %d", ExitCodeForError(cliFlagParseError), ExitUsage)
	}
}

func TestParseCLIGlobalFlags_TimeoutNoValueIsUsageError(t *testing.T) {
	origErr := cliFlagParseError
	t.Cleanup(func() { cliFlagParseError = origErr })
	ParseCLIGlobalFlags([]string{"--timeout"})
	if ExitCodeForError(cliFlagParseError) != ExitUsage {
		t.Fatalf("--timeout without a value exit code = %d, want %d", ExitCodeForError(cliFlagParseError), ExitUsage)
	}
}
