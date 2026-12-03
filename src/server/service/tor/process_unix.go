//go:build !linux && !windows

// SPDX-License-Identifier: MIT
package tor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func configureTorProcess(*exec.Cmd) {}

func reapStaleTor(binary, torrc, pidPath string) error {
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return fmt.Errorf("read Tor pid file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return fmt.Errorf("Tor pid file %s is invalid", pidPath)
	}
	output, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "stat=,command=").Output()
	if err != nil {
		return fmt.Errorf("inspect Tor process %d: %w", pid, err)
	}
	processInfo := strings.TrimSpace(string(output))
	if processInfo == "" || strings.HasPrefix(processInfo, "Z") {
		return os.Remove(pidPath)
	}
	if !strings.Contains(processInfo, binary) || !strings.Contains(processInfo, torrc) {
		return fmt.Errorf("Tor pid file %s points to a process that does not match this instance; refusing to stop it", pidPath)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find Tor process %d: %w", pid, err)
	}
	if err := process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("terminate stale Tor process %d: %w", pid, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if err := process.Signal(syscall.Signal(0)); err != nil {
			return os.Remove(pidPath)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill stale Tor process %d: %w", pid, err)
	}
	return fmt.Errorf("stale Tor process %d remained after forced termination", pid)
}
