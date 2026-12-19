// SPDX-License-Identifier: MIT
package config

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
)

const bearerAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func ensureGeneratedConfigSecrets(configDir string, cfg *AppConfig) error {
	if cfg == nil {
		return nil
	}
	generated := make(map[string]string)
	if err := generatePrimaryConfigSecrets(cfg, generated); err != nil {
		return err
	}
	generateWebhookSecrets(cfg, generated)
	if err := generateMetricsSecrets(cfg, generated); err != nil {
		return err
	}
	return persistGeneratedConfigSecrets(configDir, cfg, generated)
}

func generatePrimaryConfigSecrets(cfg *AppConfig, generated map[string]string) error {
	if cfg.Server.Token == "" {
		token, err := newBearerToken("adm_")
		if err != nil {
			return fmt.Errorf("generate server.token: %w", err)
		}
		cfg.Server.Token = token
		cfg.GeneratedServerToken = true
		generated["server.token"] = token
	} else if !IsValidOperatorToken(cfg.Server.Token) {
		log.Printf("ERROR: configuration key server.token is invalid; operator authentication is disabled")
	}
	if cfg.Server.Security.EncryptionKey == "" {
		cfg.Server.Security.EncryptionKey = generateToken(32)
		cfg.Server.Security.EncryptionKeyVersion = 1
		generated["security.encryption_key"] = cfg.Server.Security.EncryptionKey
	}
	return nil
}

func generateWebhookSecrets(cfg *AppConfig, generated map[string]string) {
	for _, role := range []struct {
		name     string
		webhooks *map[string]string
	}{
		{"admin", &cfg.Server.Contact.Admin.Webhooks},
		{"security", &cfg.Server.Contact.Security.Webhooks},
		{"abuse", &cfg.Server.Contact.Abuse.Webhooks},
		{"general", &cfg.Server.Contact.General.Webhooks},
	} {
		if *role.webhooks == nil {
			continue
		}
		for name, endpoint := range *role.webhooks {
			secretName := name + "_secret"
			if strings.HasSuffix(name, "_secret") || strings.TrimSpace(endpoint) == "" || strings.TrimSpace((*role.webhooks)[secretName]) != "" {
				continue
			}
			secret := generateToken(32)
			(*role.webhooks)[secretName] = secret
			generated["contact."+role.name+".webhooks."+secretName] = secret
		}
	}
}

func generateMetricsSecrets(cfg *AppConfig, generated map[string]string) error {
	for _, token := range []struct {
		name  string
		value *string
	}{
		{"metrics.prometheus.token", &cfg.Server.Metrics.Auth.Tokens.Prometheus},
		{"metrics.grafana.token", &cfg.Server.Metrics.Auth.Tokens.Grafana},
		{"metrics.loki.token.pull", &cfg.Server.Metrics.Auth.Tokens.Loki},
	} {
		if *token.value != "" {
			continue
		}
		value, err := newBearerToken("mtr_")
		if err != nil {
			return fmt.Errorf("generate %s: %w", token.name, err)
		}
		*token.value = value
		generated[token.name] = value
	}
	return nil
}

func persistGeneratedConfigSecrets(configDir string, cfg *AppConfig, generated map[string]string) error {
	if len(generated) == 0 && (cfg.Server.Security.EncryptionKey == "" || cfg.Server.Security.EncryptionKeyVersion != 0) {
		return nil
	}
	keys := make([]string, 0, len(generated))
	for key := range generated {
		if key != "security.encryption_key_version" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	cfg.GeneratedSecretKeys = keys
	secretsPath := filepath.Join(configDir, "secrets.yml")
	secrets, err := readConfigNode(secretsPath)
	if err != nil {
		return fmt.Errorf("read secrets.yml: %w", err)
	}
	for key, value := range generated {
		parts := strings.Split(key, ".")
		node, nodeErr := yamlNodeForValue(value)
		if nodeErr != nil {
			return fmt.Errorf("encode generated secret %s: %w", key, nodeErr)
		}
		if err := setYAMLPath(secrets, parts, node); err != nil {
			return fmt.Errorf("set generated secret %s: %w", key, err)
		}
	}
	if cfg.Server.Security.EncryptionKey != "" && cfg.Server.Security.EncryptionKeyVersion == 0 {
		cfg.Server.Security.EncryptionKeyVersion = 1
		node, nodeErr := yamlNodeForValue(1)
		if nodeErr != nil {
			return fmt.Errorf("encode encryption key version: %w", nodeErr)
		}
		if err := setYAMLPath(secrets, []string{"security", "encryption_key_version"}, node); err != nil {
			return fmt.Errorf("set encryption key version: %w", err)
		}
	}
	data, err := marshalYAML(secrets)
	if err != nil {
		return fmt.Errorf("encode secrets.yml: %w", err)
	}
	if err := atomicConfigWrite(secretsPath, data); err != nil {
		return fmt.Errorf("persist generated secrets: %w", err)
	}
	return nil
}

// StageEncryptionKey writes an inactive encryption key to secrets.yml.new.
// The staged document preserves all existing secret values and is durable
// before the caller stores the wrapped previous key in the database.
func StageEncryptionKey(configDir, key string, version int) error {
	if len(key) != 64 {
		return fmt.Errorf("staged encryption key must contain 32 bytes")
	}
	stagedPath := filepath.Join(configDir, "secrets.yml.new")
	if _, err := os.Lstat(stagedPath); err == nil {
		return fmt.Errorf("staged encryption key file already exists")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect staged encryption key file: %w", err)
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	secrets, err := readConfigNode(secretsPath)
	if err != nil {
		return fmt.Errorf("read secrets.yml: %w", err)
	}
	for _, item := range []struct {
		name  string
		value interface{}
	}{{"encryption_key", key}, {"encryption_key_version", version}} {
		node, nodeErr := yamlNodeForValue(item.value)
		if nodeErr != nil {
			return fmt.Errorf("encode staged %s: %w", item.name, nodeErr)
		}
		if err := setYAMLPath(secrets, []string{"security", item.name}, node); err != nil {
			return fmt.Errorf("set staged %s: %w", item.name, err)
		}
	}
	data, err := marshalYAML(secrets)
	if err != nil {
		return fmt.Errorf("encode staged secrets.yml: %w", err)
	}
	if err := atomicConfigWrite(stagedPath, data); err != nil {
		return fmt.Errorf("write staged secrets.yml: %w", err)
	}
	return syncConfigDirectory(configDir)
}

// LoadStagedEncryptionKey returns the key and version from a staged secrets file.
func LoadStagedEncryptionKey(configDir string) (string, int, bool, error) {
	path := filepath.Join(configDir, "secrets.yml.new")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("inspect staged secrets.yml: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return "", 0, false, fmt.Errorf("staged secrets.yml must be a regular 0600 file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", 0, false, fmt.Errorf("read staged secrets.yml: %w", err)
	}
	secrets, err := decodeConfigMap(data)
	if err != nil {
		return "", 0, false, fmt.Errorf("parse staged secrets.yml: %w", err)
	}
	value, ok := pathValue(secrets, "security", "encryption_key")
	key, keyOK := value.(string)
	versionValue, versionOK := pathValue(secrets, "security", "encryption_key_version")
	version, versionIntOK := versionValue.(int)
	if !ok || !keyOK || len(key) != 64 || !versionOK || !versionIntOK || version < 1 {
		return "", 0, false, fmt.Errorf("staged secrets.yml has an invalid encryption key")
	}
	return key, version, true, nil
}

// InstallStagedEncryptionKey atomically activates secrets.yml.new.
func InstallStagedEncryptionKey(configDir string) error {
	stagedPath := filepath.Join(configDir, "secrets.yml.new")
	if _, _, exists, err := LoadStagedEncryptionKey(configDir); err != nil {
		return err
	} else if !exists {
		return fmt.Errorf("staged secrets.yml does not exist")
	}
	if err := os.Rename(stagedPath, filepath.Join(configDir, "secrets.yml")); err != nil {
		return fmt.Errorf("activate staged secrets.yml: %w", err)
	}
	return syncConfigDirectory(configDir)
}

func syncConfigDirectory(configDir string) error {
	dir, err := os.Open(configDir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		return err
	}
	return nil
}

func newBearerToken(prefix string) (string, error) {
	var token strings.Builder
	token.Grow(36)
	token.WriteString(prefix)
	limit := big.NewInt(int64(len(bearerAlphabet)))
	for range 32 {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", fmt.Errorf("generate bearer token: %w", err)
		}
		token.WriteByte(bearerAlphabet[n.Int64()])
	}
	return token.String(), nil
}

func defaultBearerToken() string {
	token, err := newBearerToken("adm_")
	if err != nil {
		panic(fmt.Sprintf("config: failed to generate default operator token: %v", err))
	}
	return token
}

func readLegacySecretsFromBackup(configPath string) map[string]string {
	for _, path := range []string{configPath, configPath + ".bak"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		root, err := decodeConfigMap(data)
		if err != nil {
			continue
		}
		security, ok := pathValue(root, "server", "security")
		if !ok {
			continue
		}
		values, ok := security.(map[string]interface{})
		if !ok {
			continue
		}
		legacy := make(map[string]string)
		for _, key := range []string{"installation_secret", "installation_secret_previous", "installation_secret_previous_expires", "encryption_key_previous", "encryption_key_previous_expires"} {
			if value, exists := values[key]; exists && fmt.Sprint(value) != "" {
				legacy[key] = fmt.Sprint(value)
			}
		}
		if len(legacy) > 0 {
			return legacy
		}
	}
	return nil
}

type secretImportStore interface {
	Write(context.Context, func(*sql.Tx) error) error
}

func ImportLegacyAppSecrets(db secretImportStore, configPath string, cfg *AppConfig) error {
	if db == nil || cfg == nil || len(cfg.LegacyAppSecrets) == 0 {
		return nil
	}
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		legacyKey, err := dbstore.ApplicationSecretsUseLegacyKey(context.Background(), tx)
		if err != nil {
			return fmt.Errorf("inspect application-secret columns: %w", err)
		}
		for legacyName, value := range cfg.LegacyAppSecrets {
			name := legacyName
			encodedValue := base64.StdEncoding.EncodeToString([]byte(value))
			if strings.HasSuffix(name, "_previous_expires") {
				name = strings.TrimSuffix(name, "_expires") + "_until"
				encodedValue = value
			}
			var count int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM app_secrets WHERE name = ?`, name).Scan(&count); err != nil {
				return fmt.Errorf("check legacy app secret %s: %w", name, err)
			}
			if count != 0 {
				continue
			}
			if err := dbstore.InsertApplicationSecretRow(context.Background(), tx, legacyKey, name, encodedValue, time.Now().UTC().Format(time.RFC3339Nano), false); err != nil {
				return fmt.Errorf("import legacy app secret %s: %w", name, err)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("import legacy app secrets: %w", err)
	}
	if err := removeLegacySecretsFromFiles(configPath); err != nil {
		log.Printf("config: imported legacy app secrets but could not remove old config values: %v", err)
	}
	return nil
}

func removeLegacySecretsFromFiles(configPath string) error {
	paths := []string{configPath}
	dropDir, err := configDropinDir(filepath.Dir(configPath))
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dropDir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yml") && !strings.HasSuffix(entry.Name(), ".yaml")) {
			continue
		}
		paths = append(paths, filepath.Join(dropDir, entry.Name()))
	}
	legacyNames := []string{"installation_secret", "installation_secret_previous", "installation_secret_previous_expires", "encryption_key_previous", "encryption_key_previous_expires"}
	for _, path := range paths {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return fmt.Errorf("read %s after secret import: %w", path, readErr)
		}
		root, decodeErr := decodeConfigMap(data)
		if decodeErr != nil {
			return fmt.Errorf("parse %s after secret import: %w", path, decodeErr)
		}
		changed := false
		for _, key := range legacyNames {
			if deletePathValue(root, "server", "security", key) {
				changed = true
			}
		}
		if !changed {
			continue
		}
		encoded, encodeErr := marshalYAML(root)
		if encodeErr != nil {
			return encodeErr
		}
		if err := atomicConfigWrite(path, encoded); err != nil {
			return fmt.Errorf("remove imported legacy keys from %s: %w", path, err)
		}
	}
	return nil
}
