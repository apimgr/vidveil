// SPDX-License-Identifier: MIT
// AI.md PART 16: Coverage tests for the no-JS preferences save path —
// PreferencesSave, getRequestResultsPerPage, getRequestOpenNewTab.
package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPreferencesSaveHonorsGPCAndWritesNoOptionalCookies(t *testing.T) {
	h := newRenderTestHandler()
	form := url.Values{"theme": {"dark"}, "lang": {"fr"}, "vidveil_pref_results_per_page": {"50"}, "consent_form": {"1"}, "consent_preferences": {"1"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request = request.WithContext(context.WithValue(request.Context(), GPCOptOutKey, true))
	response := httptest.NewRecorder()
	h.PreferencesSave(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("save status = %d, want redirect", response.Code)
	}
	if cookies := response.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("GPC request set optional cookies: %#v", cookies)
	}
}

func TestPreferencesSaveConsentWithdrawalExpiresPreferenceCookies(t *testing.T) {
	h := newRenderTestHandler()
	form := url.Values{"consent_form": {"1"}}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	request.AddCookie(&http.Cookie{Name: resultsPerPageCookieName, Value: "50"})
	response := httptest.NewRecorder()
	h.PreferencesSave(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("withdrawal response = %d with Clear-Site-Data %q", response.Code, response.Header().Get("Clear-Site-Data"))
	}
	expired := map[string]bool{}
	for _, cookie := range response.Result().Cookies() {
		if cookie.MaxAge < 0 {
			expired[cookie.Name] = true
		}
	}
	for _, name := range []string{"theme", resultsPerPageCookieName} {
		if !expired[name] {
			t.Errorf("withdrawal did not expire %s preference cookie", name)
		}
	}
}

// ── getRequestResultsPerPage ────────────────────────────────────────────────

func TestGetRequestResultsPerPage_NoCookie_ReturnsDefault(t *testing.T) {
	h := newRenderTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)

	if got := h.getRequestResultsPerPage(req); got != "0" {
		t.Errorf("getRequestResultsPerPage() = %q, want %q", got, "0")
	}
}

func TestGetRequestResultsPerPage_ValidCookie_ReturnsValue(t *testing.T) {
	h := newRenderTestHandler()
	for _, want := range []string{"20", "50", "100"} {
		req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
		req.AddCookie(&http.Cookie{Name: resultsPerPageCookieName, Value: want})

		if got := h.getRequestResultsPerPage(req); got != want {
			t.Errorf("getRequestResultsPerPage() with cookie %q = %q, want %q", want, got, want)
		}
	}
}

func TestGetRequestResultsPerPage_InvalidCookie_ReturnsDefault(t *testing.T) {
	h := newRenderTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	req.AddCookie(&http.Cookie{Name: resultsPerPageCookieName, Value: "9999"})

	if got := h.getRequestResultsPerPage(req); got != "0" {
		t.Errorf("getRequestResultsPerPage() with invalid cookie = %q, want %q", got, "0")
	}
}

// ── getRequestOpenNewTab ─────────────────────────────────────────────────────

func TestGetRequestOpenNewTab_NoCookie_ReturnsDefaultTrue(t *testing.T) {
	h := newRenderTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)

	if got := h.getRequestOpenNewTab(req); got != true {
		t.Errorf("getRequestOpenNewTab() = %v, want true", got)
	}
}

func TestGetRequestOpenNewTab_CookieSetToOne_ReturnsTrue(t *testing.T) {
	h := newRenderTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	req.AddCookie(&http.Cookie{Name: openNewTabCookieName, Value: "1"})

	if got := h.getRequestOpenNewTab(req); got != true {
		t.Errorf("getRequestOpenNewTab() with cookie=1 = %v, want true", got)
	}
}

func TestGetRequestOpenNewTab_CookieSetToZero_ReturnsFalse(t *testing.T) {
	h := newRenderTestHandler()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	req.AddCookie(&http.Cookie{Name: openNewTabCookieName, Value: "0"})

	if got := h.getRequestOpenNewTab(req); got != false {
		t.Errorf("getRequestOpenNewTab() with cookie=0 = %v, want false", got)
	}
}

func TestPreferencesPage_RendersSavedAppPreferenceCookies(t *testing.T) {
	setRealTemplatesFS(t)
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	req.Header.Set("Accept", "text/html")
	for name, value := range map[string]string{
		"vidveil_pref_max_history":        "25",
		"vidveil_pref_auto_clear_history": "7",
	} {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}

	h.PreferencesPage(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("PreferencesPage status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	for _, expected := range []string{
		`<option value="25" selected>25</option>`,
		`<option value="7" selected>After 7 days</option>`,
		`<input type="checkbox" checked disabled>`,
	} {
		if !strings.Contains(rr.Body.String(), expected) {
			t.Errorf("preferences page missing saved value %q", expected)
		}
	}
	if strings.Contains(rr.Body.String(), `name="vidveil_pref_proxy_images"`) {
		t.Error("thumbnail proxy must not be editable as a guest preference")
	}
}

func TestPreferencesSaveAutomaticLanguageDeletesExplicitCookie(t *testing.T) {
	h := newRenderTestHandler()
	form := url.Values{"lang": {"auto"}}
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "lang", Value: "fr"})
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
	response := httptest.NewRecorder()
	h.PreferencesSave(response, req)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("automatic language save status = %d, want 303", response.Code)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" {
			if cookie.MaxAge >= 0 {
				t.Errorf("automatic language cookie = %#v, want deletion", cookie)
			}
			return
		}
	}
	t.Fatal("automatic language selection did not clear lang cookie")
}

func TestPreferencesPage_NoJSRestoresSavedEngineSelection(t *testing.T) {
	setRealTemplatesFS(t)
	h := newRenderTestHandler()
	h.engineMgr.InitializeEngines()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	req.Header.Set("User-Agent", "Lynx/2.9.0")
	req.AddCookie(&http.Cookie{Name: engineSelectionCookieName, Value: "1"})
	req.AddCookie(&http.Cookie{Name: "vidveil_pref_engine_pornhub", Value: "1"})

	h.PreferencesPage(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("PreferencesPage no-JS status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `name="engines" value="pornhub" checked`) {
		t.Error("no-JS preferences page did not restore the selected PornHub engine")
	}
	if strings.Contains(rr.Body.String(), `name="engines" value="xvideos" checked`) {
		t.Error("no-JS preferences page unexpectedly selected the unchecked XVideos engine")
	}
}

func TestPreferencesPage_EngineSelectionsDefaultToAllEnabled(t *testing.T) {
	setRealTemplatesFS(t)
	h := newRenderTestHandler()
	h.engineMgr.InitializeEngines()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	req.Header.Set("User-Agent", "Lynx/2.9.0")

	h.PreferencesPage(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("preferences page status = %d, want 200", rr.Code)
	}
	if len(h.engineMgr.ListEngines()) == 0 {
		t.Fatal("preferences page rendered no engine checkboxes")
	}
	for _, info := range h.engineMgr.ListEngines() {
		if !strings.Contains(rr.Body.String(), `name="engines" value="`+info.Name+`" checked>`) {
			t.Errorf("default engine checkbox %q was not checked", info.Name)
		}
	}
}

// ── PreferencesSave ──────────────────────────────────────────────────────────

func TestPreferencesSave_GetMethod_IsNotFound(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)

	h.PreferencesSave(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("PreferencesSave GET: status = %d, want %d", rr.Code, http.StatusNotFound)
	}
	if len(rr.Result().Cookies()) != 0 {
		t.Errorf("PreferencesSave GET: expected no cookies set, got %d", len(rr.Result().Cookies()))
	}
}

func TestPreferencesSave_ValidPost_SetsAllCookiesAndRedirects(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()

	form := url.Values{}
	form.Set("theme", "dark")
	form.Set(resultsPerPageCookieName, "50")
	form.Set(openNewTabCookieName, "1")
	form.Set("consent_form", "1")
	form.Set("consent_preferences", "1")

	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	h.PreferencesSave(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Errorf("PreferencesSave POST: status = %d, want %d", rr.Code, http.StatusSeeOther)
	}
	if loc := rr.Header().Get("Location"); loc != "/" {
		t.Errorf("PreferencesSave POST: Location = %q, want /", loc)
	}

	got := map[string]string{}
	for _, c := range rr.Result().Cookies() {
		got[c.Name] = c.Value
	}
	if got["theme"] != "dark" {
		t.Errorf("PreferencesSave POST: theme cookie = %q, want dark", got["theme"])
	}
	if got[resultsPerPageCookieName] != "50" {
		t.Errorf("PreferencesSave POST: %s cookie = %q, want 50", resultsPerPageCookieName, got[resultsPerPageCookieName])
	}
	if got[openNewTabCookieName] != "1" {
		t.Errorf("PreferencesSave POST: %s cookie = %q, want 1", openNewTabCookieName, got[openNewTabCookieName])
	}
}

func TestPreferencesSaveWithoutConsentWritesNothingAndShowsConsentNotice(t *testing.T) {
	setRealTemplatesFS(t)
	h := newRenderTestHandler()
	form := url.Values{
		"theme":                         {"light"},
		"vidveil_pref_results_per_page": {"50"},
		"consent_form":                  {"1"},
		"engines_selection_set":         {"1"},
	}
	request := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.PreferencesSave(response, request)
	if response.Code != http.StatusSeeOther || !strings.Contains(response.Header().Get("Location"), "consent_required=1") {
		t.Fatalf("save without consent = %d %q, want 303 with consent notice", response.Code, response.Header().Get("Location"))
	}
	if cookies := response.Result().Cookies(); len(cookies) != 0 {
		for _, cookie := range cookies {
			if cookie.Name != "cookie_consent" {
				t.Fatalf("preference %q was written without consent", cookie.Name)
			}
		}
	}

	page := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/preferences?consent_required=1", nil)
	pageRequest.Header.Set("User-Agent", "Mozilla/5.0")
	h.PreferencesPage(page, pageRequest)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `id="consent-heading"`) || !strings.Contains(page.Body.String(), "Your changes were not stored") {
		t.Fatalf("consent notice page = %d: expected translated notice and consent control", page.Code)
	}
}

func TestPreferencesSave_PersistsEngineSelectionIncludingUncheckedEngines(t *testing.T) {
	h := newRenderTestHandler()
	h.engineMgr.InitializeEngines()
	rr := httptest.NewRecorder()
	form := url.Values{}
	form.Set("engines_selection_set", "1")
	form.Set("consent_form", "1")
	form.Set("consent_preferences", "1")
	form.Add("engines", "pornhub")
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	h.PreferencesSave(rr, req)

	cookies := map[string]string{}
	for _, cookie := range rr.Result().Cookies() {
		cookies[cookie.Name] = cookie.Value
	}
	if cookies[engineSelectionCookieName] != "1" {
		t.Errorf("engine selection marker = %q, want 1", cookies[engineSelectionCookieName])
	}
	if cookies[engineSelectionValueCookieName] != encodeEngineSelection(map[string]struct{}{"pornhub": {}}, h.engineMgr.ListEngines()) {
		t.Errorf("packed engine selection = %q, want compact pornhub selection", cookies[engineSelectionValueCookieName])
	}
	if len(rr.Result().Cookies()) > 30 {
		t.Errorf("preferences save emitted %d cookies; want a compact response", len(rr.Result().Cookies()))
	}
}

func TestPreferencesSave_WithoutEngineManagerDoesNotPanicOrDisableEngines(t *testing.T) {
	h := NewSearchHandler(nil, nil)
	form := url.Values{"engines_selection_set": {"1"}, "theme": {"dark"}}
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()

	h.PreferencesSave(rr, req)

	if rr.Code != http.StatusSeeOther {
		t.Fatalf("PreferencesSave status = %d, want %d", rr.Code, http.StatusSeeOther)
	}
	for _, cookie := range rr.Result().Cookies() {
		if cookie.Name == engineSelectionValueCookieName || cookie.Name == engineSelectionCookieName {
			t.Fatalf("nil engine manager wrote selection cookie %q", cookie.Name)
		}
	}
}

func TestPreferencesSave_OmittedPreferenceIsNotReset(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()

	form := url.Values{}
	form.Set("theme", "light")
	form.Set(resultsPerPageCookieName, "20")
	// openNewTab intentionally omitted — an absent checkbox means "unchecked".

	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})

	h.PreferencesSave(rr, req)

	got := map[string]string{}
	for _, c := range rr.Result().Cookies() {
		got[c.Name] = c.Value
	}
	if _, exists := got[openNewTabCookieName]; exists {
		t.Errorf("PreferencesSave POST: omitted preference was unexpectedly reset to %q", got[openNewTabCookieName])
	}
}

func TestPreferencesSave_InvalidThemeAndResultsPerPage_SkipsThoseCookies(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()

	form := url.Values{}
	form.Set("theme", "not-a-real-theme")
	form.Set(resultsPerPageCookieName, "not-a-number")

	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	h.PreferencesSave(rr, req)

	for _, c := range rr.Result().Cookies() {
		if c.Name == "theme" {
			t.Errorf("PreferencesSave POST: expected no theme cookie for invalid value, got %q", c.Value)
		}
		if c.Name == resultsPerPageCookieName {
			t.Errorf("PreferencesSave POST: expected no %s cookie for invalid value, got %q", resultsPerPageCookieName, c.Value)
		}
	}
}

// ── safeReturnPath / redirect parameter ─────────────────────────────────────

func TestPreferencesSave_ValidReturnTo_RedirectsToOriginatingPage(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()

	form := url.Values{}
	form.Set("theme", "dark")
	form.Set("redirect", "/search?q=test")

	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})

	h.PreferencesSave(rr, req)

	if loc := rr.Header().Get("Location"); loc != "/search?q=test" {
		t.Errorf("PreferencesSave POST redirect: Location = %q, want /search?q=test", loc)
	}
}

func TestPreferencesSave_CrossHostReturnTo_FallsBackToPreferences(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()

	form := url.Values{}
	form.Set("theme", "dark")
	form.Set("redirect", "https://evil.example/phish")

	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})

	h.PreferencesSave(rr, req)

	if loc := rr.Header().Get("Location"); loc != "/" {
		t.Errorf("PreferencesSave POST cross-host redirect: Location = %q, want /", loc)
	}
}

func TestPreferencesSave_ProtocolRelativeReturnTo_FallsBackToPreferences(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()

	form := url.Values{}
	form.Set("theme", "dark")
	form.Set("redirect", "//evil.example/phish")

	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})

	h.PreferencesSave(rr, req)

	if loc := rr.Header().Get("Location"); loc != "/" {
		t.Errorf("PreferencesSave POST protocol-relative redirect: Location = %q, want /", loc)
	}
}

func TestPreferencesSave_SelfLoopReturnTo_FallsBackToPreferences(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()

	form := url.Values{}
	form.Set("theme", "dark")
	form.Set("redirect", "/server/preferences")

	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})

	h.PreferencesSave(rr, req)

	if loc := rr.Header().Get("Location"); loc != "/" {
		t.Errorf("PreferencesSave POST self-loop redirect: Location = %q, want /", loc)
	}
}
