// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - TUI TUIStyles from Palette
package tui

import (
	"github.com/apimgr/vidveil/src/common/theme"
	"github.com/charmbracelet/lipgloss"
)

// TUIStyles holds the TUI styles derived from the theme palette
type TUIStyles struct {
	Base     lipgloss.Style
	Title    lipgloss.Style
	Selected lipgloss.Style
	Error    lipgloss.Style
	Success  lipgloss.Style
	Warning  lipgloss.Style
	Muted    lipgloss.Style
	Border   lipgloss.Style
}

// StylesFromTerminalPalette creates TUI styles from the ANSI-mapped
// TerminalPalette — see AI.md PART 16 "CLI/TUI Color Mapping".
func StylesFromTerminalPalette(p theme.TerminalPalette) TUIStyles {
	return TUIStyles{
		Base: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.Foreground)),
		Title: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.Primary)).Bold(true),
		Selected: lipgloss.NewStyle().Reverse(true),
		Error:    lipgloss.NewStyle().Foreground(lipgloss.Color(p.Error)),
		Success:  lipgloss.NewStyle().Foreground(lipgloss.Color(p.Success)),
		Warning:  lipgloss.NewStyle().Foreground(lipgloss.Color(p.Warning)),
		Muted:    lipgloss.NewStyle().Foreground(lipgloss.Color(p.Muted)),
		Border:   lipgloss.NewStyle().BorderForeground(lipgloss.Color(p.Border)),
	}
}

// DefaultTUIStyles returns the default dark theme styles using the ANSI palette.
func DefaultTUIStyles() TUIStyles {
	return StylesFromTerminalPalette(theme.TerminalPaletteDark)
}

// LightTUIStyles returns light theme styles using the ANSI palette.
func LightTUIStyles() TUIStyles {
	return StylesFromTerminalPalette(theme.TerminalPaletteLight)
}
