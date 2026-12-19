// SPDX-License-Identifier: MIT
package cmd

import "testing"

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
		{name: "invalid ttl", edit: func(config *CLIConfig) { config.Cache.TTL = "forever" }},
		{name: "nonpositive ttl", edit: func(config *CLIConfig) { config.Cache.TTL = "0s" }},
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
	cliConfig.Cache.Enabled = false
	cliConfig.Cache.TTL = "unused"
	cliConfig.Cache.MaxSize = "unused"
	if err := validateCLIConfigResponseCache(); err != nil {
		t.Fatalf("disabled cache validated unused settings: %v", err)
	}
}
