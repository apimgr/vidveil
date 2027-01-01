// SPDX-License-Identifier: MIT
package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMaxActiveRequestsConfig(t *testing.T) {
	t.Run("omitted uses CPU-scaled default", func(t *testing.T) {
		cfg := DefaultAppConfig()
		if got := EffectiveMaxActiveRequests(cfg.Server.Limits.MaxActiveRequests); got != DefaultMaxActiveRequests() {
			t.Fatalf("effective max active requests = %d, want CPU default %d", got, DefaultMaxActiveRequests())
		}
		encoded, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatalf("marshal default config: %v", err)
		}
		if strings.Contains(string(encoded), "max_active_requests:") {
			t.Fatal("default config writes an optional max_active_requests override")
		}
	})

	t.Run("valid override", func(t *testing.T) {
		cfg := DefaultAppConfig()
		if err := yaml.Unmarshal([]byte("server:\n  limits:\n    max_active_requests: 128\n"), cfg); err != nil {
			t.Fatalf("decode valid override: %v", err)
		}
		validateConfig(cfg)
		if got := EffectiveMaxActiveRequests(cfg.Server.Limits.MaxActiveRequests); got != 128 {
			t.Fatalf("effective max active requests = %d, want 128", got)
		}
	})

	for _, input := range []string{"invalid", "0", "-1", "65537"} {
		t.Run("invalid "+input, func(t *testing.T) {
			cfg := DefaultAppConfig()
			yamlText := "server:\n  port: '8081'\n  limits:\n    max_active_requests: " + input + "\n"
			if err := yaml.Unmarshal([]byte(yamlText), cfg); err != nil {
				t.Fatalf("decode invalid override instead of preserving config: %v", err)
			}
			validateConfig(cfg)
			if cfg.Server.Port != "8081" {
				t.Fatalf("unrelated config value = %q, want 8081", cfg.Server.Port)
			}
			if got := EffectiveMaxActiveRequests(cfg.Server.Limits.MaxActiveRequests); got != DefaultMaxActiveRequests() {
				t.Fatalf("effective max active requests = %d, want CPU default %d", got, DefaultMaxActiveRequests())
			}
		})
	}
}

func TestMaxBodySizeRequiresPositiveValueAndUnit(t *testing.T) {
	for _, test := range []struct {
		value string
		valid bool
	}{
		{value: "1B", valid: true},
		{value: "10MB", valid: true},
		{value: "0MB", valid: false},
		{value: "4096", valid: false},
		{value: "999999999999999999999GB", valid: false},
	} {
		if got := validConfigBodySize(test.value); got != test.valid {
			t.Errorf("validConfigBodySize(%q) = %t, want %t", test.value, got, test.valid)
		}
	}

	cfg := DefaultAppConfig()
	if err := yaml.Unmarshal([]byte("server:\n  limits:\n    max_body_size: 4096\n"), cfg); err != nil {
		t.Fatalf("decode invalid size without discarding config: %v", err)
	}
	validateConfig(cfg)
	if got := cfg.Server.Limits.MaxBodySize; got != "10MB" {
		t.Fatalf("invalid max_body_size = %q, want default 10MB", got)
	}
}
