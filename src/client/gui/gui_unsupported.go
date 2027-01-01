// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI mode — BSD fallback.

//go:build freebsd || netbsd || openbsd

package gui

import (
	"errors"

	"github.com/apimgr/vidveil/src/common/i18n"
)

// IsGUIAvailable always returns false on BSD — no GUI backend is implemented.
func IsGUIAvailable() bool {
	return false
}

// Launch always returns errGUIUnsupportedBSD on BSD.
func Launch(config *GUIConfig) error {
	language := ""
	if config != nil {
		language = config.Language
	}
	return errors.New(i18n.Translate(language, "gui.unsupported_platform"))
}
