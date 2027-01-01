// SPDX-License-Identifier: MIT
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStagedEncryptionKeyPreservesSecretsAndInstallsAtomically(t *testing.T) {
	configDir := t.TempDir()
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if err := os.WriteFile(secretsPath, []byte("server:\n  operator_token: adm_existing\n  security:\n    encryption_key: "+strings.Repeat("a", 64)+"\n    encryption_key_version: 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	newKey := strings.Repeat("b", 64)
	if err := StageEncryptionKey(configDir, newKey, 3); err != nil {
		t.Fatal(err)
	}
	stagedPath := filepath.Join(configDir, "secrets.yml.new")
	info, err := os.Stat(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("staged secrets mode = %04o, want 0600", info.Mode().Perm())
	}
	gotKey, gotVersion, exists, err := LoadStagedEncryptionKey(configDir)
	if err != nil || !exists || gotKey != newKey || gotVersion != 3 {
		t.Fatalf("LoadStagedEncryptionKey() = (%q, %d, %v, %v)", gotKey, gotVersion, exists, err)
	}
	if err := InstallStagedEncryptionKey(configDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stagedPath); !os.IsNotExist(err) {
		t.Fatalf("staged file remains after install: %v", err)
	}
	active, err := os.ReadFile(secretsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(active), newKey) || !strings.Contains(string(active), "adm_existing") {
		t.Fatalf("active secrets did not preserve existing secret and install new key: %s", active)
	}
}

func TestLoadStagedEncryptionKeyRejectsInsecureFile(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml.new"), []byte("server: {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := LoadStagedEncryptionKey(configDir); err == nil {
		t.Fatal("LoadStagedEncryptionKey accepted a file without mode 0600")
	}
}
