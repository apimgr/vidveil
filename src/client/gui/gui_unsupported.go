// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI mode — BSD fallback. gogpu/gogpu's windowing layer does
// not implement a BSD backend, so -tags gui on freebsd/netbsd/openbsd falls
// back to this stub (TUI/CLI remain available) instead of gui.go.

//go:build gui && (freebsd || netbsd || openbsd)

package gui

import (
	"errors"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
)

// GUIConfig holds the configuration passed to the GUI launcher.
// Defined here (not in gui.go) so this build variant shares the same type.
type GUIConfig struct {
	ServerURL        string
	Token            string
	APIVersion       string
	Timeout          int
	Retry            int
	RetryDelay       time.Duration
	Version          string
	BinaryName       string
	Language         string
	FirstRun         bool
	CacheDirectory   string
	CacheEnabled     bool
	CacheTTL         time.Duration
	CacheMaxBytes    int64
	SaveLogin        func(serverURL, token string) error
	SaveServer       func(serverURL, token string) error
	SaveSetup        func(serverURL, token string, save, setAsDefault bool) error
	SaveOwnerToken   func(token string) error
	AutostartEnabled func() bool
	SetAutostart     func(bool) error
	CheckUpdate      func() (string, error)
	ApplyUpdate      func() error
}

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
