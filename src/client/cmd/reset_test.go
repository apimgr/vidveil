// SPDX-License-Identifier: MIT
package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareClientResetRemovesStaleOwnedDataAndPreservesExceptions(t *testing.T) {
	root := t.TempDir()
	paths := clientResetPaths{
		config: filepath.Join(root, "config"),
		data:   filepath.Join(root, "data"),
		cache:  filepath.Join(root, "cache"),
		logs:   filepath.Join(root, "logs"),
	}
	configPath := filepath.Join(paths.config, "cli.yml")
	for _, path := range []string{
		configPath,
		filepath.Join(paths.config, "ssl", "client.pem"),
		filepath.Join(paths.config, "tor", "state"),
		filepath.Join(paths.data, "old.db"),
		filepath.Join(paths.cache, "response.json"),
		filepath.Join(paths.logs, "audit.log"),
		filepath.Join(paths.logs, "client.log"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		content := []byte("state")
		if path == configPath {
			content = []byte("app:\n  spec_version: 202612311211\nserver:\n  url: https://old.example\nauth:\n  token: old-token\n")
		}
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := prepareClientReset(configPath, paths); err != nil {
		t.Fatalf("prepareClientReset: %v", err)
	}
	for _, path := range []string{
		configPath,
		filepath.Join(paths.data, "old.db"),
		filepath.Join(paths.cache, "response.json"),
		filepath.Join(paths.logs, "client.log"),
	} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("stale path %s remains, stat error = %v", path, err)
		}
	}
	for _, path := range []string{
		filepath.Join(paths.config, "ssl", "client.pem"),
		filepath.Join(paths.config, "tor", "state"),
		filepath.Join(paths.logs, "audit.log"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("preserved path %s: %v", path, err)
		}
	}
}

func TestPrepareClientResetKeepsFirstRunConfigWithoutStoredData(t *testing.T) {
	root := t.TempDir()
	paths := clientResetPaths{
		config: filepath.Join(root, "config"),
		data:   filepath.Join(root, "data"),
		cache:  filepath.Join(root, "cache"),
		logs:   filepath.Join(root, "logs"),
	}
	configPath := filepath.Join(paths.config, "cli.yml")
	if err := os.MkdirAll(paths.config, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  url: https://operator.example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareClientReset(configPath, paths); err != nil {
		t.Fatalf("prepareClientReset: %v", err)
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("first-run config was removed: %v", err)
	}
}

func TestClearClientResetDirectoryKeepsRecordUntilFinalRemoval(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "cli.yml")
	otherPath := filepath.Join(dir, "profile.yml")
	for path, content := range map[string][]byte{
		configPath: []byte("app:\n  spec_version: 202612311211\n"),
		otherPath:  []byte("profile: old\n"),
	} {
		if err := os.WriteFile(path, content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := clearClientResetDirectory(dir, "", []string{configPath}); err != nil {
		t.Fatalf("clear client directory: %v", err)
	}
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("version record was removed before the final step: %v", err)
	}
	if _, err := os.Stat(otherPath); !os.IsNotExist(err) {
		t.Fatalf("unpreserved client file remains, stat error = %v", err)
	}
	if err := removeClientResetConfig(configPath); err != nil {
		t.Fatalf("remove final client record: %v", err)
	}
	if _, err := os.Lstat(configPath); !os.IsNotExist(err) {
		t.Fatalf("client record remains after final step, stat error = %v", err)
	}
}
