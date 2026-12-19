// SPDX-License-Identifier: MIT
// AI.md PART 28: Test coverage for tui package pure functions.
package tui

import (
	"testing"

	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/common/theme"
	"github.com/charmbracelet/lipgloss"
)

func TestGetLayoutConfigUsesTerminalSizeModes(t *testing.T) {
	cases := []struct {
		mode       terminal.SizeMode
		maxColumns int
		truncateAt int
		sidebar    bool
		multiPane  bool
		tileLayout bool
	}{
		{terminal.SizeModeMicro, 2, 30, false, false, false},
		{terminal.SizeModeMinimal, 3, 40, false, false, false},
		{terminal.SizeModeCompact, 4, 60, false, false, false},
		{terminal.SizeModeStandard, 6, 80, false, false, false},
		{terminal.SizeModeWide, 8, 120, true, false, false},
		{terminal.SizeModeUltrawide, 12, 200, true, true, false},
		{terminal.SizeModeMassive, 20, 0, true, true, true},
	}
	for _, testCase := range cases {
		config := GetLayoutConfig(testCase.mode)
		if config.MaxColumns != testCase.maxColumns || config.TruncateAt != testCase.truncateAt {
			t.Errorf("GetLayoutConfig(%s) = columns %d, truncate %d; want %d, %d", testCase.mode, config.MaxColumns, config.TruncateAt, testCase.maxColumns, testCase.truncateAt)
		}
		if config.ShowSidebar != testCase.sidebar || config.MultiPane != testCase.multiPane || config.TileLayout != testCase.tileLayout {
			t.Errorf("GetLayoutConfig(%s) = sidebar %t, multi-pane %t, tile %t; want %t, %t, %t", testCase.mode, config.ShowSidebar, config.MultiPane, config.TileLayout, testCase.sidebar, testCase.multiPane, testCase.tileLayout)
		}
	}
}

func TestGetLayoutConfigUnknownModeUsesStandard(t *testing.T) {
	if got, want := GetLayoutConfig(terminal.SizeMode(-1)), GetLayoutConfig(terminal.SizeModeStandard); got != want {
		t.Fatalf("GetLayoutConfig(unknown) = %#v, want standard %#v", got, want)
	}
}

func TestGetSpacingForMode(t *testing.T) {
	cases := []struct {
		mode terminal.SizeMode
		want int
	}{
		{terminal.SizeModeMicro, SpaceXS},
		{terminal.SizeModeMinimal, SpaceXS},
		{terminal.SizeModeCompact, SpaceS},
		{terminal.SizeModeStandard, SpaceM},
		{terminal.SizeModeWide, SpaceL},
		{terminal.SizeModeUltrawide, SpaceXL},
		{terminal.SizeModeMassive, SpaceXL},
	}
	for _, testCase := range cases {
		if got := GetSpacingForMode(testCase.mode); got != testCase.want {
			t.Errorf("GetSpacingForMode(%s) = %d, want %d", testCase.mode, got, testCase.want)
		}
	}
}

// --- TUI Styles ---

// TestDefaultTUIStyles_NoPanic verifies DefaultTUIStyles does not panic.
func TestDefaultTUIStyles_NoPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("DefaultTUIStyles() panicked: %v", r)
		}
	}()
	_ = DefaultTUIStyles()
}

// TestLightTUIStyles_NoPanic verifies LightTUIStyles does not panic.
func TestLightTUIStyles_NoPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("LightTUIStyles() panicked: %v", r)
		}
	}()
	_ = LightTUIStyles()
}

func TestStylesFromTerminalPaletteUsesConfiguredColors(t *testing.T) {
	styles := StylesFromTerminalPalette(theme.TerminalPaletteDark)
	if got, want := styles.Base.GetForeground(), lipgloss.Color(theme.TerminalPaletteDark.Foreground); got != want {
		t.Fatalf("base foreground = %q, want ANSI palette color %q", got, want)
	}
}
