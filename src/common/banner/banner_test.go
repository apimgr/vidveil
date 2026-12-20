// SPDX-License-Identifier: MIT
package banner

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func testBanner() Banner {
	return Banner{
		Groups: [][]Line{
			{{Plain: "VidVeil: 1.2.3", Fancy: "🚀 VidVeil: 📦 1.2.3"},
				{Icon: "🔒", Plain: "Running in mode: production"}},
			{{Icon: "📡", Plain: "Listening on https://vidveil.example"}},
		},
		Micro:      "VidVeil https://vidveil.example",
		SmallToken: "secret",
	}
}

func TestRenderAtLayouts(t *testing.T) {
	tests := []struct {
		name      string
		width     int
		plain     bool
		firstLine string
		boxed     bool
		icons     bool
	}{
		{name: "plain", width: 100, plain: true, firstLine: "VidVeil: 1.2.3"},
		{name: "small", width: 39, firstLine: "VidVeil https://vidveil.example"},
		{name: "medium", width: 40, firstLine: "VidVeil: 1.2.3"},
		{name: "large", width: 60, firstLine: "🚀 VidVeil: 📦 1.2.3", icons: true},
		{name: "x-large", width: 100, firstLine: "╭", boxed: true, icons: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := RenderAt(testBanner(), test.width, test.plain, false)
			if !strings.HasPrefix(output, test.firstLine) {
				t.Fatalf("first line = %q, want prefix %q", strings.Split(output, "\n")[0], test.firstLine)
			}
			if strings.Contains(output, "╭") != test.boxed {
				t.Fatalf("boxed = %t, want %t", strings.Contains(output, "╭"), test.boxed)
			}
			if strings.Contains(output, "🔒") != test.icons {
				t.Fatalf("icons present = %t, want %t", strings.Contains(output, "🔒"), test.icons)
			}
			if strings.Contains(output, "├") {
				t.Fatalf("banner contains an inner divider: %q", output)
			}
			if test.width < 40 && !strings.Contains(output, "\nsecret\n") {
				t.Fatalf("small layout omitted the raw one-time token: %q", output)
			}
		})
	}
}

func TestRenderAtXlargeFallsBackWhenBoxDoesNotFit(t *testing.T) {
	banner := testBanner()
	banner.Groups[1][0].Plain = "Listening on https://vidveil.example/a/very/long/path/that/will/not/fit/and/more/long/url/path/segments/to/exceed/eighty/columns"
	output := RenderAt(banner, 80, false, false)
	if strings.Contains(output, "╭") || !strings.Contains(output, "📡 Listening on ") {
		t.Fatalf("long URL did not fall back to the large layout: %q", output)
	}
}

func TestRenderAtSmallWidthWrapsMicroBannerWithoutOverflow(t *testing.T) {
	output := RenderAt(testBanner(), 12, false, false)
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	if len(lines) < 3 || lines[0] != "VidVeil" || !strings.HasPrefix(lines[1], "https://") {
		t.Fatalf("small banner lines = %q, want app name then wrapped URL", lines)
	}
	for _, line := range lines {
		if got := lipgloss.Width(line); got > 12 {
			t.Errorf("small banner line width = %d, exceeds 12 columns: %q", got, line)
		}
	}
}

func TestRenderAtPlainColorKeepsPlainContent(t *testing.T) {
	output := RenderAt(testBanner(), 120, true, true)
	if !strings.Contains(output, "\033[36m") || strings.Contains(output, "🚀") || strings.Contains(output, "╭") {
		t.Fatalf("plain color output has incorrect decoration: %q", output)
	}
}

func TestRenderAtEmptyBanner(t *testing.T) {
	if got := RenderAt(Banner{}, 80, false, false); got != "╭────╮\n╰────╯\n" {
		t.Fatalf("empty banner = %q, want empty box", got)
	}
}
