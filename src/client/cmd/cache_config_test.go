// SPDX-License-Identifier: MIT
package cmd

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestValidateCLIConfigResponseCache(t *testing.T) {
	original := cliConfig
	t.Cleanup(func() { cliConfig = original })

	cliConfig = defaultCLIConfig()
	if err := validateCLIConfigResponseCache(); err != nil {
		t.Fatalf("valid defaults rejected: %v", err)
	}

	for _, test := range []struct {
		name string
		edit func(*CLIConfig)
	}{
		{name: "invalid ttl", edit: func(config *CLIConfig) { config.Cache.ResponseExpiry = "forever" }},
		{name: "negative ttl", edit: func(config *CLIConfig) { config.Cache.ResponseExpiry = "-1m" }},
		{name: "invalid maximum size", edit: func(config *CLIConfig) { config.Cache.MaxSize = "unlimited" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			cliConfig = defaultCLIConfig()
			test.edit(cliConfig)
			if err := validateCLIConfigResponseCache(); err == nil {
				t.Fatal("invalid cache setting was accepted")
			}
		})
	}

	cliConfig = defaultCLIConfig()
	cliConfig.Cache.ResponseExpiry = "0"
	if err := validateCLIConfigResponseCache(); err != nil {
		t.Fatalf("zero response expiry should disable cache: %v", err)
	}
	if cliResponseCacheEnabled() {
		t.Fatal("zero response expiry enabled cache")
	}
}

func TestCLICacheConfigAcceptsNumericResponseExpiry(t *testing.T) {
	var cache CLICacheConfig
	if err := yaml.Unmarshal([]byte("response_expiry: 0\nmax_size: 100MB\n"), &cache); err != nil {
		t.Fatalf("decode numeric response expiry: %v", err)
	}
	if cache.ResponseExpiry != "0" || cache.MaxSize != "100MB" {
		t.Fatalf("decoded cache config = %+v, want zero expiry and 100MB cap", cache)
	}
}
