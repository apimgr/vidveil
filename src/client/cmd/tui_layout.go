// SPDX-License-Identifier: MIT
// AI.md PART 32: render responsive TUI columns and result details.
package cmd

import (
	"strings"

	clienttui "github.com/apimgr/vidveil/src/client/tui"
	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/charmbracelet/lipgloss"
)

const tuiMinimumColumnWidth = 30

func tuiSearchGridDimensions(layout TUILayoutConfig, terminalWidth int) (int, int) {
	mainWidth := terminalWidth
	if mainWidth < 1 {
		mainWidth = 1
	}
	if layout.ShowSidebar {
		mainWidth -= layout.SidebarWidth + 5
		if mainWidth < 1 {
			mainWidth = 1
		}
	}
	maxColumns := layout.MaxColumns
	if maxColumns < 1 {
		maxColumns = 1
	}
	fitColumns := mainWidth / tuiMinimumColumnWidth
	if fitColumns < 1 {
		fitColumns = 1
	}
	if fitColumns < maxColumns {
		maxColumns = fitColumns
	}
	if !layout.ShowSidebar && !layout.MultiPane && !layout.TileLayout {
		maxColumns = 1
	}
	return maxColumns, mainWidth
}

func renderTUILayoutItems(items []string, selected int, layout TUILayoutConfig, terminalWidth int, sizeMode terminal.SizeMode) []string {
	columns, mainWidth := tuiSearchGridDimensions(layout, terminalWidth)
	cellWidth := mainWidth / columns
	if cellWidth < 1 {
		cellWidth = 1
	}
	spacing := clienttui.GetSpacingForMode(sizeMode)
	if spacing > 2 {
		spacing = 2
	}
	lines := make([]string, 0, (len(items)+columns-1)/columns)
	for start := 0; start < len(items); start += columns {
		end := start + columns
		if end > len(items) {
			end = len(items)
		}
		var line strings.Builder
		for index := start; index < end; index++ {
			prefix := "  "
			if index == selected {
				prefix = "> "
			}
			item := prefix + items[index]
			if layout.TileLayout {
				item = "[" + item + "]"
			}
			item = truncateTUIText(item, cellWidth)
			line.WriteString(item)
			if index < end-1 {
				padding := cellWidth - lipgloss.Width(item)
				if padding < 1 {
					padding = 1
				}
				line.WriteString(strings.Repeat(" ", padding+spacing))
			}
		}
		lines = append(lines, line.String())
	}
	return lines
}
