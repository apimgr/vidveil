// SPDX-License-Identifier: MIT
//go:build !windows

// AI.md PART 23: Non-Windows stub for UAC functions
package system

import (
	"fmt"
	"os"
	"os/exec"
)

// ElevationResult represents the result of an elevation attempt
type ElevationResult int

const (
	ElevationAlreadyAdmin ElevationResult = iota
	ElevationSuccess
	ElevationCanceled
	ElevationFailed
)

// IsRunningElevated checks if the current process has root privileges
func IsRunningElevated() bool {
	return os.Getuid() == 0
}

// RequestElevation attempts to restart with elevated privileges using sudo/doas/pkexec
// per AI.md PART 23 escalation order
func RequestElevation(args ...string) ElevationResult {
	if IsRunningElevated() {
		return ElevationAlreadyAdmin
	}

	// This would restart with sudo - but typically we just check and fail
	return ElevationFailed
}

// RunAsAdmin runs a command with elevated privileges
func RunAsAdmin(command string, args ...string) error {
	if IsRunningElevated() {
		cmd := exec.Command(command, args...)
		return cmd.Run()
	}

	// Try escalation methods in priority order per AI.md PART 23
	escalator := DetectEscalation()
	if escalator == "" {
		return fmt.Errorf("no escalation method available (need sudo, doas, or pkexec)")
	}

	fullArgs := append([]string{command}, args...)
	if escalator == "osascript" {
		return runWithOSAScript(fullArgs)
	}
	cmd := exec.Command(escalator, fullArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// RequireAdmin checks if root privileges are required and returns error if not available
// Returns false (no exit needed) and nil error if already root
// Returns false and error if not root and no escalation available
func RequireAdmin(operation string) (bool, error) {
	if IsRunningElevated() {
		return false, nil
	}

	return false, fmt.Errorf("operation '%s' requires root privileges. Try running with sudo", operation)
}

// GetWindowsServiceAccount returns empty string on non-Windows
func GetWindowsServiceAccount(serviceName string) string {
	return ""
}

// isRunningAsService checks if running as a system service
func isRunningAsService() bool {
	// Check if started by systemd or similar
	return os.Getppid() == 1
}
