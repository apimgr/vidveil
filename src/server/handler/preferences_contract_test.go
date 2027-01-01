// SPDX-License-Identifier: MIT
package handler

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPreferencesPageRendersPreferencesHubAndNativeActions(t *testing.T) {
	setRealTemplatesFS(t)
	h := newRenderTestHandler()
	for _, userAgent := range []string{"Mozilla/5.0", "Lynx/2.9"} {
		req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
		req.Header.Set("Accept", "text/html")
		req.Header.Set("User-Agent", userAgent)
		response := httptest.NewRecorder()
		h.PreferencesPage(response, req)
		body := response.Body.String()
		if response.Code != http.StatusOK {
			t.Fatalf("PreferencesPage(%q) status = %d", userAgent, response.Code)
		}
		if strings.Contains(body, `id="sync-url"`) || strings.Contains(body, `id="sync-code"`) || strings.Contains(body, `name="code"`) {
			t.Errorf("PreferencesPage(%q) rendered sync controls on the preferences hub", userAgent)
		}
		if !strings.Contains(body, `name="consent_form" value="1"`) || !strings.Contains(body, `name="consent_analytics"`) {
			t.Errorf("PreferencesPage(%q) omitted consent controls", userAgent)
		}
		if strings.Contains(body, `id="cookie-consent"`) {
			t.Errorf("PreferencesPage(%q) rendered the duplicate consent banner", userAgent)
		}
		if !strings.Contains(body, `popovertarget="`) || !strings.Contains(body, `value="reset"`) || !strings.Contains(body, `href="/"`) {
			t.Errorf("PreferencesPage(%q) omitted native reset or Cancel controls", userAgent)
		}
		for _, contract := range []string{
			`id="preferences-save-btn"`, `class="btn btn-primary"`,
			`class="btn btn-secondary"`, `class="preferences-reset-action"`,
			`class="btn btn-danger"`,
		} {
			if !strings.Contains(body, contract) {
				t.Errorf("PreferencesPage(%q) omitted action styling contract %q", userAgent, contract)
			}
		}
		if !strings.Contains(body, `href="/server/preferences/sync"`) {
			t.Errorf("PreferencesPage(%q) omitted the sync child page", userAgent)
		}
		if !strings.Contains(body, `href="/server/preferences/tokens"`) || strings.Contains(body, `action="/server/preferences/token/reveal"`) || strings.Contains(body, `action="/server/preferences/token/restore"`) {
			t.Errorf("PreferencesPage(%q) did not keep token management on its own page", userAgent)
		}
		if got := strings.Count(body, `id="preferences-form"`); got != 1 {
			t.Errorf("PreferencesPage(%q) has %d preferences forms, want exactly one", userAgent, got)
		}
		for _, forbidden := range []string{`id="favorites-heading"`, `favorites-import-form`, `favorites-clear-form`, `href="/favorites/export"`, `data-action="export-history"`, `data-action="import-history"`} {
			if strings.Contains(body, forbidden) {
				t.Errorf("PreferencesPage(%q) contains action %q that belongs outside this page", userAgent, forbidden)
			}
		}
	}
}

func TestPreferencesSaveIgnoresCodeAndAppliesConsent(t *testing.T) {
	h := newRenderTestHandler()
	code := base64.RawURLEncoding.EncodeToString([]byte("lang=fr&theme=dark"))
	form := url.Values{
		"theme":               {"light"},
		"code":                {code},
		"consent_form":        {"1"},
		"consent_preferences": {"1"},
		"consent_analytics":   {"1"},
		"ccpa_opt_out":        {"1"},
	}
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.PreferencesSave(response, req)
	if response.Code != http.StatusSeeOther || response.Body.Len() != 0 {
		t.Fatalf("PreferencesSave status/body = %d/%q, want 303/empty", response.Code, response.Body.String())
	}
	cookies := map[string]*http.Cookie{}
	for _, cookie := range response.Result().Cookies() {
		cookies[cookie.Name] = cookie
	}
	if cookies["theme"] == nil || cookies["theme"].Value != "light" || cookies["lang"] != nil {
		t.Fatalf("preferences save applied the code control field: %#v", cookies)
	}
	if cookies["cookie_consent"] == nil {
		t.Fatalf("web consent choices were not applied: %#v", cookies)
	}
	if !strings.Contains(cookies["cookie_consent"].Value, "%22analytics%22%3Atrue") {
		t.Errorf("analytics consent was not recorded: %q", cookies["cookie_consent"].Value)
	}
}

func TestPreferencesSaveInvalidCodeValueKeepsSubmittedValue(t *testing.T) {
	h := newRenderTestHandler()
	code := base64.RawURLEncoding.EncodeToString([]byte("theme=neon&lang=not-a-locale"))
	form := url.Values{"code": {code}, "theme": {"light"}, "lang": {"fr"}}
	form.Set("consent_form", "1")
	form.Set("consent_preferences", "1")
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.PreferencesSave(response, req)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("PreferencesSave status = %d, want 303", response.Code)
	}
	cookies := map[string]string{}
	for _, cookie := range response.Result().Cookies() {
		cookies[cookie.Name] = cookie.Value
	}
	if cookies["theme"] != "light" || cookies["lang"] != "fr" {
		t.Fatalf("invalid imported values replaced submitted values: %#v", cookies)
	}
}

func TestPreferencesSaveCodeDoesNotOverrideEngineSelection(t *testing.T) {
	h := newRenderTestHandler()
	h.engineMgr.InitializeEngines()
	code := base64.RawURLEncoding.EncodeToString([]byte(engineSelectionValueCookieName + "=none&" + engineSelectionCookieName + "=1"))
	form := url.Values{
		"code":                  {code},
		"engines_selection_set": {"1"},
		"engines":               {"pornhub"},
		"consent_form":          {"1"},
		"consent_preferences":   {"1"},
	}
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.PreferencesSave(response, req)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("PreferencesSave status = %d, want 303", response.Code)
	}
	cookies := map[string]string{}
	imported := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range response.Result().Cookies() {
		cookies[cookie.Name] = cookie.Value
		imported.AddCookie(cookie)
	}
	selected, configured := requestEngineSelection(imported, h.engineMgr.ListEngines())
	if !configured || len(selected) != 1 {
		t.Fatalf("submitted engine selection = %#v, configured=%t; code must be ignored", selected, configured)
	}
}

func TestPreferencesSaveCodeDoesNotOverrideCompactEngineSelection(t *testing.T) {
	h := newRenderTestHandler()
	h.engineMgr.InitializeEngines()
	engines := h.engineMgr.ListEngines()
	packed := encodeEngineSelection(map[string]struct{}{"pornhub": {}}, engines)
	code := base64.RawURLEncoding.EncodeToString([]byte(engineSelectionValueCookieName + "=" + packed + "&" + engineSelectionCookieName + "=1"))
	form := url.Values{"code": {code}, "engines_selection_set": {"1"}, "engines": {"xvideos"}, "consent_form": {"1"}, "consent_preferences": {"1"}}
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.PreferencesSave(response, req)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("PreferencesSave status = %d, want 303", response.Code)
	}
	imported := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range response.Result().Cookies() {
		imported.AddCookie(cookie)
		if cookie.Name == engineSelectionValueCookieName {
			selected, configured := requestEngineSelection(imported, engines)
			if !configured || len(selected) != 1 || selected["xvideos"] != true {
				t.Fatalf("compact submitted engine selection = %#v, code should not apply", selected)
			}
			return
		}
	}
	t.Fatal("compact imported engine selection cookie was not set")
}

func TestPreferencesResetDeletesAppCookiesAndPreservesCredentials(t *testing.T) {
	h := newRenderTestHandler()
	form := url.Values{"action": {"reset"}, "redirect": {"/search?q=hello"}}
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, name := range []string{"theme", "lang", "vidveil_pref_results_per_page", engineSelectionCookieName, engineSelectionValueCookieName, "cookie_consent", "ccpa_opt_out", "vidveil_build", "content_ack", "age_verified", "dismissed_announcements", "vidveil_csrf", "vidveil_owner_token_ab5213f6"} {
		req.AddCookie(&http.Cookie{Name: name, Value: "present"})
	}
	response := httptest.NewRecorder()
	h.PreferencesSave(response, req)
	if response.Code != http.StatusSeeOther || response.Header().Get("Clear-Site-Data") != `"storage"` || response.Body.Len() != 0 {
		t.Fatalf("reset response = %d, Clear-Site-Data %q, body %q", response.Code, response.Header().Get("Clear-Site-Data"), response.Body.String())
	}
	deleted := map[string]bool{}
	deletedHTTPOnly := map[string]bool{}
	for _, cookie := range response.Result().Cookies() {
		if cookie.MaxAge < 0 {
			deleted[cookie.Name] = true
			deletedHTTPOnly[cookie.Name] = cookie.HttpOnly
		}
	}
	for _, name := range []string{"theme", "lang", "vidveil_pref_results_per_page", engineSelectionCookieName, engineSelectionValueCookieName, "cookie_consent", "ccpa_opt_out", "vidveil_build", "content_ack", "age_verified", "dismissed_announcements"} {
		if !deleted[name] {
			t.Errorf("reset did not delete %q", name)
		}
	}
	for _, name := range []string{"theme", "lang", "vidveil_pref_results_per_page", engineSelectionCookieName, engineSelectionValueCookieName, "cookie_consent"} {
		if !deletedHTTPOnly[name] {
			t.Errorf("reset did not preserve HttpOnly on %q deletion", name)
		}
	}
	if deleted["vidveil_csrf"] || deleted["vidveil_owner_token_ab5213f6"] {
		t.Error("reset deleted a CSRF or credential cookie")
	}
}

func TestApplyPreferencesDoesNotReportControlFieldsAsIgnored(t *testing.T) {
	h := newRenderTestHandler()
	values := url.Values{
		"csrf_token": {"token"}, "code": {"bad"}, "redirect": {"/"}, "action": {"save"},
		"consent_form": {"1"}, "consent_preferences": {"1"}, "consent_analytics": {"1"}, "ccpa_opt_out": {"1"},
		"theme": {"neon"},
	}
	response := httptest.NewRecorder()
	result := h.applyPreferences(response, httptest.NewRequest(http.MethodPost, "/", nil), values)
	if len(result.Ignored) != 1 || result.Ignored[0] != "theme" {
		t.Fatalf("ignored control fields = %#v, want only invalid theme", result.Ignored)
	}
}
