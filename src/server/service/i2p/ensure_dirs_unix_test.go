//go:build !windows

// SPDX-License-Identifier: MIT
package i2p

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestEnsureDirsDoesNotChownSymlinkTarget(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("changing ownership to a different uid requires root")
	}

	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	dataI2PDir := filepath.Join(dataDir, "i2p")
	if err := os.MkdirAll(dataI2PDir, 0700); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(root, "outside-target")
	if err := os.WriteFile(target, []byte("target"), 0600); err != nil {
		t.Fatal(err)
	}
	const targetUID = 65534
	const targetGID = 65534
	if err := os.Chown(target, targetUID, targetGID); err != nil {
		t.Skipf("cannot set test target ownership: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(dataI2PDir, "outside-link")); err != nil {
		t.Fatal(err)
	}

	svc := NewService(config.DefaultI2PConfig(), configDir, dataDir, filepath.Join(root, "logs"), nil)
	if err := svc.ensureDirs(); err != nil {
		t.Fatalf("ensureDirs: %v", err)
	}

	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("unexpected target stat type %T", info.Sys())
	}
	if stat.Uid != targetUID || stat.Gid != targetGID {
		t.Fatalf("symlink target ownership = %d:%d, want %d:%d", stat.Uid, stat.Gid, targetUID, targetGID)
	}
}
