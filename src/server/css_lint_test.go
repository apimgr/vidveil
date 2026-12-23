// SPDX-License-Identifier: MIT
package server

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/theme"
	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
)

var sharedCSSClasses = map[string]bool{
	"alert": true, "alert-title": true, "badge": true, "badge-debug": true,
	"banner-dock":       true,
	"badge-development": true, "badge-error": true, "badge-info": true,
	"badge-neutral": true, "badge-ok": true, "badge-production": true,
	"badge-warning": true, "breadcrumb": true, "btn": true, "btn-danger": true,
	"btn-ghost": true, "btn-icon": true, "btn-primary": true,
	"btn-secondary": true, "btn-sm": true, "btn-lg": true, "btn-xl": true,
	"btn--block": true, "check": true, "check-box": true, "check-label": true,
	"cluster": true, "code-block": true, "container": true, "container-sm": true,
	"container-md": true, "container-lg": true, "container-xl": true,
	"cookie-banner": true, "cookie-banner-content": true,
	"cookie-buttons": true, "cookie-message": true, "data-table": true,
	"empty-state": true, "empty-state-icon": true, "empty-state-message": true,
	"empty-state-title": true, "empty-state-lg": true, "empty-state-xl": true,
	"feature-list": true, "feature-enabled": true, "feature-disabled": true,
	"footer-i2p": true, "footer-onion": true, "form-actions": true,
	"preferences-reset-action": true,
	"form-group":               true, "form-group-error": true, "form-group-help": true,
	"form-group-label": true, "form-group--error": true,
	"form-group--success": true, "grid": true, "header": true,
	"hub-desc": true, "hub-item": true, "hub-link": true, "hub-list": true,
	"hub-title": true, "icon": true, "icon-sm": true, "icon-lg": true,
	"icon-xl": true, "icon-hero": true, "info-list": true,
	"info-label": true, "info-value": true, "input": true,
	"input-sm": true, "input-lg": true, "modal": true,
	"modal-actions": true, "modal-body": true, "nav-checkbox": true,
	"nav-close": true, "nav-link": true, "nav-links": true,
	"nav-overlay": true, "nav-panel": true, "nav-toggle": true,
	"page-header": true, "page-header--hero": true, "page-lead": true, "page-title": true,
	"policy-link": true, "section-card": true, "section-card-title": true,
	"section-card--flush": true, "site-banner": true,
	"site-banner-close": true, "site-banner-dismiss": true,
	"site-banner-error": true, "site-banner-icon": true,
	"site-banner-info": true, "site-banner-success": true,
	"site-banner-text": true, "site-banner-warning": true,
	"site-brand": true, "site-footer": true, "site-header": true,
	"site-header-actions": true, "site-header-link": true, "site-main": true, "skip-link": true,
	"stack": true, "table-wrapper": true, "text-center": true,
	"text-end": true, "text-mono": true, "text-muted": true,
	"text-start": true, "tile": true, "tile-icon": true, "tile-label": true,
	"tile-sm": true, "tile-lg": true, "tile-xl": true,
	"theme-dark": true, "theme-light": true, "theme-auto": true, "theme-button": true,
	"toast": true, "toast-close": true, "toast-container": true,
	"toast-icon": true, "toast-message": true, "toast-progress": true,
	"toggle": true, "toggle-help": true, "toggle-label": true,
	"toggle-thumb": true, "toggle-track": true, "toggle-sm": true,
	"toggle-lg": true, "visually-hidden": true,
	"mt-0": true, "mt-1": true, "mt-2": true, "mt-3": true,
	"mt-4": true, "mt-6": true, "mt-8": true,
	"mb-0": true, "mb-1": true, "mb-2": true, "mb-3": true,
	"mb-4": true, "mb-6": true, "mb-8": true,
	"gap-1": true, "gap-2": true, "gap-3": true, "gap-4": true, "gap-6": true,
	"admin-footer": true, "api-token": true, "avatar": true,
	"btn-accept": true, "btn-decline": true, "copy-btn": true,
	"copy-icon": true,
	"copy-text": true, "copy-value": true, "dropdown-item": true,
	"hash": true, "i2p-address": true, "ip-address": true,
	"long-string":    true,
	"monospace-data": true, "node-list": true,
	"notification-bell": true, "onion-address": true, "profile-menu": true,
	"spinner": true, "stats-grid": true, "status": true,
	"status-banner": true, "status-error": true, "status-info": true,
	"status-neutral": true, "status-ok": true, "status-text": true,
	"status-warning": true, "theme-toggle-form": true,
	"uuid": true, "sidebar": true,
	"search-form--lead": true, "search-form-row": true, "search-form-input": true,
	"swagger-ui": true, "opblock": true, "scheme-container": true,
	"model-box": true, "info": true, "title": true, "opblock-tag": true,
	"parameter__name": true, "response-col_status": true, "topbar": true,
	"graphiql-container": true,
}

var classPattern = regexp.MustCompile(`\.([A-Za-z_][A-Za-z0-9_-]*)`)
var idPattern = regexp.MustCompile(`#([A-Za-z_][A-Za-z0-9_-]*)`)
var tagPattern = regexp.MustCompile(`(?:^|[\s>+~])([A-Za-z][A-Za-z0-9_-]*)`)
var dimensionPattern = regexp.MustCompile(`(?i)(?:^|[\s,(])(?:-?[0-9]*\.?[0-9]+)(?:px|rem|em|vh|vw|ch|%|s|ms)(?:$|[\s,)])`)
var colorPattern = regexp.MustCompile(`(?i)(#[0-9a-f]{3,8}\b|\b(?:rgb|rgba|hsl|hsla|color)\s*\(|\b(?:black|white|red|blue|green|transparent)\b)`)
var breakpointPattern = regexp.MustCompile(`(?m)^([\t ]*)@media\s*\(\s*(min|max)-width:\s*([0-9]+)px\s*\)`)
var projectCSSClasses = map[string]bool{}
var projectCSSBlocks = map[string]bool{}

type cssLintContext struct {
	layerStack []string
	nameStack  []string
	layer      string
	selectors  []string
}

func TestEmbeddedProjectStylesheetsFollowCSSArchitecture(t *testing.T) {
	loadProjectCSSCatalog(t)
	styles, err := fs.Sub(embeddedFS, "static/css")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	if err := fs.WalkDir(styles, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".css") && !excludedThemeStylesheet(path) && !strings.HasPrefix(path, "vendor/") {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("embedded static/css contains no project stylesheets")
	}
	for _, name := range files {
		name := name
		t.Run(name, func(t *testing.T) {
			body, err := fs.ReadFile(styles, name)
			if err != nil {
				t.Fatal(err)
			}
			for _, issue := range lintStylesheet(body) {
				t.Error(issue)
			}
		})
	}
}

func TestPublicFormPagesUseCanonicalButtonVariants(t *testing.T) {
	paths := []string{
		"template/page/age-verify.tmpl",
		"template/nojs/age-verify.tmpl",
		"template/page/preferences.tmpl",
		"template/nojs/preferences.tmpl",
	}
	for _, path := range paths {
		body, err := embeddedFS.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		classes := regexp.MustCompile(`class="([^"]+)"`).FindAllStringSubmatch(string(body), -1)
		for _, attribute := range classes {
			for _, className := range strings.Fields(attribute[1]) {
				switch className {
				case "btn-yes", "btn-no", "btn-danger--outline", "primary", "secondary":
					t.Errorf("%s uses non-canonical button class %q", path, className)
				}
			}
		}
		buttons := regexp.MustCompile(`(?is)<(?:button|a)\b[^>]*\bclass="([^"]+)"[^>]*>`).FindAllStringSubmatch(string(body), -1)
		for _, button := range buttons {
			classes := strings.Fields(button[1])
			hasBase := false
			hasVariant := false
			for _, className := range classes {
				hasBase = hasBase || className == "btn"
				switch className {
				case "btn-primary", "btn-secondary", "btn-danger", "btn-ghost", "btn-icon":
					hasVariant = true
				}
			}
			if hasVariant && !hasBase {
				t.Errorf("%s has a button variant without the .btn base class: %q", path, button[1])
			}
		}
	}
}

func TestFavoritesClearPopoverIsHiddenUntilOpened(t *testing.T) {
	body, err := embeddedFS.ReadFile("static/css/public.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(body)
	for _, rule := range []string{
		".favorites-clear-popover {\n    display: none;",
		".favorites-clear-popover[popover]:popover-open {\n    display: flex;",
	} {
		if !strings.Contains(css, rule) {
			t.Errorf("public.css is missing popover visibility rule %q", rule)
		}
	}
}

func TestHomepageMarkupClassesHaveStyles(t *testing.T) {
	styles, err := fs.Sub(embeddedFS, "static/css")
	if err != nil {
		t.Fatal(err)
	}
	var cssClasses = map[string]bool{}
	if err := fs.WalkDir(styles, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".css") || strings.HasPrefix(path, "vendor/") || excludedThemeStylesheet(path) {
			return walkErr
		}
		body, err := fs.ReadFile(styles, path)
		if err != nil {
			return err
		}
		for _, match := range classPattern.FindAllStringSubmatch(string(body), -1) {
			cssClasses[match[1]] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	classAttribute := regexp.MustCompile(`class="([^"]+)"`)
	for _, path := range []string{"template/page/index.tmpl", "template/nojs/home.tmpl"} {
		body, err := fs.ReadFile(embeddedFS, path)
		if err != nil {
			t.Fatal(err)
		}
		mainStart := strings.Index(string(body), `<main`)
		mainEnd := strings.Index(string(body), `</main>`)
		if mainStart < 0 || mainEnd < mainStart {
			t.Fatalf("%s has no homepage main element", path)
		}
		main := string(body[mainStart : mainEnd+len(`</main>`)])
		for _, attribute := range classAttribute.FindAllStringSubmatch(main, -1) {
			for _, className := range strings.Fields(attribute[1]) {
				if className == "badge-{{.Badge.Status}}" {
					for _, status := range []string{"ok", "info", "warning", "neutral"} {
						if !cssClasses["badge-"+status] {
							t.Errorf("%s has no stylesheet rule for badge status %q", path, status)
						}
					}
					continue
				}
				if strings.HasPrefix(className, "page-") || cssClasses[className] {
					continue
				}
				t.Errorf("%s uses homepage class %q without a stylesheet rule", path, className)
			}
		}
	}
}

func loadProjectCSSCatalog(t *testing.T) {
	t.Helper()
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve CSS conformance test source path")
	}
	ideaPath := filepath.Join(filepath.Dir(sourceFile), "..", "..", "IDEA.md")
	idea, err := os.ReadFile(ideaPath)
	if err != nil {
		t.Fatalf("read project UI component catalog: %v", err)
	}
	projectCSSClasses = map[string]bool{}
	projectCSSBlocks = map[string]bool{}
	section := false
	rowPattern := regexp.MustCompile(`\|([^|]*)\|([^|]*)\|([^|]*)\|([^|]*)\|`)
	for _, line := range strings.Split(string(idea), "\n") {
		if strings.HasPrefix(line, "### ") || strings.HasPrefix(line, "## ") {
			section = strings.TrimSpace(line) == "### UI components"
			continue
		}
		if !section {
			continue
		}
		columns := rowPattern.FindStringSubmatch(line)
		if len(columns) != 5 || strings.Contains(columns[1], "---") {
			continue
		}
		classes := classPattern.FindAllStringSubmatch(strings.Join(columns[1:], " "), -1)
		for _, class := range classes {
			projectCSSClasses[class[1]] = true
		}
		blocks := classPattern.FindAllStringSubmatch(columns[2], -1)
		if len(blocks) > 0 {
			projectCSSBlocks[blocks[0][1]] = true
		}
	}
	if len(projectCSSClasses) == 0 {
		t.Fatal("IDEA.md ### UI components must declare the project's CSS classes")
	}
}

func excludedThemeStylesheet(path string) bool {
	base := path[strings.LastIndex(path, "/")+1:]
	return base == "swagger-theme.css" || base == "graphql-theme.css" || base == "runtime.css"
}

func lintStylesheet(body []byte) []string {
	issues := lintBreakpoints(body)
	parser := css.NewParser(parse.NewInputString(string(body)), false)
	ctx := cssLintContext{}
	for {
		grammar, _, data := parser.Next()
		if grammar == css.ErrorGrammar {
			if err := parser.Err(); err != nil && err != io.EOF {
				issues = append(issues, "CSS parse error: "+err.Error())
			} else if parser.HasParseError() {
				issues = append(issues, "CSS parser reported malformed input")
			}
			break
		}
		switch grammar {
		case css.BeginAtRuleGrammar:
			atRule := cssGrammarText(data, parser.Values())
			ctx.nameStack = append(ctx.nameStack, atRule)
			ctx.layerStack = append(ctx.layerStack, ctx.layer)
			if strings.HasPrefix(strings.ToLower(atRule), "@layer") {
				ctx.layer = strings.TrimSpace(strings.TrimPrefix(atRule, "@layer"))
			}
		case css.EndAtRuleGrammar:
			if n := len(ctx.nameStack); n > 0 {
				ctx.nameStack = ctx.nameStack[:n-1]
			}
			if n := len(ctx.layerStack); n > 0 {
				ctx.layer = ctx.layerStack[n-1]
				ctx.layerStack = ctx.layerStack[:n-1]
			}
		case css.BeginRulesetGrammar:
			selector := cssGrammarText(data, parser.Values())
			ctx.selectors = append(ctx.selectors, selector)
			if strings.TrimSpace(ctx.layer) == "" {
				issues = append(issues, "unlayered selector: "+strings.TrimSpace(selector))
			}
			issues = append(issues, lintSelector(selector, ctx.layer)...)
		case css.EndRulesetGrammar:
			if n := len(ctx.selectors); n > 0 {
				ctx.selectors = ctx.selectors[:n-1]
			}
		case css.DeclarationGrammar, css.CustomPropertyGrammar:
			property := strings.ToLower(strings.TrimSpace(string(data)))
			value := cssValuesText(parser.Values())
			selector := ""
			if n := len(ctx.selectors); n > 0 {
				selector = ctx.selectors[n-1]
			}
			issues = append(issues, lintDeclaration(property, value, selector, ctx.layer, ctx.nameStack)...)
		}
	}
	return issues
}

func lintBreakpoints(body []byte) []string {
	var issues []string
	lines := strings.Split(string(body), "\n")
	for lineIndex, line := range lines {
		match := breakpointPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		lineNumber := lineIndex + 1
		if match[2] != "min" {
			issues = append(issues, fmt.Sprintf("line %d: breakpoint must use min-width", lineNumber))
		}
		breakpoint := match[3]
		name, valid := map[string]string{"640": "sm", "768": "md", "1024": "lg", "1280": "xl"}[breakpoint]
		if !valid {
			issues = append(issues, fmt.Sprintf("line %d: unsupported viewport breakpoint %spx", lineNumber, breakpoint))
			continue
		}
		if lineIndex == 0 || strings.TrimSpace(lines[lineIndex-1]) != "/* "+name+" */" {
			issues = append(issues, fmt.Sprintf("line %d: breakpoint %s must be named in the preceding comment", lineNumber, name))
		}
	}
	return issues
}

func cssGrammarText(data []byte, values []css.Token) string {
	var result strings.Builder
	result.Write(data)
	for _, value := range values {
		result.Write(value.Data)
	}
	return result.String()
}

func cssValuesText(values []css.Token) string {
	var result strings.Builder
	for _, value := range values {
		result.Write(value.Data)
	}
	return result.String()
}

func lintSelector(selector, layer string) []string {
	var issues []string
	for _, part := range strings.Split(selector, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if externalThemeSelector(part) {
			continue
		}
		if idPattern.MatchString(part) {
			issues = append(issues, "ID selector: "+part)
		}
		if layer == "components" {
			ids, classes, elements := selectorSpecificity(part)
			if ids > 0 || classes > 4 || elements > 1 {
				issues = append(issues, "components selector exceeds specificity (0,4,1): "+part)
			}
		}
		issues = append(issues, lintDescendantSubject(part)...)
		for _, match := range classPattern.FindAllStringSubmatch(part, -1) {
			className := match[1]
			if !knownCSSClass(className) {
				issues = append(issues, "class is not in the component catalog, primitives, utilities, or page hooks: ."+className)
			}
		}
	}
	return issues
}

func knownCSSClass(className string) bool {
	return sharedCSSClasses[className] || projectCSSClasses[className] || strings.HasPrefix(className, "page-") || regexp.MustCompile(`^is-[a-z][a-z0-9-]*$`).MatchString(className)
}

func selectorSpecificity(selector string) (ids, classes, elements int) {
	selector = stripCSSFunction(selector, "where")
	ids = len(idPattern.FindAllString(selector, -1))
	classes = len(classPattern.FindAllString(selector, -1))
	classes += strings.Count(selector, "[")
	selector = regexp.MustCompile(`\[[^\]]*\]|#[A-Za-z_][A-Za-z0-9_-]*|\.[A-Za-z_][A-Za-z0-9_-]*`).ReplaceAllString(selector, " ")
	pseudo := regexp.MustCompile(`:{1,2}[A-Za-z_-][A-Za-z0-9_-]*(?:\([^)]*\))?`)
	for _, match := range pseudo.FindAllString(selector, -1) {
		if strings.HasPrefix(match, "::") {
			elements++
		} else if !strings.HasPrefix(match, ":where(") {
			classes++
		}
	}
	selector = pseudo.ReplaceAllString(selector, " ")
	for _, match := range tagPattern.FindAllStringSubmatch(selector, -1) {
		if match[1] != "" && match[1] != "from" && match[1] != "to" {
			elements++
		}
	}
	return ids, classes, elements
}

func stripCSSFunction(selector, name string) string {
	pattern := regexp.MustCompile(`:` + regexp.QuoteMeta(name) + `\([^)]*\)`)
	return pattern.ReplaceAllString(selector, "")
}

func lintDescendantSubject(selector string) []string {
	var issues []string
	if externalThemeSelector(selector) {
		return issues
	}
	for _, part := range strings.Split(selector, ",") {
		part = strings.TrimSpace(part)
		fields := strings.Fields(regexp.MustCompile(`[>+~]`).ReplaceAllString(part, " "))
		if len(fields) < 2 {
			continue
		}
		parent := fields[len(fields)-2]
		subject := fields[len(fields)-1]
		if !regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*(?::|$)`).MatchString(subject) {
			continue
		}
		tag := strings.ToLower(strings.SplitN(subject, ":", 2)[0])
		if classPattern.MatchString(parent) && !bareElementAllowed(parent, tag) {
			issues = append(issues, "bare element descendant under generic or foreign component class: "+part)
		}
	}
	return issues
}

func externalThemeSelector(selector string) bool {
	for _, className := range []string{".swagger-ui", ".opblock", ".scheme-container", ".model-box", ".graphiql-container"} {
		if strings.Contains(selector, className) {
			return true
		}
	}
	return false
}

func bareElementAllowed(parent, tag string) bool {
	allowed := map[string]map[string]bool{
		".site-footer": {"a": true},
		".info-list":   {"dt": true, "dd": true},
		".data-table":  {"th": true, "td": true},
		".toggle":      {"input": true, "label": true},
		".code-block":  {"pre": true},
	}
	for component, tags := range allowed {
		if strings.Contains(parent, component) && tags[tag] {
			return true
		}
	}
	for component := range projectCSSBlocks {
		if strings.Contains(parent, "."+component) && (tag == "dt" || tag == "dd" || tag == "th" || tag == "td" || tag == "pre" || tag == "input" || tag == "label") {
			return true
		}
	}
	return false
}

func lintDeclaration(property, value, selector, layer string, atRules []string) []string {
	var issues []string
	lowerValue := strings.ToLower(value)
	if strings.Contains(lowerValue, "!important") && !importantExempt(atRules) {
		issues = append(issues, "!important outside print or reduced-motion rules in "+selector)
	}
	if layer != "tokens" {
		colorValue := regexp.MustCompile(`(?i)var\([^()]*\)`).ReplaceAllString(value, "")
		colorValue = regexp.MustCompile(`(?i)color-mix\([^)]*\)`).ReplaceAllString(colorValue, "")
		if colorPattern.MatchString(colorValue) && property != "content" {
			issues = append(issues, "literal color outside tokens layer in "+selector+": "+property+": "+value)
		}
		if tokenBoundProperty(property) && !tokenBoundValue(strings.TrimSpace(strings.TrimSuffix(lowerValue, "!important"))) {
			issues = append(issues, "literal value outside tokens layer in "+selector+": "+property+": "+value)
		}
	}
	if physicalProperty(property) {
		issues = append(issues, "physical directional property instead of a logical property in "+selector+": "+property)
	}
	if property == "text-align" && (strings.Contains(lowerValue, "left") || strings.Contains(lowerValue, "right")) {
		issues = append(issues, "physical text alignment instead of start/end in "+selector)
	}
	if property == "float" && (lowerValue == "left" || lowerValue == "right") {
		issues = append(issues, "physical float instead of inline-start/inline-end in "+selector)
	}
	return issues
}

func importantExempt(atRules []string) bool {
	for _, atRule := range atRules {
		lower := strings.ToLower(atRule)
		if strings.Contains(lower, "@media print") || strings.Contains(lower, "prefers-reduced-motion") {
			return true
		}
	}
	return false
}

func tokenBoundProperty(property string) bool {
	return property == "font-size" || property == "margin" || strings.HasPrefix(property, "margin-") ||
		property == "padding" || strings.HasPrefix(property, "padding-") || property == "gap" ||
		property == "row-gap" || property == "column-gap" || property == "border-radius" ||
		strings.HasSuffix(property, "-radius")
}

func tokenBoundValue(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	value = regexp.MustCompile(`!important\s*$`).ReplaceAllString(value, "")
	if value == "" {
		return true
	}
	if strings.Contains(value, "var(") || strings.Contains(value, "env(") {
		literal := regexp.MustCompile(`(?i)(?:var|env)\([^()]*\)`).ReplaceAllString(value, "")
		return !dimensionPattern.MatchString(literal)
	}
	for _, token := range strings.FieldsFunc(value, func(r rune) bool { return r == ' ' || r == '\t' || r == ',' || r == '/' }) {
		switch token {
		case "0", "auto", "inherit", "initial", "unset", "none", "normal":
			continue
		}
		return false
	}
	return true
}

func physicalProperty(property string) bool {
	if property == "inset" {
		return true
	}
	if property == "overflow-x" || property == "overflow-y" {
		return false
	}
	for _, suffix := range []string{"-left", "-right", "-top", "-bottom"} {
		if strings.HasSuffix(property, suffix) {
			return true
		}
	}
	switch property {
	case "left", "right", "top", "bottom":
		return true
	default:
		return false
	}
}

func TestCommonCSSPaletteMatchesGoPalette(t *testing.T) {
	body, err := embeddedFS.ReadFile("static/css/common.css")
	if err != nil {
		t.Fatal(err)
	}
	declarations, err := commonThemeDeclarations(body)
	if err != nil {
		t.Fatal(err)
	}
	dark := theme.ThemePaletteDark
	roles := []paletteRole{
		{"Background", "--color-bg", dark.Background},
		{"Foreground", "--color-text", dark.Foreground},
		{"Primary", "--color-primary", dark.Primary},
		{"Secondary", "--color-secondary", dark.Secondary},
		{"Accent", "--color-accent", dark.Accent},
		{"Success", "--color-success", dark.Success},
		{"Warning", "--color-warning", dark.Warning},
		{"Error", "--color-error", dark.Error},
		{"Info", "--color-info", dark.Info},
		{"Surface", "--color-bg-card", dark.Surface},
		{"SurfaceAlt", "--color-bg-secondary", dark.SurfaceAlt},
		{"Border", "--color-border", dark.Border},
		{"Muted", "--color-muted", dark.Muted},
	}
	assertPalette := func(themeName string, values map[string]string, palette []paletteRole) {
		t.Helper()
		for _, role := range palette {
			if got := values[role.token]; got != role.value {
				t.Errorf("%s palette %s (%s) = %q, want Go ThemePalette value %q", themeName, role.name, role.token, got, role.value)
			}
		}
	}
	assertPalette("dark", declarations["dark"], roles)
	light := theme.ThemePaletteLight
	lightRoles := make([]paletteRole, len(roles))
	copy(lightRoles, roles)
	lightValues := []string{
		light.Background, light.Foreground, light.Primary, light.Secondary,
		light.Accent, light.Success, light.Warning, light.Error,
		light.Info, light.Surface, light.SurfaceAlt, light.Border, light.Muted,
	}
	for i := range lightRoles {
		lightRoles[i].value = lightValues[i]
	}
	assertPalette("light", declarations["light"], lightRoles)
}

func TestFooterLinksMeetRequiredTouchTarget(t *testing.T) {
	body, err := embeddedFS.ReadFile("static/css/components.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(body)
	ruleStart := strings.Index(css, ".site-footer a {")
	if ruleStart < 0 {
		t.Fatal("components.css is missing the required .site-footer a rule")
	}
	ruleEnd := strings.Index(css[ruleStart:], "}")
	if ruleEnd < 0 {
		t.Fatal("components.css has an unterminated .site-footer a rule")
	}
	rule := css[ruleStart : ruleStart+ruleEnd]
	for _, declaration := range []string{
		"display: inline-block;",
		"min-height: var(--size-md);",
		"line-height: var(--size-md);",
	} {
		if !strings.Contains(rule, declaration) {
			t.Errorf(".site-footer a rule is missing %q", declaration)
		}
	}
}

type paletteRole struct {
	name  string
	token string
	value string
}

func commonThemeDeclarations(body []byte) (map[string]map[string]string, error) {
	result := map[string]map[string]string{"dark": {}, "light": {}}
	parser := css.NewParser(parse.NewInputString(string(body)), false)
	var ruleStack []string
	for {
		grammar, _, data := parser.Next()
		if grammar == css.ErrorGrammar {
			if err := parser.Err(); err != nil && err != io.EOF {
				return nil, err
			}
			if parser.HasParseError() {
				return nil, io.ErrUnexpectedEOF
			}
			return result, nil
		}
		switch grammar {
		case css.BeginRulesetGrammar:
			ruleStack = append(ruleStack, cssGrammarText(data, parser.Values()))
		case css.EndRulesetGrammar:
			if len(ruleStack) > 0 {
				ruleStack = ruleStack[:len(ruleStack)-1]
			}
		case css.DeclarationGrammar, css.CustomPropertyGrammar:
			if len(ruleStack) == 0 {
				continue
			}
			selector := strings.TrimSpace(ruleStack[len(ruleStack)-1])
			themeName := ""
			if selector == ":root" {
				themeName = "dark"
			} else if strings.Contains(selector, "html.theme-light") {
				themeName = "light"
			}
			if themeName == "" {
				continue
			}
			property := strings.TrimSpace(string(data))
			if strings.HasPrefix(property, "--color-") {
				result[themeName][property] = strings.TrimSpace(cssValuesText(parser.Values()))
			}
		}
	}
}
