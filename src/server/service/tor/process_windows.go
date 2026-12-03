//go:build windows

// SPDX-License-Identifier: MIT
package tor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
	filter := fmt.Sprintf("PID eq %d", pid)
	list, err := exec.Command("tasklist.exe", "/FI", filter, "/FO", "CSV", "/NH").Output()
	if err != nil {
		return fmt.Errorf("inspect Tor process %d: %w", pid, err)
	}
	if !strings.Contains(string(list), strconv.Itoa(pid)) {
		return os.Remove(pidPath)
	}
	query := fmt.Sprintf("(Get-CimInstance Win32_Process -Filter 'ProcessId=%d').CommandLine", pid)
	output, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", query).Output()
	if err != nil {
		return fmt.Errorf("inspect Tor process command line %d: %w", pid, err)
	}
	line := strings.ToLower(string(output))
	if !strings.Contains(line, strings.ToLower(filepath.Base(binary))) || !strings.Contains(line, strings.ToLower(torrc)) {
		return fmt.Errorf("Tor pid file %s points to a process that does not match this instance; refusing to stop it", pidPath)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("terminate stale Tor process %d: %w", pid, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		list, _ := exec.Command("tasklist.exe", "/FI", filter, "/FO", "CSV", "/NH").Output()
		if !strings.Contains(string(list), strconv.Itoa(pid)) {
			return os.Remove(pidPath)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("stale Tor process %d did not exit after termination", pid)
}
