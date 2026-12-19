// SPDX-License-Identifier: MIT
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMigrateLegacyDNSProviderAliases(t *testing.T) {
	t.Run("conflicting aliases are preserved and degrade health", func(t *testing.T) {
		configDir := t.TempDir()
		configPath := filepath.Join(configDir, "server.yml")
		original := []byte("server:\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n    dns01:\n      provider: route53\n")
		if err := os.WriteFile(configPath, original, 0600); err != nil {
			t.Fatal("write server.yml:", err)
		}
		pending, err := migrateConfigLayout(configPath)
		if err != nil {
			t.Fatalf("migrate config: %v", err)
		}
		if pending[configConflictMigrationMarker] != "true" {
			t.Fatal("provider conflict did not mark configuration health degraded")
		}
		migrated, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatal("read migrated config:", err)
		}
		for _, value := range []string{"provider: cloudflare", "provider: route53"} {
			if !strings.Contains(string(migrated), value) {
				t.Errorf("source config did not preserve %s", value)
			}
		}
		if strings.Contains(string(migrated), "dns_provider:") {
			t.Error("conflicting legacy aliases were migrated to the canonical provider")
		}
		backup, err := os.ReadFile(configPath + ".bak")
		if err != nil {
			t.Fatal("read migration backup:", err)
		}
		if string(backup) != string(original) {
			t.Error("migration backup did not preserve the original provider aliases byte for byte")
		}
	})

	for _, test := range []struct {
		name      string
		providers map[string]interface{}
		want      string
	}{
		{
			name:      "equal aliases migrate once",
			providers: map[string]interface{}{"server": map[string]interface{}{"ssl": map[string]interface{}{"letsencrypt": map[string]interface{}{"provider": "cloudflare"}, "dns01": map[string]interface{}{"provider": "cloudflare"}}}},
			want:      "cloudflare",
		},
		{
			name:      "canonical value wins",
			providers: map[string]interface{}{"server": map[string]interface{}{"ssl": map[string]interface{}{"letsencrypt": map[string]interface{}{"dns_provider": "digitalocean", "provider": "cloudflare"}, "dns01": map[string]interface{}{"provider": "route53"}}}},
			want:      "digitalocean",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			pending := make(map[string]string)
			if !migrateLegacyKeys(test.providers, pending) {
				t.Fatal("provider aliases did not trigger migration")
			}
			if pending[configConflictMigrationMarker] != "" {
				t.Fatal("non-conflicting provider migration marked configuration degraded")
			}
			if got, ok := pathValue(test.providers, "ssl", "letsencrypt", "dns_provider"); !ok || got != test.want {
				t.Fatalf("canonical provider = %#v, present %t; want %q", got, ok, test.want)
			}
			if _, ok := pathValue(test.providers, "ssl", "letsencrypt", "provider"); ok {
				t.Error("Let's Encrypt provider alias remains after migration")
			}
			if _, ok := pathValue(test.providers, "ssl", "dns01", "provider"); ok {
				t.Error("DNS-01 provider alias remains after migration")
			}
		})
	}
}

func TestMigrateLegacyNELSettings(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{"security": map[string]interface{}{"nel": map[string]interface{}{
			"enabled": true, "max_age_seconds": 3600, "include_subdomains": false, "sample_rate": 0.25,
		}}},
		"web": map[string]interface{}{"headers": map[string]interface{}{"nel_enabled": false}},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("legacy NEL settings did not trigger migration")
	}
	for key, want := range map[string]interface{}{
		"nel_enabled": false, "nel_max_age_seconds": 3600,
		"nel_include_subdomains": false, "nel_sample_rate": 0.25,
	} {
		if got, ok := pathValue(root, "web", "headers", key); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("web.headers.%s = %#v, present %t; want %#v", key, got, ok, want)
		}
	}
	if _, ok := pathValue(root, "server", "security", "nel"); ok {
		t.Error("legacy NEL subtree remains after migration")
	}
}

func TestMigrateLegacyEncryptedDNSCredentials(t *testing.T) {
	const encryptionKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const credentialValue = "migration-secret-value"
	credentialJSON, err := json.Marshal(map[string]string{"DNSUPDATE_TSIG_KEY": credentialValue, "DNSUPDATE_NAMESERVER": "ns.example.test"})
	if err != nil {
		t.Fatal("encode credential JSON:", err)
	}
	encrypted, err := encryptDNSCredential(string(credentialJSON), encryptionKey)
	if err != nil {
		t.Fatal("encrypt legacy credentials:", err)
	}
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"security": map[string]interface{}{"encryption_key": encryptionKey},
			"ssl":      map[string]interface{}{"letsencrypt": map[string]interface{}{"provider": "rfc2136", "credentials_encrypted": encrypted}},
		},
	}
	original, err := marshalYAML(root)
	if err != nil {
		t.Fatal("encode source config:", err)
	}
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal("write server.yml:", err)
	}
	pending, err := migrateConfigLayout(configPath)
	if err != nil {
		t.Fatalf("migrate config: %v", err)
	}
	if pending[configConflictMigrationMarker] != "" {
		t.Fatal("valid encrypted credentials marked configuration degraded")
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal("read migrated server.yml:", err)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal("read migrated secrets.yml:", err)
	}
	for _, data := range [][]byte{serverData, secretsData} {
		if strings.Contains(string(data), credentialValue) {
			t.Fatal("plaintext DNS credential was written to a configuration file")
		}
	}
	secrets, err := decodeConfigMap(secretsData)
	if err != nil {
		t.Fatal("decode migrated secrets.yml:", err)
	}
	credentials, ok := pathValue(secrets, "ssl", "letsencrypt", "dns_credentials")
	if !ok {
		t.Fatal("canonical flat DNS credential map is missing from secrets.yml")
	}
	credentialMap, ok := credentials.(map[string]interface{})
	if !ok || len(credentialMap) != 2 {
		t.Fatalf("canonical DNS credentials map has unexpected shape: %T", credentials)
	}
	for name, want := range map[string]string{"DNSUPDATE_TSIG_KEY": credentialValue, "DNSUPDATE_NAMESERVER": "ns.example.test"} {
		encoded, ok := credentialMap[name].(string)
		if !ok || !strings.HasPrefix(encoded, "enc:v1:") {
			t.Errorf("credential %s was not encrypted at rest", name)
			continue
		}
		got, err := decryptDNSCredential(encoded, encryptionKey)
		if err != nil || got != want {
			t.Errorf("credential %s did not survive migration", name)
		}
	}
	serverConfig, err := decodeConfigMap(serverData)
	if err != nil {
		t.Fatal("decode migrated server.yml:", err)
	}
	if got, ok := pathValue(serverConfig, "ssl", "letsencrypt", "dns_provider"); !ok || got != "rfc2136" {
		t.Errorf("canonical DNS provider = %#v, present %t", got, ok)
	}
}

func TestMigrateLegacyEncryptedDNSCredentialsFailurePreservesSource(t *testing.T) {
	const actualKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const configuredKey = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	encrypted, err := encryptDNSCredential(`{"DNSUPDATE_TSIG_KEY":"private-value"}`, actualKey)
	if err != nil {
		t.Fatal("encrypt fixture:", err)
	}
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	root := map[string]interface{}{"server": map[string]interface{}{
		"security": map[string]interface{}{"encryption_key": configuredKey},
		"ssl":      map[string]interface{}{"letsencrypt": map[string]interface{}{"provider": "rfc2136", "credentials_encrypted": encrypted}},
	}}
	original, err := marshalYAML(root)
	if err != nil {
		t.Fatal("encode source config:", err)
	}
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal("write server.yml:", err)
	}
	pending, err := migrateConfigLayout(configPath)
	if err != nil {
		t.Fatalf("migrate config: %v", err)
	}
	if pending[configMigrationDegradedMarker] != "true" || pending[configConflictMigrationMarker] != "" {
		t.Fatal("failed credential decryption did not mark configuration degraded")
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal("read migrated server.yml:", err)
	}
	backup, err := os.ReadFile(configPath + ".bak")
	if err != nil {
		t.Fatal("read migration backup:", err)
	}
	if !strings.Contains(string(serverData), encrypted) {
		t.Error("legacy encrypted credential was removed from source config")
	}
	if string(backup) != string(original) {
		t.Error("failed credential migration did not preserve the source byte for byte in its backup")
	}
	if strings.Contains(string(serverData), "private-value") || strings.Contains(string(backup), "private-value") {
		t.Error("plaintext credential appeared in source or backup")
	}
}

func TestMigrateLegacyEncryptedDNSCredentialsUsesProviderFromServerLayer(t *testing.T) {
	const encryptionKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const credentialValue = "dns-secret"
	encrypted, err := encryptDNSCredential(`{"DNSUPDATE_TSIG_KEY":"dns-secret"}`, encryptionKey)
	if err != nil {
		t.Fatal("encrypt legacy credentials:", err)
	}
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	serverOriginal := []byte("ssl:\n  letsencrypt:\n    dns_provider: rfc2136\n")
	if err := os.WriteFile(configPath, serverOriginal, 0600); err != nil {
		t.Fatal("write server.yml:", err)
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	secretsOriginal := []byte("security:\n  encryption_key: " + encryptionKey + "\nssl:\n  letsencrypt:\n    credentials_encrypted: " + encrypted + "\n")
	if err := os.WriteFile(secretsPath, secretsOriginal, 0600); err != nil {
		t.Fatal("write secrets.yml:", err)
	}
	pending, err := migrateConfigLayout(configPath)
	if err != nil {
		t.Fatalf("migrate config: %v", err)
	}
	if pending[configMigrationDegradedMarker] != "" {
		t.Fatal("valid credential-only secrets file was marked degraded")
	}
	gotSecrets, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal("read migrated secrets.yml:", err)
	}
	if strings.Contains(string(gotSecrets), credentialValue) || strings.Contains(string(gotSecrets), "credentials_encrypted") {
		t.Fatal("legacy plaintext or encrypted credential field remains in secrets.yml")
	}
	root, err := decodeConfigMap(gotSecrets)
	if err != nil {
		t.Fatal("decode migrated secrets.yml:", err)
	}
	value, ok := pathValue(root, "ssl", "letsencrypt", "dns_credentials", "DNSUPDATE_TSIG_KEY")
	encoded, isString := value.(string)
	if !ok || !isString || !strings.HasPrefix(encoded, "enc:v1:") {
		t.Fatalf("migrated DNS credential = %#v, present %t; want encrypted canonical credential", value, ok)
	}
	decrypted, err := decryptDNSCredential(encoded, encryptionKey)
	if err != nil || decrypted != credentialValue {
		t.Fatal("migrated DNS credential did not decrypt to its original value")
	}
}

func TestMigrateLegacyEncryptedDNSCredentialsRejectsCollisionAcrossLayers(t *testing.T) {
	const encryptionKey = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	encrypted, err := encryptDNSCredential(`{"DNSUPDATE_TSIG_KEY":"legacy-value"}`, encryptionKey)
	if err != nil {
		t.Fatal("encrypt legacy credentials:", err)
	}
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	serverOriginal := []byte("ssl:\n  letsencrypt:\n    dns_provider: rfc2136\n    dns_credentials:\n      DNSUPDATE_TSIG_KEY: enc:v1:existing-value\n")
	if err := os.WriteFile(configPath, serverOriginal, 0600); err != nil {
		t.Fatal("write server.yml:", err)
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	secretsOriginal := []byte("security:\n  encryption_key: " + encryptionKey + "\nssl:\n  letsencrypt:\n    credentials_encrypted: " + encrypted + "\n")
	if err := os.WriteFile(secretsPath, secretsOriginal, 0600); err != nil {
		t.Fatal("write secrets.yml:", err)
	}
	pending, err := migrateConfigLayout(configPath)
	if err != nil {
		t.Fatalf("migrate config: %v", err)
	}
	if pending[configMigrationDegradedMarker] != "true" {
		t.Fatal("cross-layer credential collision was not marked degraded")
	}
	gotSecrets, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal("read secrets.yml:", err)
	}
	if !strings.Contains(string(gotSecrets), encrypted) || !strings.Contains(string(gotSecrets), "credentials_encrypted") {
		t.Fatalf("colliding legacy encrypted credential was removed from its source: %s", gotSecrets)
	}
	backup, err := os.ReadFile(secretsPath + ".bak")
	if err != nil {
		t.Fatal("read secrets backup:", err)
	}
	if string(backup) != string(secretsOriginal) {
		t.Fatal("collision migration backup did not preserve secrets.yml byte for byte")
	}
}

func TestMigrateLegacyFlatDNSCredentials(t *testing.T) {
	for _, test := range []struct {
		name string
		root map[string]interface{}
	}{
		{
			name: "server-prefixed layout",
			root: map[string]interface{}{
				"server": map[string]interface{}{"ssl": map[string]interface{}{"letsencrypt": map[string]interface{}{
					"dns_credentials_CF_DNS_API_TOKEN": "legacy-token",
					"dns_credentials_EXISTING":         "legacy-duplicate",
					"dns_credentials":                  map[string]interface{}{"EXISTING": "canonical-token"},
				}}},
			},
		},
		{
			name: "canonical layout",
			root: map[string]interface{}{"ssl": map[string]interface{}{"letsencrypt": map[string]interface{}{
				"dns_credentials_CF_DNS_API_TOKEN": "legacy-token",
			}}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !migrateLegacyKeys(test.root, make(map[string]string)) {
				t.Fatal("flat DNS credentials did not trigger migration")
			}
			credentialsValue, ok := pathValue(test.root, "ssl", "letsencrypt", "dns_credentials")
			credentials, isMap := credentialsValue.(map[string]interface{})
			if !ok || !isMap {
				t.Fatalf("canonical DNS credential map = %#v, present %t", credentialsValue, ok)
			}
			if got := credentials["CF_DNS_API_TOKEN"]; got != "legacy-token" {
				t.Errorf("migrated credential = %#v; want legacy-token", got)
			}
			if test.name == "server-prefixed layout" && credentials["EXISTING"] != "canonical-token" {
				t.Errorf("canonical duplicate credential = %#v; want canonical-token", credentials["EXISTING"])
			}
			letsencryptValue, _ := pathValue(test.root, "ssl", "letsencrypt")
			letsencrypt, _ := letsencryptValue.(map[string]interface{})
			for key := range letsencrypt {
				if strings.HasPrefix(key, "dns_credentials_") {
					t.Errorf("flat DNS credential key %q remains after migration", key)
				}
			}
		})
	}
}

func TestMigrateConfigLayoutPreservesSettingsAndMovesSecrets(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	input := "server:\n  port: \"64900\"\n  branding:\n    title: Example\n  token: operator-secret\n  notifications:\n    email:\n      smtp:\n        host: mail.example.test\n        password: smtp-secret\n  metrics:\n    auth:\n      tokens:\n        loki: metrics-loki-token\n  logs:\n    remote:\n      loki:\n        auth:\n          bearer_token: loki-secret\ndata:\n  cve:\n    api_key: nvd-secret\n"
	if err := os.WriteFile(configPath, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout: %v", err)
	}
	serverData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(serverData), "Example") || strings.Contains(string(serverData), "operator-secret") || strings.Contains(string(serverData), "smtp-secret") || strings.Contains(string(serverData), "nvd-secret") || strings.Contains(string(serverData), "metrics-loki-token") || strings.Contains(string(serverData), "loki-secret") {
		t.Fatalf("server.yml did not preserve ordinary settings and remove secrets: %s", serverData)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("migration created server.d without an existing drop-in directory: %v", err)
	}
	secretsData, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"operator-secret", "smtp-secret", "nvd-secret", "loki-secret", "metrics-loki-token"} {
		if !strings.Contains(string(secretsData), secret) {
			t.Errorf("secrets.yml is missing %s", secret)
		}
	}
	if !strings.Contains(string(secretsData), "smtp_password: smtp-secret") {
		t.Errorf("secrets.yml does not use the canonical SMTP secret key: %s", secretsData)
	}
	for _, path := range []string{configPath + ".bak", filepath.Join(configDir, "secrets.yml")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Errorf("%s mode = %04o, want 0600", path, info.Mode().Perm())
		}
	}
}

func TestMigrateConfigLayoutRemovesDatabaseMirrorSwitches(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	original := []byte("db:\n  cache:\n    enabled: false\n    offline_mode: false\n    path: /var/lib/vidveil/db/cache.db\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal("write server.yml:", err)
	}
	dropinDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropinDir, 0700); err != nil {
		t.Fatal("create server.d:", err)
	}
	dropinPath := filepath.Join(dropinDir, "database.yml")
	dropinOriginal := []byte("server:\n  database:\n    cache:\n      offline_mode: true\n")
	if err := os.WriteFile(dropinPath, dropinOriginal, 0600); err != nil {
		t.Fatal("write database drop-in:", err)
	}
	if _, err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout: %v", err)
	}
	for _, path := range []string{configPath, dropinPath} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("read migrated config:", err)
		}
		if strings.Contains(string(data), "enabled:") || strings.Contains(string(data), "offline_mode:") {
			t.Errorf("removed database cache switches remain in %s: %s", path, data)
		}
	}
	for path, want := range map[string][]byte{configPath + ".bak": original, dropinPath + ".bak": dropinOriginal} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("read migration backup:", err)
		}
		if string(got) != string(want) {
			t.Errorf("backup %s differs from original: got %q, want %q", path, got, want)
		}
	}
}

func TestMigrateConfigLayoutRenamesYamlDropinsAndCanonicalizesContents(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: 64900\n"), 0600); err != nil {
		t.Fatal(err)
	}
	legacyDir := filepath.Join(configDir, "yaml.d")
	if err := os.Mkdir(legacyDir, 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte("server:\n  branding:\n    title: Existing drop-in\n")
	if err := os.WriteFile(filepath.Join(legacyDir, "branding.yml"), original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(configDir, "server.d", "branding.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "server:") || !strings.Contains(string(got), "branding:\n  title: Existing drop-in") {
		t.Fatalf("renamed drop-in was not canonicalized: got %q", got)
	}
	if _, err := os.Lstat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("yaml.d remains after successful rename: %v", err)
	}
}

func TestConfigDropinDirPrefersServerDWhenBothLayoutsExist(t *testing.T) {
	configDir := t.TempDir()
	current := filepath.Join(configDir, "server.d")
	legacy := filepath.Join(configDir, "yaml.d")
	if err := os.Mkdir(current, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	got, err := configDropinDir(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != current {
		t.Fatalf("selected drop-in directory %q, want %q", got, current)
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatalf("legacy directory was changed despite server.d existing: %v", err)
	}
}

func TestMigrateConfigLayoutDoesNotCreateDropInWithoutChanges(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: \"64900\"\n  address: 127.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout: %v", err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("server.d exists despite no migration: %v", err)
	}
}

func TestMigrateLegacyClearSiteDataFlattensKeysAndPreservesCanonicalValues(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"security": map[string]interface{}{
				"headers": map[string]interface{}{
					"clear_site_data": map[string]interface{}{
						"on_logout":             true,
						"on_consent_withdrawal": false,
						"execution_contexts":    true,
					},
				},
			},
		},
		"web": map[string]interface{}{"headers": map[string]interface{}{}},
	}
	if !migrateLegacyClearSiteData(root) {
		t.Fatal("legacy Clear-Site-Data settings were not migrated")
	}
	for key, want := range map[string]interface{}{
		"clear_site_data_on_consent_withdrawal": false,
		"clear_site_data_execution_contexts":    true,
	} {
		got, ok := pathValue(root, "web", "headers", key)
		if !ok || got != want {
			t.Errorf("%s = %#v, want %#v (present=%t)", key, got, want, ok)
		}
	}
	if _, ok := pathValue(root, "web", "headers", "clear_site_data_on_logout"); ok {
		t.Error("legacy logout setting without a canonical config key was migrated")
	}
	if _, ok := pathValue(root, "server", "security", "headers"); ok {
		t.Error("legacy server.security.headers section remains after migration")
	}
}

func TestMigrateLegacyAdminPathRemovesObsoleteSetting(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"admin": map[string]interface{}{"path": "/operator"},
		},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("legacy admin path did not trigger configuration migration")
	}
	if _, ok := pathValue(root, "admin_path"); ok {
		t.Fatal("legacy server.admin.path was migrated into an unsupported setting")
	}
	if _, ok := pathValue(root, "server", "admin", "path"); ok {
		t.Fatal("legacy server.admin.path remains after migration")
	}
}

func TestMigrateLegacyUserAndOrgSections(t *testing.T) {
	for _, test := range []struct {
		name      string
		legacy    string
		canonical string
	}{
		{name: "users", legacy: "users", canonical: "user"},
		{name: "orgs", legacy: "orgs", canonical: "org"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := map[string]interface{}{
				"server": map[string]interface{}{
					test.legacy: map[string]interface{}{"enabled": true},
				},
			}
			if !migrateLegacyKeys(root, make(map[string]string)) {
				t.Fatal("legacy section did not trigger migration")
			}
			if got, ok := pathValue(root, test.canonical, "enabled"); !ok || got != true {
				t.Errorf("canonical section value = %#v, present %t; want true", got, ok)
			}
			if _, ok := pathValue(root, "server", test.legacy); ok {
				t.Errorf("legacy server.%s section remains after migration", test.legacy)
			}
			if _, ok := pathValue(root, test.legacy); ok {
				t.Errorf("legacy root %s section was created instead of %s", test.legacy, test.canonical)
			}
		})
	}
}

func TestMigrateLegacyServerFlattensPathsBeyondFourLevels(t *testing.T) {
	for _, test := range []struct {
		name           string
		canonicalValue int
		want           int
	}{
		{name: "legacy value", want: 3600},
		{name: "canonical value wins", canonicalValue: 7200, want: 7200},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := map[string]interface{}{
				"server": map[string]interface{}{
					"web": map[string]interface{}{
						"cache": map[string]interface{}{
							"static": map[string]interface{}{
								"max": map[string]interface{}{"age": 3600},
							},
						},
					},
				},
			}
			if test.canonicalValue != 0 {
				setPathValue(root, test.canonicalValue, "web", "cache", "static", "max_age")
			}
			if !migrateLegacyKeys(root, make(map[string]string)) {
				t.Fatal("legacy nested setting did not trigger configuration migration")
			}
			if got, ok := pathValue(root, "web", "cache", "static", "max_age"); !ok || got != test.want {
				t.Fatalf("flattened value = %#v, present %t; want %d", got, ok, test.want)
			}
			if _, ok := pathValue(root, "web", "cache", "static", "max", "age"); ok {
				t.Fatal("legacy over-deep setting remained after migration")
			}
		})
	}
}

func TestMigrateLegacyServerPreservesBrandingLanguageMaps(t *testing.T) {
	for _, test := range []struct {
		name           string
		canonicalValue interface{}
		wantDefault    string
		wantFrench     string
	}{
		{name: "legacy values", wantDefault: "<p>Legacy default</p>", wantFrench: "<p>Ancien texte</p>"},
		{name: "canonical values win", canonicalValue: map[string]interface{}{"default": "<p>Canonical default</p>"}, wantDefault: "<p>Canonical default</p>", wantFrench: "<p>Ancien texte</p>"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := map[string]interface{}{
				"server": map[string]interface{}{
					"branding": map[string]interface{}{
						"content": map[string]interface{}{
							"about": map[string]interface{}{
								"body": map[string]interface{}{
									"default": "<p>Legacy default</p>",
									"fr":      "<p>Ancien texte</p>",
								},
							},
						},
					},
				},
			}
			if test.canonicalValue != nil {
				setPathValue(root, test.canonicalValue, "branding", "content", "about", "body")
			}
			if !migrateLegacyKeys(root, make(map[string]string)) {
				t.Fatal("legacy branding content did not trigger migration")
			}
			for language, want := range map[string]string{"default": test.wantDefault, "fr": test.wantFrench} {
				got, ok := pathValue(root, "branding", "content", "about", "body", language)
				if !ok || got != want {
					t.Errorf("about body[%s] = %#v, present %t; want %q", language, got, ok, want)
				}
			}
			if _, ok := pathValue(root, "branding", "content", "about", "body_default"); ok {
				t.Fatal("localized body was flattened into body_default")
			}
		})
	}
}

func TestMigrateLegacyServerEmailSettings(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"email": map[string]interface{}{
				"smtp": map[string]interface{}{
					"host":     "legacy.example.test",
					"port":     587,
					"username": "legacy-user",
					"tls":      "starttls",
					"password": "legacy-password",
				},
				"from_name":  "Legacy Sender",
				"from_email": "legacy@example.test",
			},
		},
		"notify": map[string]interface{}{
			"email": map[string]interface{}{"smtp_host": "canonical.example.test"},
		},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("legacy server.email settings did not trigger migration")
	}
	for _, test := range []struct {
		path []string
		want interface{}
	}{
		{path: []string{"notify", "email", "smtp_host"}, want: "canonical.example.test"},
		{path: []string{"notify", "email", "smtp_port"}, want: 587},
		{path: []string{"notify", "email", "smtp_username"}, want: "legacy-user"},
		{path: []string{"notify", "email", "smtp_tls"}, want: "starttls"},
		{path: []string{"notify", "email", "smtp_password"}, want: "legacy-password"},
		{path: []string{"notify", "email", "from_name"}, want: "Legacy Sender"},
		{path: []string{"notify", "email", "from_email"}, want: "legacy@example.test"},
	} {
		if got, ok := pathValue(root, test.path...); !ok || got != test.want {
			t.Errorf("%s = %#v, present %t; want %#v", strings.Join(test.path, "."), got, ok, test.want)
		}
	}
	if _, ok := pathValue(root, "server", "email"); ok {
		t.Error("legacy server.email section remains after migration")
	}
}

func TestMigrateLegacyServerNotificationsSMTPSettings(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"notifications": map[string]interface{}{
				"email": map[string]interface{}{
					"smtp": map[string]interface{}{
						"host":     "legacy.example.test",
						"port":     2525,
						"username": "legacy-user",
						"tls":      "starttls",
						"password": "legacy-password",
					},
				},
			},
		},
		"notify": map[string]interface{}{
			"email": map[string]interface{}{"smtp_host": "canonical.example.test"},
		},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("legacy server.notifications SMTP settings did not trigger migration")
	}
	for _, test := range []struct {
		path []string
		want interface{}
	}{
		{path: []string{"notify", "email", "smtp_host"}, want: "canonical.example.test"},
		{path: []string{"notify", "email", "smtp_port"}, want: 2525},
		{path: []string{"notify", "email", "smtp_username"}, want: "legacy-user"},
		{path: []string{"notify", "email", "smtp_tls"}, want: "starttls"},
		{path: []string{"notify", "email", "smtp_password"}, want: "legacy-password"},
	} {
		if got, ok := pathValue(root, test.path...); !ok || got != test.want {
			t.Errorf("%s = %#v, present %t; want %#v", strings.Join(test.path, "."), got, ok, test.want)
		}
	}
	if _, ok := pathValue(root, "server", "notifications"); ok {
		t.Error("legacy server.notifications section remains after migration")
	}
}

func TestMigrateLegacyLokiLogSettings(t *testing.T) {
	root := map[string]interface{}{
		"log": map[string]interface{}{"loki": map[string]interface{}{
			"push_url":          "https://legacy.example.test/loki/api/v1/push",
			"tenant_id":         "legacy-tenant",
			"auth_bearer_token": "legacy-token",
			"enabled":           true,
		}},
		"metrics": map[string]interface{}{"loki": map[string]interface{}{
			"url": "https://canonical.example.test/loki/api/v1/push",
		}},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("legacy log.loki settings did not trigger migration")
	}
	for _, test := range []struct {
		path []string
		want interface{}
	}{
		{path: []string{"metrics", "loki", "url"}, want: "https://canonical.example.test/loki/api/v1/push"},
		{path: []string{"metrics", "loki", "tenant"}, want: "legacy-tenant"},
		{path: []string{"metrics", "loki", "token", "push"}, want: "legacy-token"},
		{path: []string{"metrics", "loki", "enabled"}, want: true},
	} {
		if got, ok := pathValue(root, test.path...); !ok || got != test.want {
			t.Errorf("%s = %#v, present %t; want %#v", strings.Join(test.path, "."), got, ok, test.want)
		}
	}
	if _, ok := pathValue(root, "log", "loki"); ok {
		t.Error("legacy log.loki section remains after migration")
	}
}

func TestMigrateLegacySchedulerLogCompression(t *testing.T) {
	for _, test := range []struct {
		name        string
		log         map[string]interface{}
		wantGlobal  interface{}
		wantPresent bool
	}{
		{name: "legacy switch becomes global default", log: map[string]interface{}{}, wantGlobal: false, wantPresent: true},
		{name: "global value wins", log: map[string]interface{}{"compress": true}, wantGlobal: true, wantPresent: true},
		{name: "audit override prevents legacy global value", log: map[string]interface{}{"audit": map[string]interface{}{"compress": true}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := map[string]interface{}{
				"scheduler": map[string]interface{}{"log_rotation": map[string]interface{}{"compress": false}},
				"log":       test.log,
			}
			if !migrateLegacyKeys(root, make(map[string]string)) {
				t.Fatal("legacy scheduler log compression did not trigger migration")
			}
			if got, ok := pathValue(root, "log", "compress"); ok != test.wantPresent || (ok && !reflect.DeepEqual(got, test.wantGlobal)) {
				t.Errorf("log.compress = %#v, present %t; want %#v, present %t", got, ok, test.wantGlobal, test.wantPresent)
			}
			if _, ok := pathValue(root, "scheduler", "log_rotation", "compress"); ok {
				t.Error("legacy scheduler.log_rotation.compress remains after migration")
			}
		})
	}
}

func TestMigrateRemovedLegacyRateLimitSettings(t *testing.T) {
	legacySettings := func() map[string]interface{} {
		return map[string]interface{}{"enabled": true, "requests": 10, "window": "1m", "auth": map[string]interface{}{"login": map[string]interface{}{"requests": 3}}}
	}
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"rate_limit": legacySettings(),
			"limits":     legacySettings(),
			"limit":      legacySettings(),
		},
		"rate_limit": legacySettings(),
		"limits":     legacySettings(),
		"limit": map[string]interface{}{
			"enabled": true, "requests": 10, "window": "1m", "auth": map[string]interface{}{"login": map[string]interface{}{"requests": 3}},
			"auth_failures": map[string]interface{}{"burst": 8},
		},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("removed legacy rate-limit settings did not trigger migration")
	}
	for _, path := range [][]string{
		{"server", "rate_limit", "enabled"}, {"server", "rate_limit", "requests"}, {"server", "rate_limit", "window"}, {"server", "rate_limit", "auth"},
		{"server", "limits", "enabled"}, {"server", "limits", "auth"}, {"server", "limit", "enabled"}, {"server", "limit", "auth"},
		{"rate_limit", "enabled"}, {"rate_limit", "requests"}, {"rate_limit", "window"}, {"rate_limit", "auth"},
		{"limits", "enabled"}, {"limits", "requests"}, {"limits", "window"}, {"limits", "auth"},
		{"limit", "enabled"}, {"limit", "requests"}, {"limit", "window"}, {"limit", "auth"},
	} {
		if _, ok := pathValue(root, path...); ok {
			t.Errorf("removed legacy key %s remains after migration", strings.Join(path, "."))
		}
	}
	if got, ok := pathValue(root, "limit", "auth_failures", "burst"); !ok || got != 8 {
		t.Errorf("canonical limit.auth_failures.burst = %#v, present %t; want 8", got, ok)
	}
}

func TestMigrateRemovedLegacyCanonicalSettings(t *testing.T) {
	root := map[string]interface{}{
		"log":       map[string]interface{}{"include_debug": true},
		"web":       map[string]interface{}{"llms": map[string]interface{}{"enabled": true}},
		"privacy":   map[string]interface{}{"content": map[string]interface{}{"notice": "obsolete"}},
		"mcp":       map[string]interface{}{"enabled": true},
		"scheduler": map[string]interface{}{"enabled": false},
		"i18n":      map[string]interface{}{"auto_detect": true, "rtl_languages": []interface{}{"ar"}, "show_selector": true, "translations_dir": "/obsolete"},
		"geoip":     map[string]interface{}{"enabled": true, "dir": "/obsolete", "databases": []interface{}{"country"}, "country_mode": "allow"},
		"db":        map[string]interface{}{"sqlite": map[string]interface{}{"path": "/obsolete"}},
		"metrics":   map[string]interface{}{"endpoint": "/obsolete"},
		"notify":    map[string]interface{}{"email_enabled": true, "webhook_enabled": true},
		"server":    map[string]interface{}{"logging": map[string]interface{}{"include_debug": true}},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("removed legacy settings did not trigger migration")
	}
	for _, path := range [][]string{
		{"log", "include_debug"}, {"web", "llms", "enabled"},
		{"privacy", "content"}, {"mcp"}, {"scheduler", "enabled"},
		{"i18n", "auto_detect"}, {"i18n", "rtl_languages"}, {"i18n", "show_selector"}, {"i18n", "translations_dir"},
		{"geoip", "enabled"}, {"geoip", "dir"}, {"geoip", "databases"}, {"geoip", "country_mode"},
		{"db", "sqlite"}, {"metrics", "endpoint"}, {"notify", "email_enabled"}, {"notify", "webhook_enabled"},
	} {
		if _, ok := pathValue(root, path...); ok {
			t.Errorf("removed legacy key %s remains after migration", strings.Join(path, "."))
		}
	}
}

func TestMigrateLegacySchedulerSchedulesPreservesCanonicalTaskSettings(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"schedule": map[string]interface{}{"backup_daily": "0 3 * * *", "token_cleanup": "@every 20m", "unknown_task": "0 4 * * *", "geoip_update": 42},
		},
		"scheduler": map[string]interface{}{
			"backup_daily": map[string]interface{}{"enabled": false, "schedule": "0 2 * * *"},
		},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("valid legacy scheduler schedule did not trigger migration")
	}
	if got, _ := pathValue(root, "scheduler", "backup_daily", "schedule"); got != "0 2 * * *" {
		t.Errorf("canonical schedule = %#v, want canonical value 0 2 * * *", got)
	}
	if got, _ := pathValue(root, "scheduler", "backup_daily", "enabled"); got != false {
		t.Errorf("canonical task enabled = %#v, want false", got)
	}
	if got, _ := pathValue(root, "scheduler", "token_cleanup", "schedule"); got != "@every 20m" {
		t.Errorf("legacy schedule without a canonical value = %#v, want exact legacy value", got)
	}
	if _, ok := pathValue(root, "scheduler", "unknown_task"); ok {
		t.Error("unknown task was migrated into the canonical scheduler section")
	}
	if _, ok := pathValue(root, "scheduler", "geoip_update"); ok {
		t.Error("malformed schedule was migrated into the canonical scheduler section")
	}
	if got, _ := pathValue(root, "scheduler", "backup_daily", "schedule"); got != "0 2 * * *" {
		t.Errorf("canonical task schedule was changed: %#v", got)
	}
}

func TestMigrateConfigLayoutBacksUpUnknownAndMalformedLegacySchedules(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	original := []byte("server:\n  port: 64900\n  schedule:\n    unknown_task: \"0 4 * * *\"\n    geoip_update: 42\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout: %v", err)
	}
	backup, err := os.ReadFile(configPath + ".bak")
	if err != nil {
		t.Fatalf("read migration backup: %v", err)
	}
	if string(backup) != string(original) {
		t.Fatalf("migration backup = %q, want original %q", backup, original)
	}
	migrated, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(migrated), "unknown_task") || strings.Contains(string(migrated), "geoip_update: 42") {
		t.Fatalf("invalid legacy schedules remain in migrated config: %s", migrated)
	}
}

func TestMigrateConfigLayoutPreservesUnsupportedCanonicalKey(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	original := []byte("data:\n  cve:\n    filter_by_cpe: true\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout: %v", err)
	}
	got, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("migration changed an unlisted unknown key: got %q, want %q", got, original)
	}
}

func TestValidLegacySchedule(t *testing.T) {
	for _, schedule := range []string{"0 3 * * *", "@every 15m", "@daily"} {
		if !validLegacySchedule(schedule) {
			t.Errorf("validLegacySchedule(%q) = false", schedule)
		}
	}
	for _, schedule := range []string{"", "61 3 * * *", "@every invalid", "@every 5s", "@every 0s", "* * *"} {
		if validLegacySchedule(schedule) {
			t.Errorf("validLegacySchedule(%q) = true", schedule)
		}
	}
}

func TestMigrateLegacyBrandingAndAdminAliases(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"title":       "Legacy title",
			"description": "Legacy description",
			"seo": map[string]interface{}{
				"default_title":       "SEO title",
				"default_description": "SEO description",
				"opengraph": map[string]interface{}{
					"image":       "https://example.test/image.png",
					"description": "obsolete",
				},
				"twitter": map[string]interface{}{"site": "@legacy"},
			},
			"branding": map[string]interface{}{
				"logo_url":      "https://example.test/logo.svg",
				"favicon_url":   "https://example.test/favicon.ico",
				"primary_color": "#123456",
				"footer_text":   "<b>legacy</b>",
			},
			"pages": map[string]interface{}{
				"about": map[string]interface{}{"content": "Legacy about copy"},
			},
			"admin": map[string]interface{}{"email": "admin@example.test"},
		},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("legacy branding and admin aliases did not trigger migration")
	}
	for _, expected := range []struct {
		path []string
		want interface{}
	}{
		{[]string{"branding", "title"}, "Legacy title"},
		{[]string{"branding", "description"}, "Legacy description"},
		{[]string{"seo", "og_image"}, "https://example.test/image.png"},
		{[]string{"seo", "twitter_handle"}, "@legacy"},
		{[]string{"branding", "logo"}, "https://example.test/logo.svg"},
		{[]string{"branding", "favicon"}, "https://example.test/favicon.ico"},
		{[]string{"web", "ui", "accent"}, "#123456"},
		{[]string{"branding", "content", "footer", "format"}, "html"},
		{[]string{"branding", "content", "footer", "body"}, "<p>&lt;b&gt;legacy&lt;/b&gt;</p>"},
		{[]string{"branding", "content", "about", "format"}, "md"},
		{[]string{"branding", "content", "about", "body"}, "Legacy about copy"},
		{[]string{"contact", "admin", "email"}, "admin@example.test"},
	} {
		if got, ok := pathValue(root, expected.path...); !ok || !reflect.DeepEqual(got, expected.want) {
			t.Errorf("%s = %#v, present %t; want %#v", strings.Join(expected.path, "."), got, ok, expected.want)
		}
	}
	for _, removed := range [][]string{{"seo", "opengraph", "description"}, {"server"}} {
		if _, ok := pathValue(root, removed...); ok {
			t.Errorf("legacy path %s remains after migration", strings.Join(removed, "."))
		}
	}
}

func TestMigrateLegacySEOAliasesPreserveEmptyCanonicalValues(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{"seo": map[string]interface{}{
			"opengraph": map[string]interface{}{"image": "https://legacy.example.test/image.png"},
			"twitter":   map[string]interface{}{"site": "@legacy"},
		}},
		"seo": map[string]interface{}{"og_image": "", "twitter_handle": ""},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("legacy SEO aliases did not trigger migration")
	}
	for _, path := range [][]string{{"seo", "og_image"}, {"seo", "twitter_handle"}} {
		if value, ok := pathValue(root, path...); !ok || value != "" {
			t.Errorf("canonical %s = %#v, present %t; want the existing empty value", strings.Join(path, "."), value, ok)
		}
	}
}

func TestMigrateLegacyHTTPSPortAndSecurityHeaders(t *testing.T) {
	root := map[string]interface{}{
		"server": map[string]interface{}{
			"port":       "8080",
			"https_port": 8443,
			"security_headers": map[string]interface{}{
				"hsts":         true,
				"hsts_max_age": 31536000,
				"obsolete":     true,
			},
		},
	}
	if !migrateLegacyKeys(root, make(map[string]string)) {
		t.Fatal("legacy HTTPS port and security-header aliases did not trigger migration")
	}
	for _, expected := range []struct {
		path []string
		want interface{}
	}{
		{[]string{"server", "port"}, "8080,8443"},
		{[]string{"web", "hsts", "enabled"}, true},
		{[]string{"web", "hsts", "max_age_seconds"}, 31536000},
	} {
		if got, ok := pathValue(root, expected.path...); !ok || !reflect.DeepEqual(got, expected.want) {
			t.Errorf("%s = %#v, present %t; want %#v", strings.Join(expected.path, "."), got, ok, expected.want)
		}
	}
	if _, ok := pathValue(root, "server", "https_port"); ok {
		t.Error("legacy server.https_port remains after migration")
	}
	if _, ok := pathValue(root, "web", "headers", "obsolete"); ok {
		t.Error("obsolete security-header key was retained")
	}
}
