// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - Shell Completion Command
package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	paths "github.com/apimgr/vidveil/src/client/paths"
)

// RunShellCommand handles shell completion commands
// Per AI.md PART 1: Function names MUST reveal intent - "runShell" is ambiguous
// Per AI.md PART 32: Built-in shell completion support
func RunShellCommand(args []string) error {
	if len(args) == 0 {
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("shell.usage", "binary", BinaryName)))
	}

	shellType := ""
	if len(args) > 1 {
		shellType = args[1]
	}

	switch args[0] {
	case "complete":
		OutputCompletionCandidates(args[1:])
		return nil
	case "completions":
		return OutputShellCompletionScript(shellType)
	case "init":
		return OutputShellInitSnippet(shellType)
	case "-h", "--help":
		printShellCommandHelp()
		return nil
	default:
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("shell.unknown_command", "command", args[0])))
	}
}

type cliCompletionFlagDefinition struct {
	name, description  string
	values, helpValues []string
	value, path        bool
}

type cliCompletionCommandDefinition struct {
	name, usage, description string
	flags                    []cliCompletionFlagDefinition
}

var cliCompletionGlobalFlags = []cliCompletionFlagDefinition{
	{name: "-h", description: "completion.flag.help"}, {name: "--help", description: "completion.flag.help"},
	{name: "-v", description: "completion.flag.version"}, {name: "--version", description: "completion.flag.version"},
	{name: "--shell", description: "completion.flag.shell", value: true, values: []string{"completions", "init"}},
	{name: "--server", description: "completion.flag.server", value: true},
	{name: "--token", description: "completion.flag.token", value: true},
	{name: "--token-file", description: "completion.flag.token_file", value: true, path: true},
	{name: "--config", description: "completion.flag.config", value: true, path: true},
	{name: "--format", description: "completion.flag.format", value: true, values: []string{"table", "json", "plain"}},
	{name: "--debug", description: "completion.flag.debug"},
	{name: "--color", description: "completion.flag.color", value: true, values: []string{"auto", "true", "yes", "on", "1", "enable", "enabled", "false", "no", "off", "0", "disable", "disabled"}, helpValues: []string{"auto", "on", "off"}},
	{name: "--lang", description: "completion.flag.lang", value: true},
	{name: "--update", description: "completion.flag.update", value: true, values: []string{"check", "yes"}},
}

var cliCompletionCommands = []cliCompletionCommandDefinition{
	{name: "search", usage: "search <query>", description: "completion.command.search", flags: []cliCompletionFlagDefinition{{name: "--limit", description: "completion.flag.limit", value: true}, {name: "--page", description: "completion.flag.page", value: true}, {name: "--engines", description: "completion.flag.engines", value: true}}},
	{name: "engines", usage: "engines", description: "completion.command.engines", flags: []cliCompletionFlagDefinition{{name: "--enabled", description: "completion.flag.enabled"}, {name: "--disabled", description: "completion.flag.disabled"}, {name: "--all", description: "completion.flag.all"}}},
	{name: "bangs", usage: "bangs", description: "completion.command.bangs", flags: []cliCompletionFlagDefinition{{name: "--search", description: "completion.flag.bang_search", value: true}}},
	{name: "probe", usage: "probe", description: "completion.command.probe", flags: []cliCompletionFlagDefinition{{name: "--all", description: "completion.flag.all"}, {name: "--engines", description: "completion.flag.probe_engines", value: true}, {name: "--query", description: "completion.flag.query", value: true}}},
	{name: "health", usage: "health", description: "completion.command.health"},
	{name: "favorites", usage: "favorites", description: "completion.command.favorites", flags: []cliCompletionFlagDefinition{{name: "--url", description: "completion.flag.url", value: true}, {name: "--title", description: "completion.flag.title", value: true}, {name: "--thumbnail", description: "completion.flag.thumbnail", value: true}, {name: "--source", description: "completion.flag.source", value: true}, {name: "--yes", description: "completion.flag.yes"}}},
	{name: "api", usage: "api", description: "completion.command.api", flags: []cliCompletionFlagDefinition{{name: "--data", description: "completion.flag.data", value: true}, {name: "--data-file", description: "completion.flag.data_file", value: true, path: true}, {name: "--token-output-file", description: "completion.flag.token_output_file", value: true, path: true}}},
	{name: "login", usage: "login", description: "completion.command.login"},
}

// OutputCompletionCandidates resolves suggestions from the full command line.
// Shell scripts call this entry point so ordering, values, and state stay in
// the binary rather than in shell-specific copies of the CLI definition.
func OutputCompletionCandidates(words []string) {
	current, words := splitCurrentCompletionWord(words)
	scan := scanCLICompletionWords(words, cliCompletionDefinitions())
	for _, candidate := range resolveCompletionCandidates(scan) {
		if candidate == "__complete_path__" || strings.HasPrefix(candidate, current) {
			fmt.Println(candidate)
		}
	}
}

type cliCompletionScan struct {
	command      string
	pendingValue string
	shellAction  string
	used         map[string]bool
	definitions  map[string]cliCompletionFlagDefinition
}

func splitCurrentCompletionWord(words []string) (string, []string) {
	if len(words) == 0 {
		return "", words
	}
	return words[len(words)-1], words[:len(words)-1]
}

func cliCompletionDefinitions() map[string]cliCompletionFlagDefinition {
	definitions := make(map[string]cliCompletionFlagDefinition)
	for _, flag := range cliCompletionGlobalFlags {
		definitions[flag.name] = flag
	}
	for _, command := range cliCompletionCommands {
		for _, flag := range command.flags {
			definitions[flag.name] = flag
		}
	}
	return definitions
}

func scanCLICompletionWords(words []string, definitions map[string]cliCompletionFlagDefinition) cliCompletionScan {
	scan := cliCompletionScan{used: make(map[string]bool), definitions: definitions}
	for index := 0; index < len(words); index++ {
		word := words[index]
		if scan.pendingValue != "" {
			if scan.pendingValue == "--shell" {
				scan.shellAction = word
			}
			scan.pendingValue = ""
			continue
		}
		if word == "--" {
			break
		}
		if strings.HasPrefix(word, "-") && strings.Contains(word, "=") {
			word = strings.SplitN(word, "=", 2)[0]
		}
		switch word {
		case "-h":
			word = "--help"
		case "-v":
			word = "--version"
		}
		if definition, exists := definitions[word]; exists && definition.value {
			scan.used[word] = true
			scan.pendingValue = word
			if index+1 < len(words) {
				if word == "--shell" {
					scan.shellAction = words[index+1]
				}
				index++
				scan.pendingValue = ""
			}
			continue
		}
		if strings.HasPrefix(word, "-") {
			scan.used[word] = true
			continue
		}
		if scan.command == "" {
			scan.command = word
		}
	}
	return scan
}

func resolveCompletionCandidates(scan cliCompletionScan) []string {
	var candidates []string
	if scan.pendingValue != "" {
		candidates = completionFlagValueCandidates(scan)
	} else if scan.shellAction != "" {
		candidates = completionShellCandidates(scan.shellAction)
	} else {
		candidates = completionCommandAndFlagCandidates(scan)
	}
	sort.Strings(candidates)
	return candidates
}

func completionFlagValueCandidates(scan cliCompletionScan) []string {
	flag := scan.pendingValue
	definition := scan.definitions[flag]
	candidates := append([]string(nil), definition.values...)
	if definition.path {
		candidates = append(candidates, "__complete_path__")
	}
	if flag == "--shell" && scan.shellAction != "" {
		candidates = append(candidates, "bash", "zsh", "fish", "powershell", "pwsh")
	}
	if flag == "--config" {
		candidates = append(candidates, completionConfigProfiles()...)
	}
	return candidates
}

func completionShellCandidates(action string) []string {
	candidates := []string{"bash", "zsh", "fish", "powershell", "pwsh"}
	if action == "init" {
		candidates = append(candidates, "sh", "dash", "ksh")
	}
	return candidates
}

func completionCommandAndFlagCandidates(scan cliCompletionScan) []string {
	var candidates []string
	if scan.command == "" {
		for _, command := range cliCompletionCommands {
			candidates = append(candidates, command.name)
		}
	}
	for _, definition := range cliCompletionGlobalFlags {
		canonical := canonicalCompletionFlag(definition.name)
		if !scan.used[canonical] {
			candidates = append(candidates, definition.name)
		}
	}
	for _, command := range cliCompletionCommands {
		if command.name != scan.command {
			continue
		}
		for _, definition := range command.flags {
			if !scan.used[definition.name] {
				candidates = append(candidates, definition.name)
			}
		}
	}
	return candidates
}

func canonicalCompletionFlag(flag string) string {
	switch flag {
	case "-h":
		return "--help"
	case "-v":
		return "--version"
	default:
		return flag
	}
}

func completionConfigProfiles() []string {
	profilesDir := filepath.Join(filepath.Dir(paths.ConfigFile()), "profiles")
	entries, err := os.ReadDir(profilesDir)
	if err != nil {
		return nil
	}
	profiles := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		extension := strings.ToLower(filepath.Ext(entry.Name()))
		if extension != ".yml" && extension != ".yaml" {
			continue
		}
		profiles = append(profiles, strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())))
	}
	return profiles
}

// printShellCommandHelp prints help for the shell command
// Per AI.md PART 1: Function names MUST reveal intent - "shellHelp" is ambiguous
func printShellCommandHelp() {
	fmt.Println(translateCLIMessage("help.shell", "binary", BinaryName))
}

// OutputShellCompletionScript outputs the completion script for the specified shell
// Per AI.md PART 1: Function names MUST reveal intent - "shellCompletions" is ambiguous
func OutputShellCompletionScript(shellType string) error {
	if shellType == "" {
		shellType = DetectCurrentShellType()
	}

	switch shellType {
	case "bash":
		return outputBashCompletionScript()
	case "zsh":
		return OutputZshCompletionScript()
	case "fish":
		return OutputFishCompletionScript()
	case "powershell", "pwsh":
		return OutputPowershellCompletionScript()
	default:
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("shell.completion_unsupported", "shell", shellType)))
	}
}

// OutputShellInitSnippet outputs the initialization snippet for the specified shell
// Per AI.md PART 1: Function names MUST reveal intent - "shellInit" is ambiguous
func OutputShellInitSnippet(shellType string) error {
	if shellType == "" {
		shellType = DetectCurrentShellType()
	}

	binaryName := filepath.Base(os.Args[0])

	switch shellType {
	case "bash":
		fmt.Printf("source <(%s --shell completions bash)\n", binaryName)
	case "zsh":
		fmt.Printf("source <(%s --shell completions zsh)\n", binaryName)
	case "fish":
		fmt.Printf("%s --shell completions fish | source\n", binaryName)
	case "sh", "dash", "ksh":
		fmt.Println("# " + translateCLIMessage("shell.no_completion", "binary", binaryName, "shell", shellType))
	case "powershell", "pwsh":
		fmt.Printf("Invoke-Expression (& %s --shell completions powershell)\n", binaryName)
	default:
		return NewExitError(ExitUsage, fmt.Errorf("%s", translateCLIMessage("shell.init_unsupported", "shell", shellType)))
	}
	return nil
}

// DetectCurrentShellType returns the current shell name from $SHELL or a safe default.
func DetectCurrentShellType() string {
	shellEnv := os.Getenv("SHELL")
	if shellEnv == "" {
		return "bash"
	}

	return filepath.Base(shellEnv)
}

// outputBashCompletionScript outputs bash completion script
// Per AI.md PART 1: Function names MUST reveal intent - "bashCompletions" is ambiguous
func outputBashCompletionScript() error {
	completionTitle := translateCLIMessage("completion.comment.bash", "binary", BinaryName)
	installationNote := translateCLIMessage("completion.comment.bash_install", "binary", BinaryName)
	fmt.Printf(`# %s
%s

_%s_completions() {
    local cur="${COMP_WORDS[COMP_CWORD]}" item
    local -a words=("${COMP_WORDS[@]:1:COMP_CWORD}") candidates=()
    COMPREPLY=()
    while IFS= read -r item; do candidates+=("$item"); done < <("${COMP_WORDS[0]}" --shell complete "${words[@]}")
    if [[ " ${candidates[*]} " == *" __complete_path__ "* ]]; then
        COMPREPLY=( $(compgen -f -- "${cur}") )
        return 0
    fi
    COMPREPLY=( $(compgen -W "${candidates[*]}" -- "${cur}") )
}

complete -F _%s_completions %s
`, completionTitle, installationNote, BinaryName, BinaryName, BinaryName)
	return nil
}

// OutputZshCompletionScript outputs zsh completion script
// Per AI.md PART 1: Function names MUST reveal intent - "zshCompletions" is ambiguous
func OutputZshCompletionScript() error {
	completionTitle := translateCLIMessage("completion.comment.zsh", "binary", BinaryName)
	installationNote := translateCLIMessage("completion.comment.zsh_install", "binary", BinaryName)
	fmt.Printf(`#compdef %s

%s
%s

__%s() {
    local -a candidates
    candidates=("${(@f)$("$words[1]" --shell complete "${words[@]:1:$((CURRENT - 1))}")}")
    if (( ${candidates[(Ie)__complete_path__]} )); then
        _files
        return
    fi
    _describe 'completion' candidates
}

compdef __%s %s
`, BinaryName, completionTitle, installationNote, BinaryName, BinaryName, BinaryName)
	return nil
}

// OutputFishCompletionScript outputs fish completion script
// Per AI.md PART 1: Function names MUST reveal intent - "fishCompletions" is ambiguous
func OutputFishCompletionScript() error {
	completionTitle := translateCLIMessage("completion.comment.fish", "binary", BinaryName)
	fmt.Printf(`# %s
complete -c %s -f -a '(__%s_complete)'
function __%s_complete
    set -l tokens (commandline -opc)
    set -e tokens[1]
    set -l suggestions (command %s --shell complete $tokens)
    if contains __complete_path__ $suggestions
        __fish_complete_path
    else
        printf '%s\n' $suggestions
    end
end
`, completionTitle, BinaryName, BinaryName, BinaryName, BinaryName, "%s")
	return nil
}

// OutputPowershellCompletionScript outputs PowerShell completion script
// Per AI.md PART 1: Function names MUST reveal intent - "powershellCompletions" is ambiguous
func OutputPowershellCompletionScript() error {
	fmt.Printf(`Register-ArgumentCompleter -Native -CommandName %s -ScriptBlock {
    param($wordToComplete, $commandAst, $cursorPosition)
    $tokens = @($commandAst.CommandElements | Where-Object { $_.Extent.StartOffset -lt $cursorPosition } | Select-Object -Skip 1 | ForEach-Object { $_.Extent.Text })
    $commandName = $commandAst.GetCommandName()
    $candidates = @(& $commandName --shell complete @tokens)
    if ($candidates -contains '__complete_path__') {
        $directory = Split-Path -Parent $wordToComplete
        $prefix = Split-Path -Leaf $wordToComplete
        if ($directory -eq '') { $directory = '.' }
        Get-ChildItem -Force -LiteralPath $directory -Name | Where-Object { $_ -like "$prefix*" } | ForEach-Object { [System.Management.Automation.CompletionResult]::new($_, $_, 'ProviderItem', $_) }
        return
    }
    $candidates |
        Where-Object { $_ -like "$wordToComplete*" } |
        ForEach-Object { [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_) }
}
`, BinaryName)
	return nil
}
