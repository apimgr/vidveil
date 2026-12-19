//go:build linux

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
	"syscall"
	"time"
)

func configureTorProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}

func reapStaleTor(binary, torrc, pidPath string) error {
	data, err := os.ReadFile(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("tor pid file is missing: %s", pidPath)
	}
	if err != nil {
		return fmt.Errorf("read Tor pid file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return fmt.Errorf("tor pid file %s is invalid", pidPath)
	}
	procPath := filepath.Join("/proc", strconv.Itoa(pid))
	command, err := os.ReadFile(filepath.Join(procPath, "cmdline"))
	if errors.Is(err, os.ErrNotExist) {
		return os.Remove(pidPath)
	}
	if err != nil {
		return fmt.Errorf("inspect Tor process %d: %w", pid, err)
	}
	args := strings.Split(strings.TrimRight(string(command), "\x00"), "\x00")
	if err := validateStaleTorIdentity(pid, procPath, pidPath, binary, torrc, args); err != nil {
		return err
	}
	return terminateStaleTorProcess(pid, procPath, pidPath)
}

func validateStaleTorIdentity(pid int, procPath, pidPath, binary, torrc string, args []string) error {
	actualBinary, err := os.Readlink(filepath.Join(procPath, "exe"))
	if err != nil {
		return fmt.Errorf("resolve Tor process executable %d: %w", pid, err)
	}
	expectedBinary, err := filepath.EvalSymlinks(binary)
	if err != nil || actualBinary != expectedBinary || !torrcArgumentMatches(args, torrc) {
		return fmt.Errorf("tor pid file %s points to a process that does not match this instance; refusing to stop it", pidPath)
	}
	return nil
}

func terminateStaleTorProcess(pid int, procPath, pidPath string) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("terminate stale Tor process %d: %w", pid, err)
	}
	if waitForTorProcessExit(procPath, 10*time.Second, 100*time.Millisecond) {
		return os.Remove(pidPath)
	}
	if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill stale Tor process %d: %w", pid, err)
	}
	if waitForTorProcessExit(procPath, 2*time.Second, 50*time.Millisecond) {
		return os.Remove(pidPath)
	}
	return fmt.Errorf("stale Tor process %d remained after forced termination", pid)
}

func waitForTorProcessExit(procPath string, timeout, interval time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(procPath); errors.Is(err, os.ErrNotExist) {
			return true
		}
		state, _ := os.ReadFile(filepath.Join(procPath, "stat"))
		fields := strings.Fields(string(state))
		if len(fields) > 2 && fields[2] == "Z" {
			return true
		}
		time.Sleep(interval)
	}
	return false
}

func torrcArgumentMatches(args []string, torrc string) bool {
	for index, arg := range args {
		if (arg == "-f" || arg == "--torrc-file") && index+1 < len(args) && args[index+1] == torrc {
			return true
		}
		if strings.HasPrefix(arg, "-f") && arg != "-f" && strings.TrimPrefix(arg, "-f") == torrc {
			return true
		}
		if strings.HasPrefix(arg, "--torrc-file=") && strings.TrimPrefix(arg, "--torrc-file=") == torrc {
			return true
		}
	}
	return false
}
