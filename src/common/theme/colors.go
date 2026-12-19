// SPDX-License-Identifier: MIT
// Package theme provides unified theming
// See AI.md PART 7 for specification
package theme

// ThemePalette defines the shared semantic color roles used by web, CLI, and TUI themes.
type ThemePalette struct {
	Background string `json:"background"`
	Foreground string `json:"foreground"`
	Primary    string `json:"primary"`
	Secondary  string `json:"secondary"`
	Accent     string `json:"accent"`
	Success    string `json:"success"`
	Warning    string `json:"warning"`
	Error      string `json:"error"`
	Info       string `json:"info"`
	Surface    string `json:"surface"`
	SurfaceAlt string `json:"surface_alt"`
	Border     string `json:"border"`
	Muted      string `json:"muted"`
}

// ColorPalette is retained for callers that use the original palette name.
type ColorPalette = ThemePalette

var (
	// ThemePaletteDark is the default dark color palette.
	ThemePaletteDark = ThemePalette{
		Background: "#282a36", Foreground: "#f8f8f2",
		Primary: "#e0c7ff", Secondary: "#50fa7b", Accent: "#ffb3d9",
		Success: "#50fa7b", Warning: "#ffb86c", Error: "#ffb3b3", Info: "#8be9fd",
		Surface: "#2b2d3a", SurfaceAlt: "#21222c", Border: "#959bad", Muted: "#b8c0e0",
	}

	// ThemePaletteLight is the light color palette.
	ThemePaletteLight = ThemePalette{
		Background: "#ffffff", Foreground: "#1f2328",
		Primary: "#0969da", Secondary: "#1a7f37", Accent: "#8250df",
		Success: "#1a7f37", Warning: "#7d4e00", Error: "#d1242f", Info: "#0969da",
		Surface: "#ffffff", SurfaceAlt: "#f6f8fa", Border: "#818b98", Muted: "#59636e",
	}
)

// GetThemePalette returns the canonical palette for the requested theme mode.
func GetThemePalette(mode string) ThemePalette {
	switch mode {
	case "light":
		return ThemePaletteLight
	case "system":
		if DetectTerminalDark() {
			return ThemePaletteDark
		}
		return ThemePaletteLight
	default:
		return ThemePaletteDark
	}
}

// GetColorPalette preserves the original API while returning the canonical palette.
func GetColorPalette(mode string) ColorPalette {
	return GetThemePalette(mode)
}

// GetColorPaletteName returns the name of the palette based on mode
func GetColorPaletteName(mode string) string {
	switch mode {
	case "light":
		return "light"
	case "system":
		if DetectTerminalDark() {
			return "dark"
		}
		return "light"
	default:
		return "dark"
	}
}

// TerminalPalette holds ANSI 16-color indices (0-15) for CLI/TUI — never
// the literal hex ColorPalette. lipgloss.Color() and the ESC[38;5;{n}m
// escape both accept these indices directly. This is the REQUIRED baseline
// for CLI/TUI output; the literal hex ColorPalette is an opt-in enhancement
// only for terminals that report true-color support.
// Values match AI.md PART 16 "Themes" TerminalPalette exactly.
type TerminalPalette struct {
	Foreground string
	Muted      string
	Primary    string
	Success    string
	Warning    string
	Error      string
	Info       string
	Border     string
}

var (
	// TerminalPaletteDark is the ANSI-mapped baseline for the dark theme.
	// Values match AI.md PART 16 "Themes" TerminalPaletteDark exactly.
	TerminalPaletteDark = TerminalPalette{
		Foreground: "15", Muted: "7", Primary: "13",
		Success: "10", Warning: "11", Error: "9", Info: "12", Border: "13",
	}

	// TerminalPaletteLight is the ANSI-mapped baseline for the light theme.
	// Values match AI.md PART 16 "Themes" TerminalPaletteLight exactly.
	TerminalPaletteLight = TerminalPalette{
		Foreground: "0", Muted: "8", Primary: "4",
		Success: "2", Warning: "3", Error: "1", Info: "4", Border: "4",
	}
)

// GetTerminalPalette returns the ANSI-mapped baseline palette based on mode.
// Supported modes: "dark", "light", "system"
func GetTerminalPalette(mode string) TerminalPalette {
	switch mode {
	case "light":
		return TerminalPaletteLight
	case "system":
		if DetectTerminalDark() {
			return TerminalPaletteDark
		}
		return TerminalPaletteLight
	default:
		return TerminalPaletteDark
	}
}
