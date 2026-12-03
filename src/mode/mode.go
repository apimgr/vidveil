// SPDX-License-Identifier: MIT
// Package mode handles application mode (production/development) and debug settings
// per AI.md PART 5 - NON-NEGOTIABLE
package mode

import (
	"os"
	"runtime"
	"strings"

	"github.com/apimgr/vidveil/src/config"
)

var (
	currentMode  = AppModeProduction
	debugEnabled = false
)

// AppMode represents the application mode per AI.md PART 1
// Per AI.md PART 1: "Mode" alone is ambiguous - could be display mode, app mode, etc.
type AppMode int

const (
	// AppModeProduction mode (default) - secure defaults, minimal logging
	AppModeProduction AppMode = iota
	// AppModeDevelopment mode - relaxed security, verbose logging
	AppModeDevelopment
	// AppModeDebug mode - explicit diagnostics mode with development behavior.
	AppModeDebug
)

// String returns the mode as a string
func (m AppMode) String() string {
	switch m {
	case AppModeDevelopment:
		return "development"
	case AppModeDebug:
		return "debug"
	default:
		return "production"
	}
}

// SetAppMode sets the application mode from a string
// Accepts PART 6 mode shortcuts and preserves debug as a distinct mode.
// An explicit --debug flag or DEBUG env var still takes priority over its default.
func SetAppMode(m string) {
	switch strings.ToLower(m) {
	case "dev", "devel", "development":
		currentMode = AppModeDevelopment
	case "debug":
		currentMode = AppModeDebug
		SetDebug(true)
	default:
		currentMode = AppModeProduction
	}
	updateProfilingSettings()
}

// SetDebug enables or disables debug mode
// AppModeDebug mode enables pprof endpoints, verbose logging, etc.
func SetDebug(enabled bool) {
	debugEnabled = enabled
	updateProfilingSettings()
}

// updateProfilingSettings enables/disables profiling based on debug flag
func updateProfilingSettings() {
	if debugEnabled {
		// Enable profiling when debug is on
		runtime.SetBlockProfileRate(1)
		runtime.SetMutexProfileFraction(1)
	} else {
		// Disable profiling when debug is off
		runtime.SetBlockProfileRate(0)
		runtime.SetMutexProfileFraction(0)
	}
}

// CurrentAppMode returns the current application mode
// Per AI.md PART 1: Function names must reveal intent
func CurrentAppMode() AppMode {
	return currentMode
}

// IsAppModeDevelopment returns true if in development mode
// Per AI.md PART 1: Boolean functions must be specific about what they check
func IsAppModeDevelopment() bool {
	return currentMode == AppModeDevelopment
}

// IsAppModeDebug returns true only when the distinct debug mode is selected.
func IsAppModeDebug() bool {
	return currentMode == AppModeDebug
}

// IsAppModeProduction returns true if in production mode
// Per AI.md PART 1: Boolean functions must be specific about what they check
func IsAppModeProduction() bool {
	return currentMode == AppModeProduction
}

// IsDebugEnabled returns true if debug mode is enabled (--debug or DEBUG=true)
// AppModeDebug mode is separate from development mode
// Per AI.md PART 1: "IsDebug" is ambiguous - debug what?
func IsDebugEnabled() bool {
	return debugEnabled
}

// AppModeString returns mode string with debug suffix if enabled
// Example: "production", "production [debugging]", "development [debugging]"
// Per AI.md PART 1: Function names must reveal intent
func AppModeString() string {
	s := currentMode.String()
	if debugEnabled {
		s += " [debugging]"
	}
	return s
}

// SetAppModeFromEnv sets mode and debug from environment variables
// MODE env var sets mode, DEBUG env var sets debug
func SetAppModeFromEnv() {
	if m := os.Getenv("MODE"); m != "" {
		SetAppMode(m)
	}
	// A non-empty DEBUG value overrides the MODE=debug default; empty counts as unset.
	if v, set := os.LookupEnv("DEBUG"); set && v != "" {
		SetDebug(config.ParseBoolOrDefault("DEBUG", v, debugEnabled))
	}
}

// InitializeAppMode initializes mode from CLI flags and environment
// CLI flags take priority over environment variables
func InitializeAppMode(modeFlag string, debugFlag bool) {
	InitializeAppModeWithDebugOverride(modeFlag, debugFlag, debugFlag)
}

// InitializeAppModeWithDebugOverride resolves the application mode and debug
// state independently, preserving the PART 6 priority even for --debug=false.
func InitializeAppModeWithDebugOverride(modeFlag string, debugFlag, debugFlagSet bool) {
	selectedMode := os.Getenv("MODE")
	if modeFlag != "" {
		selectedMode = modeFlag
	}

	modeIsDebug := strings.EqualFold(strings.TrimSpace(selectedMode), "debug")
	switch strings.ToLower(strings.TrimSpace(selectedMode)) {
	case "dev", "devel", "development":
		currentMode = AppModeDevelopment
	case "debug":
		currentMode = AppModeDebug
	default:
		currentMode = AppModeProduction
	}

	if debugFlagSet {
		debugEnabled = debugFlag
	} else if debugValue, set := os.LookupEnv("DEBUG"); set && debugValue != "" {
		debugEnabled = config.ParseBoolOrDefault("DEBUG", debugValue, modeIsDebug)
	} else {
		debugEnabled = modeIsDebug
	}
	updateProfilingSettings()
}

// ConsoleIcon returns an emoji icon for the current mode
// Used for console output per AI.md
func ConsoleIcon() string {
	if currentMode == AppModeDebug {
		return "🐛"
	}
	if IsAppModeProduction() {
		return "🔒"
	}
	return "🔧"
}

// ConsoleModeMessage returns a formatted mode message for console output
// Example: "🔒 Running in mode: production [debugging]"
func ConsoleModeMessage() string {
	return ConsoleIcon() + " Running in mode: " + AppModeString()
}

// ShouldLogVerbose returns true if verbose logging should be enabled
// Verbose in development mode OR when debug is enabled
func ShouldLogVerbose() bool {
	return IsAppModeDevelopment() || IsAppModeDebug() || IsDebugEnabled()
}

// ShouldCacheTemplates returns true if templates should be cached
// Cached in production mode, not cached in development (hot reload)
func ShouldCacheTemplates() bool {
	return IsAppModeProduction() && !IsDebugEnabled()
}

// ShouldCacheStatic returns true if static files should be cached
// Cached in production mode, not cached in development (hot reload)
func ShouldCacheStatic() bool {
	return IsAppModeProduction() && !IsDebugEnabled()
}

// ShouldShowStackTraces returns true if stack traces should be shown in errors
// Shown in development mode or when debug is enabled
func ShouldShowStackTraces() bool {
	return IsAppModeDevelopment() || IsAppModeDebug() || IsDebugEnabled()
}

// ShouldEnableDebugEndpoints returns true if debug endpoints should be registered
// Only enabled when debug flag is set, regardless of mode
func ShouldEnableDebugEndpoints() bool {
	return IsDebugEnabled()
}
