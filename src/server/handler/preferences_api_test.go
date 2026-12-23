package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPreferencesAPISetHonorsGPCAndWritesNoOptionalCookies(t *testing.T) {
	h := newRenderTestHandler()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/preferences", strings.NewReader(`{"theme":"dark"}`))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(context.WithValue(request.Context(), GPCOptOutKey, true))
	response := httptest.NewRecorder()
	h.PreferencesAPISet(response, request)
	if len(response.Result().Cookies()) != 0 {
		t.Fatalf("GPC API request set optional cookies: %#v", response.Result().Cookies())
	}
	if response.Code != http.StatusOK {
		t.Fatalf("GPC API response status = %d, want 200", response.Code)
	}
}

func TestRequestSearchPreferencesHonorCookiesAndExplicitQueryValues(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=test", nil)
	r.AddCookie(&http.Cookie{Name: "vidveil_pref_show_ai_content", Value: "1"})
	r.AddCookie(&http.Cookie{Name: previewFirstCookieName, Value: "0"})
	r.AddCookie(&http.Cookie{Name: "vidveil_pref_default_duration", Value: "short"})
	r.AddCookie(&http.Cookie{Name: "vidveil_pref_default_sort", Value: "views"})
	r.AddCookie(&http.Cookie{Name: "vidveil_pref_min_quality", Value: "720"})
	r.AddCookie(&http.Cookie{Name: "vidveil_pref_min_duration", Value: "180"})

	if !requestShowAIContent(r) || requestPreviewFirst(r) {
		t.Fatal("search preferences did not apply show-AI and preview-first cookies")
	}
	filters := parseResultFilterOptions(r)
	if filters.MaxDuration != 599 || filters.SortBy != "views" || filters.MinQuality != 720 || filters.UserMinDuration != 180 {
		t.Fatalf("cookie-backed filters = %#v", filters)
	}

	query := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=test&show_ai=0&preview_first=1&duration=&sort=&min_quality=0&min_duration=0", nil)
	query.AddCookie(&http.Cookie{Name: "vidveil_pref_show_ai_content", Value: "1"})
	query.AddCookie(&http.Cookie{Name: previewFirstCookieName, Value: "0"})
	query.AddCookie(&http.Cookie{Name: "vidveil_pref_default_duration", Value: "short"})
	query.AddCookie(&http.Cookie{Name: "vidveil_pref_default_sort", Value: "views"})
	query.AddCookie(&http.Cookie{Name: "vidveil_pref_min_quality", Value: "720"})
	query.AddCookie(&http.Cookie{Name: "vidveil_pref_min_duration", Value: "180"})
	if requestShowAIContent(query) || !requestPreviewFirst(query) {
		t.Fatal("explicit search query did not override show-AI and preview-first cookies")
	}
	filters = parseResultFilterOptions(query)
	if filters.MaxDuration != 0 || filters.SortBy != "" || filters.MinQuality != 0 || filters.UserMinDuration != 0 {
		t.Fatalf("explicit query filters were overridden by cookies: %#v", filters)
	}
}

func TestPreferencesImportDirectValuesOverrideCodeAndSetsCookieContract(t *testing.T) {
	h := newRenderTestHandler()
	raw := "theme=dark&lang=fr&vidveil_pref_results_per_page=50"
	code := base64.RawURLEncoding.EncodeToString([]byte(raw))
	req := httptest.NewRequest(http.MethodGet, "https://example.test/server/preferences/sync/import?code="+url.QueryEscape(code)+"&theme=light", nil)
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
	rr := httptest.NewRecorder()
	h.PreferencesImport(rr, req)
	if rr.Code != http.StatusSeeOther || rr.Body.Len() != 0 || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("import response status/body/cache = %d/%q/%q", rr.Code, rr.Body.String(), rr.Header().Get("Cache-Control"))
	}
	cookies := map[string]*http.Cookie{}
	for _, cookie := range rr.Result().Cookies() {
		cookies[cookie.Name] = cookie
	}
	if cookies["theme"] == nil || cookies["theme"].Value != "light" {
		t.Fatalf("theme cookie = %#v", cookies["theme"])
	}
	if cookies[resultsPerPageCookieName] == nil || cookies[resultsPerPageCookieName].Value != "50" {
		t.Fatalf("app preference cookie = %#v", cookies[resultsPerPageCookieName])
	}
	for _, name := range []string{"theme", "lang", resultsPerPageCookieName} {
		cookie := cookies[name]
		if cookie == nil {
			t.Fatalf("missing %s cookie", name)
		}
		if !cookie.HttpOnly || cookie.Path != "/" || cookie.MaxAge != 31536000 || cookie.SameSite != http.SameSiteLaxMode || !cookie.Secure {
			t.Errorf("%s cookie attributes = %#v", name, cookie)
		}
	}
	for _, cookie := range cookies {
		if cookie.Name == "cookie_consent" || strings.Contains(cookie.Name, "token") {
			t.Errorf("credential/consent cookie was applied: %s", cookie.Name)
		}
	}
}

func TestPreferencesAPIGetAndSet(t *testing.T) {
	h := newRenderTestHandler()
	get := httptest.NewRecorder()
	h.PreferencesAPIGet(get, httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences", nil))
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), `"prefs"`) || !strings.Contains(get.Body.String(), `"ok": true`) {
		t.Fatalf("GET response = %d %s", get.Code, get.Body.String())
	}

	body := `{"theme":"dark","vidveil_pref_results_per_page":"100","cookie_consent":"all","vidveil_pref_proxy_images":"0","consent_form":"1","consent_preferences":"1"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"preferences":true}`)})
	set := httptest.NewRecorder()
	h.PreferencesAPISet(set, req)
	if set.Code != http.StatusOK || !strings.Contains(set.Body.String(), `"applied"`) || !strings.Contains(set.Body.String(), `"ignored"`) || !strings.Contains(set.Body.String(), `"vidveil_pref_proxy_images"`) {
		t.Fatalf("POST response = %d %s", set.Code, set.Body.String())
	}
	var response struct {
		Data preferenceResult `json:"data"`
	}
	if err := json.Unmarshal(set.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode preference response: %v", err)
	}
	if len(response.Data.Applied) != 3 || len(response.Data.Ignored) != 1 || response.Data.Applied[1] != "vidveil_pref_proxy_images" || response.Data.Ignored[0] != "cookie_consent" {
		t.Fatalf("preference result = applied %v, ignored %v", response.Data.Applied, response.Data.Ignored)
	}
	cookies := set.Result().Cookies()
	if len(cookies) != 3 {
		t.Fatalf("expected three preference cookies, got %d", len(cookies))
	}
	cookieNames := map[string]bool{}
	for _, cookie := range cookies {
		cookieNames[cookie.Name] = true
	}
	if !cookieNames["vidveil_pref_proxy_images"] || !cookieNames["vidveil_pref_results_per_page"] || cookieNames["cookie_consent"] {
		t.Fatalf("preference cookies or API consent write contract violated: %v", cookieNames)
	}
}

func TestPreferencesAPISetCannotUseRequestConsentFields(t *testing.T) {
	h := newRenderTestHandler()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader(`{"theme":"light","consent_form":"1","consent_preferences":"1"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	h.PreferencesAPISet(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"consent_required": true`) {
		t.Fatalf("API consent fields bypassed the stored-consent gate: %d %s", response.Code, response.Body.String())
	}
	if cookies := response.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("API consent fields produced cookies: %#v", cookies)
	}
}

func TestPreferencesAPISetRequiresPreferenceConsent(t *testing.T) {
	h := newRenderTestHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader(`{"theme":"light","vidveil_pref_results_per_page":"50"}`))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	h.PreferencesAPISet(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("POST status = %d, want 200: %s", response.Code, response.Body.String())
	}
	var result struct {
		Data preferenceResult `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode consent-gated response: %v", err)
	}
	if !result.Data.ConsentRequired || len(result.Data.Applied) != 0 || len(result.Data.Ignored) != 2 {
		t.Fatalf("consent-gated result = %#v", result.Data)
	}
	if cookies := response.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("preferences were written without consent: %#v", cookies)
	}
}

func TestPreferencesAPISetRejectsWhenNoSuppliedValueIsValid(t *testing.T) {
	h := newRenderTestHandler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader(`{"theme":"neon"}`))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	h.PreferencesAPISet(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid save status = %d, want %d: %s", rr.Code, http.StatusBadRequest, rr.Body.String())
	}
}

func TestSafePreferenceRedirectRejectsExternalAndMalformedTargets(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://example.test/server/preferences/sync/import", nil)
	for _, target := range []string{"//evil.example", "/\\evil.example", "https://evil.example/path", "/path\r\nLocation: https://evil.example"} {
		if got := safeRelativePreferenceRedirect(target, req); got != "" {
			t.Errorf("unsafe redirect %q accepted as %q", target, got)
		}
	}
	req.Header.Set("Referer", "http://example.test/search")
	if got := safeRefererPreferenceRedirect(req.Referer(), req); got != "" {
		t.Errorf("cross-scheme Referer accepted as %q", got)
	}
}

func TestPreferencesAPIJSONEnvelopeIsValid(t *testing.T) {
	h := newRenderTestHandler()
	rr := httptest.NewRecorder()
	h.PreferencesAPIGet(rr, httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences", nil))
	var response map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response["data"]) == 0 {
		t.Fatalf("missing data envelope: %s", rr.Body.String())
	}
}
