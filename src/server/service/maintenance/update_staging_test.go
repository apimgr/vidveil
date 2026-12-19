// SPDX-License-Identifier: MIT
package maintenance

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidStagedUpdateVersion(t *testing.T) {
	for _, version := range []string{"1.2.3", "20261201120000-beta", "devel", "v1.2.3"} {
		if !validStagedUpdateVersion(version) {
			t.Errorf("version %q was rejected", version)
		}
	}
	for _, version := range []string{"", "../1.2.3", "1.2.3\\payload", "1.2.3\x00", "1.2.3?token", "202612011200-beta", "20260230000000-beta", "v2.0.0-beta", "vv1.2.3", "devel-evil"} {
		if validStagedUpdateVersion(version) {
			t.Errorf("unsafe version %q was accepted", version)
		}
	}
}

func TestFailStagedUpdateRemovesMetadataSymlinkWithoutReadingTarget(t *testing.T) {
	dataDir := t.TempDir()
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(target, []byte(`{"version":"1.2.3"}`), 0600); err != nil {
		t.Fatal(err)
	}
	metadataPath := filepath.Join(updateDir, "version.json")
	if err := os.Symlink(target, metadataPath); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	manager := NewMaintenanceManager(t.TempDir(), dataDir, "1.2.2")
	if err := manager.FailStagedUpdate(nil); err == nil {
		t.Fatal("symlinked staged metadata was accepted")
	}
	if _, err := os.Lstat(metadataPath); !os.IsNotExist(err) {
		t.Fatalf("staged metadata symlink still exists: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != `{"version":"1.2.3"}` {
		t.Fatalf("symlink target changed: %q, %v", data, err)
	}
}

func TestStagedUpdateMetadataReadIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "version.json")
	if err := os.WriteFile(path, make([]byte, (1<<20)+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateStagedMetadataOwnedBy(path, uint32(os.Geteuid())); err == nil {
		t.Fatal("oversized staged metadata was accepted")
	}
}
