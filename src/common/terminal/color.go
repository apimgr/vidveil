// SPDX-License-Identifier: MIT
// AI.md PART 8: NO_COLOR Support
// All binaries (server, client, agent) MUST respect the NO_COLOR standard.
package terminal

import (
	"os"
	"strings"
	"sync"

	"golang.org/x/term"

	"github.com/apimgr/vidveil/src/common/display"
)

// ColorMode represents the color output mode
type ColorMode int

const (
	// ColorModeAuto auto-detects color support (default)
	ColorModeAuto ColorMode = iota
	// ColorModeAlways forces color output
	ColorModeAlways
	// ColorModeNever disables color output
	ColorModeNever
)

// colorConfig holds the global color configuration
// Per AI.md PART 8: Thread-safe access required
var (
	colorConfig struct {
		mode      ColorMode
		flagMode  ColorMode
		flagSet   bool
		emojiMode ColorMode
		mu        sync.RWMutex
	}
)

// SetColorMode sets the color output mode
// A non-empty NO_COLOR always wins; terminal capability and a CLI flag are
// evaluated before configuration.
func SetColorMode(mode ColorMode) {
	colorConfig.mu.Lock()
	defer colorConfig.mu.Unlock()
	colorConfig.mode = mode
	colorConfig.flagSet = false
}

// SetColorFlag records a command-line override, distinct from configuration.
func SetColorFlag(mode ColorMode) {
	colorConfig.mu.Lock()
	defer colorConfig.mu.Unlock()
	colorConfig.flagMode = mode
	colorConfig.flagSet = true
}

// SetEmojiMode sets the configured emoji output mode.
func SetEmojiMode(mode ColorMode) {
	colorConfig.mu.Lock()
	defer colorConfig.mu.Unlock()
	colorConfig.emojiMode = mode
}

// ParseColorFlag parses the --color flag value
// Per AI.md PART 8: canonical values are auto, on, off (aliases accepted)
func ParseColorFlag(value string) ColorMode {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "always", "1", "y", "t", "yes", "true", "on", "ok", "enable", "enabled", "yep", "yup", "yeah", "aye", "si", "oui", "da", "hai", "affirmative", "accept", "allow", "grant", "sure", "totally":
		return ColorModeAlways
	case "never", "0", "n", "f", "no", "false", "off", "disable", "disabled", "nope", "nah", "nay", "nein", "non", "niet", "iie", "lie", "negative", "reject", "block", "revoke", "deny", "noway":
		return ColorModeNever
	default:
		return ColorModeAuto
	}
}

// ColorEnabled checks if color output should be used
// Per AI.md PART 8, non-TTY output and a non-empty NO_COLOR always disable
// color. Only --color=on overrides TERM=dumb on a terminal.
func ColorEnabled() bool {
	return colorEnabled(term.IsTerminal(int(os.Stdout.Fd())))
}

func colorEnabled(isTerminal bool) bool {
	if !isTerminal || os.Getenv("NO_COLOR") != "" {
		return false
	}
	colorConfig.mu.RLock()
	mode := colorConfig.mode
	flagMode, flagSet := colorConfig.flagMode, colorConfig.flagSet
	colorConfig.mu.RUnlock()
	if flagSet {
		mode = flagMode
	}

	switch mode {
	case ColorModeAlways:
		return os.Getenv("TERM") != "dumb" || (flagSet && flagMode == ColorModeAlways)
	case ColorModeNever:
		return false
	default:
		return colorAutoDetect()
	}
}

// colorAutoDetect performs automatic color detection
// Per AI.md PART 8
func colorAutoDetect() bool {
	return colorAutoDetectFor(term.IsTerminal(int(os.Stdout.Fd())))
}

func colorAutoDetectFor(isTerminal bool) bool {
	// Per AI.md PART 8: NO_COLOR env var (non-empty = disable colors)
	if os.Getenv("NO_COLOR") != "" {
		return false
	}

	// Check if stdout is a terminal
	if !isTerminal {
		return false
	}

	// TERM=dumb disables colors
	if os.Getenv("TERM") == "dumb" {
		return false
	}

	return true
}

// CanUseANSI checks if ANSI escape sequences (cursor movement, clear screen, etc.) should be used.
// Per AI.md PART 7: TERM=dumb and NO_COLOR both disable ANSI output.
// Takes the detected display environment for accurate dumb-terminal detection.
func CanUseANSI(env *display.DisplayEnv) bool {
	if env != nil && env.IsDumbTerminal() {
		return false
	}
	if env != nil {
		return env.IsTerminal
	}
	return term.IsTerminal(int(os.Stdout.Fd()))
}

// StyleEnabled checks if text styling (bold/underline/italic) should be used
// Styling follows the same NO_COLOR, terminal and TERM=dumb restrictions as color.
func StyleEnabled() bool {
	return styleEnabled(term.IsTerminal(int(os.Stdout.Fd())))
}

func styleEnabled(isTerminal bool) bool {
	if !isTerminal || os.Getenv("TERM") == "dumb" || os.Getenv("NO_COLOR") != "" {
		return false
	}

	colorConfig.mu.RLock()
	mode := colorConfig.mode
	if colorConfig.flagSet {
		mode = colorConfig.flagMode
	}
	colorConfig.mu.RUnlock()

	return mode != ColorModeNever
}

// EmojiEnabled checks if emoji output should be used
// A non-empty NO_COLOR or TERM=dumb disables emojis, regardless of configuration.
func EmojiEnabled() bool {
	return emojiEnabled(term.IsTerminal(int(os.Stdout.Fd())))
}

func emojiEnabled(isTerminal bool) bool {
	if !isTerminal || os.Getenv("NO_COLOR") != "" {
		return false
	}
	colorConfig.mu.RLock()
	mode := colorConfig.emojiMode
	colorConfig.mu.RUnlock()

	// TERM=dumb is an unconditional capability limit; neither configuration nor
	// NO_COLOR overrides it.
	if os.Getenv("TERM") == "dumb" {
		return false
	}

	// Config disable (force emojis off)
	if mode == ColorModeNever {
		return false
	}

	return true
}

// ANSI escape codes
// Per AI.md PART 8: Standard ANSI escape sequences
const (
	ANSIReset     = "\033[0m"
	ANSIBold      = "\033[1m"
	ANSIDim       = "\033[2m"
	ANSIItalic    = "\033[3m"
	ANSIUnderline = "\033[4m"

	// Foreground colors (affected by NO_COLOR)
	ANSIBlack   = "\033[30m"
	ANSIRed     = "\033[31m"
	ANSIGreen   = "\033[32m"
	ANSIYellow  = "\033[33m"
	ANSIBlue    = "\033[34m"
	ANSIMagenta = "\033[35m"
	ANSICyan    = "\033[36m"
	ANSIWhite   = "\033[37m"

	// Bright foreground colors (affected by NO_COLOR)
	ANSIBrightBlack   = "\033[90m"
	ANSIBrightRed     = "\033[91m"
	ANSIBrightGreen   = "\033[92m"
	ANSIBrightYellow  = "\033[93m"
	ANSIBrightBlue    = "\033[94m"
	ANSIBrightMagenta = "\033[95m"
	ANSIBrightCyan    = "\033[96m"
	ANSIBrightWhite   = "\033[97m"

	// Background colors (affected by NO_COLOR)
	ANSIBgBlack   = "\033[40m"
	ANSIBgRed     = "\033[41m"
	ANSIBgGreen   = "\033[42m"
	ANSIBgYellow  = "\033[43m"
	ANSIBgBlue    = "\033[44m"
	ANSIBgMagenta = "\033[45m"
	ANSIBgCyan    = "\033[46m"
	ANSIBgWhite   = "\033[47m"
)

// Color applies color code if colors are enabled
// Per AI.md PART 8: Returns plain string if colors disabled (NO_COLOR set)
func Color(text, colorCode string) string {
	if !ColorEnabled() {
		return text
	}
	return colorCode + text + ANSIReset
}

// Style applies styling code if styling is enabled
// Per AI.md PART 8: NO_COLOR disables all ANSI styling.
func Style(text, styleCode string) string {
	if !StyleEnabled() {
		return text
	}
	return styleCode + text + ANSIReset
}

// Bold returns bold text
// Per AI.md PART 8: NO_COLOR and TERM=dumb both disable bold output.
func Bold(text string) string {
	return Style(text, ANSIBold)
}

// Dim returns dim text
// Per AI.md PART 8: NOT affected by NO_COLOR (only by TERM=dumb)
func Dim(text string) string {
	return Style(text, ANSIDim)
}

// Italic returns italic text
// Per AI.md PART 8: NOT affected by NO_COLOR (only by TERM=dumb)
func Italic(text string) string {
	return Style(text, ANSIItalic)
}

// Underline returns underlined text
// Per AI.md PART 8: NOT affected by NO_COLOR (only by TERM=dumb)
func Underline(text string) string {
	return Style(text, ANSIUnderline)
}

// Red returns red text if colors enabled
// Per AI.md PART 8: Affected by NO_COLOR
func Red(text string) string {
	return Color(text, ANSIRed)
}

// Green returns green text if colors enabled
// Per AI.md PART 8: Affected by NO_COLOR
func Green(text string) string {
	return Color(text, ANSIGreen)
}

// Yellow returns yellow text if colors enabled
// Per AI.md PART 8: Affected by NO_COLOR
func Yellow(text string) string {
	return Color(text, ANSIYellow)
}

// Blue returns blue text if colors enabled
// Per AI.md PART 8: Affected by NO_COLOR
func Blue(text string) string {
	return Color(text, ANSIBlue)
}

// Cyan returns cyan text if colors enabled
// Per AI.md PART 8: Affected by NO_COLOR
func Cyan(text string) string {
	return Color(text, ANSICyan)
}

// Emoji returns the emoji if enabled, otherwise returns the fallback text
// Per AI.md PART 8: Emojis disabled when NO_COLOR is set
func Emoji(emoji, fallback string) string {
	if EmojiEnabled() {
		return emoji
	}
	return fallback
}

// StatusIcon returns appropriate status icon based on emoji support
// Per AI.md PART 8
func StatusIcon(success bool) string {
	if success {
		return Emoji("✅", "[OK]")
	}
	return Emoji("❌", "[FAIL]")
}

// WarningIcon returns warning icon based on emoji support
func WarningIcon() string {
	return Emoji("⚠️", "[WARN]")
}

// InfoIcon returns info icon based on emoji support
func InfoIcon() string {
	return Emoji("ℹ️", "[INFO]")
}

// RocketIcon returns rocket icon based on emoji support
func RocketIcon() string {
	return Emoji("🚀", ">>")
}

// GlobeIcon returns globe icon based on emoji support
func GlobeIcon() string {
	return Emoji("🌐", "*")
}

// KeyIcon returns key icon based on emoji support
func KeyIcon() string {
	return Emoji("🔑", "[KEY]")
}

// LockIcon returns lock icon based on emoji support
func LockIcon() string {
	return Emoji("🔒", "[LOCK]")
}

// WrenchIcon returns wrench icon based on emoji support
func WrenchIcon() string {
	return Emoji("🔧", "[DEV]")
}

// BugIcon returns bug icon based on emoji support
func BugIcon() string {
	return Emoji("🐛", "[DEBUG]")
}

// StopIcon returns stop icon based on emoji support
func StopIcon() string {
	return Emoji("🛑", "[STOP]")
}

// UserIcon returns user icon based on emoji support
func UserIcon() string {
	return Emoji("👤", "[USER]")
}

// StopButtonIcon returns the stopped-state icon based on emoji support
func StopButtonIcon() string {
	return Emoji("⏹️", "[STOPPED]")
}

// QuestionIcon returns the unknown-state icon based on emoji support
func QuestionIcon() string {
	return Emoji("❓", "[?]")
}

// PackageIcon returns the package/update icon based on emoji support
func PackageIcon() string {
	return Emoji("📦", "[UPDATE]")
}
