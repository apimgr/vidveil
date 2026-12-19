// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for pure-output cmd functions.
// Covers printSearchCommandHelp, JSON/plain/table search output, printProbeCommandHelp,
// JSON/plain/table probe output, RunShellCommand, printShellCommandHelp,
// OutputShellCompletionScript, OutputShellInitSnippet, and all shell-specific
// completion script generators. No network calls are made.
package cmd

import (
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/client/api"
)

// ── helpers ──────────────────────────────────────────────────────────────────

func makeSearchResponse() *api.SearchResponse {
	return &api.SearchResponse{
		Ok:    true,
		Query: "test",
		Count: 2,
		Results: []api.SearchResult{
			{
				Title:    "Test Video One",
				URL:      "https://example.com/1",
				Duration: "10:00",
				Views:    "1000",
				Engine:   "ph",
			},
			{
				Title:       "Test Video Two With A Very Long Title That Goes Beyond Fifty Characters",
				URL:         "https://example.com/2",
				Duration:    "5:30",
				Views:       "500",
				Engine:      "xv",
				Description: "A test video",
				Tags:        []string{"test", "video"},
			},
		},
	}
}

func makeProbeResults() []EngineProbeResult {
	return []EngineProbeResult{
		{
			Name:           "ph",
			DisplayName:    "PornHub",
			Tier:           1,
			Available:      true,
			Enabled:        true,
			ResponseTimeMS: 200,
			ResultCount:    20,
		},
		{
			Name:           "xv",
			DisplayName:    "XVideos",
			Tier:           1,
			Available:      false,
			Enabled:        true,
			ResponseTimeMS: 0,
			Error:          "timeout",
		},
	}
}

// ── search.go output functions ───────────────────────────────────────────────

func TestPrintSearchCommandHelp_NoPanic(t *testing.T) {
	printSearchCommandHelp()
}

func TestOutputSearchResultsAsJSON_NoPanic(t *testing.T) {
	resp := makeSearchResponse()
	if err := OutputSearchResultsAsJSON(resp); err != nil {
		t.Errorf("OutputSearchResultsAsJSON: unexpected error: %v", err)
	}
}

func TestOutputSearchResultsAsPlain_WithResults_NoPanic(t *testing.T) {
	resp := makeSearchResponse()
	if err := OutputSearchResultsAsPlain(resp); err != nil {
		t.Errorf("OutputSearchResultsAsPlain: unexpected error: %v", err)
	}
}

func TestOutputSearchResultsAsPlain_WithDurationAndViews_NoPanic(t *testing.T) {
	resp := &api.SearchResponse{
		Ok:    true,
		Query: "test",
		Count: 1,
		Results: []api.SearchResult{
			{Title: "T", URL: "u", Duration: "3:00", Views: "100"},
		},
	}
	if err := OutputSearchResultsAsPlain(resp); err != nil {
		t.Errorf("OutputSearchResultsAsPlain: %v", err)
	}
}

func TestOutputSearchResultsAsTable_NoPanic(t *testing.T) {
	resp := makeSearchResponse()
	if err := OutputSearchResultsAsTable(resp); err != nil {
		t.Errorf("OutputSearchResultsAsTable: unexpected error: %v", err)
	}
}

func TestOutputSearchResultsAsTable_Empty_NoPanic(t *testing.T) {
	resp := &api.SearchResponse{Ok: true, Query: "none", Count: 0}
	if err := OutputSearchResultsAsTable(resp); err != nil {
		t.Errorf("OutputSearchResultsAsTable empty: %v", err)
	}
}

// ── probe.go output functions ─────────────────────────────────────────────────

func TestPrintProbeCommandHelp_NoPanic(t *testing.T) {
	printProbeCommandHelp()
}

func TestOutputProbeResultsAsJSON_NoPanic(t *testing.T) {
	results := makeProbeResults()
	if err := OutputProbeResultsAsJSON(results); err != nil {
		t.Errorf("OutputProbeResultsAsJSON: %v", err)
	}
}

func TestOutputProbeResultsAsPlainIsLineOriented(t *testing.T) {
	results := []EngineProbeResult{{Name: "ph", Available: true}, {Name: "xv", Available: false}}
	output := captureStdoutForTest(t, func() error {
		return OutputProbeResultsAsPlain(results)
	})
	if output != "ph: available\nxv: unavailable\n" {
		t.Fatalf("plain probe output = %q", output)
	}
}

func TestOutputProbeResultsAsTable_NoPanic(t *testing.T) {
	results := makeProbeResults()
	probeVerboseMode = false
	if err := OutputProbeResultsAsTable(results); err != nil {
		t.Errorf("OutputProbeResultsAsTable: %v", err)
	}
}

func TestOutputProbeResultsAsTable_Verbose_NoPanic(t *testing.T) {
	results := makeProbeResults()
	probeVerboseMode = true
	defer func() { probeVerboseMode = false }()
	if err := OutputProbeResultsAsTable(results); err != nil {
		t.Errorf("OutputProbeResultsAsTable verbose: %v", err)
	}
}

func TestOutputProbeResultsAsTable_WithCapabilities_NoPanic(t *testing.T) {
	results := []EngineProbeResult{
		{
			Name:           "ph",
			DisplayName:    "PornHub",
			Available:      true,
			ResultCount:    5,
			ResponseTimeMS: 100,
			Capabilities: map[string]interface{}{
				"has_preview":  true,
				"has_download": true,
			},
			FieldStats: map[string]int{
				ProbeFieldStatHasThumbnail: 5,
				ProbeFieldStatHasDuration:  5,
			},
		},
	}
	probeVerboseMode = true
	defer func() { probeVerboseMode = false }()
	if err := OutputProbeResultsAsTable(results); err != nil {
		t.Errorf("OutputProbeResultsAsTable with caps: %v", err)
	}
}

// ── shell.go functions ────────────────────────────────────────────────────────

func TestRunShellCommand_NoArgs_ReturnsError(t *testing.T) {
	err := RunShellCommand([]string{})
	if err == nil {
		t.Error("RunShellCommand no args: expected error, got nil")
	}
}

func TestRunShellCommand_Help_NoPanic(t *testing.T) {
	err := RunShellCommand([]string{"--help"})
	if err != nil {
		t.Errorf("RunShellCommand --help: %v", err)
	}
}

func TestRunShellCommand_ShortHelp_NoPanic(t *testing.T) {
	err := RunShellCommand([]string{"-h"})
	if err != nil {
		t.Errorf("RunShellCommand -h: %v", err)
	}
}

func TestRunShellCommand_Completions_Bash_NoPanic(t *testing.T) {
	err := RunShellCommand([]string{"completions", "bash"})
	if err != nil {
		t.Errorf("RunShellCommand completions bash: %v", err)
	}
}

func TestRunShellCommand_Completions_Zsh_NoPanic(t *testing.T) {
	err := RunShellCommand([]string{"completions", "zsh"})
	if err != nil {
		t.Errorf("RunShellCommand completions zsh: %v", err)
	}
}

func TestRunShellCommand_Init_Bash_NoPanic(t *testing.T) {
	err := RunShellCommand([]string{"init", "bash"})
	if err != nil {
		t.Errorf("RunShellCommand init bash: %v", err)
	}
}

func TestRunShellCommand_Unknown_ReturnsError(t *testing.T) {
	err := RunShellCommand([]string{"bogus"})
	if err == nil {
		t.Error("RunShellCommand bogus: expected error")
	}
}

func TestPrintShellCommandHelp_NoPanic(t *testing.T) {
	printShellCommandHelp()
}

func TestOutputShellCompletionScript_Bash_NoPanic(t *testing.T) {
	if err := OutputShellCompletionScript("bash"); err != nil {
		t.Errorf("OutputShellCompletionScript bash: %v", err)
	}
}

func TestOutputShellCompletionScript_Zsh_NoPanic(t *testing.T) {
	if err := OutputShellCompletionScript("zsh"); err != nil {
		t.Errorf("OutputShellCompletionScript zsh: %v", err)
	}
}

func TestOutputShellCompletionScript_Fish_NoPanic(t *testing.T) {
	if err := OutputShellCompletionScript("fish"); err != nil {
		t.Errorf("OutputShellCompletionScript fish: %v", err)
	}
}

func TestOutputShellCompletionScript_POSIXShells_ReturnUsageError(t *testing.T) {
	for _, shell := range []string{"sh", "dash", "ksh"} {
		t.Run(shell, func(t *testing.T) {
			err := OutputShellCompletionScript(shell)
			if ExitCodeForError(err) != 2 {
				t.Fatalf("OutputShellCompletionScript(%q) exit code = %d, want 2; error: %v", shell, ExitCodeForError(err), err)
			}
		})
	}
}

func TestOutputShellCompletionScript_Powershell_NoPanic(t *testing.T) {
	if err := OutputShellCompletionScript("powershell"); err != nil {
		t.Errorf("OutputShellCompletionScript powershell: %v", err)
	}
}

func TestOutputShellCompletionScript_Pwsh_NoPanic(t *testing.T) {
	if err := OutputShellCompletionScript("pwsh"); err != nil {
		t.Errorf("OutputShellCompletionScript pwsh: %v", err)
	}
}

func TestOutputCompletionCandidatesSupportsOrderValuesAndNoRepeats(t *testing.T) {
	cases := []struct {
		name  string
		words []string
		want  []string
		avoid []string
	}{
		{name: "command before flag", words: []string{"search", "--format", ""}, want: []string{"table", "json", "plain"}},
		{name: "flag before command", words: []string{"--format", "json", "search", ""}, want: []string{"--server"}, avoid: []string{"--format"}},
		{name: "dynamic shell values", words: []string{"--shell", "completions", ""}, want: []string{"bash", "zsh", "fish", "powershell", "pwsh"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := captureStdoutForTest(t, func() error {
				OutputCompletionCandidates(testCase.words)
				return nil
			})
			for _, value := range testCase.want {
				if !strings.Contains("\n"+got, "\n"+value+"\n") {
					t.Errorf("completion candidates %q missing %q", got, value)
				}
			}
			for _, value := range testCase.avoid {
				if strings.Contains("\n"+got, "\n"+value+"\n") {
					t.Errorf("completion candidates %q unexpectedly include %q", got, value)
				}
			}
		})
	}
}

func TestShellCompletionScriptsDelegateToBinaryDefinitions(t *testing.T) {
	outputs := []struct {
		name string
		fn   func() error
	}{
		{name: "bash", fn: func() error { return outputBashCompletionScript() }},
		{name: "zsh", fn: OutputZshCompletionScript},
		{name: "fish", fn: OutputFishCompletionScript},
		{name: "powershell", fn: OutputPowershellCompletionScript},
	}
	for _, output := range outputs {
		t.Run(output.name, func(t *testing.T) {
			script := captureStdoutForTest(t, output.fn)
			if !strings.Contains(script, "--shell complete") {
				t.Errorf("%s completion script does not query the binary for candidates", output.name)
			}
		})
	}
}

func TestCLIHelpAndCompletionShareDefinitions(t *testing.T) {
	help := captureStdoutForTest(t, func() error {
		printCLIHelpMessage()
		return nil
	})
	offers := captureStdoutForTest(t, func() error {
		OutputCompletionCandidates([]string{""})
		return nil
	})
	for _, definition := range cliCompletionGlobalFlags {
		if !strings.Contains(help, definition.name) {
			t.Errorf("CLI help is missing completion flag definition %q", definition.name)
		}
		if !strings.Contains("\n"+offers, "\n"+definition.name+"\n") {
			t.Errorf("completion offers are missing flag definition %q", definition.name)
		}
		if len(definition.values) > 0 {
			if definition.name == "--update" {
				continue
			}
			valueOffers := captureStdoutForTest(t, func() error {
				OutputCompletionCandidates([]string{definition.name, ""})
				return nil
			})
			for _, value := range definition.values {
				if !strings.Contains(help, value) || !strings.Contains("\n"+valueOffers, "\n"+value+"\n") {
					t.Errorf("help/completion definition %q is missing value %q", definition.name, value)
				}
			}
		}
	}
	for _, definition := range cliCompletionCommands {
		if !strings.Contains(help, definition.name) {
			t.Errorf("CLI help is missing completion command definition %q", definition.name)
		}
		if !strings.Contains("\n"+offers, "\n"+definition.name+"\n") {
			t.Errorf("completion offers are missing command definition %q", definition.name)
		}
	}
	colorValues := captureStdoutForTest(t, func() error {
		OutputCompletionCandidates([]string{"--color", ""})
		return nil
	})
	for _, alias := range []string{"true", "yes", "1", "enable", "enabled", "false", "no", "0", "disable", "disabled"} {
		if strings.Contains("\n"+colorValues, "\n"+alias+"\n") {
			t.Errorf("client color completion exposes non-canonical value %q", alias)
		}
	}
	if !strings.Contains(help, "Color output: auto, on, or off") {
		t.Error("client help does not describe canonical color values")
	}
}

func TestCLIHasNoTimeoutFlag(t *testing.T) {
	root := newCLICommandTree(nil)
	if root.PersistentFlags().Lookup("timeout") != nil {
		t.Fatal("CLI command tree exposes an undocumented timeout flag")
	}
	if strings.Contains(captureStdoutForTest(t, func() error {
		printCLIHelpMessage()
		return nil
	}), "--timeout") {
		t.Fatal("CLI help advertises an undocumented timeout flag")
	}
}

func TestCompletionCandidatesPreservePathCompletionSignal(t *testing.T) {
	got := captureStdoutForTest(t, func() error {
		OutputCompletionCandidates([]string{"--token-file", "/tmp/vidveil-fi"})
		return nil
	})
	if !strings.Contains(got, "__complete_path__") {
		t.Fatalf("path completion signal was filtered by the typed path prefix: %q", got)
	}
}

func TestCommandHelpUsesCommandCompletionDefinitions(t *testing.T) {
	helps := map[string]func(){
		"search":    printSearchCommandHelp,
		"engines":   PrintEnginesCommandHelp,
		"bangs":     PrintBangsCommandHelp,
		"probe":     printProbeCommandHelp,
		"favorites": printFavoritesHelp,
		"api":       printAPICommandHelp,
		"login":     printLoginCommandHelp,
	}
	for command, printHelp := range helps {
		help := captureStdoutForTest(t, func() error {
			printHelp()
			return nil
		})
		for _, definition := range cliCompletionCommands {
			if definition.name != command {
				continue
			}
			for _, flag := range definition.flags {
				if !strings.Contains(help, flag.name) {
					t.Errorf("%s help is missing shared flag definition %q", command, flag.name)
				}
			}
		}
	}
}

func TestOutputShellCompletionScript_Unknown_ReturnsError(t *testing.T) {
	if err := OutputShellCompletionScript("csh"); err == nil {
		t.Error("OutputShellCompletionScript csh: expected error")
	}
}

func TestOutputShellCompletionScript_Empty_UsesDetected(t *testing.T) {
	// With empty string, it detects from env; result depends on $SHELL
	// Just ensure it doesn't panic — error is acceptable for unknown shells
	_ = OutputShellCompletionScript("")
}

func TestOutputShellInitSnippet_Bash_NoPanic(t *testing.T) {
	if err := OutputShellInitSnippet("bash"); err != nil {
		t.Errorf("OutputShellInitSnippet bash: %v", err)
	}
}

func TestOutputShellInitSnippet_Zsh_NoPanic(t *testing.T) {
	if err := OutputShellInitSnippet("zsh"); err != nil {
		t.Errorf("OutputShellInitSnippet zsh: %v", err)
	}
}

func TestOutputShellInitSnippet_Fish_NoPanic(t *testing.T) {
	if err := OutputShellInitSnippet("fish"); err != nil {
		t.Errorf("OutputShellInitSnippet fish: %v", err)
	}
}

func TestOutputShellInitSnippet_Sh_NoPanic(t *testing.T) {
	out := captureStdoutForTest(t, func() error { return OutputShellInitSnippet("sh") })
	if !strings.HasPrefix(out, "# ") || !strings.Contains(out, "sh has no programmable completion") {
		t.Errorf("OutputShellInitSnippet sh = %q, want safe no-op comment", out)
	}
}

func TestOutputShellInitSnippet_Dash_NoPanic(t *testing.T) {
	out := captureStdoutForTest(t, func() error { return OutputShellInitSnippet("dash") })
	if !strings.HasPrefix(out, "# ") || !strings.Contains(out, "dash has no programmable completion") {
		t.Errorf("OutputShellInitSnippet dash = %q, want safe no-op comment", out)
	}
}

func TestOutputShellInitSnippet_Ksh_NoPanic(t *testing.T) {
	out := captureStdoutForTest(t, func() error { return OutputShellInitSnippet("ksh") })
	if !strings.HasPrefix(out, "# ") || !strings.Contains(out, "ksh has no programmable completion") {
		t.Errorf("OutputShellInitSnippet ksh = %q, want safe no-op comment", out)
	}
}

func TestOutputShellInitSnippet_Powershell_NoPanic(t *testing.T) {
	if err := OutputShellInitSnippet("powershell"); err != nil {
		t.Errorf("OutputShellInitSnippet powershell: %v", err)
	}
}

func TestOutputShellInitSnippet_Pwsh_NoPanic(t *testing.T) {
	if err := OutputShellInitSnippet("pwsh"); err != nil {
		t.Errorf("OutputShellInitSnippet pwsh: %v", err)
	}
}

func TestOutputShellInitSnippet_Unknown_ReturnsError(t *testing.T) {
	if err := OutputShellInitSnippet("csh"); err == nil {
		t.Error("OutputShellInitSnippet csh: expected error")
	}
}

func TestOutputZshCompletionScript_NoPanic(t *testing.T) {
	if err := OutputZshCompletionScript(); err != nil {
		t.Errorf("OutputZshCompletionScript: %v", err)
	}
}

func TestOutputFishCompletionScript_NoPanic(t *testing.T) {
	if err := OutputFishCompletionScript(); err != nil {
		t.Errorf("OutputFishCompletionScript: %v", err)
	}
}

func TestOutputPowershellCompletionScript_NoPanic(t *testing.T) {
	if err := OutputPowershellCompletionScript(); err != nil {
		t.Errorf("OutputPowershellCompletionScript: %v", err)
	}
}
