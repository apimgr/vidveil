// SPDX-License-Identifier: MIT
// AI.md PART 32: shared native GUI configuration.

package gui

import "time"

// GUIConfig holds the configuration passed to the platform GUI launcher.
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
	SaveOwnerToken   func(token string) error
	SaveSetup        func(serverURL, token string, save, setAsDefault bool) error
	AutostartEnabled func() bool
	SetAutostart     func(bool) error
	CheckUpdate      func() (string, error)
	ApplyUpdate      func() error
}
