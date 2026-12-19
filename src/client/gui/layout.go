// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI Responsive Layout.
//go:build gui && !freebsd && !netbsd && !openbsd

package gui

// Layout describes the GUI arrangement for the current display dimensions.
type Layout struct {
	Mode      string
	Columns   int
	Sidebar   bool
	SidebarW  int
	FontScale float64
	MinWidth  int
	MinHeight int
}

// calculateGUILayout scales the minimum window and content for display DPI.
func calculateGUILayout(width, _ int, dpi float64) Layout {
	if dpi <= 0 {
		dpi = 96
	}
	scale := dpi / 96.0
	layout := Layout{
		Mode:      "mobile",
		Columns:   1,
		FontScale: scale,
		MinWidth:  int(800 * scale),
		MinHeight: int(600 * scale),
	}
	switch {
	case width >= 3840:
		layout.Mode = "dashboard"
		layout.Columns = 4
		layout.Sidebar = true
		layout.SidebarW = int(300 * scale)
	case width >= 2560:
		layout.Mode = "wide"
		layout.Columns = 3
		layout.Sidebar = true
		layout.SidebarW = int(280 * scale)
	case width >= 1920:
		layout.Mode = "standard"
		layout.Columns = 2
		layout.Sidebar = true
		layout.SidebarW = int(250 * scale)
	case width >= 1280:
		layout.Mode = "compact"
		layout.Sidebar = true
		layout.SidebarW = int(200 * scale)
	}
	return layout
}
