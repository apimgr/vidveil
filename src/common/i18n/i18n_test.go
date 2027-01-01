// SPDX-License-Identifier: MIT
// AI.md PART 30: I18N & A11Y - Internationalization Tests
package i18n

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNew(t *testing.T) {
	translator := newTranslator()

	if translator == nil {
		t.Fatal("New() returned nil")
	}

	if translator.fallback != "en" {
		t.Errorf("Expected default fallback 'en', got '%s'", translator.fallback)
	}
}

func TestTranslate(t *testing.T) {
	translator := newTranslator()

	// Test existing key
	result := translator.Translate("en", "nav.home")
	if result == "" || result == "nav.home" {
		t.Errorf("Expected translation for 'nav.home', got '%s'", result)
	}

	// Test missing key returns key itself
	result = translator.Translate("en", "nonexistent.key")
	if result != "nonexistent.key" {
		t.Errorf("Expected 'nonexistent.key' for missing translation, got '%s'", result)
	}
}

func TestHelpFAQRecentSearchJavascriptCopy(t *testing.T) {
	got := newTranslator().Translate("en", "help.faq_js_a")
	want := "Search and preferences work without JavaScript. Recent searches are stored in this browser and require JavaScript."
	if got != want {
		t.Fatalf("help FAQ JavaScript copy = %q, want %q", got, want)
	}
}

func TestRootCLIHelpIdentifiesScreenReaderPath(t *testing.T) {
	got := newTranslator().Translate("en", "cli.help.root")
	for _, want := range []string{"For screen-reader access, run a CLI command", "the full-screen TUI is not a screen-reader interface"} {
		if !strings.Contains(got, want) {
			t.Errorf("root CLI help is missing %q", want)
		}
	}
}

func TestTranslateFormat(t *testing.T) {
	translator := newTranslator()

	// Test named translation interpolation with time.minutes.
	result := translator.TranslateFormat("en", "time.minutes", "count", 42)
	if result == "" {
		t.Error("Expected formatted translation, got empty string")
	}

	// Should contain the number
	if result != "42 minutes ago" {
		t.Errorf("expected named placeholder replacement, got %q", result)
	}
	if got := translator.TranslateFormat("en", "time.minutes", 42); got != "{count} minutes ago" {
		t.Errorf("odd interpolation arguments should leave translation unchanged, got %q", got)
	}
	if got := translator.TranslateFormat("en", "time.minutes", map[string]string{"count": "7"}); got != "7 minutes ago" {
		t.Errorf("named interpolation map failed, got %q", got)
	}
}

func TestParseAcceptLanguage(t *testing.T) {
	tests := []struct {
		header   string
		expected []string
	}{
		{"en-US,en;q=0.9", []string{"en-us", "en"}},
		{"en", []string{"en"}},
		{"fr-FR,fr;q=0.9,en;q=0.8", []string{"fr-fr", "fr", "en"}},
		{"de-DE", []string{"de-de"}},
		{"fr;q=0.3,de;q=0.8,en;q=0", []string{"de", "fr"}},
		{"", nil},
	}

	for _, tt := range tests {
		t.Run(tt.header, func(t *testing.T) {
			result := parseAcceptLanguage(tt.header)
			if len(tt.expected) == 0 && len(result) != 0 {
				t.Errorf("parseAcceptLanguage(%q) = %v, want empty", tt.header, result)
			}
			if len(tt.expected) > 0 && len(result) == 0 {
				t.Errorf("parseAcceptLanguage(%q) returned empty, want %v", tt.header, tt.expected)
			}
			if len(result) != len(tt.expected) {
				t.Errorf("parseAcceptLanguage(%q) = %v, want %v", tt.header, result, tt.expected)
			} else {
				for i := range result {
					if result[i] != tt.expected[i] {
						t.Errorf("parseAcceptLanguage(%q) = %v, want %v", tt.header, result, tt.expected)
						break
					}
				}
			}
		})
	}
}

func TestAvailableLocales(t *testing.T) {
	translator := newTranslator()

	locales := translator.AvailableLocales()

	if len(locales) == 0 {
		t.Error("Expected at least one available locale")
	}

	// English should always be available
	found := false
	for _, locale := range locales {
		if locale == "en" {
			found = true
			break
		}
	}

	if !found {
		t.Error("English should be available")
	}
}

func TestLanguageRegistryMatchesEmbeddedLocales(t *testing.T) {
	locales := newTranslator().AvailableLocales()
	translator := newTranslator()
	if len(locales) != len(SupportedLanguageRegistry) {
		t.Fatalf("embedded locales = %v, registry has %d entries", locales, len(SupportedLanguageRegistry))
	}
	for _, locale := range locales {
		if _, ok := LocaleInfoFor(locale); !ok {
			t.Errorf("embedded locale %q is missing registry metadata", locale)
		}
	}
	for _, info := range SupportedLanguageRegistry {
		if !translator.HasLocale(info.Code) {
			t.Errorf("registry locale %q has no embedded locale file", info.Code)
		}
		if info.NativeName == "" || (info.Direction != "ltr" && info.Direction != "rtl") || len(info.PluralCategories) == 0 {
			t.Errorf("incomplete locale registry entry: %#v", info)
		}
	}
}

func TestConfiguredAvailableLocalesRestrictRequestMatching(t *testing.T) {
	translator := newTranslator()
	translator.SetAvailableLocales([]string{"en", "fr"})
	request := httptest.NewRequest(http.MethodGet, "/?lang=ja", nil)
	if got := translator.GetLocale(request); got != DefaultLocale {
		t.Fatalf("disabled query locale = %q, want English fallback", got)
	}
	if got := translator.AvailableLocales(); len(got) != 2 || got[0] != "en" || got[1] != "fr" {
		t.Fatalf("configured locales = %#v, want [en fr]", got)
	}
}

func TestMiddleware(t *testing.T) {
	translator := newTranslator()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Get locale from request context (set by middleware per AI.md PART 30)
		locale := LocaleFromContext(r.Context())
		if locale == "" {
			t.Error("locale not set in context by middleware")
		}
		w.WriteHeader(http.StatusOK)
	})

	middleware := translator.Middleware(handler)

	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Accept-Language", "en-US")
	rr := httptest.NewRecorder()

	middleware.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", rr.Code)
	}
}

func TestTemplateFunc(t *testing.T) {
	translator := newTranslator()

	fn := translator.TemplateFunc("en")

	if fn == nil {
		t.Fatal("TemplateFunc() returned nil")
	}

	// Test the function
	result := fn("nav.home")
	if result == "" || result == "nav.home" {
		t.Errorf("Expected translation, got '%s'", result)
	}
}

func TestTranslationKeys(t *testing.T) {
	translator := newTranslator()

	// Test common keys that should exist
	keys := []string{
		"nav.home",
		"nav.search",
		"nav.preferences",
		"nav.about",
		"search.placeholder",
		"search.button",
		"footer.powered",
		"action.submit",
		"action.cancel",
		"status.loading",
		"error.generic",
	}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			result := translator.Translate("en", key)
			if result == key {
				t.Errorf("Translation missing for key '%s'", key)
			}
		})
	}
}

func TestReferencedTranslationKeysExistInEnglish(t *testing.T) {
	_, testFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate i18n test source")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(testFile), "../../.."))
	srcRoot := filepath.Join(root, "src")

	data, err := os.ReadFile(filepath.Join(filepath.Dir(testFile), "locales", "en.json"))
	if err != nil {
		t.Fatalf("read English locale: %v", err)
	}
	var english map[string]json.RawMessage
	if err := json.Unmarshal(data, &english); err != nil {
		t.Fatalf("parse English locale: %v", err)
	}

	keyPattern := regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*(\.[A-Za-z][A-Za-z0-9_-]*)+$`)
	jsCallPattern := regexp.MustCompile(`(\b(t|translate|Translate)\s*|\bi18n\.(t|translate|Translate)\s*)\(\s*["']([A-Za-z][A-Za-z0-9_.-]*)["']`)
	templatePattern := regexp.MustCompile(`\{\{[- ]*t\s+"([A-Za-z][A-Za-z0-9_.-]*)"`)
	references := make(map[string][]string)
	add := func(key, source string) {
		if keyPattern.MatchString(key) {
			references[key] = append(references[key], source)
		}
	}
	walkErr := filepath.WalkDir(srcRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "vendor", "node_modules", "generated", "gen":
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || strings.Contains(filepath.ToSlash(path), "/vendor/") || strings.Contains(filepath.ToSlash(path), "/generated/") {
			return nil
		}
		ext := filepath.Ext(path)
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		switch ext {
		case ".go":
			if strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return fmt.Errorf("parse %s: %w", rel, err)
			}
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) < 2 {
					return true
				}
				name := ""
				switch fn := call.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				}
				switch name {
				case "Translate", "TranslateFormat", "TranslatePlural", "TranslatePluralFormat":
					if literal, ok := call.Args[1].(*ast.BasicLit); ok && literal.Kind == token.STRING {
						if key, err := strconv.Unquote(literal.Value); err == nil {
							add(key, rel)
						}
					}
				}
				return true
			})
		case ".rs":
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range jsCallPattern.FindAllSubmatch(content, -1) {
				add(string(match[4]), rel)
			}
		case ".js":
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range jsCallPattern.FindAllSubmatch(content, -1) {
				add(string(match[4]), rel)
			}
		case ".tmpl", ".html", ".gotmpl", ".gohtml":
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range templatePattern.FindAllSubmatch(content, -1) {
				add(string(match[1]), rel)
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("scan translation references: %v", walkErr)
	}

	keys := make([]string, 0, len(references))
	for key := range references {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, exists := english[key]; !exists {
			sort.Strings(references[key])
			t.Errorf("translation key %q referenced by %s is missing from en.json", key, strings.Join(references[key], ", "))
		}
	}
}

func TestHasLocale(t *testing.T) {
	translator := newTranslator()

	if !translator.HasLocale("en") {
		t.Error("Should have 'en' locale")
	}

	if translator.HasLocale("nonexistent") {
		t.Error("Should not have 'nonexistent' locale")
	}
}

func TestAddTranslation(t *testing.T) {
	translator := newTranslator()

	translator.AddTranslation("en", "test.key", "Test Value")

	result := translator.Translate("en", "test.key")
	if result != "Test Value" {
		t.Errorf("Expected 'Test Value', got '%s'", result)
	}
}

func TestGetLocale(t *testing.T) {
	translator := newTranslator()

	// Test with Accept-Language header
	req := httptest.NewRequest("GET", "/test", nil)
	req.Header.Set("Accept-Language", "en-US")

	locale := translator.GetLocale(req)
	if locale != "en" {
		t.Errorf("Expected 'en', got '%s'", locale)
	}

	// Test with lang query param
	req2 := httptest.NewRequest("GET", "/test?lang=en", nil)
	locale2 := translator.GetLocale(req2)
	if locale2 != "en" {
		t.Errorf("Expected 'en', got '%s'", locale2)
	}
}

func TestGlobalTranslator(t *testing.T) {
	// Test the global convenience functions
	result := Translate("en", "nav.home")
	if result == "" || result == "nav.home" {
		t.Errorf("Translate() should return translation, got '%s'", result)
	}

	result2 := TranslateFormat("en", "time.minutes", "count", 5)
	if result2 == "" || result2 == "time.minutes" {
		t.Errorf("TranslateFormat() should return formatted translation, got '%s'", result2)
	}
}

// TestDirection covers Direction() for all RTL locales, LTR locales, subtags, and empty input.
func TestDirection(t *testing.T) {
	tests := []struct {
		locale string
		want   string
	}{
		// RTL base locales
		{"ar", "rtl"},
		// The supported registry currently contains Arabic as its only RTL locale.
		{"fa", "ltr"},
		{"he", "ltr"},
		{"ur", "ltr"},
		{"ps", "ltr"},
		{"sd", "ltr"},
		{"yi", "ltr"},
		// RTL with subtag (hyphen separator)
		{"ar-SA", "rtl"},
		{"he-IL", "ltr"},
		// RTL with underscore separator
		{"fa_IR", "ltr"},
		// LTR locales
		{"en", "ltr"},
		{"fr", "ltr"},
		{"de", "ltr"},
		{"zh", "ltr"},
		{"ja", "ltr"},
		{"es", "ltr"},
		// LTR with subtag
		{"en-US", "ltr"},
		// Mixed case normalised
		{"AR", "rtl"},
		{"HE-IL", "ltr"},
		// Empty input
		{"", "ltr"},
	}

	for _, tt := range tests {
		t.Run(tt.locale, func(t *testing.T) {
			got := Direction(tt.locale)
			if got != tt.want {
				t.Errorf("Direction(%q) = %q, want %q", tt.locale, got, tt.want)
			}
		})
	}
}

// TestDetectLocale covers DetectLocale() priority: query param > cookie > Accept-Language > default.
func TestDetectLocale(t *testing.T) {
	t.Run("query_param_wins", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/?lang=FR", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "de"})
		req.Header.Set("Accept-Language", "ja")
		got := DetectLocale(req)
		if got != "fr" {
			t.Errorf("DetectLocale() with ?lang=FR = %q, want %q", got, "fr")
		}
	})

	t.Run("cookie_wins_over_header", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "DE"})
		req.Header.Set("Accept-Language", "ja")
		got := DetectLocale(req)
		if got != "de" {
			t.Errorf("DetectLocale() with cookie=DE = %q, want %q", got, "de")
		}
	})

	t.Run("accept_language_first_tag", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Language", "FR-FR,fr;q=0.9,en;q=0.8")
		got := DetectLocale(req)
		if got != "fr" {
			t.Errorf("DetectLocale() Accept-Language = %q, want %q", got, "fr")
		}
	})

	t.Run("accept_language_with_quality_only", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Language", "en;q=0.5")
		got := DetectLocale(req)
		if got != "en" {
			t.Errorf("DetectLocale() Accept-Language q-only = %q, want %q", got, "en")
		}
	})

	t.Run("no_signals_returns_default", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		got := DetectLocale(req)
		if got != DefaultLocale {
			t.Errorf("DetectLocale() no signals = %q, want %q", got, DefaultLocale)
		}
	})

	t.Run("empty_lang_query_skipped", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/?lang=", nil)
		got := DetectLocale(req)
		if got != DefaultLocale {
			t.Errorf("DetectLocale() empty ?lang= = %q, want %q", got, DefaultLocale)
		}
	})

	t.Run("whitespace_lang_query_skipped", func(t *testing.T) {
		// URL-encode spaces so httptest.NewRequest accepts the URL.
		req := httptest.NewRequest("GET", "/?lang=%20%20", nil)
		got := DetectLocale(req)
		if got != DefaultLocale {
			t.Errorf("DetectLocale() whitespace ?lang= = %q, want %q", got, DefaultLocale)
		}
	})

	t.Run("empty_cookie_value_skipped", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: ""})
		got := DetectLocale(req)
		if got != DefaultLocale {
			t.Errorf("DetectLocale() empty cookie = %q, want %q", got, DefaultLocale)
		}
	})

	t.Run("accept_language_semicolon_split", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Language", "zh;q=0.8")
		got := DetectLocale(req)
		if got != "zh" {
			t.Errorf("DetectLocale() semicolon split = %q, want %q", got, "zh")
		}
	})
}

// TestLoadDefaultTranslations verifies that loadDefaultTranslations() populates
// the expected English keys when called directly on a bare Translator.
func TestLoadDefaultTranslations(t *testing.T) {
	tr := &Translator{
		translations: make(map[string]map[string]string),
		fallback:     DefaultLocale,
	}
	tr.loadDefaultTranslations()

	if _, ok := tr.translations["en"]; !ok {
		t.Fatal("loadDefaultTranslations() did not create 'en' locale")
	}

	required := []string{
		"app.name", "nav.home", "search.placeholder", "footer.powered",
		"action.save", "status.enabled", "error.generic", "time.now",
	}
	for _, k := range required {
		if v, ok := tr.translations["en"][k]; !ok || v == "" {
			t.Errorf("loadDefaultTranslations() missing or empty key %q", k)
		}
	}
}

// TestLoadEmbeddedTranslations exercises loadEmbeddedTranslations() by
// creating a fresh Translator and verifying that the embedded locale files
// (en, ar, de, …) are all loaded.
func TestLoadEmbeddedTranslations(t *testing.T) {
	tr := &Translator{
		translations: make(map[string]map[string]string),
		fallback:     DefaultLocale,
	}
	tr.loadEmbeddedTranslations()

	if len(tr.translations) == 0 {
		t.Fatal("loadEmbeddedTranslations() loaded no translations")
	}

	if _, ok := tr.translations["en"]; !ok {
		t.Error("loadEmbeddedTranslations() did not load 'en' locale")
	}

	// ar.json is present in the embedded FS — must be loaded too.
	if _, ok := tr.translations["ar"]; !ok {
		t.Error("loadEmbeddedTranslations() did not load 'ar' locale")
	}
}

// TestTranslateFallback covers the locale-fallback chain in Translate():
// unknown locale → language-only subtag → fallback locale → key passthrough.
func TestTranslateFallback(t *testing.T) {
	tr := newTranslator()

	t.Run("subtag_falls_back_to_lang", func(t *testing.T) {
		// "en-US" is not a loaded locale but "en" is; should return English value.
		got := tr.Translate("en-US", "nav.home")
		want := tr.Translate("en", "nav.home")
		if got != want {
			t.Errorf("Translate(en-US) = %q, want %q", got, want)
		}
	})

	t.Run("unknown_locale_falls_back_to_default", func(t *testing.T) {
		got := tr.Translate("xx", "nav.home")
		want := tr.Translate("en", "nav.home")
		if got != want {
			t.Errorf("Translate(xx) = %q, want %q", got, want)
		}
	})

	t.Run("missing_key_returns_key", func(t *testing.T) {
		got := tr.Translate("en", "totally.nonexistent.key.xyz")
		if got != "totally.nonexistent.key.xyz" {
			t.Errorf("Translate() missing key = %q, want key passthrough", got)
		}
	})

	t.Run("known_rtl_locale_ar", func(t *testing.T) {
		// ar.json is embedded — translation should NOT fall back to English.
		got := tr.Translate("ar", "nav.home")
		enVal := tr.Translate("en", "nav.home")
		if got == "nav.home" {
			t.Error("Translate(ar, nav.home) returned key passthrough; ar.json not loaded?")
		}
		if got == enVal {
			t.Error("Translate(ar, nav.home) returned English value; ar.json translation not used")
		}
	})
}

// TestGetLocaleAllPaths exercises all four branches of GetLocale().
func TestGetLocaleAllPaths(t *testing.T) {
	tr := newTranslator()

	t.Run("query_param_known_locale", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/?lang=en", nil)
		got := tr.GetLocale(req)
		if got != "en" {
			t.Errorf("GetLocale() ?lang=en = %q, want en", got)
		}
	})

	t.Run("query_param_unknown_locale_uses_english", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/?lang=xx", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "de"})
		req.Header.Set("Accept-Language", "en")
		got := tr.GetLocale(req)
		if got != DefaultLocale {
			t.Errorf("GetLocale() unknown ?lang=xx = %q, want English %q", got, DefaultLocale)
		}
	})

	t.Run("unsupported_accept_language_uses_configured_fallback", func(t *testing.T) {
		configured := newTranslator()
		configured.SetLocaleConfig([]string{"en", "de"}, "de")
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Language", "xx")
		if got := configured.GetLocale(req); got != "de" {
			t.Errorf("GetLocale() with unsupported Accept-Language = %q, want configured fallback de", got)
		}
	})

	t.Run("unsupported_cookie_resolves_to_english", func(t *testing.T) {
		configured := newTranslator()
		configured.SetLocaleConfig([]string{"en", "de"}, "de")
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "xx"})
		req.Header.Set("Accept-Language", "de")
		if got := configured.GetLocale(req); got != DefaultLocale {
			t.Errorf("GetLocale() with unsupported cookie = %q, want English %q", got, DefaultLocale)
		}
	})

	t.Run("cookie_known_locale", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "ar"})
		got := tr.GetLocale(req)
		if got != "ar" {
			t.Errorf("GetLocale() cookie=ar = %q, want ar", got)
		}
	})

	t.Run("cookie_unknown_locale_falls_to_header", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "xx"})
		req.Header.Set("Accept-Language", "en")
		got := tr.GetLocale(req)
		if got != "en" {
			t.Errorf("GetLocale() unknown cookie falls to header, got %q", got)
		}
	})

	t.Run("accept_language_subtag_resolution", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		// "en-US" is not a loaded locale but "en" is — should resolve via subtag stripping.
		req.Header.Set("Accept-Language", "en-US,de;q=0.5")
		got := tr.GetLocale(req)
		if got != "en" {
			t.Errorf("GetLocale() en-US subtag = %q, want en", got)
		}
	})

	t.Run("no_signals_returns_fallback", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		got := tr.GetLocale(req)
		if got != tr.FallbackLocale() {
			t.Errorf("GetLocale() no signals = %q, want %q", got, tr.FallbackLocale())
		}
	})
}

// TestAddTranslationNewLocale checks AddTranslation() for a brand-new locale
// (the branch where the locale map doesn't exist yet).
func TestAddTranslationNewLocale(t *testing.T) {
	tr := newTranslator()

	tr.AddTranslation("zz", "hello", "Zello")

	got := tr.Translate("zz", "hello")
	if got != "Zello" {
		t.Errorf("AddTranslation new locale: got %q, want %q", got, "Zello")
	}
}

// TestAddTranslationOverwrite verifies that a second AddTranslation call
// overwrites the previous value for the same key.
func TestAddTranslationOverwrite(t *testing.T) {
	tr := newTranslator()

	tr.AddTranslation("en", "test.overwrite", "first")
	tr.AddTranslation("en", "test.overwrite", "second")

	got := tr.Translate("en", "test.overwrite")
	if got != "second" {
		t.Errorf("AddTranslation overwrite: got %q, want %q", got, "second")
	}
}

// TestLoadTranslations covers LoadTranslations() for both a new locale and
// merging into an existing one.
func TestLoadTranslations(t *testing.T) {
	t.Run("new_locale", func(t *testing.T) {
		tr := newTranslator()
		tr.LoadTranslations("zz", map[string]string{
			"greeting": "Hola",
			"farewell": "Adios",
		})
		if tr.Translate("zz", "greeting") != "Hola" {
			t.Error("LoadTranslations new locale: greeting not loaded")
		}
		if tr.Translate("zz", "farewell") != "Adios" {
			t.Error("LoadTranslations new locale: farewell not loaded")
		}
	})

	t.Run("merge_into_existing", func(t *testing.T) {
		tr := newTranslator()
		original := tr.Translate("en", "nav.home")

		tr.LoadTranslations("en", map[string]string{
			"custom.extra": "Extra",
		})

		// Existing key must survive the merge.
		if tr.Translate("en", "nav.home") != original {
			t.Error("LoadTranslations merge: existing key was clobbered")
		}
		if tr.Translate("en", "custom.extra") != "Extra" {
			t.Error("LoadTranslations merge: new key not present")
		}
	})

	t.Run("overwrite_existing_key", func(t *testing.T) {
		tr := newTranslator()
		tr.LoadTranslations("en", map[string]string{
			"nav.home": "Overwritten",
		})
		if tr.Translate("en", "nav.home") != "Overwritten" {
			t.Error("LoadTranslations: overwrite of existing key did not take effect")
		}
	})
}

// TestGetAllTranslations covers GetAllTranslations() for a known locale,
// verifies the result is a copy (not the internal map), and tests the nil
// return for an unknown locale.
func TestGetAllTranslations(t *testing.T) {
	tr := newTranslator()

	t.Run("known_locale_returns_copy", func(t *testing.T) {
		got := tr.GetAllTranslations("en")
		if got == nil {
			t.Fatal("GetAllTranslations(en) returned nil")
		}
		if _, ok := got["nav.home"]; !ok {
			t.Error("GetAllTranslations(en): nav.home key missing")
		}
		// Mutate the returned map; the internal map must be unaffected.
		got["nav.home"] = "MUTATED"
		original := tr.Translate("en", "nav.home")
		if original == "MUTATED" {
			t.Error("GetAllTranslations returned a reference to the internal map, not a copy")
		}
	})

	t.Run("unknown_locale_returns_nil", func(t *testing.T) {
		got := tr.GetAllTranslations("xx-unknown")
		if got != nil {
			t.Errorf("GetAllTranslations(unknown) = %v, want nil", got)
		}
	})
}

// TestMiddlewareAllPaths exercises every locale-resolution branch inside Middleware.
func TestMiddlewareAllPaths(t *testing.T) {
	tr := newTranslator()

	noop := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read locale from context per AI.md PART 30 (middleware stores it there)
		w.Header().Set("X-Got-Locale", LocaleFromContext(r.Context()))
		w.WriteHeader(http.StatusOK)
	})

	wrapped := tr.Middleware(noop)

	t.Run("query_param_is_one_shot_without_consent", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/?lang=ar", nil)
		rr := httptest.NewRecorder()
		wrapped.ServeHTTP(rr, req)

		if got := rr.Header().Get("X-Got-Locale"); got != "ar" {
			t.Errorf("Middleware ?lang=ar: locale =%q, want ar", got)
		}

		for _, c := range rr.Result().Cookies() {
			if c.Name == "lang" {
				t.Error("Middleware wrote lang cookie without preference consent")
			}
		}
	})

	t.Run("query_param_persists_after_preference_consent", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/?lang=ar", nil)
		req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
		rr := httptest.NewRecorder()
		wrapped.ServeHTTP(rr, req)
		for _, c := range rr.Result().Cookies() {
			if c.Name == "lang" && c.Value == "ar" {
				if !c.HttpOnly || c.MaxAge != 365*24*60*60 {
					t.Errorf("lang cookie attributes = %+v", c)
				}
				return
			}
		}
		t.Error("Middleware did not persist lang after preference consent")
	})

	t.Run("unknown_query_param_uses_english_without_persisting", func(t *testing.T) {
		configured := newTranslator()
		configured.SetLocaleConfig([]string{"en", "fr", "ar"}, "fr")
		configuredWrapped := configured.Middleware(noop)
		req := httptest.NewRequest("GET", "/?lang=xx", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "ar"})
		req.Header.Set("Accept-Language", "fr")
		rr := httptest.NewRecorder()
		configuredWrapped.ServeHTTP(rr, req)

		locale := rr.Header().Get("X-Got-Locale")
		if locale != DefaultLocale {
			t.Errorf("Middleware: unsupported ?lang=xx locale = %q, want English %q", locale, DefaultLocale)
		}
		for _, cookie := range rr.Result().Cookies() {
			if cookie.Name == "lang" {
				t.Errorf("Middleware persisted unsupported ?lang=xx as cookie %q", cookie.Value)
			}
		}
	})

	t.Run("cookie_sets_locale", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "ar"})
		rr := httptest.NewRecorder()
		wrapped.ServeHTTP(rr, req)

		if got := rr.Header().Get("X-Got-Locale"); got != "ar" {
			t.Errorf("Middleware cookie=ar: locale =%q, want ar", got)
		}
	})

	t.Run("unknown_cookie_falls_to_accept_language", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "lang", Value: "xx"})
		req.Header.Set("Accept-Language", "en")
		rr := httptest.NewRecorder()
		wrapped.ServeHTTP(rr, req)

		if got := rr.Header().Get("X-Got-Locale"); got != "en" {
			t.Errorf("Middleware unknown cookie: locale =%q, want en", got)
		}
	})

	t.Run("no_signals_uses_fallback", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		rr := httptest.NewRecorder()
		wrapped.ServeHTTP(rr, req)

		if got := rr.Header().Get("X-Got-Locale"); got != DefaultLocale {
			t.Errorf("Middleware no signals: locale =%q, want %q", got, DefaultLocale)
		}
	})

	t.Run("non_tls_cookie_not_secure", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/?lang=en", nil)
		req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
		rr := httptest.NewRecorder()
		wrapped.ServeHTTP(rr, req)

		found := false
		for _, c := range rr.Result().Cookies() {
			if c.Name == "lang" {
				found = true
				if c.Secure {
					t.Error("Middleware non-TLS request: cookie should not be Secure")
				}
				break
			}
		}
		if !found {
			t.Error("Middleware: lang cookie not set for ?lang=en")
		}
	})
}

// TestTemplateFuncWithArgs exercises the args branch of TemplateFunc.
func TestTemplateFuncWithArgs(t *testing.T) {
	tr := newTranslator()

	t.Run("with_format_args", func(t *testing.T) {
		fn := tr.TemplateFunc("en")
		got := fn("time.minutes", 5)
		if got == "time.minutes" {
			t.Error("TemplateFunc with args: key passthrough, translation not applied")
		}
		if got == "" {
			t.Error("TemplateFunc with args: returned empty string")
		}
	})

	t.Run("without_args_uses_translate", func(t *testing.T) {
		fn := tr.TemplateFunc("en")
		got := fn("nav.home")
		want := tr.Translate("en", "nav.home")
		if got != want {
			t.Errorf("TemplateFunc no args = %q, want %q", got, want)
		}
	})

	t.Run("unknown_locale_falls_back", func(t *testing.T) {
		fn := tr.TemplateFunc("xx")
		got := fn("nav.home")
		want := tr.Translate("en", "nav.home")
		if got != want {
			t.Errorf("TemplateFunc unknown locale = %q, want %q (fallback)", got, want)
		}
	})
}

// TestLocalesFS verifies all required locale files are embedded in the binary.
func TestLocalesFS(t *testing.T) {
	for _, info := range SupportedLanguageRegistry {
		name := info.Code
		if _, err := localesFS.ReadFile("locales/" + name + ".json"); err != nil {
			t.Errorf("required embedded locale %s.json is unavailable: %v", name, err)
		}
	}
}

func TestFormatTimeUsesLocaleAndDigits(t *testing.T) {
	instant := time.Date(2026, time.January, 2, 15, 4, 0, 0, time.UTC)
	if got := FormatTimeInZone(instant, "de", "UTC"); got != "02.01.2026 15:04" {
		t.Errorf("German timestamp = %q", got)
	}
	if got := FormatTimeInZone(instant, "ar", "UTC"); got != "٠٢/٠١/٢٠٢٦ ٣:٠٤ م" {
		t.Errorf("Arabic timestamp = %q", got)
	}
}

func TestFormatTimeUsesUTCForTorRequests(t *testing.T) {
	t.Setenv("TZ", "Pacific/Honolulu")
	instant := time.Date(2026, time.January, 2, 15, 4, 0, 0, time.UTC)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request = request.WithContext(WithTorRequest(request.Context()))
	if got := FormatTime(request, instant, "en"); got != "January 02, 2026 at 15:04:00 UTC" {
		t.Errorf("Tor timestamp = %q", got)
	}
}

// TestKeyConsistency enforces the locale integrity requirements from AI.md PART 30.
func TestKeyConsistency(t *testing.T) {
	// Load all locale files from the embedded FS
	entries, err := localesFS.ReadDir("locales")
	if err != nil {
		t.Fatalf("cannot read locales directory: %v", err)
	}

	locales := make(map[string]map[string]json.RawMessage)
	localeKeyOrders := make(map[string][]string)
	for _, e := range entries {
		if e.IsDir() || len(e.Name()) < 6 {
			continue
		}
		name := e.Name()
		if name[len(name)-5:] != ".json" {
			continue
		}
		lang := name[:len(name)-5]

		data, err := localesFS.ReadFile("locales/" + name)
		if err != nil {
			t.Errorf("cannot read locales/%s: %v", name, err)
			continue
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(data, &m); err != nil {
			t.Errorf("cannot parse locales/%s: %v", name, err)
			continue
		}
		locales[lang] = m
		keys, err := orderedJSONKeys(data)
		if err != nil {
			t.Errorf("cannot read key order in locales/%s: %v", name, err)
			continue
		}
		localeKeyOrders[lang] = keys
	}

	enKeys, ok := locales["en"]
	if !ok {
		t.Fatal("en.json not found in embedded locales")
	}
	enOrder := localeKeyOrders["en"]
	for _, required := range []string{"ar", "de", "es", "fr", "it", "ja", "zh"} {
		if _, exists := locales[required]; !exists {
			t.Errorf("required locale %s.json is missing", required)
		}
	}

	// Build sorted key list for deterministic output
	keys := make([]string, 0, len(enKeys))
	for k := range enKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	placeholderPattern := regexp.MustCompile(`\{[A-Za-z][A-Za-z0-9_]*\}`)
	readValue := func(lang, key string, raw json.RawMessage) string {
		t.Helper()
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Errorf("locale %s key %q must contain a string: %v", lang, key, err)
			return ""
		}
		if value == "" {
			t.Errorf("locale %s key %q has an empty value", lang, key)
		}
		return value
	}
	enValues := make(map[string]string, len(enKeys))
	for key, raw := range enKeys {
		enValues[key] = readValue("en", key, raw)
	}

	// Every locale must have exactly the canonical key set, non-empty strings,
	// and the same named interpolation variables as the English source.
	for lang, trans := range locales {
		if lang == "en" {
			continue
		}
		if got := localeKeyOrders[lang]; !sameStringOrder(got, enOrder) {
			t.Errorf("locale %s key order differs from en.json", lang)
		}
		for _, key := range keys {
			raw, exists := trans[key]
			if !exists {
				t.Errorf("locale %s missing key %q (present in en.json)", lang, key)
				continue
			}
			value := readValue(lang, key, raw)
			if got, want := placeholderPattern.FindAllString(value, -1), placeholderPattern.FindAllString(enValues[key], -1); !sameStringSet(got, want) {
				t.Errorf("locale %s key %q interpolation variables = %v, want %v", lang, key, got, want)
			}
		}
		for key := range trans {
			if _, exists := enKeys[key]; !exists {
				t.Errorf("locale %s has orphaned key %q not present in en.json", lang, key)
			}
		}
	}
}

func orderedJSONKeys(data []byte) ([]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('{') {
		return nil, fmt.Errorf("expected JSON object")
	}
	keys := make([]string, 0)
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("expected object key, got %T", token)
		}
		keys = append(keys, key)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return keys, nil
}

func sameStringOrder(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[string]int, len(a))
	for _, value := range a {
		counts[value]++
	}
	for _, value := range b {
		counts[value]--
		if counts[value] < 0 {
			return false
		}
	}
	return true
}
