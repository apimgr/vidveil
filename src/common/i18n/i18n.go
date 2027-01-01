// SPDX-License-Identifier: MIT
// AI.md PART 30: I18N & A11Y - Internationalization Support
package i18n

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/common/httputil"
	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// ctxKey is an unexported type for context keys in this package.
type ctxKey int

// langKey is the context key for the resolved locale.
const (
	langKey ctxKey = iota
	torTimeKey
)

// WithTorRequest marks a request so locale-aware display times use UTC.
func WithTorRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, torTimeKey, true)
}

// LocaleFromContext returns the locale stored by LanguageMiddleware,
// or DefaultLocale ("en") if none is present.
func LocaleFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(langKey).(string); ok && v != "" {
		return v
	}
	return DefaultLocale
}

//go:embed locales/*.json
var localesFS embed.FS

// DefaultLocale is the default locale per AI.md
const DefaultLocale = "en"

// Direction returns "rtl" for right-to-left locales and "ltr" otherwise per
// AI.md PART 30 (<html lang dir> A11Y requirement).
func Direction(locale string) string {
	base := strings.ToLower(locale)
	if idx := strings.IndexAny(base, "-_"); idx > 0 {
		base = base[:idx]
	}
	if info, ok := LocaleInfoFor(base); ok {
		return info.Direction
	}
	return "ltr"
}

// DetectLocale picks the best locale from a request without requiring a loaded Translator.
// It checks the "lang" query parameter, then the "lang" cookie, then the Accept-Language header.
// Falls back to DefaultLocale ("en") if none match.
func DetectLocale(r *http.Request) string {
	return GlobalTranslator().GetLocale(r)
}

// Translator handles translations per AI.md PART 30
type Translator struct {
	// translations: locale -> key -> translation
	translations map[string]map[string]string
	fallback     string
	enabled      []string
	mu           sync.RWMutex
}

// newTranslator creates a new translator
func newTranslator() *Translator {
	t := &Translator{
		translations: make(map[string]map[string]string),
		fallback:     DefaultLocale,
	}

	// Load embedded translations
	t.loadEmbeddedTranslations()

	return t
}

// loadEmbeddedTranslations loads translations from embedded files
func (t *Translator) loadEmbeddedTranslations() {
	files, err := localesFS.ReadDir("locales")
	if err != nil {
		// No embedded translations, use defaults
		t.loadDefaultTranslations()
		return
	}

	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}

		locale := strings.TrimSuffix(file.Name(), ".json")
		data, err := localesFS.ReadFile("locales/" + file.Name())
		if err != nil {
			continue
		}

		var trans map[string]string
		if err := json.Unmarshal(data, &trans); err != nil {
			continue
		}

		t.translations[locale] = trans
	}

	// Ensure English exists
	if _, ok := t.translations["en"]; !ok {
		t.loadDefaultTranslations()
	}
}

// loadDefaultTranslations loads default English translations
func (t *Translator) loadDefaultTranslations() {
	t.translations["en"] = defaultEnglishTranslations()
}

func defaultEnglishTranslations() map[string]string {
	translations := make(map[string]string)
	for _, group := range []map[string]string{
		defaultEnglishCommonTranslations(),
		defaultEnglishNavigationTranslations(),
		defaultEnglishSearchTranslations(),
		defaultEnglishFiltersTranslations(),
		defaultEnglishAgeVerificationTranslations(),
		defaultEnglishPreferencesTranslations(),
		defaultEnglishAboutTranslations(),
		defaultEnglishPrivacyTranslations(),
		defaultEnglishAdminTranslations(),
		defaultEnglishCommonActionsTranslations(),
		defaultEnglishStatusTranslations(),
		defaultEnglishErrorsTranslations(),
		defaultEnglishTimeTranslations(),
		defaultEnglishFooterTranslations(),
	} {
		for key, value := range group {
			translations[key] = value
		}
	}
	return translations
}

func defaultEnglishCommonTranslations() map[string]string {
	return map[string]string{
		"app.name":        "Vidveil",
		"app.tagline":     "Privacy-respecting adult video meta search",
		"app.description": "Search across multiple adult video sites without tracking",
	}
}

func defaultEnglishNavigationTranslations() map[string]string {
	return map[string]string{
		"nav.home":        "Home",
		"nav.search":      "Search",
		"nav.preferences": "Preferences",
		"nav.about":       "About",
		"nav.privacy":     "Privacy",
		"nav.admin":       "Admin",
		"nav.favorites":   "Favorites",
		"nav.help":        "Help",
		"nav.menu":        "Menu",
	}
}

func defaultEnglishSearchTranslations() map[string]string {
	return map[string]string{
		"search.placeholder":        "Search for videos...",
		"search.button":             "Search",
		"search.no_results":         "No results found",
		"search.loading":            "Searching...",
		"search.results":            "Results",
		"search.results_for":        "Results for",
		"search.load_more":          "Load More",
		"search.engines":            "Search Engines",
		"search.all_engines":        "All Engines",
		"search.select_all":         "Select All",
		"search.deselect_all":       "Deselect All",
		"search.bang_prefix":        "Use bangs:",
		"search.connecting_engines": "Connecting to engines...",
		"search.streaming":          "streaming...",
		"search.did_you_mean":       "Did you mean:",
		"search.related_searches":   "Related searches",
		"search.loading_more":       "Loading more...",
		"search.connecting":         "Connecting...",
		"search.load_more_results":  "Load More Results",
	}
}

func defaultEnglishFiltersTranslations() map[string]string {
	return map[string]string{
		"filter.duration":    "Duration:",
		"filter.any":         "Any",
		"filter.under_10":    "Under 10 min",
		"filter.10_30":       "10-30 min",
		"filter.over_30":     "Over 30 min",
		"filter.sort":        "Sort:",
		"filter.relevance":   "Relevance",
		"filter.longest":     "Longest",
		"filter.shortest":    "Shortest",
		"filter.most_viewed": "Most Viewed",
		"filter.apply":       "Apply Filters",
	}
}

func defaultEnglishAgeVerificationTranslations() map[string]string {
	return map[string]string{
		"age.title":    "Age Verification Required",
		"age.question": "Are you 18 years of age or older?",
		"age.yes":      "Yes, I am 18 or older",
		"age.no":       "No, I am under 18",
		"age.warning":  "This website contains adult content. You must be 18 years or older to enter.",
		"age.remember": "Remember my choice for 30 days",
	}
}

func defaultEnglishPreferencesTranslations() map[string]string {
	return map[string]string{
		"prefs.title":                "Preferences",
		"prefs.theme":                "Theme",
		"prefs.theme.dark":           "Dark",
		"prefs.theme.light":          "Light",
		"prefs.theme.auto":           "Auto (System)",
		"prefs.engines":              "Search Engines",
		"prefs.results_page":         "Results per Page",
		"prefs.save":                 "Save Preferences",
		"prefs.saved":                "Preferences saved!",
		"prefs.reset":                "Reset to Defaults",
		"prefs.reset_confirm_title":  "Forget me?",
		"prefs.reset_confirm_body":   "This erases ALL cookies and local data for this site. It cannot be undone.",
		"prefs.reset_confirm_action": "Erase everything",
	}
}

func defaultEnglishAboutTranslations() map[string]string {
	return map[string]string{
		"about.title":       "About Vidveil",
		"about.description": "Vidveil is a privacy-respecting adult video meta search engine.",
		"about.features":    "Features",
		"about.source":      "Source Code",
		"about.license":     "License",
	}
}

func defaultEnglishPrivacyTranslations() map[string]string {
	return map[string]string{
		"privacy.title":   "Privacy Policy",
		"privacy.summary": "We do not track you. We do not store your searches. We do not use cookies for tracking.",
	}
}

func defaultEnglishAdminTranslations() map[string]string {
	return map[string]string{
		"admin.login":           "Login",
		"admin.logout":          "Logout",
		"admin.username":        "Username",
		"admin.password":        "Password",
		"admin.remember":        "Remember me",
		"admin.dashboard":       "Dashboard",
		"admin.settings":        "Settings",
		"admin.engines":         "Engines",
		"admin.logs":            "Logs",
		"admin.system":          "System",
		"admin.backup":          "Backup",
		"admin.invalid_creds":   "Invalid username or password",
		"admin.session_expired": "Session expired, please login again",
	}
}

func defaultEnglishCommonActionsTranslations() map[string]string {
	return map[string]string{
		"action.save":    "Save",
		"action.cancel":  "Cancel",
		"action.delete":  "Delete",
		"action.edit":    "Edit",
		"action.confirm": "Confirm",
		"action.close":   "Close",
		"action.back":    "Back",
		"action.next":    "Next",
		"action.submit":  "Submit",
		"action.reset":   "Reset",
		"action.refresh": "Refresh",
		"action.copy":    "Copy",
		"action.copied":  "Copied!",
	}
}

func defaultEnglishStatusTranslations() map[string]string {
	return map[string]string{
		"status.enabled":   "Enabled",
		"status.disabled":  "Disabled",
		"status.online":    "Online",
		"status.offline":   "Offline",
		"status.healthy":   "Healthy",
		"status.unhealthy": "Unhealthy",
		"status.loading":   "Loading...",
		"status.error":     "Error",
		"status.success":   "Success",
		"status.warning":   "Warning",
	}
}

func defaultEnglishErrorsTranslations() map[string]string {
	return map[string]string{
		"error.generic":       "An error occurred",
		"error.not_found":     "Page not found",
		"error.server":        "Server error",
		"error.unauthorized":  "Unauthorized",
		"error.forbidden":     "Access denied",
		"error.rate_limited":  "Too many requests, please try again later",
		"error.request_timeout": "Request timeout",
		"error.invalid_input": "Invalid input",
		"error.go_home":       "Go Home",
		"error.go_back":       "Go Back",
	}
}

func defaultEnglishTimeTranslations() map[string]string {
	return map[string]string{
		"time.now":      "Just now",
		"time.minutes":  "{count} minutes ago",
		"time.hours":    "{count} hours ago",
		"time.days":     "{count} days ago",
		"time.duration": "Duration",
		"time.views":    "views",
	}
}

func defaultEnglishFooterTranslations() map[string]string {
	return map[string]string{
		"footer.copyright": "All rights reserved",
		"footer.powered":   "Powered by Vidveil",
	}
}

// Translate translates a key for the given locale
func (t *Translator) Translate(locale, key string) string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	// Try exact locale
	if trans, ok := t.translations[locale]; ok {
		if val, ok := trans[key]; ok {
			return val
		}
	}

	// Try language part only (e.g., "en" from "en-US")
	if idx := strings.Index(locale, "-"); idx > 0 {
		lang := locale[:idx]
		if trans, ok := t.translations[lang]; ok {
			if val, ok := trans[key]; ok {
				return val
			}
		}
	}

	// Fall back to default locale
	if trans, ok := t.translations[t.fallback]; ok {
		if val, ok := trans[key]; ok {
			return val
		}
	}

	// Return key if no translation found
	return key
}

// TranslatePlural selects a CLDR cardinal form from flattened locale keys.
func (t *Translator) TranslatePlural(locale, key string, count int) string {
	tag, err := language.Parse(locale)
	if err != nil {
		tag = language.English
	}
	form := pluralFormName(plural.Cardinal.MatchPlural(tag, count, 0, 0, 0, 0))
	translationKey := key + "_" + form
	translation := t.Translate(locale, translationKey)
	if translation == translationKey {
		return t.Translate(locale, key+"_other")
	}
	return translation
}

func pluralFormName(form plural.Form) string {
	switch form {
	case plural.Zero:
		return "zero"
	case plural.One:
		return "one"
	case plural.Two:
		return "two"
	case plural.Few:
		return "few"
	case plural.Many:
		return "many"
	default:
		return "other"
	}
}

// TranslateFormat replaces named placeholders using alternating token and value arguments.
func (t *Translator) TranslateFormat(locale, key string, args ...interface{}) string {
	return replaceNamedValues(t.Translate(locale, key), args...)
}

// TranslatePluralFormat applies named values to the CLDR-selected translation.
func (t *Translator) TranslatePluralFormat(locale, key string, count int, args ...interface{}) string {
	return replaceNamedValues(t.TranslatePlural(locale, key, count), args...)
}

func replaceNamedValues(translation string, args ...interface{}) string {
	var values map[string]string
	if len(args) == 1 {
		values, _ = args[0].(map[string]string)
	} else {
		if len(args)%2 != 0 {
			return translation
		}
		values = make(map[string]string, len(args)/2)
		for i := 0; i < len(args); i += 2 {
			token, ok := args[i].(string)
			if !ok || strings.TrimSpace(token) == "" {
				return translation
			}
			values[token] = fmt.Sprint(args[i+1])
		}
	}
	tokens := make([]string, 0, len(values))
	for token := range values {
		tokens = append(tokens, token)
	}
	sort.Strings(tokens)
	replacements := make([]string, 0, len(values)*2)
	for _, token := range tokens {
		if strings.TrimSpace(token) == "" || strings.ContainsAny(token, "{}") {
			return translation
		}
		replacements = append(replacements, "{"+token+"}", values[token])
	}
	return strings.NewReplacer(replacements...).Replace(translation)
}

// GetLocale extracts the preferred locale from an HTTP request per AI.md
func (t *Translator) GetLocale(r *http.Request) string {
	// Check query parameter first
	if locale := httputil.QueryTextValue(r, "lang"); locale != "" {
		if matched, ok := t.matchLocale(locale); ok {
			return matched
		}
		return DefaultLocale
	}

	// Check cookie (name: "lang" per AI.md PART 30)
	if cookie, err := r.Cookie("lang"); err == nil && cookie.Value != "" {
		if matched, ok := t.matchLocale(cookie.Value); ok {
			return matched
		}
		return DefaultLocale
	}

	// Parse Accept-Language header per AI.md PART 30
	acceptLang := r.Header.Get("Accept-Language")
	if acceptLang != "" {
		locales := parseAcceptLanguage(acceptLang)
		for _, locale := range locales {
			if matched, ok := t.matchLocale(locale); ok {
				return matched
			}
		}
	}

	return t.FallbackLocale()
}

// FallbackLocale returns the configured fallback locale.
func (t *Translator) FallbackLocale() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.fallback
}

func (t *Translator) matchLocale(value string) (string, bool) {
	value = strings.TrimSpace(strings.ReplaceAll(value, "_", "-"))
	for _, locale := range t.AvailableLocales() {
		if strings.EqualFold(locale, value) {
			return locale, true
		}
	}
	if idx := strings.IndexByte(value, '-'); idx > 0 {
		for _, locale := range t.AvailableLocales() {
			if strings.EqualFold(locale, value[:idx]) {
				return locale, true
			}
		}
	}
	return "", false
}

// parseAcceptLanguage parses the Accept-Language header
func parseAcceptLanguage(header string) []string {
	type candidate struct {
		locale  string
		quality float64
		order   int
	}
	var candidates []candidate
	for order, part := range strings.Split(header, ",") {
		fields := strings.Split(part, ";")
		locale := strings.ToLower(strings.TrimSpace(fields[0]))
		if locale == "" || locale == "*" {
			continue
		}
		quality := 1.0
		valid := true
		for _, parameter := range fields[1:] {
			name, value, ok := strings.Cut(strings.TrimSpace(parameter), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(name), "q") {
				continue
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || parsed < 0 || parsed > 1 {
				valid = false
				break
			}
			quality = parsed
		}
		if valid && quality > 0 {
			candidates = append(candidates, candidate{locale: locale, quality: quality, order: order})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].quality == candidates[j].quality {
			return candidates[i].order < candidates[j].order
		}
		return candidates[i].quality > candidates[j].quality
	})
	locales := make([]string, len(candidates))
	for i, item := range candidates {
		locales[i] = item.locale
	}
	return locales
}

// HasLocale checks if a locale is available
func (t *Translator) HasLocale(locale string) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	_, ok := t.translations[locale]
	return ok
}

// AvailableLocales returns all available locales
func (t *Translator) AvailableLocales() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.enabled != nil {
		return append([]string(nil), t.enabled...)
	}

	locales := make([]string, 0, len(t.translations))
	for locale := range t.translations {
		locales = append(locales, locale)
	}
	return locales
}

// SetAvailableLocales narrows request matching to the configured locale set.
func (t *Translator) SetAvailableLocales(locales []string) {
	allowed := make(map[string]struct{}, len(locales))
	for _, locale := range locales {
		if _, ok := LocaleInfoFor(locale); ok {
			allowed[locale] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(allowed))
	for _, info := range SupportedLanguageRegistry {
		if _, ok := allowed[info.Code]; ok {
			ordered = append(ordered, info.Code)
		}
	}
	t.mu.Lock()
	t.enabled = ordered
	t.mu.Unlock()
}

// SetLocaleConfig atomically updates enabled locales and their fallback.
func (t *Translator) SetLocaleConfig(locales []string, fallback string) {
	allowed := make(map[string]struct{}, len(locales))
	for _, locale := range locales {
		locale = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(locale, "_", "-")))
		if _, ok := LocaleInfoFor(locale); ok {
			allowed[locale] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(allowed))
	for _, info := range SupportedLanguageRegistry {
		if _, ok := allowed[info.Code]; ok {
			ordered = append(ordered, info.Code)
		}
	}
	fallback = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(fallback, "_", "-")))
	t.mu.Lock()
	t.enabled = ordered
	if _, ok := allowed[fallback]; ok {
		t.fallback = fallback
	} else if _, ok := allowed[DefaultLocale]; ok {
		t.fallback = DefaultLocale
	} else if len(ordered) > 0 {
		t.fallback = ordered[0]
	}
	t.mu.Unlock()
}

// SetFallbackLocale selects the configured locale used when a request has no
// supported language preference.
func (t *Translator) SetFallbackLocale(locale string) {
	locale = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(locale, "_", "-")))
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.translations[locale]; !ok {
		return
	}
	if t.enabled != nil {
		for _, enabled := range t.enabled {
			if enabled == locale {
				t.fallback = locale
				return
			}
		}
		return
	}
	t.fallback = locale
}

// AddTranslation adds or updates a translation
func (t *Translator) AddTranslation(locale, key, value string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, ok := t.translations[locale]; !ok {
		t.translations[locale] = make(map[string]string)
	}
	t.translations[locale][key] = value
}

// LoadTranslations loads translations from a map
func (t *Translator) LoadTranslations(locale string, trans map[string]string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if _, ok := t.translations[locale]; !ok {
		t.translations[locale] = make(map[string]string)
	}

	for k, v := range trans {
		t.translations[locale][k] = v
	}
}

// GetAllTranslations returns all translations for a locale
func (t *Translator) GetAllTranslations(locale string) map[string]string {
	t.mu.RLock()
	defer t.mu.RUnlock()

	if trans, ok := t.translations[locale]; ok {
		// Return a copy
		result := make(map[string]string)
		for k, v := range trans {
			result[k] = v
		}
		return result
	}

	return nil
}

// Middleware detects the request language, persists an accepted query preference,
// and adds the locale to the request context per AI.md PART 30.
func (t *Translator) Middleware(next http.Handler) http.Handler {
	return t.MiddlewareWithSecure(func(r *http.Request) bool { return r.TLS != nil })(next)
}

// MiddlewareWithSecure resolves language preferences and lets the application
// supply its trusted request-scheme decision for cookie security attributes.
func (t *Translator) MiddlewareWithSecure(isSecure func(*http.Request) bool) func(http.Handler) http.Handler {
	return t.MiddlewareWithSecureAndConsent(isSecure, hasPreferencesConsent)
}

// MiddlewareWithSecureAndConsent resolves language preferences and persists a
// query-selected locale only when the visitor accepted preference cookies.
func (t *Translator) MiddlewareWithSecureAndConsent(isSecure func(*http.Request) bool, canPersist func(*http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			locale := t.localeFromQuery(w, r, isSecure, canPersist)
			if locale == "" {
				locale = t.localeFromCookie(r)
			}
			if locale == "" {
				locale = t.GetLocale(r)
			}
			if locale == "" {
				locale = t.FallbackLocale()
			}

			// Store resolved locale in request context per AI.md PART 30.
			ctx := context.WithValue(r.Context(), langKey, locale)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func (t *Translator) localeFromQuery(w http.ResponseWriter, r *http.Request, isSecure, canPersist func(*http.Request) bool) string {
	query := strings.TrimSpace(httputil.QueryTextValue(r, "lang"))
	if query == "" {
		return ""
	}
	locale, ok := t.matchLocale(query)
	if !ok {
		return DefaultLocale
	}
	if canPersist != nil && canPersist(r) {
		t.setLanguagePreferenceCookie(w, r, locale, isSecure)
	}
	return locale
}

func (t *Translator) localeFromCookie(r *http.Request) string {
	cookie, err := r.Cookie("lang")
	if err != nil {
		return ""
	}
	locale, ok := t.matchLocale(cookie.Value)
	if !ok {
		return ""
	}
	return locale
}

func (t *Translator) setLanguagePreferenceCookie(w http.ResponseWriter, r *http.Request, locale string, isSecure func(*http.Request) bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     "lang",
		Value:    locale,
		Path:     "/",
		MaxAge:   365 * 24 * 60 * 60,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecure != nil && isSecure(r),
	})
}

func hasPreferencesConsent(r *http.Request) bool {
	cookie, err := r.Cookie("cookie_consent")
	if err != nil || cookie.Value == "" {
		return false
	}
	value, err := url.QueryUnescape(cookie.Value)
	if err != nil {
		return false
	}
	var consent struct {
		Preferences bool `json:"preferences"`
	}
	return json.Unmarshal([]byte(value), &consent) == nil && consent.Preferences
}

// TemplateFunc returns a template function for use in Go templates
func (t *Translator) TemplateFunc(locale string) func(key string, args ...interface{}) string {
	return func(key string, args ...interface{}) string {
		if len(args) > 0 {
			return t.TranslateFormat(locale, key, args...)
		}
		return t.Translate(locale, key)
	}
}

// Global translator instance
var globalTranslator *Translator
var translatorOnce sync.Once

// GlobalTranslator returns the global translator instance
func GlobalTranslator() *Translator {
	translatorOnce.Do(func() {
		globalTranslator = newTranslator()
	})
	return globalTranslator
}

// Translate is a convenience function for the global translator
func Translate(locale, key string) string {
	return GlobalTranslator().Translate(locale, key)
}

// TranslatePlural is a convenience function for the global translator.
func TranslatePlural(locale, key string, count int) string {
	return GlobalTranslator().TranslatePlural(locale, key, count)
}

// Pluralize selects a CLDR cardinal form for a flattened translation key.
func Pluralize(key string, count int, locale string) string {
	return TranslatePlural(locale, key, count)
}

// TranslatePluralFormat is a convenience function for the global translator.
func TranslatePluralFormat(locale, key string, count int, args ...interface{}) string {
	return GlobalTranslator().TranslatePluralFormat(locale, key, count, args...)
}

// FormatNumber formats a decimal number using the locale's grouping and decimal separators.
func FormatNumber(value float64, locale string) string {
	tag, err := language.Parse(locale)
	if err != nil {
		tag = language.English
	}
	return message.NewPrinter(tag).Sprintf("%.2f", value)
}

// FormatTime formats a request-facing timestamp in the configured server zone,
// using UTC for requests marked as Tor traffic.
func FormatTime(r *http.Request, value time.Time, locale string) string {
	zone := strings.TrimSpace(os.Getenv("TZ"))
	if zone == "" {
		zone = "America/New_York"
	}
	if r != nil {
		if tor, _ := r.Context().Value(torTimeKey).(bool); tor {
			zone = "UTC"
		}
	}
	return FormatTimeInZone(value, locale, zone)
}

// FormatTimeInZone formats a timestamp without consulting the host's local zone.
func FormatTimeInZone(value time.Time, locale, zone string) string {
	return formatInZone(value, locale, zone, "format.datetime", "2006-01-02 15:04:05")
}

// FormatDateInZone formats a date using the locale's reference-time layout.
func FormatDateInZone(value time.Time, locale, zone string) string {
	return formatInZone(value, locale, zone, "format.date", "2006-01-02")
}

func formatInZone(value time.Time, locale, zone, key, fallback string) string {
	location, err := time.LoadLocation(zone)
	if err != nil {
		location = time.UTC
	}
	layout := Translate(locale, key)
	if layout == key || layout == "" {
		layout = fallback
	}
	formatted := value.In(location).Format(layout)
	formatted = strings.ReplaceAll(formatted, "AM", Translate(locale, "format.am"))
	formatted = strings.ReplaceAll(formatted, "PM", Translate(locale, "format.pm"))
	digits := []rune(Translate(locale, "format.digits"))
	if len(digits) == 10 {
		var localized strings.Builder
		for _, character := range formatted {
			if character >= '0' && character <= '9' {
				localized.WriteRune(digits[character-'0'])
			} else {
				localized.WriteRune(character)
			}
		}
		formatted = localized.String()
	}
	return formatted
}

// TranslateFormat is a convenience function for the global translator with formatting
func TranslateFormat(locale, key string, args ...interface{}) string {
	return GlobalTranslator().TranslateFormat(locale, key, args...)
}
