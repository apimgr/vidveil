// SPDX-License-Identifier: MIT
package handler

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveCacheTLSFileConfinesAndSecuresFiles(t *testing.T) {
	sslDir := filepath.Join(t.TempDir(), "ssl")
	if err := os.Mkdir(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sslDir, "ca.pem")
	if err := os.WriteFile(path, []byte("certificate"), 0644); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveCacheTLSFile(sslDir, "ca.pem")
	if err != nil {
		t.Fatalf("resolveCacheTLSFile() error: %v", err)
	}
	if resolved != path {
		t.Fatalf("resolved path = %q, want %q", resolved, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("TLS file mode = %04o, want 0600", info.Mode().Perm())
	}
	if _, err := resolveCacheTLSFile(sslDir, "../outside.pem"); err == nil {
		t.Fatal("path traversal should be rejected")
	}
}
