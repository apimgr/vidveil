// SPDX-License-Identifier: MIT
//go:build !windows

// Package display provides display/terminal detection
// See AI.md PART 7 for specification
package display

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func platformSupportsUnicode() bool {
	for _, variable := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		locale := strings.ToUpper(strings.TrimSpace(os.Getenv(variable)))
		if locale == "" {
			continue
		}
		return strings.Contains(locale, "UTF-8") || strings.Contains(locale, "UTF8")
	}
	return false
}

// detectPlatformDisplay detects the display environment for Unix-like systems
func (e *DisplayEnv) detectPlatformDisplay() {
	switch runtime.GOOS {
	case "linux", "freebsd", "openbsd", "netbsd":
		e.detectUnixDisplay()
	case "darwin":
		e.detectMacOSDisplay()
	default:
		e.DisplayType = "none"
		e.HasDisplay = false
	}
}

// detectUnixDisplay detects display on Linux/BSD
func (e *DisplayEnv) detectUnixDisplay() {
	// Check Wayland first (preferred on modern Linux)
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		e.DisplayType = "wayland"
		e.HasDisplay = true
		return
	}

	// Check X11
	if os.Getenv("DISPLAY") != "" {
		e.DisplayType = "x11"
		e.HasDisplay = true
		return
	}

	e.DisplayType = "none"
	e.HasDisplay = false
}

// detectMacOSDisplay detects display on macOS
func (e *DisplayEnv) detectMacOSDisplay() {
	// SSH session to macOS - no local display access
	if e.IsSSH {
		e.DisplayType = "none"
		e.HasDisplay = false
		return
	}

	if os.Getenv("__CFBundleIdentifier") != "" {
		e.DisplayType = "macos"
		e.HasDisplay = true
		return
	}

	command := exec.Command("launchctl", "managername")
	output, err := command.Output()
	if macOSDisplayAvailable(output, err) {
		e.DisplayType = "macos"
		e.HasDisplay = true
		return
	}
	e.DisplayType = "none"
	e.HasDisplay = false
}

func macOSDisplayAvailable(output []byte, err error) bool {
	return err == nil && strings.Contains(string(output), "Aqua")
}
