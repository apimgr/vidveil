// SPDX-License-Identifier: MIT
// AI.md PART 13: Health & Versioning
package version

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

var (
	// Version is the application version
	// Set by the build; defaults to "dev" for local development.
	Version = "dev"

	// CommitID is the git commit hash
	CommitID = "unknown"

	// BuildTime is the build timestamp
	BuildTime = "unknown"

	// OfficialSite is the official server URL per AI.md PART 7
	// Empty = users must use --server flag for CLI client
	OfficialSite = ""

	// GoVersion is the Go version used to build
	GoVersion = runtime.Version()

	// OS/Arch platform
	GOOS   = runtime.GOOS
	GOARCH = runtime.GOARCH
)

// GetVersion returns the current version string
// Per AI.md PART 1: "Get()" alone is ambiguous - get what?
func GetVersion() string {
	return Version
}

// GetFullVersion returns the full version string for display
// Per AI.md PART 13: --version Output (no v prefix); binary name from os.Args[0]
func GetFullVersion() string {
	binaryName := filepath.Base(os.Args[0])
	result := fmt.Sprintf("%s %s (%s)\nBuilt: %s\nGo: %s\nOS/Arch: %s/%s",
		binaryName, Version, GetShortCommitID(), BuildTime, GoVersion, GOOS, GOARCH)
	return result
}

// GetShortVersion returns version string (no v prefix per AI.md version rules)
func GetShortVersion() string {
	return Version
}

// GetShortCommitID returns the build commit identity in the seven-character
// form used by the command-line version output.
func GetShortCommitID() string {
	if len(CommitID) > 7 {
		return CommitID[:7]
	}
	return CommitID
}

// AssetStamp returns the asset version-busting stamp per AI.md PART 9:
// "{project_version}-{short_commit}". Appended to static asset URLs as
// ?v={stamp} by the asset() template helper; static responses are only
// served immutable when the request stamp matches this value.
func AssetStamp() string {
	commit := CommitID
	if len(commit) > 7 {
		commit = commit[:7]
	}
	return Version + "-" + commit
}

// GetVersionInfo returns version info as a map for JSON responses
func GetVersionInfo() map[string]string {
	return map[string]string{
		"version":    Version,
		"commit":     CommitID,
		"build_time": BuildTime,
		"go_version": GoVersion,
		"os":         GOOS,
		"arch":       GOARCH,
	}
}
