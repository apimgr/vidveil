// SPDX-License-Identifier: MIT
// AI.md PART 32: GUI responsive layout behavior.
//go:build gui && !freebsd && !netbsd && !openbsd

package gui

import "testing"

func TestCalculateGUILayoutWidthBreakpoints(t *testing.T) {
	cases := []struct {
		name        string
		width       int
		mode        string
		columns     int
		sidebar     bool
		sidebarSize int
	}{
		{name: "mobile", width: 1279, mode: "mobile", columns: 1},
		{name: "720p compact", width: 1280, mode: "compact", columns: 1, sidebar: true, sidebarSize: 200},
		{name: "below 1080p", width: 1919, mode: "compact", columns: 1, sidebar: true, sidebarSize: 200},
		{name: "1080p standard", width: 1920, mode: "standard", columns: 2, sidebar: true, sidebarSize: 250},
		{name: "below 1440p", width: 2559, mode: "standard", columns: 2, sidebar: true, sidebarSize: 250},
		{name: "1440p wide", width: 2560, mode: "wide", columns: 3, sidebar: true, sidebarSize: 280},
		{name: "below 4k", width: 3839, mode: "wide", columns: 3, sidebar: true, sidebarSize: 280},
		{name: "4k dashboard", width: 3840, mode: "dashboard", columns: 4, sidebar: true, sidebarSize: 300},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			layout := calculateGUILayout(testCase.width, 1080, 96)
			if layout.Mode != testCase.mode || layout.Columns != testCase.columns || layout.Sidebar != testCase.sidebar || layout.SidebarW != testCase.sidebarSize {
				t.Fatalf("calculateGUILayout(%d, 1080, 96) = %#v", testCase.width, layout)
			}
		})
	}
}

func TestCalculateGUILayoutScalesForDPI(t *testing.T) {
	layout := calculateGUILayout(3840, 2160, 192)
	if layout.FontScale != 2 || layout.MinWidth != 1600 || layout.MinHeight != 1200 || layout.SidebarW != 600 {
		t.Fatalf("calculateGUILayout at 192 DPI = %#v, want scale 2 and doubled dimensions", layout)
	}
}

func TestCalculateGUILayoutInvalidDPIUsesBaseline(t *testing.T) {
	layout := calculateGUILayout(1279, 720, 0)
	if layout.FontScale != 1 || layout.MinWidth != 800 || layout.MinHeight != 600 {
		t.Fatalf("calculateGUILayout at invalid DPI = %#v, want 96 DPI defaults", layout)
	}
}

func TestUpdateResponsiveLayoutRecalculatesAfterWindowResize(t *testing.T) {
	session := &guiSession{}
	if !session.updateResponsiveLayout(1279, 720, 96) {
		t.Fatal("first layout calculation did not initialize the GUI layout")
	}
	if session.layout.Mode != "mobile" {
		t.Fatalf("initial layout mode = %q, want mobile", session.layout.Mode)
	}
	if session.updateResponsiveLayout(1279, 720, 96) {
		t.Fatal("unchanged window dimensions caused an unnecessary layout rebuild")
	}
	if !session.updateResponsiveLayout(1920, 1080, 96) {
		t.Fatal("window resize did not recalculate the GUI layout")
	}
	if session.layout.Mode != "standard" || session.layout.Columns != 2 || !session.layout.Sidebar {
		t.Fatalf("resized layout = %#v, want standard two-column layout with sidebar", session.layout)
	}
	if !session.updateResponsiveLayout(1920, 1080, 192) || session.layout.FontScale != 2 {
		t.Fatalf("DPI change did not recalculate the GUI scale: %#v", session.layout)
	}
}
