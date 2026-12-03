// SPDX-License-Identifier: MIT
// AI.md PART 21: Restore requires the server to be stopped.
package app

import (
	"fmt"

	signalpkg "github.com/apimgr/vidveil/src/server/signal"
)

func restorePreflight(pidFile, binaryName string) error {
	running, pid, err := signalpkg.CheckPIDFile(pidFile, binaryName)
	if err != nil {
		return fmt.Errorf("check whether the server is stopped: %w", err)
	}
	if running {
		return fmt.Errorf("server process %d is running; stop it before restoring", pid)
	}
	return nil
}

func restoreCompletionMessage(command string, detected bool) string {
	if detected && command != "" {
		return "Restore complete. Start the server with: " + command
	}
	return "Restore complete. No supported service manager was detected; start the server manually."
}
