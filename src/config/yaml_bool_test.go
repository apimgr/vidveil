// SPDX-License-Identifier: MIT
package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestNormalizeConfigLayerBooleansIgnoresNullWithoutWarning(t *testing.T) {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte("server:\n  daemonize: null\n"), &document); err != nil {
		t.Fatalf("parse YAML: %v", err)
	}
	var warnings int
	normalizeYAMLBoolFieldsWithInvalid(document.Content[0], reflect.TypeOf(ServerConfig{}), "", func(string, int, string) {
		warnings++
	})

	if warnings != 0 {
		t.Fatalf("null boolean emitted %d warnings, want none", warnings)
	}
	if field := yamlMapValue(yamlMapValue(document.Content[0], "server"), "daemonize"); field != nil {
		t.Fatal("null boolean remained in the config layer")
	}
}

func TestNormalizeConfigLayerBooleansWarnsOnlyOnceAcrossReloads(t *testing.T) {
	file := filepath.Join(t.TempDir(), "server.yml")
	previousStderr := os.Stderr
	warningFile, err := os.CreateTemp(t.TempDir(), "config-bool-warning-")
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = warningFile
	t.Cleanup(func() { os.Stderr = previousStderr })

	for range 2 {
		var document yaml.Node
		if err := yaml.Unmarshal([]byte("server:\n  daemonize: maybe\n"), &document); err != nil {
			t.Fatalf("parse YAML: %v", err)
		}
		normalizeConfigLayerBooleans(document.Content[0], file)
	}
	if err := warningFile.Sync(); err != nil {
		t.Fatal(err)
	}
	warnings, err := os.ReadFile(warningFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(warnings), "invalid boolean; ignoring this layer's value"); got != 1 {
		t.Fatalf("invalid boolean warning count across reloads = %d, want 1: %s", got, warnings)
	}
	if err := warningFile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeConfigLayerColorAutoSelectsAutomaticMode(t *testing.T) {
	var document yaml.Node
	if err := yaml.Unmarshal([]byte("output:\n  color: auto\n"), &document); err != nil {
		t.Fatalf("parse YAML: %v", err)
	}
	var warnings int
	normalizeYAMLBoolFieldsWithInvalid(document.Content[0], reflect.TypeOf(ServerConfig{}), "", func(string, int, string) {
		warnings++
	})
	if warnings != 0 {
		t.Fatalf("output.color: auto emitted %d warnings, want none", warnings)
	}
	encoded, err := yaml.Marshal(&document)
	if err != nil {
		t.Fatalf("marshal normalized YAML: %v", err)
	}
	var cfg ServerConfig
	if err := yaml.Unmarshal(encoded, &cfg); err != nil {
		t.Fatalf("decode normalized configuration: %v", err)
	}
	if cfg.Output.Color != nil {
		t.Fatalf("output.color: auto decoded as %t, want automatic (unset)", *cfg.Output.Color)
	}
}
