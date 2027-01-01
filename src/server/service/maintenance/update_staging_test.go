// SPDX-License-Identifier: MIT
package maintenance

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestPersistStagedUpdateWritesPlainVersionSelector(t *testing.T) {
	dataDir := t.TempDir()
	updateDir := filepath.Join(dataDir, "update")
	if err := os.Mkdir(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	selectorPath := filepath.Join(updateDir, "vidveil.new.version")
	if err := os.WriteFile(selectorPath, []byte("stale\n"), 0600); err != nil {
		t.Fatal(err)
	}
	binary := []byte("verified candidate")
	if err := persistStagedUpdate(dataDir, "v1.2.3", binary); err != nil {
		t.Fatal(err)
	}
	selector, err := os.ReadFile(selectorPath)
	if err != nil || string(selector) != "1.2.3\n" {
		t.Fatalf("version selector = %q, %v; want plain version plus newline", selector, err)
	}
	if info, err := os.Stat(selectorPath); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("version selector mode = %v, %v; want 0600", info, err)
	}
	if _, err := os.Stat(filepath.Join(updateDir, "version.json")); !os.IsNotExist(err) {
		t.Fatalf("legacy JSON selector remains: %v", err)
	}
	digest := sha256.Sum256(binary)
	wantDigest := hex.EncodeToString(digest[:]) + "\n"
	gotDigest, err := os.ReadFile(filepath.Join(updateDir, "vidveil.new.sha256"))
	if err != nil || string(gotDigest) != wantDigest {
		t.Fatalf("staged digest = %q, %v; want %q", gotDigest, err, wantDigest)
	}
}

func TestValidStagedUpdateVersion(t *testing.T) {
	for _, version := range []string{"1.2.3", "20261201120000-beta", "devel", "v1.2.3", "V2.0.0-beta"} {
		if !validStagedUpdateVersion(version) {
			t.Errorf("version %q was rejected", version)
		}
	}
	for _, version := range []string{"", "../1.2.3", "1.2.3\\payload", "1.2.3\x00", "1.2.3?token", "202612011200-beta", "20260230000000-beta", "v2.0.0-beta+build.1", "vv1.2.3", "devel-evil"} {
		if validStagedUpdateVersion(version) {
			t.Errorf("unsafe version %q was accepted", version)
		}
	}
}

func TestFailStagedUpdateRemovesSelectorSymlinkWithoutReadingTarget(t *testing.T) {
	dataDir := t.TempDir()
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "outside.version")
	if err := os.WriteFile(target, []byte("1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	metadataPath := filepath.Join(updateDir, "vidveil.new.version")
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
	if data, err := os.ReadFile(target); err != nil || string(data) != "1.2.3\n" {
		t.Fatalf("symlink target changed: %q, %v", data, err)
	}
}

func TestStagedUpdateSelectorMustBeSmallAndNewlineTerminated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vidveil.new.version")
	if err := os.WriteFile(path, make([]byte, 65), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readStagedUpdateVersion(path, uint32(os.Geteuid())); err == nil {
		t.Fatal("oversized staged version selector was accepted")
	}
	if err := os.WriteFile(path, []byte("1.2.3"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readStagedUpdateVersion(path, uint32(os.Geteuid())); err == nil {
		t.Fatal("unterminated staged version selector was accepted")
	}
	if err := os.WriteFile(path, []byte("1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := readStagedUpdateVersion(path, uint32(os.Geteuid())); err != nil || got != "1.2.3" {
		t.Fatalf("valid staged version selector = %q, %v", got, err)
	}
}
