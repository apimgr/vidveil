// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI stub — compiled when -tags gui is NOT provided.
// Standard CGO_ENABLED=0 builds always use this file; native GUI requires -tags gui.

//go:build !gui

package gui

import "errors"

// errGUIUnsupported is returned when the binary was not compiled with -tags gui.
var errGUIUnsupported = errors.New("GUI not available: binary was not built with -tags gui")

// GUIConfig holds the configuration passed to the GUI launcher.
// Defined here (not in gui.go) so both stub and real builds share the same type.
type GUIConfig struct {
	ServerURL        string
	Token            string
	APIVersion       string
	Timeout          int
	Version          string
	BinaryName       string
	Language         string
	FirstRun         bool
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
func Launch(_ *GUIConfig) error {
	return errGUIUnsupported
}
