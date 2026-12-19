// SPDX-License-Identifier: MIT
// Package theme provides unified theming
// See AI.md PART 7 for specification
package theme

import (
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// DetectSystemDark detects if the system is using a dark theme
func DetectSystemDark() bool {
	switch runtime.GOOS {
	case "linux", "freebsd", "openbsd", "netbsd":
		return detectLinuxDark()
	case "darwin":
		return detectMacOSDark()
	case "windows":
		return detectWindowsDark()
	default:
		// Default to dark
		return true
	}
}

// detectLinuxDark checks for dark theme on Linux
func detectLinuxDark() bool {
	cmd := exec.Command("gsettings", "get", "org.gnome.desktop.interface", "color-scheme")
	output, err := cmd.Output()
	return linuxThemeIsDark(output, err)
}

func linuxThemeIsDark(output []byte, err error) bool {
	if err != nil {
		return true
	}
	return strings.Contains(strings.ToLower(string(output)), "dark")
}

// DetectTerminalDark reads the terminal background index from COLORFGBG.
func DetectTerminalDark() bool {
	fields := strings.Split(os.Getenv("COLORFGBG"), ";")
	background, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil || background < 0 || background > 15 {
		return true
	}
	return background <= 6
}

// ResolveTerminalTheme resolves the configured TUI theme to a concrete palette.
func ResolveTerminalTheme(mode string) string {
	switch mode {
	case "dark", "light":
		return mode
	case "system":
		if DetectTerminalDark() {
			return "dark"
		}
		return "light"
	default:
		return "dark"
	}
}

// detectMacOSDark checks for dark mode on macOS
func detectMacOSDark() bool {
	cmd := exec.Command("defaults", "read", "-g", "AppleInterfaceStyle")
	output, err := cmd.Output()
	if err != nil {
		// If command fails, light mode is likely active
		return false
	}
	return strings.TrimSpace(string(output)) == "Dark"
}

// detectWindowsDark checks for dark mode on Windows
func detectWindowsDark() bool {
	// Windows uses registry to store theme preference
	// HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize
	// AppsUseLightTheme = 0 means dark mode

	cmd := exec.Command("reg", "query",
		"HKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Themes\\Personalize",
		"/v", "AppsUseLightTheme")
	output, err := cmd.Output()
	if err != nil {
		// Default to dark
		return true
	}

	// Parse output - looking for "0x0" which means dark mode
	return strings.Contains(string(output), "0x0")
}
