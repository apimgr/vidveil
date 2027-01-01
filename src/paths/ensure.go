// SPDX-License-Identifier: MIT
// AI.md PART 8: Directory creation and validation

package paths

import (
	"fmt"
	"os"
	"path/filepath"
)

// EnsureDir creates a directory with proper permissions if it does not exist,
// then verifies the directory is writable. Per AI.md PART 8:
//   - root: 0755 permissions
//   - user: 0700 permissions
func EnsureDir(path string, isRoot bool) error {
	perm := os.FileMode(0700)
	if isRoot {
		perm = 0755
	}

	if err := os.MkdirAll(path, perm); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", path, err)
	}

	// Verify writable
	testFile := filepath.Join(path, ".write-test")
	if err := os.WriteFile(testFile, []byte{}, 0600); err != nil {
		return fmt.Errorf("directory %s is not writable: %w", path, err)
	}
	if err := os.Remove(testFile); err != nil {
		return fmt.Errorf("failed to remove directory write-test file: %w", err)
	}

	return nil
}

// EnsureParents creates missing ancestors with the requested mode and leaves
// existing parent directories unchanged.
func EnsureParents(path string, mode os.FileMode) error {
	cleanPath := filepath.Clean(path)
	parent := filepath.Dir(cleanPath)
	if parent == cleanPath {
		return nil
	}

	info, err := os.Stat(parent)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("parent %q is not a directory", parent)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("inspect parent %q: %w", parent, err)
	}
	if err := EnsureParents(parent, mode); err != nil {
		return err
	}
	if err := os.Mkdir(parent, mode); err != nil {
		info, statErr := os.Stat(parent)
		if statErr != nil {
			return fmt.Errorf("create parent %q: %w", parent, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("parent %q is not a directory", parent)
		}
		return nil
	}
	if err := os.Chmod(parent, mode); err != nil {
		return fmt.Errorf("set new parent %q to mode %04o: %w", parent, mode.Perm(), err)
	}
	return nil
}

// EnsurePIDFile creates the directory for a PID file and validates the path.
// Per AI.md PART 8: PID file directory uses same permissions as EnsureDir.
func EnsurePIDFile(path string, isRoot bool) error {
	dir := filepath.Dir(path)
	return EnsureDir(dir, isRoot)
}
