// SPDX-License-Identifier: MIT
// AI.md PART 32: CLI Client - TUI Responsive Layout
package tui

import "github.com/apimgr/vidveil/src/common/terminal"

// LayoutConfig provides TUI-specific layout settings based on SizeMode.
type LayoutConfig struct {
	ShowBorders    bool
	ShowHeader     bool
	ShowFooter     bool
	ShowSidebar    bool
	SidebarWidth   int
	MaxColumns     int
	TruncateAt     int
	UseAbbrev      bool
	VerticalScroll bool
	MultiPane      bool
	TileLayout     bool
}

var layoutConfigsByMode = map[terminal.SizeMode]LayoutConfig{
	terminal.SizeModeMicro: {
		MaxColumns:     2,
		TruncateAt:     30,
		UseAbbrev:      true,
		VerticalScroll: true,
	},
	terminal.SizeModeMinimal: {
		ShowHeader:     true,
		ShowFooter:     true,
		MaxColumns:     3,
		TruncateAt:     40,
		UseAbbrev:      true,
		VerticalScroll: true,
	},
	terminal.SizeModeCompact: {
		ShowBorders:    true,
		ShowHeader:     true,
		ShowFooter:     true,
		MaxColumns:     4,
		TruncateAt:     60,
		VerticalScroll: true,
	},
	terminal.SizeModeStandard: {
		ShowBorders:    true,
		ShowHeader:     true,
		ShowFooter:     true,
		MaxColumns:     6,
		TruncateAt:     80,
		VerticalScroll: true,
	},
	terminal.SizeModeWide: {
		ShowBorders:    true,
		ShowHeader:     true,
		ShowFooter:     true,
		ShowSidebar:    true,
		SidebarWidth:   30,
		MaxColumns:     8,
		TruncateAt:     120,
		VerticalScroll: true,
	},
	terminal.SizeModeUltrawide: {
		ShowBorders:  true,
		ShowHeader:   true,
		ShowFooter:   true,
		ShowSidebar:  true,
		SidebarWidth: 40,
		MaxColumns:   12,
		TruncateAt:   200,
		MultiPane:    true,
	},
	terminal.SizeModeMassive: {
		ShowBorders:  true,
		ShowHeader:   true,
		ShowFooter:   true,
		ShowSidebar:  true,
		SidebarWidth: 50,
		MaxColumns:   20,
		MultiPane:    true,
		TileLayout:   true,
	},
}

// GetLayoutConfig returns the TUI layout settings for a terminal size mode.
func GetLayoutConfig(mode terminal.SizeMode) LayoutConfig {
	if config, ok := layoutConfigsByMode[mode]; ok {
		return config
	}
	return layoutConfigsByMode[terminal.SizeModeStandard]
}

// Spacing values scale with terminal size so compact layouts stay readable.
const (
	SpaceXS = 1
	SpaceS  = 2
	SpaceM  = 4
	SpaceL  = 6
	SpaceXL = 8
)

// GetSpacingForMode returns the spacing for a terminal size mode.
func GetSpacingForMode(mode terminal.SizeMode) int {
	switch mode {
	case terminal.SizeModeMicro, terminal.SizeModeMinimal:
		return SpaceXS
	case terminal.SizeModeCompact:
		return SpaceS
	case terminal.SizeModeStandard:
		return SpaceM
	case terminal.SizeModeWide:
		return SpaceL
	default:
		return SpaceXL
	}
}
