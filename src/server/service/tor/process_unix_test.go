//go:build !linux && !windows

// SPDX-License-Identifier: MIT
package tor

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestReapStaleTorRefusesUnrelatedProcess(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "tor.pid")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reapStaleTor("not-this-process", filepath.Join(t.TempDir(), "torrc"), pidPath); err == nil {
		t.Fatal("reapStaleTor accepted an unrelated process")
	}
	if _, err := os.Stat(pidPath); err != nil {
		t.Fatalf("refused PID file was removed: %v", err)
	}
}
