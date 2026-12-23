// SPDX-License-Identifier: MIT
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRuntimeDoesNotCreateConfigurationPaths(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	t.Setenv("BASEURL", "/environment-prefix")
	for _, key := range []string{"CONFIG_DIR", "DATA_DIR", "CACHE_DIR", "LOG_DIR", "BACKUP_DIR", "LANG"} {
		t.Setenv(key, "")
	}
	parsed, err := ParseRuntime([]string{"--config", configDir, "--data", dataDir})
	if err != nil {
		t.Fatalf("ParseRuntime: %v", err)
	}
	if parsed.Runtime.BaseURL != "" {
		t.Fatalf("BASEURL environment variable was loaded as an override: %q", parsed.Runtime.BaseURL)
	}
	for _, path := range []string{configDir, dataDir} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("ParseRuntime created %q or returned an unexpected stat error: %v", path, err)
		}
	}
}

func TestParseRuntimeValidatesFilesystemDirectoryOverrides(t *testing.T) {
	for _, key := range []string{"CONFIG_DIR", "DATA_DIR", "CACHE_DIR", "LOG_DIR", "BACKUP_DIR", "PID_FILE"} {
		t.Setenv(key, "")
	}
	valid := filepath.Join(t.TempDir(), "absolute", "directory")
	parsed, err := ParseRuntime([]string{"--data", valid})
	if err != nil {
		t.Fatalf("ParseRuntime rejected absolute directory: %v", err)
	}
	if parsed.Runtime.DataDir != valid {
		t.Errorf("DataDir = %q, want %q", parsed.Runtime.DataDir, valid)
	}
	if _, err := ParseRuntime([]string{"--data", filepath.Join("..", "outside")}); err == nil {
		t.Fatal("ParseRuntime accepted a directory override with a parent segment")
	}
}

func TestParseRuntimeValidatesPIDFileOverride(t *testing.T) {
	t.Setenv("PID_FILE", "")
	pidFile := filepath.Join(t.TempDir(), "vidveil.pid")
	parsed, err := ParseRuntime([]string{"--pid", pidFile})
	if err != nil {
		t.Fatalf("ParseRuntime rejected absolute PID file: %v", err)
	}
	if parsed.Runtime.PIDFile != pidFile {
		t.Fatalf("PIDFile = %q, want %q", parsed.Runtime.PIDFile, pidFile)
	}
	if _, err := ParseRuntime([]string{"--pid", filepath.Join("..", "outside.pid")}); err == nil {
		t.Fatal("ParseRuntime accepted a PID file path with a parent segment")
	}
	t.Setenv("PID_FILE", filepath.Join("..", "environment.pid"))
	if _, err := ParseRuntime(nil); err == nil {
		t.Fatal("ParseRuntime accepted a PID_FILE environment path with a parent segment")
	}
}

func TestParseRuntimeUsesSharedBooleanValuesForDebugEnv(t *testing.T) {
	tests := []struct {
		name  string
		value string
		debug bool
	}{
		{name: "international truthy value", value: "oui", debug: true},
		{name: "alternate truthy value", value: "yep", debug: true},
		{name: "alternate falsy value", value: "nah", debug: false},
		{name: "invalid value defaults off", value: "maybe", debug: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("DEBUG", test.value)
			parsed, err := ParseRuntime(nil)
			if err != nil {
				t.Fatalf("ParseRuntime: %v", err)
			}
			if parsed.Runtime.Debug != test.debug {
				t.Errorf("Runtime.Debug = %v, want %v for DEBUG=%q", parsed.Runtime.Debug, test.debug, test.value)
			}
		})
	}

	t.Setenv("DEBUG", "yes")
	parsed, err := ParseRuntime([]string{"--debug=false"})
	if err != nil {
		t.Fatalf("ParseRuntime with explicit false flag: %v", err)
	}
	if parsed.Runtime.Debug || !parsed.Runtime.DebugSet {
		t.Errorf("Runtime debug state = %v, set=%v; explicit --debug=false must override DEBUG=yes", parsed.Runtime.Debug, parsed.Runtime.DebugSet)
	}

	t.Setenv("DEBUG", "no")
	parsed, err = ParseRuntime([]string{"--debug=affirmative"})
	if err != nil {
		t.Fatalf("ParseRuntime with flexible --debug value: %v", err)
	}
	if !parsed.Runtime.Debug || !parsed.Runtime.DebugSet {
		t.Errorf("Runtime debug state = %v, set=%v; flexible affirmative flag must enable debug", parsed.Runtime.Debug, parsed.Runtime.DebugSet)
	}

	t.Setenv("DEBUG", "yes")
	parsed, err = ParseRuntime([]string{"--debug=maybe"})
	if err != nil {
		t.Fatalf("ParseRuntime with invalid --debug value: %v", err)
	}
	if !parsed.Runtime.Debug || parsed.Runtime.DebugSet {
		t.Errorf("Runtime debug state = %v, set=%v; invalid flag must fall through to DEBUG=yes", parsed.Runtime.Debug, parsed.Runtime.DebugSet)
	}

	parsed, err = ParseRuntime([]string{"--daemon=enabled"})
	if err != nil {
		t.Fatalf("ParseRuntime with flexible --daemon value: %v", err)
	}
	if !parsed.Runtime.Daemon {
		t.Error("Runtime daemon is false, want true for --daemon=enabled")
	}
}

func TestParseRuntimeInvalidColorFlagFallsThroughToEnvironment(t *testing.T) {
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "yes")
	previousStderr := os.Stderr
	warningFile, err := os.CreateTemp(t.TempDir(), "runtime-color-warning-")
	if err != nil {
		t.Fatal("create warning capture:", err)
	}
	os.Stderr = warningFile
	parsed, parseErr := ParseRuntime([]string{"--color=maybe"})
	os.Stderr = previousStderr
	if closeErr := warningFile.Close(); closeErr != nil {
		t.Fatal("close warning capture:", closeErr)
	}
	if parseErr != nil {
		t.Fatalf("ParseRuntime with invalid color flag: %v", parseErr)
	}
	if parsed.Runtime.Color != "" || parsed.Runtime.OutputColor != "yes" {
		t.Fatalf("runtime color sources = %q/%q, want invalid flag ignored and environment retained", parsed.Runtime.Color, parsed.Runtime.OutputColor)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal("read warning capture:", err)
	}
	if !strings.Contains(string(warnings), "--color: output.color: invalid value") {
		t.Fatalf("invalid color flag warning = %q, want source and key", warnings)
	}
}

func TestParseRuntimeValidatesAddressOverrides(t *testing.T) {
	t.Setenv("LISTEN", "127.0.0.1")
	parsed, err := ParseRuntime([]string{"--address=not-an-ip"})
	if err != nil {
		t.Fatalf("ParseRuntime with invalid flag and valid LISTEN: %v", err)
	}
	if parsed.Runtime.Address != "127.0.0.1" {
		t.Fatalf("address = %q, want valid lower-priority LISTEN value", parsed.Runtime.Address)
	}

	t.Setenv("LISTEN", "invalid-address")
	parsed, err = ParseRuntime(nil)
	if err != nil {
		t.Fatalf("ParseRuntime with invalid LISTEN: %v", err)
	}
	if parsed.Runtime.Address != "" {
		t.Fatalf("invalid LISTEN address = %q, want no runtime override", parsed.Runtime.Address)
	}

	parsed, err = ParseRuntime([]string{"--address=[::]"})
	if err != nil {
		t.Fatalf("ParseRuntime with bracketed IPv6 wildcard: %v", err)
	}
	if parsed.Runtime.Address != "[::]" {
		t.Fatalf("bracketed IPv6 address = %q, want [::]", parsed.Runtime.Address)
	}
}

func TestParseRuntimeCommandUsesFlagSet(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		command []string
	}{
		{
			name:    "command-like flag value",
			args:    []string{"--address", "--status", "--status"},
			command: []string{"--status"},
		},
		{
			name:    "inline global flag before command",
			args:    []string{"--config=tor", "--status"},
			command: []string{"--status"},
		},
		{
			name:    "command arguments remain after stdlib parse",
			args:    []string{"--shell", "completions", "bash"},
			command: []string{"--shell", "completions", "bash"},
		},
		{
			name:    "bare maintenance command",
			args:    []string{"--maintenance"},
			command: []string{"--maintenance"},
		},
		{
			name:    "service install subcommand",
			args:    []string{"--service", "--install"},
			command: []string{"--service", "--install"},
		},
		{
			name:    "service disable subcommand",
			args:    []string{"--service", "--disable"},
			command: []string{"--service", "--disable"},
		},
		{
			name:    "service help subcommand",
			args:    []string{"--service", "--help"},
			command: []string{"--service", "--help"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := parseRuntimeFlags(test.args)
			if err != nil {
				t.Fatalf("parse runtime flags: %v", err)
			}
			if len(parsed.command) != len(test.command) {
				t.Fatalf("command = %#v, want %#v", parsed.command, test.command)
			}
			for index := range parsed.command {
				if parsed.command[index] != test.command[index] {
					t.Errorf("command[%d] = %q, want %q", index, parsed.command[index], test.command[index])
				}
			}
		})
	}
}

func TestParseRuntimeGlobalHelpRemainsGlobal(t *testing.T) {
	parsed, err := parseRuntimeFlags([]string{"--help"})
	if err != nil {
		t.Fatalf("parse runtime flags: %v", err)
	}
	if parsed.showHelp == nil || !*parsed.showHelp {
		t.Fatal("global --help was not preserved")
	}
}

func TestParseRuntimeRejectsDisabledCommandFlags(t *testing.T) {
	for _, command := range []string{"--status=false", "--shell=false", "--service=false", "--update=false", "--maintenance=false"} {
		t.Run(command, func(t *testing.T) {
			if _, err := parseRuntimeFlags([]string{command}); err == nil {
				t.Fatalf("parseRuntimeFlags(%q) unexpectedly succeeded", command)
			}
		})
	}
}

func TestParseRuntimeBooleanFlagsAcceptSharedTruthyValues(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "command", args: []string{"--status=yes"}, want: []string{"--status"}},
		{name: "service subcommand", args: []string{"--service", "--install=on"}, want: []string{"--service", "--install"}},
		{name: "help", args: []string{"--help=1"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := parseRuntimeFlags(test.args)
			if err != nil {
				t.Fatalf("parseRuntimeFlags(%#v): %v", test.args, err)
			}
			if len(parsed.command) != len(test.want) {
				t.Fatalf("command = %#v, want %#v", parsed.command, test.want)
			}
			for index := range test.want {
				if parsed.command[index] != test.want[index] {
					t.Errorf("command[%d] = %q, want %q", index, parsed.command[index], test.want[index])
				}
			}
			if test.name == "help" && (parsed.showHelp == nil || !*parsed.showHelp) {
				t.Fatal("--help=1 did not set global help")
			}
		})
	}
}
