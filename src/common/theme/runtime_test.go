// SPDX-License-Identifier: MIT
package theme

import (
	"strings"
	"testing"
)

func TestGenerateRuntimeStylesheetUsesConfiguredToastDurations(t *testing.T) {
	got := GenerateRuntimeStylesheet(RuntimeCSSConfig{
		ToastDurationSeconds:        8,
		ToastWarningDurationSeconds: 11,
	}, "1.2.3-abc1234")
	want := "@layer tokens {\n:root {\n  --toast-duration: 8s;\n  --toast-duration-warning: 11s;\n}\n}\n"
	if string(got.Content) != want {
		t.Fatalf("runtime CSS = %q, want %q", got.Content, want)
	}
	if !strings.HasPrefix(got.ETag, `"`) || !strings.HasSuffix(got.ETag, `"`) {
		t.Fatalf("ETag = %q, want a quoted strong ETag", got.ETag)
	}
	if got.ConfigHash == "" || got.Stamp != "1.2.3-abc1234-"+got.ConfigHash[:12] {
		t.Fatalf("stamp = %q, config hash = %q", got.Stamp, got.ConfigHash)
	}
}

func TestGenerateRuntimeStylesheetIsDeterministic(t *testing.T) {
	cfg := RuntimeCSSConfig{ToastDurationSeconds: 3, ToastWarningDurationSeconds: 5}
	first := GenerateRuntimeStylesheet(cfg, "build-stamp")
	second := GenerateRuntimeStylesheet(cfg, "build-stamp")
	if string(first.Content) != string(second.Content) || first.ETag != second.ETag || first.ConfigHash != second.ConfigHash || first.Stamp != second.Stamp {
		t.Fatal("identical runtime stylesheet inputs produced different outputs")
	}
}

func TestGenerateRuntimeStylesheetZeroDurationMeansManualDismissal(t *testing.T) {
	got := GenerateRuntimeStylesheet(RuntimeCSSConfig{}, "build-stamp")
	if !strings.Contains(string(got.Content), "--toast-duration: 0s;") || !strings.Contains(string(got.Content), "--toast-duration-warning: 0s;") {
		t.Fatalf("zero duration was not preserved: %s", got.Content)
	}
}

func TestGenerateRuntimeStylesheetChangesETagAndStampWithInputs(t *testing.T) {
	base := GenerateRuntimeStylesheet(RuntimeCSSConfig{ToastDurationSeconds: 3, ToastWarningDurationSeconds: 5}, "build-stamp")
	changed := GenerateRuntimeStylesheet(RuntimeCSSConfig{ToastDurationSeconds: 4, ToastWarningDurationSeconds: 5}, "build-stamp")
	if base.ETag == changed.ETag || base.ConfigHash == changed.ConfigHash || base.Stamp == changed.Stamp {
		t.Fatal("changing a runtime CSS input did not change its ETag, configuration hash, and cache stamp")
	}
}

func TestGenerateRuntimeStylesheetNegativeDurationsUseDefaults(t *testing.T) {
	got := GenerateRuntimeStylesheet(RuntimeCSSConfig{ToastDurationSeconds: -1, ToastWarningDurationSeconds: -1}, "")
	want := "@layer tokens {\n:root {\n  --toast-duration: 3s;\n  --toast-duration-warning: 5s;\n}\n}\n"
	if string(got.Content) != want {
		t.Fatalf("runtime CSS = %q, want defaults %q", got.Content, want)
	}
	if got.Stamp != got.ConfigHash[:12] {
		t.Fatalf("stamp without build stamp = %q, want config hash prefix %q", got.Stamp, got.ConfigHash[:12])
	}
}

func TestGenerateRuntimeStylesheetIncludesContrastAdjustedAccent(t *testing.T) {
	got := GenerateRuntimeStylesheet(RuntimeCSSConfig{
		ToastDurationSeconds:        3,
		ToastWarningDurationSeconds: 5,
		Accent:                      "#ff79c6",
	}, "build-stamp")
	css := string(got.Content)
	for _, want := range []string{
		"--color-primary:",
		"--color-primary-bg:",
		"html.theme-light",
		"@media (prefers-color-scheme: light)",
		"html.theme-auto",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("runtime CSS missing %q: %s", want, css)
		}
	}
	if got.InvalidAccent {
		t.Fatal("valid accent was reported invalid")
	}
	base, _ := parseRuntimeAccent("#ff79c6")
	dark := accentForContrast(base, [3]float64{40.0 / 255, 42.0 / 255, 54.0 / 255}, true)
	light := accentForContrast(base, [3]float64{1, 1, 1}, false)
	if contrastRatio(dark, [3]float64{40.0 / 255, 42.0 / 255, 54.0 / 255}) < 4.5 || contrastRatio(light, [3]float64{1, 1, 1}) < 4.5 {
		t.Fatal("derived accent does not meet 4.5:1 contrast on both theme backgrounds")
	}
}

func TestGenerateRuntimeStylesheetIgnoresInvalidAccentAndReportsIt(t *testing.T) {
	got := GenerateRuntimeStylesheet(RuntimeCSSConfig{Accent: "red"}, "build-stamp")
	if !got.InvalidAccent {
		t.Fatal("invalid accent was not reported to the caller")
	}
	if strings.Contains(string(got.Content), "--color-primary:") {
		t.Fatalf("invalid accent changed CSS tokens: %s", got.Content)
	}
}
