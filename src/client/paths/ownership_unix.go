// SPDX-License-Identifier: MIT
//go:build !windows

package paths

import (
	"fmt"
	"os"
	"syscall"

	"github.com/apimgr/vidveil/src/common/i18n"
)

// EnsurePathOwnership verifies that a path is owned by the current user.
func EnsurePathOwnership(path string, locale ...string) error {
	language := i18n.DefaultLocale
	if len(locale) > 0 && locale[0] != "" {
		language = locale[0]
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("%s: %w", i18n.TranslateFormat(language, "cli.path.stat_failed", "path", path), err)
	}

	statData, ok := fileInfo.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s", i18n.TranslateFormat(language, "cli.path.ownership_unavailable", "path", path))
	}

	currentUID := uint32(os.Getuid())
	currentGID := uint32(os.Getgid())
	if statData.Uid != currentUID || statData.Gid != currentGID {
		return fmt.Errorf("%s", i18n.TranslateFormat(language, "cli.path.ownership_mismatch", "path", path, "uid", statData.Uid, "gid", statData.Gid, "want_uid", currentUID, "want_gid", currentGID))
	}

	return nil
}
