// SPDX-License-Identifier: MIT
package config

import "testing"

func TestValidateCacheConnection(t *testing.T) {
	t.Run("url only", func(t *testing.T) {
		cfg := DefaultAppConfig()
		cfg.Server.Cache.URL = "valkey://cache.example:6379/0"
		cfg.Server.Cache.Host = ""
		cfg.Server.Cache.Port = 0
		if err := validateCacheConnection(cfg); err != nil {
			t.Fatalf("validateCacheConnection: %v", err)
		}
	})

	t.Run("url and host", func(t *testing.T) {
		cfg := DefaultAppConfig()
		cfg.Server.Cache.URL = "valkey://cache.example:6379/0"
		if err := validateCacheConnection(cfg); err == nil {
			t.Fatal("validateCacheConnection accepted both URL and individual connection fields")
		}
	})
}
