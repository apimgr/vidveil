// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI stub — compiled when -tags gui is NOT provided.
// Standard CGO_ENABLED=0 builds always use this file; native GUI requires -tags gui.

//go:build !gui

package gui

import (
	"errors"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
)

// GUIConfig holds the configuration passed to the GUI launcher.
// Defined here (not in gui.go) so both stub and real builds share the same type.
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
