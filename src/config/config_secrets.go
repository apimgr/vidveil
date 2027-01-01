// SPDX-License-Identifier: MIT
package config

import (
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
			return fmt.Errorf("generate server.operator_token: %w", err)
		}
		cfg.Server.Token = token
		cfg.GeneratedServerToken = true
		generated["server.operator_token"] = token
	} else if !IsValidOperatorToken(cfg.Server.Token) {
		log.Printf("ERROR: configuration key server.operator_token is invalid; operator authentication is disabled")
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
		{"metric.prometheus.token", &cfg.Server.Metrics.Auth.Tokens.Prometheus},
		{"metric.grafana.token", &cfg.Server.Metrics.Auth.Tokens.Grafana},
		{"metric.loki.status_token", &cfg.Server.Metrics.Auth.Tokens.Loki},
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
