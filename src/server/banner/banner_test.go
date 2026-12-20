// SPDX-License-Identifier: MIT
package banner

import (
	"regexp"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/i18n"
)

func TestRenderBannerLayouts(t *testing.T) {
	info := ServerBannerInfo{
		AppName:         "VidVeil",
		Version:         "1.2.3",
		AppMode:         "production",
		StartupDatetime: "December 04, 2026 at 18:19:15 EST",
		URLs:            []string{"https://vidveil.example:8443", "https://[2001:db8::1]:8443"},
		OnionURL:        "http://example.onion",
		I2PURL:          "http://example.b32.i2p",
		SMTPAddress:     "mail.example:25",
		AdminToken:      "adm_once",
		RunningAs:       "vidveil vidveil",
		ListeningOn:     "203.0.113.10:8080",
		Lang:            "en",
	}
	tests := []struct {
		name      string
		width     int
		wantFirst string
		wantBox   bool
		wantIcons bool
	}{
		{name: "small", width: 39, wantFirst: "VidVeil https://vidveil.example:8443", wantIcons: false},
		{name: "medium", width: 40, wantFirst: "VidVeil: 1.2.3", wantIcons: false},
		{name: "large", width: 60, wantFirst: "🚀 VidVeil: 📦 1.2.3", wantIcons: true},
		{name: "x-large", width: 100, wantFirst: "╭", wantBox: true, wantIcons: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := renderBanner(info, test.width, false, false)
			lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
			if !strings.HasPrefix(lines[0], test.wantFirst) {
				t.Fatalf("first line = %q, want prefix %q", lines[0], test.wantFirst)
			}
			if strings.Contains(output, "╭") != test.wantBox {
				t.Fatalf("boxed = %t, want %t: %q", strings.Contains(output, "╭"), test.wantBox, output)
			}
			if strings.Contains(output, "🧅") != test.wantIcons {
				t.Fatalf("icons present = %t, want %t", strings.Contains(output, "🧅"), test.wantIcons)
			}
			if test.name == "small" {
				if lines[len(lines)-1] != "adm_once" {
					t.Fatalf("small token line = %q, want raw token", lines[len(lines)-1])
				}
				if strings.Contains(output, "Server started on") || strings.Contains(output, "https://[2001:db8::1]") {
					t.Fatalf("small layout contains lines beyond the first URL: %q", output)
				}
				return
			}
			if !strings.Contains(output, "token: adm_once (shown once)") {
				t.Fatalf("banner omitted the one-time token line: %q", output)
			}
			if test.width < 80 {
				wantStarted := "started on December 04, 2026 at 18:19:15 EST"
				if test.width >= 60 {
					wantStarted = "✅ " + wantStarted
				}
				if lines[len(lines)-1] != wantStarted {
					t.Fatalf("last line = %q, want %q", lines[len(lines)-1], wantStarted)
				}
			}
			assertLineOrder(t, output, []string{
				"VidVeil: 1.2.3",
				"mode: production",
				"running as: vidveil vidveil",
				"listening on: 203.0.113.10:8080",
				"http://example.onion",
				"http://example.b32.i2p",
				"smtp: mail.example:25",
				"https://vidveil.example:8443",
				"https://[2001:db8::1]:8443",
				"token: adm_once (shown once)",
				"started on December 04, 2026 at 18:19:15 EST",
			})
		})
	}
}

func TestRenderBannerPlainLayout(t *testing.T) {
	info := ServerBannerInfo{
		AppName:         "VidVeil",
		Version:         "1.2.3",
		AppMode:         "development [debugging]",
		StartupDatetime: "December 04, 2026 at 18:19:15 EST",
		URLs:            []string{"https://vidveil.example"},
		OnionURL:        "http://example.onion",
		AdminToken:      "adm_once",
		RunningAs:       "vidveil vidveil",
		ListeningOn:     "203.0.113.10:8080",
		Lang:            "en",
	}
	output := renderBanner(info, 120, true, false)
	if strings.Contains(output, "\033[") || strings.Contains(output, "🚀") || strings.Contains(output, "╭") {
		t.Fatalf("plain layout contains decoration: %q", output)
	}
	assertLineOrder(t, output, []string{
		"VidVeil: 1.2.3",
		"mode: development [debugging]",
		"running as: vidveil vidveil",
		"listening on: 203.0.113.10:8080",
		"http://example.onion",
		"https://vidveil.example",
		"token: adm_once (shown once)",
		"started on December 04, 2026 at 18:19:15 EST",
	})
}

func TestRenderBannerLongURLFallsBackToLargeLayout(t *testing.T) {
	info := ServerBannerInfo{
		AppName:         "VidVeil",
		Version:         "1.2.3",
		AppMode:         "production",
		StartupDatetime: "December 04, 2026 at 18:19:15 EST",
		URLs:            []string{"https://vidveil.example/a/very/long/path/that/will/not/fit/inside/a/terminal/banner"},
		Lang:            "en",
	}
	output := renderBanner(info, 80, false, false)
	if strings.Contains(output, "╭") || !strings.Contains(output, "🌐 https://vidveil.example") {
		t.Fatalf("long URL did not use the unboxed large layout: %q", output)
	}
}

func TestRenderBannerColorDoesNotChangeLayout(t *testing.T) {
	info := ServerBannerInfo{AppName: "VidVeil", Version: "1.2.3", AppMode: "production", StartupDatetime: "December 04, 2026 at 18:19:15 EST", URLs: []string{"https://vidveil.example"}, Lang: "en"}
	plainColor := renderBanner(info, 80, true, true)
	if !strings.Contains(plainColor, "\033[36m") || strings.Contains(plainColor, "🚀") || strings.Contains(plainColor, "╭") {
		t.Fatalf("plain layout did not preserve plain content with ANSI color: %q", plainColor)
	}
	colorOn := renderBanner(info, 60, false, true)
	if !strings.Contains(colorOn, "\033[36m") || !strings.Contains(stripANSI(colorOn), "🚀 VidVeil:") {
		t.Fatalf("color flag changed banner content or did not add ANSI color: %q", colorOn)
	}
}

func TestBannerTranslationKeysHaveEnglishValues(t *testing.T) {
	for _, key := range []string{
		"cli.running_in_mode_label",
		"cli.banner_onion_label",
		"cli.banner_i2p_label",
		"cli.banner_smtp_label",
		"cli.banner_listening_label",
		"cli.banner_started_label",
		"cli.banner_admin_token_label",
		"cli.banner_running_as_label",
		"cli.banner_shown_once",
	} {
		if got := i18n.Translate("en", key); got == "" || got == key {
			t.Errorf("translation %q = %q", key, got)
		}
	}
}

func assertLineOrder(t *testing.T, output string, expected []string) {
	t.Helper()
	output = normalizeBannerOutput(output)
	index := 0
	for _, line := range expected {
		relative := strings.Index(output[index:], line)
		if relative < 0 {
			t.Fatalf("line %q missing or out of order in %q", line, output)
		}
		index += relative + len(line)
	}
}

func normalizeBannerOutput(output string) string {
	for _, icon := range []string{"🚀 ", "📦 ", "🔒 ", "🔧 ", "🧅 ", "🔗 ", "📧 ", "📡 ", "👤 ", "🌐 ", "🔑 ", "✅ "} {
		output = strings.ReplaceAll(output, icon, "")
	}
	for _, border := range []string{"╭", "╮", "╰", "╯", "├", "┤", "│", "─"} {
		output = strings.ReplaceAll(output, border, "")
	}
	return output
}

var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(value string) string {
	return ansiPattern.ReplaceAllString(value, "")
}
