// SPDX-License-Identifier: MIT
package graphql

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
	onSuccess := p.Foreground
	if name == "dark" {
		onSuccess = p.Background
	}
	return fmt.Sprintf(`.graphiql-container.theme-%[1]s { background: %[2]s; color: %[3]s; }
.graphiql-container.theme-%[1]s .CodeMirror { background: %[2]s; color: %[3]s; }
.graphiql-container.theme-%[1]s .CodeMirror .cm-def { color: %[8]s; }
.graphiql-container.theme-%[1]s .CodeMirror .cm-string { color: %[6]s; }
.graphiql-container.theme-%[1]s .CodeMirror .cm-number { color: %[9]s; }
.graphiql-container.theme-%[1]s .CodeMirror .cm-property { color: %[8]s; }
.graphiql-container.theme-%[1]s .CodeMirror-gutters { background: %[4]s; border-inline-end: 1px solid %[5]s; }
.graphiql-container.theme-%[1]s .result-window { background: %[2]s; color: %[3]s; }
.graphiql-container.theme-%[1]s .graphiql-logo { background: %[4]s; color: %[3]s; }
.graphiql-container.theme-%[1]s .execute-button { background: %[6]s; color: %[7]s; }
.graphiql-container.theme-%[1]s .toolbar-button,
.graphiql-container.theme-%[1]s .graphiql-editor-tools-tabs > button { background: %[4]s; color: %[3]s; border: 1px solid %[5]s; }
.graphiql-container.theme-%[1]s a { color: %[8]s; text-decoration: underline; }
.graphiql-container.theme-%[1]s .cm-comment,
.graphiql-container.theme-%[1]s .graphiql-logo-link { background: %[4]s; color: %[8]s; }
.graphiql-container.theme-%[1]s input,
.graphiql-container.theme-%[1]s textarea,
.graphiql-container.theme-%[1]s select { background: %[4]s; color: %[3]s; border-color: %[5]s; }
`, name, p.Background, p.Foreground, p.SurfaceAlt, p.Border, p.Success, onSuccess, p.Info, p.Warning)
}
