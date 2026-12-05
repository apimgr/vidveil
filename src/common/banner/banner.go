// SPDX-License-Identifier: MIT
// Package banner renders startup banners shared by every binary.
package banner

import (
	"os"
	"strings"

	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

// Line is one banner line. Fancy wins over Icon plus Plain when set.
type Line struct {
	Icon  string
	Plain string
	Fancy string
}

func (line Line) fancy() string {
	if line.Fancy != "" {
		return line.Fancy
	}
	if line.Icon != "" {
		return line.Icon + " " + line.Plain
	}
	return line.Plain
}

// Banner contains ordered groups, the narrow-terminal line, and unboxed trailing lines.
type Banner struct {
	Groups [][]Line
	Micro  string
	After  []string
}

// Render builds the banner for the current stdout terminal.
func Render(banner Banner) string {
	fd := int(os.Stdout.Fd())
	width, _, err := term.GetSize(fd)
	plain := err != nil || !term.IsTerminal(fd) || !terminal.EmojiEnabled()
	return RenderAt(banner, width, plain, terminal.ColorEnabled())
}

// RenderAt renders one layout. It is exported so the server renderer and layout tests use this implementation.
func RenderAt(banner Banner, width int, plain, color bool) string {
	var output strings.Builder
	switch {
	case plain:
		writeLines(&output, banner.Groups, false, color)
	case width < 40:
		writeLine(&output, banner.Micro, color)
	case width < 60:
		writeLines(&output, banner.Groups, false, color)
	case width < 80:
		writeLines(&output, banner.Groups, true, color)
	default:
		if box, fits := renderBox(banner.Groups, width, color); fits {
			output.WriteString(box)
		} else {
			writeLines(&output, banner.Groups, true, color)
		}
	}
	for _, line := range banner.After {
		writeLine(&output, line, color)
	}
	return output.String()
}

// Print writes the entire banner once under the console lock shared with log output.
func Print(banner Banner) {
	terminal.ConsoleMu.Lock()
	defer terminal.ConsoleMu.Unlock()
	_, _ = os.Stdout.WriteString(Render(banner))
}

func writeLines(output *strings.Builder, groups [][]Line, fancy, color bool) {
	for _, group := range groups {
		for _, line := range group {
			value := line.Plain
			if fancy {
				value = line.fancy()
			}
			writeLine(output, value, color)
		}
	}
}

func writeLine(output *strings.Builder, value string, color bool) {
	if color {
		output.WriteString(terminal.ANSICyan)
		output.WriteString(value)
		output.WriteString(terminal.ANSIReset)
	} else {
		output.WriteString(value)
	}
	output.WriteByte('\n')
}

func renderBox(groups [][]Line, width int, color bool) (string, bool) {
	innerWidth := 0
	for _, group := range groups {
		for _, line := range group {
			innerWidth = max(innerWidth, lipgloss.Width(line.fancy()))
		}
	}
	if innerWidth+6 > width {
		return "", false
	}
	bar := strings.Repeat("─", innerWidth+4)
	var output strings.Builder
	writeLine(&output, "╭"+bar+"╮", color)
	for groupIndex, group := range groups {
		if groupIndex > 0 {
			writeLine(&output, "├"+bar+"┤", color)
		}
		for _, line := range group {
			value := line.fancy()
			padding := strings.Repeat(" ", innerWidth-lipgloss.Width(value))
			writeLine(&output, "│  "+value+padding+"  │", color)
		}
	}
	writeLine(&output, "╰"+bar+"╯", color)
	return output.String(), true
}
