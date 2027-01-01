// SPDX-License-Identifier: MIT
package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCanonicalDatabaseCacheConfigMapsToRuntimeCache(t *testing.T) {
	config := DefaultAppConfig()
	input := []byte(`db:
  cache:
    type: valkey
    url: rediss://cache.example.test:6379/2
    host: cache.example.test
    port: 6379
    user: app
    password: secret
    db: 2
    tls:
      mode: verify-full
      ca: ca.pem
      cert: client.pem
      key: client.key
    pool_size: 12
    timeout: 3s
    key_prefix: "vidveil-test:"`)
	if err := UnmarshalConfigYAML(input, config); err != nil {
		t.Fatalf("unmarshal canonical cache config: %v", err)
	}
	cache := config.Server.Cache
	if cache.Type != "valkey" || cache.URL != "rediss://cache.example.test:6379/2" || cache.Host != "cache.example.test" || cache.Port != 6379 {
		t.Fatalf("cache connection settings = %#v", cache)
	}
	if cache.Username != "app" || cache.Password != "secret" || cache.DB != 2 || cache.Prefix != "vidveil-test:" {
		t.Fatalf("cache identity settings = %#v", cache)
	}
	if !cache.TLS || cache.TLSSkipVerify || cache.TLSMode != "verify-full" || cache.TLSCA != "ca.pem" || cache.TLSCert != "client.pem" || cache.TLSKey != "client.key" {
		t.Fatalf("cache TLS settings = %#v", cache)
	}
	if cache.PoolSize != 12 || cache.Timeout != "3s" {
		t.Fatalf("cache pool settings = %#v", cache)
	}
	if config.Server.Database.Cache.Path != "{data_dir}/db/cache.db" {
		t.Fatalf("database mirror path = %q, want fixed default", config.Server.Database.Cache.Path)
	}
	data, err := yaml.Marshal(config)
	if err != nil {
		t.Fatalf("marshal canonical cache config: %v", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf("parse marshaled canonical cache config: %v", err)
	}
	databaseCache := yamlMapValue(yamlMapValue(yamlMapValue(document.Content[0], "db"), "cache"), "type")
	if databaseCache == nil || databaseCache.Value != "valkey" {
		t.Fatalf("db.cache.type was not serialized canonically:\n%s", data)
	}
	if yamlMapValue(yamlMapValue(document.Content[0], "cache"), "type") != nil || strings.Contains(string(data), "db.cache.path") {
		t.Fatalf("external cache settings leaked into cache.dir or mirror settings:\n%s", data)
	}
}
