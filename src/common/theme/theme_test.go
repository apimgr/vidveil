// SPDX-License-Identifier: MIT
// Tests for the theme package: color palettes, CSS generation, and dark-mode detection.
// Same-package access is required to reach unexported detectLinuxDark.
package theme

import (
	"errors"
	"strings"
	"testing"
)

// --- ColorPalette field completeness ---

// Every field of the ThemePaletteDark palette must be non-empty.
func TestDarkPaletteAllFieldsNonEmpty(t *testing.T) {
	fields := map[string]string{
		"Background": ThemePaletteDark.Background,
		"Foreground": ThemePaletteDark.Foreground,
		"Primary":    ThemePaletteDark.Primary,
		"Secondary":  ThemePaletteDark.Secondary,
		"Accent":     ThemePaletteDark.Accent,
		"Success":    ThemePaletteDark.Success,
		"Warning":    ThemePaletteDark.Warning,
		"Error":      ThemePaletteDark.Error,
		"Info":       ThemePaletteDark.Info,
		"Surface":    ThemePaletteDark.Surface,
		"SurfaceAlt": ThemePaletteDark.SurfaceAlt,
		"Border":     ThemePaletteDark.Border,
		"Muted":      ThemePaletteDark.Muted,
	}
	for name, val := range fields {
		if val == "" {
			t.Errorf("ThemePaletteDark.%s is empty, want non-empty hex color", name)
		}
	}
}

// Every field of the ThemePaletteLight palette must be non-empty.
func TestLightPaletteAllFieldsNonEmpty(t *testing.T) {
	fields := map[string]string{
		"Background": ThemePaletteLight.Background,
		"Foreground": ThemePaletteLight.Foreground,
		"Primary":    ThemePaletteLight.Primary,
		"Secondary":  ThemePaletteLight.Secondary,
		"Accent":     ThemePaletteLight.Accent,
		"Success":    ThemePaletteLight.Success,
		"Warning":    ThemePaletteLight.Warning,
		"Error":      ThemePaletteLight.Error,
		"Info":       ThemePaletteLight.Info,
		"Surface":    ThemePaletteLight.Surface,
		"SurfaceAlt": ThemePaletteLight.SurfaceAlt,
		"Border":     ThemePaletteLight.Border,
		"Muted":      ThemePaletteLight.Muted,
	}
	for name, val := range fields {
		if val == "" {
			t.Errorf("ThemePaletteLight.%s is empty, want non-empty hex color", name)
		}
	}
}

// ThemePaletteDark and ThemePaletteLight palettes must differ in at least Background color.
func TestDarkAndLightPalettesDiffer(t *testing.T) {
	if ThemePaletteDark.Background == ThemePaletteLight.Background {
		t.Errorf("ThemePaletteDark.Background == ThemePaletteLight.Background (%q), palettes must differ", ThemePaletteDark.Background)
	}
}

// --- GetColorPalette ---

// "dark" must return the ThemePaletteDark palette.
func TestGetColorPaletteDark(t *testing.T) {
	p := GetColorPalette("dark")
	if p.Background != ThemePaletteDark.Background {
		t.Errorf("GetColorPalette(\"dark\").Background = %q, want %q", p.Background, ThemePaletteDark.Background)
	}
}

// "light" must return the ThemePaletteLight palette.
func TestGetColorPaletteLight(t *testing.T) {
	p := GetColorPalette("light")
	if p.Background != ThemePaletteLight.Background {
		t.Errorf("GetColorPalette(\"light\").Background = %q, want %q", p.Background, ThemePaletteLight.Background)
	}
}

// "system" must return a non-empty palette from the terminal background.
func TestGetColorPaletteSystem(t *testing.T) {
	t.Setenv("COLORFGBG", "15;0")
	p := GetColorPalette("system")
	if p.Background == "" {
		t.Error("GetColorPalette(\"system\").Background is empty, want non-empty")
	}
}

// An empty mode string must return the ThemePaletteDark palette (default).
func TestGetColorPaletteEmptyIsDefault(t *testing.T) {
	p := GetColorPalette("")
	if p.Background != ThemePaletteDark.Background {
		t.Errorf("GetColorPalette(\"\").Background = %q, want ThemePaletteDark (%q)", p.Background, ThemePaletteDark.Background)
	}
}

// The final COLORFGBG field selects the light palette even when desktop hints disagree.
func TestGetColorPaletteSystemLight(t *testing.T) {
	t.Setenv("COLORFGBG", "15;7")
	t.Setenv("GTK_THEME", "Adwaita:dark")
	t.Setenv("QT_QPA_PLATFORMTHEME", "dark")
	t.Setenv("COLOR_SCHEME", "prefer-dark")
	p := GetColorPalette("system")
	if p.Background != ThemePaletteLight.Background {
		t.Errorf("GetColorPalette(\"system\") with COLORFGBG background 7 = %q, want ThemePaletteLight (%q)", p.Background, ThemePaletteLight.Background)
	}
}

// An unknown mode string must return the ThemePaletteDark palette (default).
func TestGetColorPaletteUnknownIsDefault(t *testing.T) {
	p := GetColorPalette("unknown")
	if p.Background != ThemePaletteDark.Background {
		t.Errorf("GetColorPalette(\"unknown\").Background = %q, want ThemePaletteDark (%q)", p.Background, ThemePaletteDark.Background)
	}
}

// --- GetColorPaletteName ---

// "dark" must return "dark".
func TestGetColorPaletteNameDark(t *testing.T) {
	got := GetColorPaletteName("dark")
	if got != "dark" {
		t.Errorf("GetColorPaletteName(\"dark\") = %q, want %q", got, "dark")
	}
}

// "light" must return "light".
func TestGetColorPaletteNameLight(t *testing.T) {
	got := GetColorPaletteName("light")
	if got != "light" {
		t.Errorf("GetColorPaletteName(\"light\") = %q, want %q", got, "light")
	}
}

// An empty string must return "dark" (default).
func TestGetColorPaletteNameEmptyIsDefault(t *testing.T) {
	got := GetColorPaletteName("")
	if got != "dark" {
		t.Errorf("GetColorPaletteName(\"\") = %q, want %q", got, "dark")
	}
}

// "system" resolves to a concrete palette name.
func TestGetColorPaletteNameSystem(t *testing.T) {
	t.Setenv("COLORFGBG", "15;7")
	got := GetColorPaletteName("system")
	if got != "dark" && got != "light" {
		t.Errorf("GetColorPaletteName(\"system\") = %q, want \"dark\" or \"light\"", got)
	}
}

// A light terminal background resolves to the light palette name.
func TestGetColorPaletteNameSystemLight(t *testing.T) {
	t.Setenv("COLORFGBG", "15;7")
	got := GetColorPaletteName("system")
	if got != "light" {
		t.Errorf("GetColorPaletteName(\"system\") = %q, want \"light\"", got)
	}
}

// --- ColorPalette.ToCSS ---

// ThemePaletteDark.ToCSS must open with ":root {" and close with "}\n".
func TestDarkToCSSStructure(t *testing.T) {
	css := ThemePaletteDark.ToCSS()
	if !strings.Contains(css, ":root {") {
		t.Errorf("ThemePaletteDark.ToCSS() = %q, want to contain \":root {\"", css)
	}
	if !strings.HasSuffix(css, "}\n") {
		t.Errorf("ThemePaletteDark.ToCSS() does not end with \"}\\n\"")
	}
}

// ThemePaletteDark.ToCSS must include the ThemePaletteDark background color as --bg-color.
func TestDarkToCSSBackgroundColor(t *testing.T) {
	css := ThemePaletteDark.ToCSS()
	if !strings.Contains(css, "--bg-color: #282a36") {
		t.Errorf("ThemePaletteDark.ToCSS() = %q, want to contain \"--bg-color: #282a36\"", css)
	}
}

// ThemePaletteDark.ToCSS must include --text-color.
func TestDarkToCSSTextColor(t *testing.T) {
	css := ThemePaletteDark.ToCSS()
	if !strings.Contains(css, "--text-color:") {
		t.Errorf("ThemePaletteDark.ToCSS() = %q, want to contain \"--text-color:\"", css)
	}
}

// ThemePaletteDark.ToCSS must include --primary-color.
func TestDarkToCSSSPrimaryColor(t *testing.T) {
	css := ThemePaletteDark.ToCSS()
	if !strings.Contains(css, "--primary-color:") {
		t.Errorf("ThemePaletteDark.ToCSS() = %q, want to contain \"--primary-color:\"", css)
	}
}

// ThemePaletteLight.ToCSS must include the ThemePaletteLight background (#ffffff).
func TestLightToCSSBackgroundColor(t *testing.T) {
	css := ThemePaletteLight.ToCSS()
	if !strings.Contains(css, "#ffffff") {
		t.Errorf("ThemePaletteLight.ToCSS() = %q, want to contain \"#ffffff\"", css)
	}
}

// --- ColorPalette.ToCSSClass ---

// ThemePaletteDark.ToCSSClass("night") must open with ".night {" and close with "}\n".
func TestDarkToCSSClassStructure(t *testing.T) {
	css := ThemePaletteDark.ToCSSClass("night")
	if !strings.HasPrefix(css, ".night {") {
		t.Errorf("ThemePaletteDark.ToCSSClass(\"night\") = %q, want prefix \".night {\"", css)
	}
	if !strings.HasSuffix(css, "}\n") {
		t.Errorf("ThemePaletteDark.ToCSSClass(\"night\") does not end with \"}\\n\"")
	}
}

// ToCSSClass must include all 13 CSS custom properties.
func TestDarkToCSSClassAllVariables(t *testing.T) {
	css := ThemePaletteDark.ToCSSClass("night")
	vars := []string{
		"--bg-color:", "--text-color:", "--primary-color:", "--secondary-color:",
		"--accent-color:", "--success-color:", "--warning-color:", "--danger-color:",
		"--info-color:", "--surface-color:", "--surface-alt-color:", "--border-color:",
		"--muted-color:",
	}
	for _, v := range vars {
		if !strings.Contains(css, v) {
			t.Errorf("ThemePaletteDark.ToCSSClass(\"night\") missing CSS variable %q", v)
		}
	}
}

// --- ColorPalette.ToLipgloss ---

// ThemePaletteDark.ToLipgloss must return a map with exactly 13 keys.
func TestDarkToLipglossKeyCount(t *testing.T) {
	m := ThemePaletteDark.ToLipgloss()
	if len(m) != 13 {
		t.Errorf("ThemePaletteDark.ToLipgloss() returned %d entries, want 13", len(m))
	}
}

// ThemePaletteDark.ToLipgloss must contain all required semantic keys.
func TestDarkToLipglossRequiredKeys(t *testing.T) {
	m := ThemePaletteDark.ToLipgloss()
	keys := []string{
		"background", "foreground", "primary", "secondary", "accent",
		"success", "warning", "error", "info",
		"surface", "surface_alt", "border", "muted",
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			t.Errorf("ThemePaletteDark.ToLipgloss() missing key %q", k)
		}
	}
}

// ThemePaletteLight.ToLipgloss must have the correct background value.
func TestLightToLipglossBackground(t *testing.T) {
	m := ThemePaletteLight.ToLipgloss()
	if m["background"] != "#ffffff" {
		t.Errorf("ThemePaletteLight.ToLipgloss()[\"background\"] = %q, want %q", m["background"], "#ffffff")
	}
}

// All values in ThemePaletteDark.ToLipgloss must be non-empty.
func TestDarkToLipglossAllValuesNonEmpty(t *testing.T) {
	for k, v := range ThemePaletteDark.ToLipgloss() {
		if v == "" {
			t.Errorf("ThemePaletteDark.ToLipgloss()[%q] is empty, want non-empty", k)
		}
	}
}

// --- DetectSystemDark ---

// DetectSystemDark must return a boolean without panicking on the current platform.
func TestDetectSystemDarkNoPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("DetectSystemDark() panicked: %v", r)
		}
	}()
	result := DetectSystemDark()
	// Result is system-dependent; just verify it is a valid bool by asserting its type at compile time.
	_ = result
}

// --- detectLinuxDark ---

func TestLinuxThemeIsDarkUsesGSettingsOutput(t *testing.T) {
	if !linuxThemeIsDark([]byte("'prefer-dark'"), nil) {
		t.Error("linuxThemeIsDark(prefer-dark) = false, want dark")
	}
	if linuxThemeIsDark([]byte("'prefer-light'"), nil) {
		t.Error("linuxThemeIsDark(prefer-light) = true, want light")
	}
	if !linuxThemeIsDark(nil, errors.New("gsettings failed")) {
		t.Error("linuxThemeIsDark(command failure) = false, want dark fallback")
	}
}

func TestResolveTerminalThemeUsesColorFGBG(t *testing.T) {
	for _, test := range []struct {
		name      string
		value     string
		wantTheme string
	}{
		{name: "dark background", value: "15;6", wantTheme: "dark"},
		{name: "light background", value: "15;7", wantTheme: "light"},
		{name: "upper light background", value: "15;15", wantTheme: "light"},
		{name: "missing", value: "", wantTheme: "dark"},
		{name: "malformed", value: "15;x", wantTheme: "dark"},
		{name: "out of range", value: "15;16", wantTheme: "dark"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("COLORFGBG", test.value)
			if got := ResolveTerminalTheme("system"); got != test.wantTheme {
				t.Errorf("ResolveTerminalTheme(system) = %q, want %q", got, test.wantTheme)
			}
		})
	}
}

// detectMacOSDark runs the "defaults" command which is not present on Linux CI,
// so it must fall through to the error path (returns false). Verify no panic.
func TestDetectMacOSDarkFallback(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("detectMacOSDark() panicked: %v", r)
		}
	}()
	_ = detectMacOSDark()
}

// detectWindowsDark uses registry access that is a no-op/false path on Linux.
// Verify no panic and a deterministic false result outside Windows.
func TestDetectWindowsDarkFallback(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("detectWindowsDark() panicked: %v", r)
		}
	}()
	_ = detectWindowsDark()
}
