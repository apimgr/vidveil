// SPDX-License-Identifier: MIT
package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	paths "github.com/apimgr/vidveil/src/client/paths"
)

func TestCompletionCandidateHelperProcess(t *testing.T) {
	if os.Getenv("VIDVEIL_COMPLETION_HELPER") != "1" {
		return
	}
	for index, argument := range os.Args {
		if argument == "--" && index+2 < len(os.Args) && os.Args[index+1] == "--shell" && os.Args[index+2] == "complete" {
			OutputCompletionCandidates(os.Args[index+3:])
			os.Exit(0)
		}
	}
	os.Exit(2)
}

func TestConfigProfileCompletionsReadCurrentProfiles(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", root)
	} else {
		t.Setenv("HOME", root)
	}
	profilesDir := filepath.Join(paths.ConfigDir(), "profiles")
	if err := os.MkdirAll(profilesDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, "staging.yml"), []byte("server:\n  primary: https://example.invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got := captureStdoutForTest(t, func() error {
		OutputCompletionCandidates([]string{"--config", "sta"})
		return nil
	})
	if !containsCompletionLine(got, "staging") {
		t.Fatalf("profile completion did not read current profile files: %q", got)
	}
}

func TestShellCompletionScriptsExecuteBothOrders(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish", "powershell", "pwsh"} {
		t.Run(shell, func(t *testing.T) {
			shellPath, err := exec.LookPath(shell)
			if err != nil {
				if completionShellIsRequired(shell) {
					t.Fatalf("required shell %s is unavailable: %v", shell, err)
				}
				t.Skipf("%s is unavailable in this environment", shell)
			}
			dir := t.TempDir()
			wrapperName := "vidveil-cli"
			wrapperBody := "#!/bin/sh\nexec " + shellQuote(os.Args[0]) + " -test.run=TestCompletionCandidateHelperProcess -- \"$@\"\n"
			if runtime.GOOS == "windows" {
				wrapperName += ".cmd"
				wrapperBody = "@echo off\r\n\"" + os.Args[0] + "\" -test.run=TestCompletionCandidateHelperProcess -- %*\r\n"
			}
			wrapper := filepath.Join(dir, wrapperName)
			if err := os.WriteFile(wrapper, []byte(wrapperBody), 0700); err != nil {
				t.Fatal(err)
			}
			script := captureStdoutForTest(t, func() error { return OutputShellCompletionScript(shell) })
			scriptPath := filepath.Join(dir, "completion-script.ps1")
			if err := os.WriteFile(scriptPath, []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("VIDVEIL_COMPLETION_HELPER", "1")
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			first, second, middle, command := shellCompletionCommands(shell, wrapper, scriptPath)
			for index, scenario := range []struct {
				name  string
				code  string
				want  []string
				avoid []string
			}{{name: "command then flag value", code: first, want: []string{"json"}}, {name: "flag then command scope", code: second, want: []string{"--limit"}, avoid: []string{"--format"}}, {name: "completion before a later command", code: middle, want: []string{"json"}}, {name: "command offer", code: command, want: []string{"search"}}} {
				output := runCompletionShell(t, shell, shellPath, scenario.code)
				for _, candidate := range scenario.want {
					if !containsCompletionLine(output, candidate) {
						t.Errorf("scenario %d (%s): missing %q from offers %q", index, scenario.name, candidate, output)
					}
				}
				for _, candidate := range scenario.avoid {
					if containsCompletionLine(output, candidate) {
						t.Errorf("scenario %d (%s): repeated flag %q in offers %q", index, scenario.name, candidate, output)
					}
				}
			}
		})
	}
}

func completionShellIsRequired(shell string) bool {
	for _, required := range strings.Split(os.Getenv("VIDVEIL_COMPLETION_SHELLS_REQUIRED"), ",") {
		if strings.TrimSpace(required) == shell {
			return true
		}
	}
	return false
}

func shellCompletionCommands(shell, binary, script string) (string, string, string, string) {
	switch shell {
	case "bash":
		return fmt.Sprintf("source %s; COMP_WORDS=(%s search --format j); COMP_CWORD=3; _vidveil-cli_completions; printf '%%s\\n' \"${COMPREPLY[@]}\"", shellQuote(script), shellQuote(binary)),
			fmt.Sprintf("source %s; COMP_WORDS=(%s --format json search --l); COMP_CWORD=4; _vidveil-cli_completions; printf '%%s\\n' \"${COMPREPLY[@]}\"", shellQuote(script), shellQuote(binary)),
			fmt.Sprintf("source %s; COMP_WORDS=(%s --format j search); COMP_CWORD=2; _vidveil-cli_completions; printf '%%s\\n' \"${COMPREPLY[@]}\"", shellQuote(script), shellQuote(binary)),
			fmt.Sprintf("source %s; COMP_WORDS=(%s se); COMP_CWORD=1; _vidveil-cli_completions; printf '%%s\\n' \"${COMPREPLY[@]}\"", shellQuote(script), shellQuote(binary))
	case "zsh":
		return fmt.Sprintf("compdef() { :; }; _describe() { local name=$2; print -l -- \"${(@P)name}\"; }; source %s; words=(%s search --format j); CURRENT=4; __vidveil-cli", shellQuote(script), shellQuote(binary)),
			fmt.Sprintf("compdef() { :; }; _describe() { local name=$2; print -l -- \"${(@P)name}\"; }; source %s; words=(%s --format json search --l); CURRENT=5; __vidveil-cli", shellQuote(script), shellQuote(binary)),
			fmt.Sprintf("compdef() { :; }; _describe() { local name=$2; print -l -- \"${(@P)name}\"; }; source %s; words=(%s --format j search); CURRENT=3; __vidveil-cli", shellQuote(script), shellQuote(binary)),
			fmt.Sprintf("compdef() { :; }; _describe() { local name=$2; print -l -- \"${(@P)name}\"; }; source %s; words=(%s se); CURRENT=2; __vidveil-cli", shellQuote(script), shellQuote(binary))
	case "fish":
		return fmt.Sprintf("function commandline; printf '%%s\\n' vidveil-cli search --format j; end; source %s; __vidveil-cli_complete", shellQuote(script)),
			fmt.Sprintf("function commandline; printf '%%s\\n' vidveil-cli --format json search --l; end; source %s; __vidveil-cli_complete", shellQuote(script)),
			fmt.Sprintf("function commandline; printf '%%s\\n' vidveil-cli --format j; end; source %s; __vidveil-cli_complete", shellQuote(script)),
			fmt.Sprintf("function commandline; printf '%%s\\n' vidveil-cli se; end; source %s; __vidveil-cli_complete", shellQuote(script))
	default:
		first := "vidveil-cli search --format j"
		second := "vidveil-cli --format json search --l"
		middle := "vidveil-cli --format j search"
		command := "vidveil-cli se"
		return clientPowerShellCompletionCommand(binary, script, first, "j", len(first)),
			clientPowerShellCompletionCommand(binary, script, second, "--l", len(second)),
			clientPowerShellCompletionCommand(binary, script, middle, "j", len("vidveil-cli --format j")),
			clientPowerShellCompletionCommand(binary, script, command, "se", len(command))
	}
}

func clientPowerShellCompletionCommand(binary, script, input, word string, cursor int) string {
	return fmt.Sprintf("$env:PATH = %s + [IO.Path]::PathSeparator + $env:PATH; function Register-ArgumentCompleter { param([switch]$Native, [string]$CommandName, [scriptblock]$ScriptBlock); $global:VidveilCompletion = $ScriptBlock }; . %s; $tokens = $null; $parseErrors = $null; $inputScript = %s; $ast = [System.Management.Automation.Language.Parser]::ParseInput($inputScript, [ref]$tokens, [ref]$parseErrors); $commandAst = $ast.Find({ param($node) $node -is [System.Management.Automation.Language.CommandAst] }, $true); & $global:VidveilCompletion %s $commandAst %d | ForEach-Object CompletionText", powerShellQuote(filepath.Dir(binary)), powerShellQuote(script), powerShellQuote(input), powerShellQuote(word), cursor)
}

func powerShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func runCompletionShell(t *testing.T, shell, shellPath, code string) string {
	t.Helper()
	var command *exec.Cmd
	if shell == "powershell" || shell == "pwsh" {
		command = exec.Command(shellPath, "-NoProfile", "-Command", code)
	} else {
		command = exec.Command(shellPath, "-c", code)
	}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s completion scenario failed: %v\n%s", shell, err, output)
	}
	return string(output)
}

func containsCompletionLine(output, value string) bool {
	for _, line := range strings.Fields(output) {
		if line == value {
			return true
		}
	}
	return false
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
