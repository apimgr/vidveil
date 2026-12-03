// SPDX-License-Identifier: MIT
package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCacheTLSFileSettingsDecode(t *testing.T) {
	var cfg struct {
		Server struct {
			Cache CacheConfig `yaml:"cache"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal([]byte("server:\n  cache:\n    tls_ca: ca.pem\n    tls_cert: client.pem\n    tls_key: client.key\n"), &cfg); err != nil {
		t.Fatalf("decode cache TLS settings: %v", err)
	}
	if cfg.Server.Cache.TLSCA != "ca.pem" || cfg.Server.Cache.TLSCert != "client.pem" || cfg.Server.Cache.TLSKey != "client.key" {
		t.Fatalf("decoded TLS file settings = %#v", cfg.Server.Cache)
	}
}
