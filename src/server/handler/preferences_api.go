package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

var preferenceKeyPattern = regexp.MustCompile(`^vidveil_pref_[a-z][a-z0-9_]{0,63}$`)
var preferenceValuePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
var engineSelectionValuePattern = regexp.MustCompile(`^[a-z0-9_]{1,48}$`)
var compactEngineSelectionPattern = regexp.MustCompile(`^b[0-9a-f]{10,63}$`)

var appPreferenceCookieNames = []string{
	"theme", "lang", "cookie_consent", "ccpa_opt_out", "vidveil_build", "age_verified",
	"content_ack", "dismissed_announcements", "preview_first",
	engineSelectionCookieName, engineSelectionValueCookieName,
}

type preferenceResult struct {
	Theme           string            `json:"theme"`
	Lang            string            `json:"lang"`
	Prefs           map[string]string `json:"prefs"`
	Applied         []string          `json:"applied"`
	Ignored         []string          `json:"ignored"`
	ConsentRequired bool              `json:"consent_required,omitempty"`
}

func (h *SearchHandler) effectivePreferences(r *http.Request) preferenceResult {
	prefs := map[string]string{}
	for _, c := range r.Cookies() {
		if preferenceKeyPattern.MatchString(c.Name) {
			if _, ok := validatePreference(c.Name, c.Value); ok {
				prefs[strings.TrimPrefix(c.Name, "vidveil_pref_")] = c.Value
			}
		}
	}
	lang := i18n.DefaultLocale
	if detected, ok := canonicalPreferenceLang(resolveLocale(r)); ok {
		lang = detected
	}
	return preferenceResult{Theme: h.getRequestTheme(r), Lang: lang, Prefs: prefs, Applied: []string{}, Ignored: []string{}}
}

func validatePreference(name, value string) (string, bool) {
	if name == engineSelectionValueCookieName {
		return validateEngineSelectionPreference(value)
	}
	if len(value) > 64 {
		return "", false
	}
	return validateNamedPreference(name, value)
}

func validateEngineSelectionPreference(value string) (string, bool) {
	if value == "none" || len(value) <= 64 && compactEngineSelectionPattern.MatchString(value) && len(value)%2 == 1 {
		return value, true
	}
	if len(value) == 0 || len(value) > 64 {
		return "", false
	}
	for _, engineName := range strings.Split(value, ".") {
		if engineName == "none" || !engineSelectionValuePattern.MatchString(engineName) {
			return "", false
		}
	}
	return value, true
}

func validateNamedPreference(name, value string) (string, bool) {
	switch name {
	case "theme":
		return value, value == "dark" || value == "light" || value == "auto"
	case "lang":
		if value == "auto" {
			return value, true
		}
		return canonicalPreferenceLang(value)
	}
	if !preferenceKeyPattern.MatchString(name) || !preferenceValuePattern.MatchString(value) {
		return "", false
	}
	enums := map[string]map[string]struct{}{
		"vidveil_pref_grid_density":       setOf("comfortable", "default", "compact"),
		"vidveil_pref_thumbnail_size":     setOf("small", "medium", "large"),
		"vidveil_pref_preview_first":      setOf("0", "1"),
		"vidveil_pref_autoplay_preview":   setOf("0", "1"),
		"vidveil_pref_preview_delay":      setOf("0", "200", "500", "1000"),
		resultsPerPageCookieName:          setOf("0", "20", "50", "100"),
		openNewTabCookieName:              setOf("0", "1"),
		"vidveil_pref_show_ai_content":    setOf("0", "1"),
		"vidveil_pref_default_duration":   setOf("any", "short", "medium", "long"),
		"vidveil_pref_min_quality":        setOf("0", "240", "360", "480", "720", "1080", "2160"),
		"vidveil_pref_default_sort":       setOf("any", "duration-desc", "duration-asc", "views", "quality"),
		"vidveil_pref_min_duration":       setOf("0", "60", "180", "300", "600", "1200", "1800"),
		"vidveil_pref_max_history":        setOf("0", "10", "25", "50", "100"),
		"vidveil_pref_auto_clear_history": setOf("0", "1", "7", "30"),
	}
	if allowed, documented := enums[name]; documented {
		_, ok := allowed[value]
		return value, ok
	}
	return value, true
}

func setOf(values ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}

func canonicalPreferenceLang(value string) (string, bool) {
	value = strings.TrimSpace(value)
	for _, locale := range i18n.GlobalTranslator().AvailableLocales() {
		if strings.EqualFold(locale, value) {
			return locale, true
		}
	}
	if i := strings.IndexAny(value, "-_"); i > 0 {
		base := value[:i]
		for _, locale := range i18n.GlobalTranslator().AvailableLocales() {
			if strings.EqualFold(locale, base) {
				return locale, true
			}
		}
	}
	return "", false
}

func preferenceNames(values url.Values) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (h *SearchHandler) applyPreferences(w http.ResponseWriter, r *http.Request, values url.Values) preferenceResult {
	result := h.effectivePreferences(r)
	result.Applied, result.Ignored = []string{}, []string{}
	if GPCOptOut(r) {
		for _, name := range preferenceNames(values) {
			if !isPreferenceControlField(name) {
				result.Ignored = append(result.Ignored, name)
			}
		}
		result.ConsentRequired = true
		return result
	}
	preferencesConsent := preferencesConsentForWrite(r, values)
	secure := urlvar.SecureCookieRequest(r)
	considered := 0
	for _, name := range preferenceNames(values) {
		if isPreferenceControlField(name) {
			continue
		}
		if considered >= 32 {
			result.Ignored = append(result.Ignored, name)
			continue
		}
		considered++
		valueSet := values[name]
		if len(valueSet) > 1 {
			valueSet = valueSet[len(valueSet)-1:]
		}
		for _, raw := range valueSet {
			h.applyPreferenceValue(w, r, &result, name, raw, preferencesConsent, secure)
		}
	}
	return result
}

func isPreferenceControlField(name string) bool {
	switch name {
	case "csrf_token", "code", "redirect", "action", "consent_form", "consent_preferences", "consent_analytics", "ccpa_opt_out":
		return true
	default:
		return false
	}
}

func (h *SearchHandler) applyPreferenceValue(w http.ResponseWriter, r *http.Request, result *preferenceResult, name, raw string, preferencesConsent, secure bool) {
	if len(raw) > 64 {
		result.Ignored = append(result.Ignored, name)
		return
	}
	value, ok := validatePreference(name, raw)
	if !ok || name == "code" || name == "redirect" {
		result.Ignored = append(result.Ignored, name)
		return
	}
	if !preferencesConsent {
		result.Ignored = append(result.Ignored, name)
		result.ConsentRequired = true
		return
	}
	if name == "lang" && value == "auto" {
		http.SetCookie(w, &http.Cookie{Name: "lang", Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
		result.Lang = i18n.DefaultLocale
		if detected, ok := canonicalPreferenceLang(resolveLocale(r)); ok {
			result.Lang = detected
		}
		result.Applied = append(result.Applied, name)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: 31536000, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
	result.Applied = append(result.Applied, name)
	switch {
	case name == "theme":
		result.Theme = value
	case name == "lang":
		result.Lang = value
	case strings.HasPrefix(name, "vidveil_pref_"):
		result.Prefs[strings.TrimPrefix(name, "vidveil_pref_")] = value
	}
}

func preferencesConsentForWrite(r *http.Request, values url.Values) bool {
	if values.Get("consent_form") == "1" {
		return values.Get("consent_preferences") == "1" || values.Get("consent_preferences") == "on"
	}
	return consentPreferencesEnabled(r, false)
}

func preferenceConsentCookie(r *http.Request, values url.Values) *http.Cookie {
	preferences := values.Get("consent_preferences") == "1" || values.Get("consent_preferences") == "on"
	analytics := values.Get("consent_analytics") == "1" || values.Get("consent_analytics") == "on"
	value := fmt.Sprintf(`{"essential":true,"preferences":%t,"analytics":%t,"timestamp":%d}`, preferences, analytics, time.Now().Unix())
	return &http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(value), Path: "/", MaxAge: 31536000, HttpOnly: true, Secure: urlvar.SecureCookieRequest(r), SameSite: http.SameSiteLaxMode}
}

func (h *SearchHandler) applyWebConsent(w http.ResponseWriter, r *http.Request, values url.Values) {
	if values.Get("consent_form") != "1" || GPCOptOut(r) {
		return
	}
	preferencesBefore := consentPreferencesEnabled(r, false)
	analyticsBefore := consentAnalyticsEnabled(r)
	preferencesAfter := values.Get("consent_preferences") == "1" || values.Get("consent_preferences") == "on"
	analyticsAfter := values.Get("consent_analytics") == "1" || values.Get("consent_analytics") == "on"
	http.SetCookie(w, preferenceConsentCookie(r, values))
	if preferencesBefore && !preferencesAfter {
		expirePreferenceCookies(w, r)
	}
	if h.appConfig != nil && h.appConfig.Web.Headers.ClearSiteDataOnConsentWithdrawal &&
		((preferencesBefore && !preferencesAfter) || (analyticsBefore && !analyticsAfter)) {
		w.Header().Set("Clear-Site-Data", httputil.ClearSiteDataHeader(false))
	}
	if h.appConfig == nil || !h.appConfig.Server.Privacy.Data.Sold {
		return
	}
	if values.Get("ccpa_opt_out") == "1" || values.Get("ccpa_opt_out") == "on" {
		http.SetCookie(w, &http.Cookie{Name: "ccpa_opt_out", Value: "true", Path: "/", MaxAge: 31536000, Secure: urlvar.SecureCookieRequest(r), SameSite: http.SameSiteLaxMode})
	} else {
		http.SetCookie(w, &http.Cookie{Name: "ccpa_opt_out", Value: "", Path: "/", MaxAge: -1, Secure: urlvar.SecureCookieRequest(r), SameSite: http.SameSiteLaxMode})
	}
}

func expirePreferenceCookies(w http.ResponseWriter, r *http.Request) {
	secure := urlvar.SecureCookieRequest(r)
	expire := func(name string) {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode})
	}
	for _, name := range []string{"theme", "lang"} {
		expire(name)
	}
	for _, cookie := range r.Cookies() {
		if strings.HasPrefix(cookie.Name, "vidveil_pref_") {
			expire(cookie.Name)
		}
	}
}

func resetPreferenceCookies(w http.ResponseWriter, r *http.Request) {
	secure := urlvar.SecureCookieRequest(r)
	delete := func(name string) {
		httpOnly := name == "theme" || name == "lang" || name == "cookie_consent" || strings.HasPrefix(name, "vidveil_pref_")
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: httpOnly, Secure: secure, SameSite: http.SameSiteLaxMode})
	}
	for _, name := range appPreferenceCookieNames {
		delete(name)
	}
	for _, cookie := range r.Cookies() {
		if strings.HasPrefix(cookie.Name, "vidveil_pref_") {
			delete(cookie.Name)
		}
	}
	w.Header().Set("Clear-Site-Data", `"storage"`)
}

func (h *SearchHandler) PreferencesAPIGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	preferences := h.effectivePreferences(r)
	SendOK(w, map[string]interface{}{"theme": preferences.Theme, "lang": preferences.Lang, "prefs": preferences.Prefs})
}

func (h *SearchHandler) PreferencesAPISet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	values := url.Values{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var input map[string]json.RawMessage
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&input); err != nil {
			if IsRequestBodyTooLarge(err) {
				h.RequestBodyTooLarge(w, r)
				return
			}
			SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
			return
		}
		for key, raw := range input {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				values.Add(key, "")
				continue
			}
			values.Add(key, httputil.NormalizeTextValue(value))
		}
	} else {
		if err := r.ParseForm(); err != nil {
			if IsRequestBodyTooLarge(err) {
				h.RequestBodyTooLarge(w, r)
				return
			}
			SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
			return
		}
		values = r.PostForm
	}
	httputil.NormalizeFormValues(values)
	// Consent and CCPA can only be changed by their web-form routes. The API
	// mirror accepts preference values but must use the existing consent cookie.
	for _, name := range []string{"consent_form", "consent_preferences", "consent_analytics", "ccpa_opt_out"} {
		delete(values, name)
	}
	result := h.applyPreferences(w, r, values)
	if len(result.Applied) == 0 && !result.ConsentRequired {
		SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	SendOK(w, result)
}
