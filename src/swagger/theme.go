// SPDX-License-Identifier: MIT
package swagger

import (
	"fmt"
	"net/http"

	"github.com/apimgr/vidveil/src/common/httputil"
	sharedtheme "github.com/apimgr/vidveil/src/common/theme"
)

// DetectTheme resolves a documentation theme preference from the request.
// The shared API-documentation templates use the same root theme classes and
// CSS custom properties as the rest of the server pages.
func DetectTheme(r *http.Request) string {
	if r != nil {
		if cookie, err := r.Cookie("theme"); err == nil {
			switch cookie.Value {
			case "dark", "light", "auto":
				return cookie.Value
			}
		}
		if value := httputil.QueryTextValue(r, "theme"); value == "dark" || value == "light" || value == "auto" {
			return value
		}
	}
	return "auto"
}

// ThemeClass returns the root class consumed by the shared documentation CSS.
func ThemeClass(r *http.Request) string {
	return "theme-" + DetectTheme(r)
}

// Palette returns the shared source-of-truth palette used by the CSS theme.
// Auto starts from dark; common.css applies the light palette through the
// prefers-color-scheme media query when the visitor's system requests it.
func Palette(name string) sharedtheme.ThemePalette {
	if name == "light" {
		return sharedtheme.ThemePaletteLight
	}
	return sharedtheme.ThemePaletteDark
}

// Stylesheet returns the generated third-party theme overrides. Palette values
// come exclusively from the shared project palette.
func Stylesheet() string {
	return stylesheetFor(sharedtheme.ThemePaletteDark, "dark") + stylesheetFor(sharedtheme.ThemePaletteLight, "light")
}

func stylesheetFor(p sharedtheme.ThemePalette, name string) string {
	onPrimary := p.Surface
	onError := p.Surface
	if name == "dark" {
		onPrimary = p.Background
		onError = p.Background
	}
	return fmt.Sprintf(`.swagger-ui.theme-%[1]s { background: %[2]s; color: %[3]s; }
.swagger-ui.theme-%[1]s .info .title,
.swagger-ui.theme-%[1]s .opblock-tag,
.swagger-ui.theme-%[1]s .servers-title,
.swagger-ui.theme-%[1]s .opblock-summary-description,
.swagger-ui.theme-%[1]s .markdown,
.swagger-ui.theme-%[1]s .markdown p,
.swagger-ui.theme-%[1]s .renderedMarkdown,
.swagger-ui.theme-%[1]s .renderedMarkdown p { color: %[3]s; }
.swagger-ui.theme-%[1]s a { color: %[5]s; text-decoration: underline; }
.swagger-ui.theme-%[1]s .opblock-summary-path a { color: %[3]s; }
.swagger-ui.theme-%[1]s .topbar { background: %[4]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-get { background: color-mix(in srgb, %[5]s 10%%, %[2]s); border-color: %[5]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-post { background: color-mix(in srgb, %[6]s 10%%, %[2]s); border-color: %[6]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-put { background: color-mix(in srgb, %[7]s 10%%, %[2]s); border-color: %[7]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-delete { background: color-mix(in srgb, %[8]s 10%%, %[2]s); border-color: %[8]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-get .opblock-summary-method { background: %[5]s; color: %[12]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-post .opblock-summary-method { background: %[6]s; color: %[12]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-put .opblock-summary-method { background: %[7]s; color: %[12]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-patch .opblock-summary-method { background: %[5]s; color: %[12]s; }
.swagger-ui.theme-%[1]s input,
.swagger-ui.theme-%[1]s textarea,
.swagger-ui.theme-%[1]s select { background: %[9]s; color: %[3]s; border: 1px solid %[10]s; }
.swagger-ui.theme-%[1]s .btn { background: %[11]s; color: %[12]s; }
.swagger-ui.theme-%[1]s .topbar .download-url-wrapper .download-url-button { background: %[11]s; color: %[12]s; }
.swagger-ui.theme-%[1]s .scheme-container { background: %[4]s; color: %[3]s; }
.swagger-ui.theme-%[1]s .scheme-container .servers-title,
.swagger-ui.theme-%[1]s .scheme-container .schemes > label { color: %[3]s; }
.swagger-ui.theme-%[1]s .opblock-summary-method,
.swagger-ui.theme-%[1]s .authorization__btn svg { color: %[12]s; }
.swagger-ui.theme-%[1]s .opblock-summary-method { background: %[11]s; }
.swagger-ui.theme-%[1]s .opblock.opblock-delete .opblock-summary-method { background: %[8]s; color: %[13]s; }
.swagger-ui.theme-%[1]s pre,
.swagger-ui.theme-%[1]s code,
.swagger-ui.theme-%[1]s .microlight,
.swagger-ui.theme-%[1]s .opblock-body pre.microlight,
.swagger-ui.theme-%[1]s .info small pre,
.swagger-ui.theme-%[1]s .version-stamp pre { background: %[4]s; color: %[3]s; }
`, name, p.Background, p.Foreground, p.SurfaceAlt, p.Info, p.Success, p.Warning, p.Error, p.Surface, p.Border, p.Primary, onPrimary, onError)
}
