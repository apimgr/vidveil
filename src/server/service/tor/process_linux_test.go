//go:build linux

// SPDX-License-Identifier: MIT
package tor

import (
	"os/exec"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestConfigureTorProcessUsesParentDeathSignal(t *testing.T) {
	cmd := &exec.Cmd{}
	configureTorProcess(cmd)
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Pdeathsig != syscall.SIGTERM {
		t.Fatal("Tor process is missing its Linux parent-death signal")
	}
}

func TestReapStaleTorRefusesUnrelatedProcess(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "tor.pid")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reapStaleTor(os.Args[0], filepath.Join(t.TempDir(), "torrc"), pidPath); err == nil {
		t.Fatal("reapStaleTor accepted a process without this instance's torrc")
	}
	if _, err := os.Stat(pidPath); err != nil {
		t.Fatalf("refused PID file was removed: %v", err)
	}
}

func TestTorrcArgumentMatches(t *testing.T) {
	if !torrcArgumentMatches([]string{"tor", "-f", "/tmp/torrc"}, "/tmp/torrc") {
		t.Fatal("torrcArgumentMatches did not find -f argument")
	}
	if torrcArgumentMatches([]string{"tor", "-f", "/tmp/other"}, "/tmp/torrc") {
		t.Fatal("torrcArgumentMatches accepted a different torrc")
	}
}
