// SPDX-License-Identifier: MIT
// AI.md PART 8: Shared mount roots remain accessible without changing existing roots.
package system

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureServicePathParentsCreatesMissingParentsAs0755(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatalf("chmod existing root: %v", err)
	}
	servicePath := filepath.Join(root, "config", "nested", "vidveil")

	if err := ensureServicePathParents(servicePath); err != nil {
		t.Fatalf("ensure service path parents: %v", err)
	}
	for _, directory := range []string{
		filepath.Join(root, "config"),
		filepath.Join(root, "config", "nested"),
	} {
		info, err := os.Stat(directory)
		if err != nil {
			t.Fatalf("stat created parent %q: %v", directory, err)
		}
		if !info.IsDir() {
			t.Errorf("created parent %q is not a directory", directory)
		}
		if got := info.Mode().Perm(); got != 0755 {
			t.Errorf("created parent %q mode = %04o, want 0755", directory, got)
		}
	}
	if info, err := os.Stat(root); err != nil {
		t.Fatalf("stat existing root: %v", err)
	} else if got := info.Mode().Perm(); got != 0700 {
		t.Errorf("existing root mode = %04o, want unchanged 0700", got)
	}
	if _, err := os.Lstat(servicePath); !os.IsNotExist(err) {
		t.Errorf("service path was created with its parents: lstat error = %v", err)
	}
}

func TestEnsureServicePathParentsPreservesExistingParentMode(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "mount")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatalf("create mount parent: %v", err)
	}

	if err := ensureServicePathParents(filepath.Join(parent, "vidveil")); err != nil {
		t.Fatalf("ensure service path parents: %v", err)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatalf("stat existing mount parent: %v", err)
	}
	if got := info.Mode().Perm(); got != 0700 {
		t.Errorf("existing mount parent mode = %04o, want unchanged 0700", got)
	}
}

func TestEnsureServicePathParentsRejectsNonDirectoryParent(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "mount")
	if err := os.WriteFile(parent, []byte("file"), 0600); err != nil {
		t.Fatalf("create parent file: %v", err)
	}

	if err := ensureServicePathParents(filepath.Join(parent, "vidveil")); err == nil {
		t.Fatal("ensure service path parents succeeded through a file")
	}
}
