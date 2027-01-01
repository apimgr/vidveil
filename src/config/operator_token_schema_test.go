// SPDX-License-Identifier: MIT
package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestServerIdentityUsesCanonicalConfigKeys(t *testing.T) {
	config := DefaultAppConfig()
	config.Server.Token = "adm_0123456789abcdef0123456789abcdef"
	config.Server.BaseURL = "/mount"
	config.Server.PIDFile = false
	data, err := yaml.Marshal(config)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	for _, want := range []string{"operator_token:", "base_path: /mount", "pid_file: false"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("canonical server config is missing %q:\n%s", want, data)
		}
	}
	for _, old := range []string{"\n  token:", "\n  baseurl:", "\n  pidfile:"} {
		if strings.Contains(string(data), old) {
			t.Errorf("legacy server config key %q remains in canonical output:\n%s", old, data)
		}
	}

	var document yaml.Node
	if err := yaml.Unmarshal([]byte("server:\n  token: legacy\n"), &document); err != nil {
		t.Fatalf("parse legacy key fixture: %v", err)
	}
	warnings, err := captureConfigWarnings(t, func() {
		discardUnknownConfigKeys(document.Content[0], "server.yml")
	})
	if err != nil {
		t.Fatalf("capture schema warnings: %v", err)
	}
	if !strings.Contains(warnings, "server.token: unknown configuration key") {
		t.Fatalf("legacy operator token key was not rejected: %q", warnings)
	}
	server := yamlMapValue(document.Content[0], "server")
	if server != nil && len(server.Content) != 0 {
		t.Fatalf("legacy operator token key remains after schema validation: %#v", server.Content)
	}
}
