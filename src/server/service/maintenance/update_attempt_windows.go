// SPDX-License-Identifier: MIT
//go:build windows

package maintenance

import (
	"fmt"
	"os"
)

func writeUpdateAttemptMarker(dataDir, version string, ownerUID uint32) error {
	path := updateAttemptPath(dataDir, version)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create update-attempt marker exclusively: %w", err)
	}
	if _, err := file.WriteString(version + "\n"); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return fmt.Errorf("write update-attempt marker: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return fmt.Errorf("sync update-attempt marker: %w", err)
	}
	return file.Close()
}

func consumeUpdateAttemptSecure(dataDir, version string, expectedUID uint32) (bool, error) {
	return consumeUpdateAttempt(dataDir, version, func(path string) ([]byte, error) {
		return readStagedUpdateOwnedBy(path, expectedUID)
	}, renameUpdateAttempt)
}
