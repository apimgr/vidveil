// SPDX-License-Identifier: MIT
package app

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestRestorePreflightRejectsRunningServer(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "vidveil.pid")
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatalf("write current pid: %v", err)
	}
	if err := restorePreflight(pidFile, filepath.Base(os.Args[0])); err == nil {
		t.Fatal("restore preflight accepted a running server")
	}
}

func TestRestorePreflightAllowsStoppedServer(t *testing.T) {
	if err := restorePreflight(filepath.Join(t.TempDir(), "missing.pid"), "vidveil"); err != nil {
		t.Fatalf("restore preflight: %v", err)
	}
}

func TestRestoreCompletionMessage(t *testing.T) {
	if got, want := restoreCompletionMessage("systemctl start vidveil", true), "Restore complete. Start the server with: systemctl start vidveil"; got != want {
		t.Fatalf("completion message = %q, want %q", got, want)
	}
	if got := restoreCompletionMessage("", false); got != "Restore complete. No supported service manager was detected; start the server manually." {
		t.Fatalf("undetected completion message = %q", got)
	}
}
