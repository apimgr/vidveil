// SPDX-License-Identifier: MIT
package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCacheTLSFileSettingsDecode(t *testing.T) {
	var cfg ServerConfig
	if err := yaml.Unmarshal([]byte("db:\n  cache:\n    tls:\n      ca: ca.pem\n      cert: client.pem\n      key: client.key\n"), &cfg); err != nil {
		t.Fatalf("decode cache TLS settings: %v", err)
	}
	if cfg.Server.Cache.TLSCA != "ca.pem" || cfg.Server.Cache.TLSCert != "client.pem" || cfg.Server.Cache.TLSKey != "client.key" {
		t.Fatalf("decoded TLS file settings = %#v", cfg.Server.Cache)
	}
}
