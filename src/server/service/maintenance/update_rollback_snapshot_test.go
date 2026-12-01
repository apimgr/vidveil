// SPDX-License-Identifier: MIT
package maintenance

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteUpdateRollbackPairRestoresPreviousSnapshotOnFailure(t *testing.T) {
	dir := t.TempDir()
	binaryPath := filepath.Join(dir, "vidveil.previous")
	metadataPath := filepath.Join(dir, "vidveil.previous.json")
	if err := os.WriteFile(binaryPath, []byte("prior binary"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadataPath, []byte("prior metadata"), 0600); err != nil {
		t.Fatal(err)
	}

	installFailure := errors.New("injected metadata install failure")
	rename := func(source, target string) error {
		if strings.HasPrefix(filepath.Base(source), ".rollback-stage-") && target == metadataPath {
			return installFailure
		}
		return os.Rename(source, target)
	}
	err := writeUpdateRollbackPairWith(binaryPath, []byte("new binary"), metadataPath, []byte("new metadata"), rename)
	if !errors.Is(err, installFailure) {
		t.Fatalf("writeUpdateRollbackPairWith() error = %v, want injected failure", err)
	}
	for path, want := range map[string]string{binaryPath: "prior binary", metadataPath: "prior metadata"} {
		got, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read restored snapshot %q: %v", path, readErr)
		}
		if string(got) != want {
			t.Errorf("snapshot %q = %q, want %q", path, got, want)
		}
	}
}

func TestWriteUpdateRollbackPairReplacesSnapshot(t *testing.T) {
	dir := t.TempDir()
	binaryPath := filepath.Join(dir, "vidveil.previous")
	metadataPath := filepath.Join(dir, "vidveil.previous.json")
	if err := os.WriteFile(binaryPath, []byte("prior binary"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadataPath, []byte("prior metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeUpdateRollbackPair(binaryPath, []byte("new binary"), metadataPath, []byte("new metadata")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{binaryPath: "new binary", metadataPath: "new metadata"} {
		got, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read new snapshot %q: %v", path, readErr)
		}
		if string(got) != want {
			t.Errorf("snapshot %q = %q, want %q", path, got, want)
		}
	}
}

func TestRestoreUpdateRollbackSlotRestoresPreviousPair(t *testing.T) {
	dir := t.TempDir()
	binaryPath := filepath.Join(dir, "vidveil.previous")
	metadataPath := filepath.Join(dir, "vidveil.previous.json")
	if err := os.WriteFile(binaryPath, []byte("prior binary"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metadataPath, []byte("prior metadata"), 0600); err != nil {
		t.Fatal(err)
	}
	prior, err := readUpdateRollbackSlot(binaryPath, metadataPath, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if !prior.exists {
		t.Fatal("readUpdateRollbackSlot() marked an existing slot missing")
	}
	if err := writeUpdateRollbackPair(binaryPath, []byte("new binary"), metadataPath, []byte("new metadata")); err != nil {
		t.Fatal(err)
	}
	if err := restoreUpdateRollbackSlot(binaryPath, metadataPath, prior); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{binaryPath: "prior binary", metadataPath: "prior metadata"} {
		got, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read restored snapshot %q: %v", path, readErr)
		}
		if string(got) != want {
			t.Errorf("snapshot %q = %q, want %q", path, got, want)
		}
	}
}
