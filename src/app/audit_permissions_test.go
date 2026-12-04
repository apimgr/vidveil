// SPDX-License-Identifier: MIT
package app

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestPrepareAuditLogPermissionsUserMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	audit := config.AuditLogConfig{Enabled: true, Filename: "audit.log", Group: "readers"}
	mode, err := prepareAuditLogPermissions(dir, audit, false)
	if err != nil {
		t.Fatalf("prepareAuditLogPermissions: %v", err)
	}
	if mode != 0600 {
		t.Fatalf("audit mode = %04o, want 0600", mode)
	}
	assertMode(t, dir, 0700)
	assertMode(t, path, 0600)
}

func TestPrepareAuditLogPermissionsSystemModeWithoutGroup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	audit := config.AuditLogConfig{Enabled: true, Filename: "audit.log"}
	mode, err := prepareAuditLogPermissions(dir, audit, true)
	if err != nil {
		t.Fatalf("prepareAuditLogPermissions: %v", err)
	}
	if mode != 0600 {
		t.Fatalf("audit mode = %04o, want 0600", mode)
	}
	assertMode(t, dir, 0755)
	assertMode(t, path, 0600)
}

func TestPrepareAuditLogPermissionsSystemModeWithGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix group ownership is unavailable on Windows")
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(current.Gid)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.log")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	audit := config.AuditLogConfig{Enabled: true, Filename: "audit.log", Group: group.Name}
	mode, err := prepareAuditLogPermissions(dir, audit, true)
	if err != nil {
		t.Fatalf("prepareAuditLogPermissions: %v", err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode()&os.ModeSetgid == 0 {
		if mode != 0600 {
			t.Errorf("fallback audit mode = %04o, want 0600", mode)
		}
		assertMode(t, dir, 0755)
		assertMode(t, path, 0600)
		return
	}
	if mode != 0640 {
		t.Fatalf("audit mode = %04o, want 0640", mode)
	}
	assertMode(t, dir, 0750)
	assertMode(t, path, 0640)
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %04o, want %04o", path, got, want)
	}
}
