// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI fallback on targets without a native backend.

//go:build !linux && !windows && !darwin && !freebsd && !netbsd && !openbsd

package gui

import (
	"errors"

	"github.com/apimgr/vidveil/src/common/i18n"
)

// IsGUIAvailable returns false in standard (non-GUI) builds.
func IsGUIAvailable() bool {
	return false
}

// Launch always returns errGUIUnsupported in standard builds.
func Launch(config *GUIConfig) error {
	language := ""
	if config != nil {
		language = config.Language
	}
	return errors.New(i18n.Translate(language, "gui.unsupported_build"))
}
