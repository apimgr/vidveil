// SPDX-License-Identifier: MIT
package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestServerCompletionCandidateHelperProcess(t *testing.T) {
	if os.Getenv("VIDVEIL_COMPLETION_HELPER") != "1" {
		return
	}
	for index, argument := range os.Args {
		if argument == "--" && index+2 < len(os.Args) && os.Args[index+1] == "--shell" && os.Args[index+2] == "complete" {
			printServerCompletionCandidates(os.Args[index+3:])
			os.Exit(0)
		}
	}
	os.Exit(2)
}

func TestServerShellCompletionScriptsExecuteBothOrders(t *testing.T) {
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
			wrapperName := "vidveil"
			wrapperBody := "#!/bin/sh\nexec " + serverShellQuote(os.Args[0]) + " -test.run=TestServerCompletionCandidateHelperProcess -- \"$@\"\n"
			if runtime.GOOS == "windows" {
				wrapperName += ".cmd"
				wrapperBody = "@echo off\r\n\"" + os.Args[0] + "\" -test.run=TestServerCompletionCandidateHelperProcess -- %*\r\n"
			}
			wrapper := filepath.Join(dir, wrapperName)
			if err := os.WriteFile(wrapper, []byte(wrapperBody), 0700); err != nil {
				t.Fatal(err)
			}
			script := captureStdout(func() {
				if err := printCompletions(shell, "vidveil"); err != nil {
					t.Fatal(err)
				}
			})
			scriptPath := filepath.Join(dir, "completion-script.ps1")
			if err := os.WriteFile(scriptPath, []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("VIDVEIL_COMPLETION_HELPER", "1")
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			first, second := serverShellCompletionCommands(shell, wrapper, scriptPath)
			for index, scenario := range []struct {
				name  string
				code  string
				want  []string
				avoid []string
			}{{name: "command then flag value", code: first, want: []string{"production"}}, {name: "flag before command scope", code: second, want: []string{"validate", "vanity"}, avoid: []string{"--service"}}} {
				output, err := runServerCompletionShell(shell, shellPath, scenario.code)
				if err != nil {
					t.Fatalf("scenario %d (%s) failed: %v\n%s", index, scenario.name, err, output)
				}
				for _, candidate := range scenario.want {
					if !serverCompletionLineExists(output, candidate) {
						t.Errorf("scenario %d (%s): missing %q from offers %q", index, scenario.name, candidate, output)
					}
				}
				for _, candidate := range scenario.avoid {
					if serverCompletionLineExists(output, candidate) {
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

func serverShellCompletionCommands(shell, binary, script string) (string, string) {
	switch shell {
	case "bash":
		return fmt.Sprintf("source %s; COMP_WORDS=(%s tor --mode p); COMP_CWORD=3; _vidveil_completions; printf '%%s\\n' \"${COMPREPLY[@]}\"", serverShellQuote(script), serverShellQuote(binary)),
			fmt.Sprintf("source %s; COMP_WORDS=(%s --service start tor v); COMP_CWORD=4; _vidveil_completions; printf '%%s\\n' \"${COMPREPLY[@]}\"", serverShellQuote(script), serverShellQuote(binary))
	case "zsh":
		return fmt.Sprintf("compdef() { :; }; _describe() { local name=$2; print -l -- \"${(@P)name}\"; }; source %s; words=(%s tor --mode p); CURRENT=4; _vidveil", serverShellQuote(script), serverShellQuote(binary)),
			fmt.Sprintf("compdef() { :; }; _describe() { local name=$2; print -l -- \"${(@P)name}\"; }; source %s; words=(%s --service start tor v); CURRENT=5; _vidveil", serverShellQuote(script), serverShellQuote(binary))
	case "fish":
		return fmt.Sprintf("function commandline; printf '%%s\\n' vidveil tor --mode p; end; source %s; __vidveil_complete", serverShellQuote(script)),
			fmt.Sprintf("function commandline; printf '%%s\\n' vidveil --service start tor v; end; source %s; __vidveil_complete", serverShellQuote(script))
	default:
		first := "vidveil tor --mode p"
		second := "vidveil --service start tor v"
		return serverPowerShellCompletionCommand(binary, script, first, "p", len(first)),
			serverPowerShellCompletionCommand(binary, script, second, "v", len(second))
	}
}

func serverPowerShellCompletionCommand(binary, script, input, word string, cursor int) string {
	return fmt.Sprintf("$env:PATH = %s + [IO.Path]::PathSeparator + $env:PATH; function Register-ArgumentCompleter { param([switch]$Native, [string]$CommandName, [scriptblock]$ScriptBlock); $global:VidveilCompletion = $ScriptBlock }; . %s; $tokens = $null; $parseErrors = $null; $inputScript = %s; $ast = [System.Management.Automation.Language.Parser]::ParseInput($inputScript, [ref]$tokens, [ref]$parseErrors); $commandAst = $ast.Find({ param($node) $node -is [System.Management.Automation.Language.CommandAst] }, $true); & $global:VidveilCompletion %s $commandAst %d | ForEach-Object CompletionText", serverPowerShellQuote(filepath.Dir(binary)), serverPowerShellQuote(script), serverPowerShellQuote(input), serverPowerShellQuote(word), cursor)
}

func serverPowerShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func runServerCompletionShell(shell, shellPath, code string) ([]byte, error) {
	if shell == "powershell" || shell == "pwsh" {
		return exec.Command(shellPath, "-NoProfile", "-Command", code).CombinedOutput()
	}
	return exec.Command(shellPath, "-c", code).CombinedOutput()
}

func serverCompletionLineExists(output []byte, value string) bool {
	for _, line := range strings.Fields(string(output)) {
		if line == value {
			return true
		}
	}
	return false
}

func serverShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func TestServerHelpAndCompletionShareDefinitions(t *testing.T) {
	help := captureStdout(func() { printHelp() })
	offers := captureStdout(func() { printServerCompletionCandidates([]string{""}) })
	for _, option := range serverCompletionOptions {
		if option.usage != "" && !strings.Contains(help, option.usage) {
			t.Errorf("server help is missing option definition %q", option.usage)
		}
		if option.usage != "" && !serverCompletionLineExists([]byte(offers), option.name) {
			t.Errorf("server completion offers are missing option definition %q", option.name)
		}
		if len(option.values) > 0 {
			got := captureStdout(func() { printServerCompletionCandidates([]string{option.name, ""}) })
			if option.name == "--service" && serverCompletionLineExists([]byte(got), "status") {
				t.Error("server service completion exposes the invalid status action")
			}
			for _, value := range option.values {
				if !serverCompletionLineExists([]byte(got), value) {
					t.Errorf("completion for %s is missing value %q", option.name, value)
				}
				if option.name != "--update" && !strings.Contains(help, value) {
					t.Errorf("server help for %s is missing completion value %q", option.name, value)
				}
			}
		}
	}
	colorValues := captureStdout(func() { printServerCompletionCandidates([]string{"--color", ""}) })
	for _, alias := range []string{"true", "yes", "1", "enable", "enabled", "false", "no", "0", "disable", "disabled"} {
		if serverCompletionLineExists([]byte(colorValues), alias) {
			t.Errorf("server color completion exposes non-canonical value %q", alias)
		}
	}
	if !strings.Contains(help, "--color <auto|on|off>") {
		t.Error("server help does not show canonical color values")
	}
	for _, command := range serverCompletionCommands {
		if !strings.Contains(help, command.usage) || !serverCompletionLineExists([]byte(offers), command.name) {
			t.Errorf("server help/completion command definition %q is missing", command.name)
		}
	}
}

func TestServerCompletionKeepsPathKindSignals(t *testing.T) {
	dir := captureStdout(func() { printServerCompletionCandidates([]string{"--config", "/tmp/vidveil"}) })
	file := captureStdout(func() { printServerCompletionCandidates([]string{"--pid", "/tmp/vidveil"}) })
	if !strings.Contains(dir, "__complete_dir__") {
		t.Errorf("directory completion signal was filtered by its prefix: %q", dir)
	}
	if !strings.Contains(file, "__complete_file__") {
		t.Errorf("file completion signal was filtered by its prefix: %q", file)
	}
}

func TestServerShellNamesAreQueriedFromBinary(t *testing.T) {
	completions := captureStdout(func() { printServerCompletionCandidates([]string{"--shell", "completions", ""}) })
	for _, shell := range []string{"bash", "zsh", "fish", "powershell", "pwsh"} {
		if !serverCompletionLineExists([]byte(completions), shell) {
			t.Errorf("completion shell list is missing %q", shell)
		}
	}
	init := captureStdout(func() { printServerCompletionCandidates([]string{"--shell", "init", ""}) })
	for _, shell := range []string{"sh", "dash", "ksh"} {
		if !serverCompletionLineExists([]byte(init), shell) {
			t.Errorf("init shell list is missing %q", shell)
		}
	}
}
