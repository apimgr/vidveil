// SPDX-License-Identifier: MIT
package theme

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	defaultToastDuration        = 3
	defaultToastWarningDuration = 5
)

// RuntimeCSSConfig contains configuration values rendered into runtime.css.
// Zero toast durations are valid and mean manual dismissal.
type RuntimeCSSConfig struct {
	ToastDurationSeconds        int
	ToastWarningDurationSeconds int
	Accent                      string
}

// RuntimeStylesheet is generated per request from configuration and is never
// written to the repository or disk.
type RuntimeStylesheet struct {
	Content       []byte
	ETag          string
	ConfigHash    string
	Stamp         string
	InvalidAccent bool
}

// GenerateRuntimeStylesheet returns deterministic CSS, an ETag derived from
// its content, and a cache stamp that combines the build stamp with a hash of
// all configuration inputs used to produce the stylesheet.
func GenerateRuntimeStylesheet(cfg RuntimeCSSConfig, assetStamp string) RuntimeStylesheet {
	if cfg.ToastDurationSeconds < 0 {
		cfg.ToastDurationSeconds = defaultToastDuration
	}
	if cfg.ToastWarningDurationSeconds < 0 {
		cfg.ToastWarningDurationSeconds = defaultToastWarningDuration
	}
	configInput := fmt.Sprintf("duration=%d;warning_duration=%d", cfg.ToastDurationSeconds, cfg.ToastWarningDurationSeconds)
	var css strings.Builder
	fmt.Fprintf(&css, "@layer tokens {\n:root {\n  --toast-duration: %ds;\n  --toast-duration-warning: %ds;\n", cfg.ToastDurationSeconds, cfg.ToastWarningDurationSeconds)
	accent, validAccent := parseRuntimeAccent(cfg.Accent)
	invalidAccent := strings.TrimSpace(cfg.Accent) != "" && !validAccent
	if validAccent {
		dark := accentForContrast(accent, [3]float64{40.0 / 255, 42.0 / 255, 54.0 / 255}, true)
		light := accentForContrast(accent, [3]float64{1, 1, 1}, false)
		fmt.Fprintf(&css, "  --color-primary: %s;\n  --color-primary-bg: %s;\n}\nhtml.theme-light {\n  --color-primary: %s;\n  --color-primary-bg: %s;\n}\n@media (prefers-color-scheme: light) {\n  html.theme-auto {\n    --color-primary: %s;\n    --color-primary-bg: %s;\n  }\n}\n}\n", dark.hex(), dark.tint(0.15), light.hex(), light.tint(0.12), light.hex(), light.tint(0.12))
	} else {
		css.WriteString("}\n}\n")
	}
	content := []byte(css.String())
	configDigest := sha256.Sum256([]byte(configInput + ";accent=" + strings.ToLower(strings.TrimSpace(cfg.Accent))))
	configHash := hex.EncodeToString(configDigest[:])
	contentDigest := sha256.Sum256(content)
	stamp := assetStamp
	if stamp != "" {
		stamp += "-"
	}
	stamp += configHash[:12]
	return RuntimeStylesheet{
		Content:       content,
		ETag:          `"` + hex.EncodeToString(contentDigest[:]) + `"`,
		ConfigHash:    configHash,
		Stamp:         stamp,
		InvalidAccent: invalidAccent,
	}
}

type runtimeRGB struct{ r, g, b uint8 }

func parseRuntimeAccent(value string) (runtimeRGB, bool) {
	value = strings.TrimSpace(value)
	if len(value) != 7 || value[0] != '#' {
		return runtimeRGB{}, false
	}
	parsed, err := strconv.ParseUint(value[1:], 16, 24)
	if err != nil {
		return runtimeRGB{}, false
	}
	return runtimeRGB{uint8(parsed >> 16), uint8(parsed >> 8), uint8(parsed)}, true
}

func (c runtimeRGB) hex() string { return fmt.Sprintf("#%02x%02x%02x", c.r, c.g, c.b) }

func (c runtimeRGB) tint(alpha float64) string {
	return fmt.Sprintf("rgba(%d, %d, %d, %.2f)", c.r, c.g, c.b, alpha)
}

func accentForContrast(base runtimeRGB, background [3]float64, lighten bool) runtimeRGB {
	h, s, l := rgbToHSL(base)
	candidate := base
	if contrastRatio(candidate, background) >= 4.5 {
		return candidate
	}
	for step := 1; step <= 100; step++ {
		adjusted := l + float64(step)/100
		if !lighten {
			adjusted = l - float64(step)/100
		}
		if adjusted < 0 {
			adjusted = 0
		}
		if adjusted > 1 {
			adjusted = 1
		}
		candidate = hslToRGB(h, s, adjusted)
		if contrastRatio(candidate, background) >= 4.5 || adjusted == 0 || adjusted == 1 {
			return candidate
		}
	}
	return candidate
}

func rgbToHSL(c runtimeRGB) (float64, float64, float64) {
	r, g, b := float64(c.r)/255, float64(c.g)/255, float64(c.b)/255
	max := math.Max(r, math.Max(g, b))
	min := math.Min(r, math.Min(g, b))
	h, s, l := 0.0, 0.0, (max+min)/2
	if max != min {
		delta := max - min
		if l > 0.5 {
			s = delta / (2 - max - min)
		} else {
			s = delta / (max + min)
		}
		switch max {
		case r:
			h = (g - b) / delta
			if g < b {
				h += 6
			}
		case g:
			h = (b-r)/delta + 2
		default:
			h = (r-g)/delta + 4
		}
		h /= 6
	}
	return h, s, l
}

func hslToRGB(h, s, l float64) runtimeRGB {
	var r, g, b float64
	if s == 0 {
		r, g, b = l, l, l
	} else {
		q := l * (1 + s)
		if l >= 0.5 {
			q = l + s - l*s
		}
		p := 2*l - q
		r = hueToRGB(p, q, h+1.0/3)
		g = hueToRGB(p, q, h)
		b = hueToRGB(p, q, h-1.0/3)
	}
	return runtimeRGB{uint8(math.Round(r * 255)), uint8(math.Round(g * 255)), uint8(math.Round(b * 255))}
}

func hueToRGB(p, q, t float64) float64 {
	if t < 0 {
		t++
	}
	if t > 1 {
		t--
	}
	if t < 1.0/6 {
		return p + (q-p)*6*t
	}
	if t < 1.0/2 {
		return q
	}
	if t < 2.0/3 {
		return p + (q-p)*(2.0/3-t)*6
	}
	return p
}

func contrastRatio(color runtimeRGB, background [3]float64) float64 {
	colorLuminance := relativeLuminance([3]float64{float64(color.r) / 255, float64(color.g) / 255, float64(color.b) / 255})
	backgroundLuminance := relativeLuminance(background)
	if colorLuminance < backgroundLuminance {
		colorLuminance, backgroundLuminance = backgroundLuminance, colorLuminance
	}
	return (colorLuminance + 0.05) / (backgroundLuminance + 0.05)
}

func relativeLuminance(rgb [3]float64) float64 {
	linear := func(value float64) float64 {
		if value <= 0.04045 {
			return value / 12.92
		}
		return math.Pow((value+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(rgb[0]) + 0.7152*linear(rgb[1]) + 0.0722*linear(rgb[2])
}
