// SPDX-License-Identifier: MIT
// AI.md PART 23: Cross-platform privilege escalation policy.
package system

func orderedElevationCommands(goos string, available map[string]bool) []string {
	var order []string
	switch goos {
	case "linux":
		order = []string{"sudo", "doas", "pkexec"}
	case "darwin":
		order = []string{"sudo", "osascript"}
	case "freebsd", "openbsd", "netbsd":
		order = []string{"doas", "sudo"}
	}
	commands := make([]string, 0, len(order))
	for _, method := range order {
		if available[method] {
			commands = append(commands, method)
		}
	}
	return commands
}

func shouldUseConsoleRunAsFallback(desktopAvailable, consoleAvailable bool) bool {
	return !desktopAvailable && consoleAvailable
}
