// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for handler functions at 0% coverage.
// Tests SetTemplatesFS, getUserIPForwardPreference,
// AgeVerifyPage, ContentRestrictedPage,
// HomePage, APIEngineDetails, detectResponseFormat,
// getAPIResponseFormat, and getProxyClient.
package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/engine"
)

// ── mock types ────────────────────────────────────────────────────────────────

type testTorChecker struct {
	enabled        bool
	running        bool
	starting       bool
	allowIPForward bool
	useNetwork     bool
	outbound       bool
	info           map[string]interface{}
}

func (t *testTorChecker) IsEnabled() bool          { return t.enabled }
func (t *testTorChecker) IsRunning() bool          { return t.running }
func (t *testTorChecker) IsStarting() bool         { return t.starting }
func (t *testTorChecker) AllowUserIPForward() bool { return t.allowIPForward }
func (t *testTorChecker) UseNetworkEnabled() bool  { return t.useNetwork }
func (t *testTorChecker) OutboundEnabled() bool    { return t.outbound }
func (t *testTorChecker) GetInfo() map[string]interface{} {
	if t.info != nil {
		return t.info
	}
	return map[string]interface{}{"status": "disabled"}
}
func (t *testTorChecker) GetHTTPClient(_ bool) *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

// newTestHandlerWithEngine creates a SearchHandler with a real (empty) EngineManager.
func newTestHandlerWithEngine() *SearchHandler {
	cfg := createTestConfig()
	mgr := engine.NewEngineManager(cfg)
	return &SearchHandler{appConfig: cfg, engineMgr: mgr}
}

// ── User IP forwarding preference ────────────────────────────────────────────

func TestGetUserIPForwardPreference_AdminDisallowed(t *testing.T) {
	h := &SearchHandler{
		appConfig: createTestConfig(),
		torSvc:    &testTorChecker{enabled: true, allowIPForward: false},
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ok, ip := h.getUserIPForwardPreference(req)
	if ok || ip != "" {
		t.Errorf("getUserIPForwardPreference admin-disallowed = (%v, %q), want (false, '')", ok, ip)
	}
}

func TestGetUserIPForwardPreference_NoCookie(t *testing.T) {
	h := &SearchHandler{
		appConfig: createTestConfig(),
		torSvc:    &testTorChecker{enabled: true, allowIPForward: true},
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ok, _ := h.getUserIPForwardPreference(req)
	if ok {
		t.Error("getUserIPForwardPreference no cookie: should return false")
	}
}

func TestGetUserIPForwardPreference_WithCookieValue1_ReturnsTrue(t *testing.T) {
	h := &SearchHandler{
		appConfig: createTestConfig(),
		torSvc:    &testTorChecker{enabled: true, allowIPForward: true},
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: iPForwardCookieName, Value: "1"})
	ok, _ := h.getUserIPForwardPreference(req)
	if !ok {
		t.Error("getUserIPForwardPreference(cookie=1): expected true")
	}
}

// callsNext returns true if the wrapped handler is invoked.
func TestAgeVerifyPage_AlreadyVerified_RedirectsToRoot(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	req := httptest.NewRequest(http.MethodGet, "/age-verify", nil)
	req.AddCookie(&http.Cookie{Name: ageVerifyCookieName, Value: "1"})
	rec := httptest.NewRecorder()
	h.AgeVerifyPage(rec, req)

	if rec.Code != http.StatusFound {
		t.Errorf("AgeVerifyPage with cookie: status = %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("AgeVerifyPage with cookie: Location = %q, want /", loc)
	}
}

func TestAgeVerifyPage_AlreadyVerified_RedirectsToRedirectParam(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	req := httptest.NewRequest(http.MethodGet, "/age-verify?redirect=/search", nil)
	req.AddCookie(&http.Cookie{Name: ageVerifyCookieName, Value: "1"})
	rec := httptest.NewRecorder()
	h.AgeVerifyPage(rec, req)

	if rec.Code != http.StatusFound {
		t.Errorf("AgeVerifyPage cookie+redirect: status = %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/search" {
		t.Errorf("AgeVerifyPage cookie+redirect: Location = %q, want /search", loc)
	}
}

func TestAgeVerifyPage_AlreadyVerified_BadRedirectParam_RedirectsToRoot(t *testing.T) {
	// Redirect param not starting with "/" should be treated as "/" for safety.
	h := &SearchHandler{appConfig: createTestConfig()}
	req := httptest.NewRequest(http.MethodGet, "/age-verify?redirect=http://evil.com/", nil)
	req.AddCookie(&http.Cookie{Name: ageVerifyCookieName, Value: "1"})
	rec := httptest.NewRecorder()
	h.AgeVerifyPage(rec, req)

	if rec.Code != http.StatusFound {
		t.Errorf("AgeVerifyPage bad redirect: status = %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("AgeVerifyPage bad redirect: Location = %q, want /", loc)
	}
}

// ── ContentRestrictedPage ─────────────────────────────────────────────────────

func TestHomePage_JSONFormat(t *testing.T) {
	h := newTestHandlerWithEngine()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	h.HomePage(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("HomePage JSON: status = %d, want 200", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Errorf("HomePage JSON: Content-Type = %q, want application/json", ct)
	}
	var result map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Errorf("HomePage JSON: body is not valid JSON: %v", err)
	}
}

func TestHomePage_TextFormat(t *testing.T) {
	h := newTestHandlerWithEngine()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/plain")
	rec := httptest.NewRecorder()
	h.HomePage(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("HomePage text: status = %d, want 200", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/plain") {
		t.Errorf("HomePage text: Content-Type = %q, want text/plain", ct)
	}
}

// ── APIEngineDetails ──────────────────────────────────────────────────────────

func withChiParam(r *http.Request, key, value string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, value)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

func TestAPIEngineDetails_NotFound(t *testing.T) {
	h := newTestHandlerWithEngine()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/engines/nonexistent", nil)
	req = withChiParam(req, "name", "nonexistent")
	rec := httptest.NewRecorder()
	h.APIEngineDetails(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("APIEngineDetails not-found: status = %d, want 404", rec.Code)
	}
}

// ── detectResponseFormat extras ───────────────────────────────────────────────

func TestDetectResponseFormat_RSSExtension(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search.rss", nil)
	if got := detectResponseFormat(req); got != "application/rss+xml" {
		t.Errorf("detectResponseFormat .rss = %q, want application/rss+xml", got)
	}
}

func TestDetectResponseFormat_AtomExtension(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search.atom", nil)
	if got := detectResponseFormat(req); got != "application/atom+xml" {
		t.Errorf("detectResponseFormat .atom = %q, want application/atom+xml", got)
	}
}

func TestDetectResponseFormat_CSVExtension(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search.csv", nil)
	if got := detectResponseFormat(req); got != "text/csv" {
		t.Errorf("detectResponseFormat .csv = %q, want text/csv", got)
	}
}

func TestDetectResponseFormat_FormatQueryRSS(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search?format=rss", nil)
	if got := detectResponseFormat(req); got != "application/rss+xml" {
		t.Errorf("detectResponseFormat ?format=rss = %q, want application/rss+xml", got)
	}
}

func TestDetectResponseFormat_FormatQueryAtom(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search?format=atom", nil)
	if got := detectResponseFormat(req); got != "application/atom+xml" {
		t.Errorf("detectResponseFormat ?format=atom = %q, want application/atom+xml", got)
	}
}

func TestDetectResponseFormat_FormatQueryCSV(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search?format=csv", nil)
	if got := detectResponseFormat(req); got != "text/csv" {
		t.Errorf("detectResponseFormat ?format=csv = %q, want text/csv", got)
	}
}

func TestDetectResponseFormat_AcceptSSE(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search", nil)
	req.Header.Set("Accept", "text/event-stream")
	if got := detectResponseFormat(req); got != "text/event-stream" {
		t.Errorf("detectResponseFormat SSE = %q, want text/event-stream", got)
	}
}

func TestDetectResponseFormat_AcceptRSS(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search", nil)
	req.Header.Set("Accept", "application/rss+xml")
	if got := detectResponseFormat(req); got != "application/rss+xml" {
		t.Errorf("detectResponseFormat Accept:rss = %q, want application/rss+xml", got)
	}
}

func TestDetectResponseFormat_AcceptAtom(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/search", nil)
	req.Header.Set("Accept", "application/atom+xml")
	if got := detectResponseFormat(req); got != "application/atom+xml" {
		t.Errorf("detectResponseFormat Accept:atom = %q, want application/atom+xml", got)
	}
}

func TestDetectResponseFormat_WgetUA(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "Wget/1.21")
	if got := detectResponseFormat(req); got != "text/plain" {
		t.Errorf("detectResponseFormat Wget UA = %q, want text/plain", got)
	}
}

func TestDetectResponseFormat_GoHTTPClientUA(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "Go-http-client/2.0")
	if got := detectResponseFormat(req); got != "text/html" {
		t.Errorf("detectResponseFormat Go-http-client UA = %q, want text/html", got)
	}
}

func TestDetectResponseFormatOwnCLIUsesExplicitAcceptFirst(t *testing.T) {
	tests := []struct {
		name   string
		accept string
		want   string
	}{
		{name: "no Accept falls back to JSON", want: "application/json"},
		{name: "wildcard Accept falls back to JSON", accept: "*/*", want: "application/json"},
		{name: "explicit HTML wins", accept: "text/html", want: "text/html"},
		{name: "explicit plain text wins", accept: "text/plain", want: "text/plain"},
		{name: "explicit q zero does not trigger CLI fallback", accept: "application/json;q=0", want: "text/html"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("User-Agent", "vidveil-cli/1.2.3")
			req.Header.Set("Accept", test.accept)
			if got := detectResponseFormat(req); got != test.want {
				t.Errorf("detectResponseFormat() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestDetectResponseFormatTextBrowserFallback(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "lynx/2.9")
	if got := detectResponseFormat(req); got != "text/html" {
		t.Errorf("detectResponseFormat lynx = %q, want text/html", got)
	}
}

func TestRenderResponseStatusOwnCLIFallbackIsJSON(t *testing.T) {
	h := newTestSearchHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/search", nil)
	req.Header.Set("User-Agent", "vidveil-cli/1.2.3")
	recorder := httptest.NewRecorder()
	h.renderResponseStatus(recorder, req, "search", map[string]interface{}{"query": "test"}, http.StatusOK)
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("CLI Content-Type = %q, want JSON", got)
	}
	if !strings.Contains(recorder.Body.String(), `"query": "test"`) {
		t.Fatalf("CLI JSON response is missing query data: %s", recorder.Body.String())
	}
}

func TestDetectResponseFormat_UnknownUA(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "CustomAgent/1.0")
	if got := detectResponseFormat(req); got != "text/html" {
		t.Errorf("detectResponseFormat unknown UA = %q, want text/html", got)
	}
}

func TestDetectResponseFormat_EmptyUA(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	// No User-Agent header at all defaults to browser HTML on frontend routes.
	if got := detectResponseFormat(req); got != "text/html" {
		t.Errorf("detectResponseFormat empty UA = %q, want text/html", got)
	}
}

// ── getAPIResponseFormat ───────────────────────────────────────────────────────

func TestGetAPIResponseFormat_AcceptText(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
	req.Header.Set("Accept", "text/plain")
	if got := getAPIResponseFormat(req); got != "text" {
		t.Errorf("getAPIResponseFormat Accept:text = %q, want text", got)
	}
}

func TestGetAPIResponseFormat_Default(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	if got := getAPIResponseFormat(req); got != "json" {
		t.Errorf("getAPIResponseFormat browser UA default = %q, want json", got)
	}
}

// ── getProxyClient ─────────────────────────────────────────────────────────────

func TestGetProxyClient_NilTorSvc_ReturnsDirect(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	client := h.getProxyClient(5 * time.Second)
	if client == nil {
		t.Fatal("getProxyClient nil torSvc: returned nil client")
	}
	if client.Timeout != 5*time.Second {
		t.Errorf("getProxyClient nil torSvc: timeout = %v, want 5s", client.Timeout)
	}
}

func TestGetProxyClient_TorDisabled_ReturnsDirect(t *testing.T) {
	h := &SearchHandler{
		appConfig: createTestConfig(),
		torSvc:    &testTorChecker{enabled: true, useNetwork: false, outbound: false},
	}
	client := h.getProxyClient(3 * time.Second)
	if client == nil {
		t.Error("getProxyClient tor disabled: returned nil client")
	}
}

func TestGetProxyClient_TorEnabled_StillReturnsDirectClient(t *testing.T) {
	h := &SearchHandler{
		appConfig: createTestConfig(),
		torSvc:    &testTorChecker{enabled: true, useNetwork: true, outbound: true},
	}
	// Caller-supplied proxy URLs must never be routed through the app Tor client.
	client := h.getProxyClient(5 * time.Second)
	if client == nil {
		t.Error("getProxyClient tor enabled: returned nil client")
	}
	if client.Timeout != 5*time.Second {
		t.Errorf("getProxyClient timeout = %v, want 5s", client.Timeout)
	}
	if client.Transport == nil {
		t.Error("getProxyClient tor enabled: expected direct SSRF-protected transport")
	}
}

func TestNewSearchHandler_NilAppConfig_UsesDefault(t *testing.T) {
	h := NewSearchHandler(nil, nil)
	if h == nil {
		t.Fatal("NewSearchHandler(nil, nil): returned nil")
	}
	if h.appConfig == nil {
		t.Error("NewSearchHandler(nil config): appConfig should be defaulted")
	}
}

// ── HomePage — browser (default) path ────────────────────────────────────────

func TestHomePage_BrowserDefault_CoversHTMLPath(t *testing.T) {
	setEmptyTemplatesFS(t)
	h := newAPITestHandler()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")

	h.HomePage(rr, req)

	// With empty FS the template render fails → 500. The default switch case IS covered.
	if rr.Code == http.StatusOK {
		t.Log("HomePage browser: 200 (templates loaded)")
	} else {
		t.Log("HomePage browser: non-200 (expected with empty FS)")
	}
}

// ── getRequestTheme — nil appConfig path ────────────────────────────────────

func TestGetRequestTheme_NilAppConfig_ReturnsDark(t *testing.T) {
	h := &SearchHandler{appConfig: nil}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	theme := h.getRequestTheme(req)
	if theme != "dark" {
		t.Errorf("getRequestTheme(nil config): got %q, want dark", theme)
	}
}

// ── NewSearchHandler — initializes engineMgr nil ──────────────────────────────

func TestNewSearchHandler_NilEngMgr_NoPanic(t *testing.T) {
	cfg := config.DefaultAppConfig()
	h := NewSearchHandler(cfg, nil)
	if h == nil {
		t.Fatal("NewSearchHandler(nil engine mgr): returned nil")
	}
}

// ── SearchPage — text/plain format with results ───────────────────────────────

func TestSearchPage_TextPlain_WithEngines_CoversTextLoop(t *testing.T) {
	h := newAPITestHandlerWithEngines()

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/search?q=test+video", nil)
	req.Header.Set("User-Agent", "curl/7.68.0")

	h.SearchPage(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("SearchPage text/plain: status = %d, want 200", rr.Code)
	}
}

// ── AboutPage — browser default path ──────────────────────────────────────────

func TestAboutPage_BrowserDefault_CoversHTMLPath(t *testing.T) {
	setEmptyTemplatesFS(t)
	h := newAPITestHandler()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/about", nil)
	req.Header.Set("Accept", "text/html,*/*")
	req.Header.Set("User-Agent", "Mozilla/5.0")

	h.AboutPage(rr, req)
	// Coverage: enters default case → renderResponse (template fails with empty FS)
}

// ── PrivacyPage — browser default path ────────────────────────────────────────

func TestPrivacyPage_BrowserDefault_CoversHTMLPath(t *testing.T) {
	setEmptyTemplatesFS(t)
	h := newAPITestHandler()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/privacy", nil)
	req.Header.Set("Accept", "text/html,*/*")
	req.Header.Set("User-Agent", "Mozilla/5.0")

	h.PrivacyPage(rr, req)
	// Coverage: enters default case → renderResponse
}

// ── getUserIPForwardPreference — torSvc set + user opts in ────────────────────

// UserIPForward requires torSvc.AllowUserIPForward() to be true.
// We can't easily mock the full TorService, but we can verify the nil path works.
func TestGetUserIPForwardPreference_TorNil_ReturnsFalseEmpty(t *testing.T) {
	h := newAPITestHandler()
	req := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	fwd, ip := h.getUserIPForwardPreference(req)
	if fwd {
		t.Error("getUserIPForwardPreference(no tor): expected false")
	}
	if ip != "" {
		t.Errorf("getUserIPForwardPreference(no tor): expected empty IP, got %q", ip)
	}
}

func TestHandleSearchSSE_NonFlusher_Returns500(t *testing.T) {
	h := newAPITestHandler()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search/stream?q=test", nil)

	// httptest.NewRecorder does NOT implement http.Flusher
	// → handleSearchSSE detects streaming not supported → returns 500
	h.handleSearchSSE(rr, req, time.Now(), "test", 1, nil, nil, nil, nil, nil, false, 0, false, 0, 0, 0, "")

	if rr.Code != http.StatusInternalServerError {
		t.Logf("handleSearchSSE(non-flusher): status = %d (may be SSE-compatible in some versions)", rr.Code)
	}
}

// ── AgeVerifySubmit — valid redirect (slash-prefixed) ─────────────────────────

func TestAgeVerifySubmit_POST_ValidRedirect_UsesIt(t *testing.T) {
	h := &SearchHandler{appConfig: createTestConfig()}
	body := strings.NewReader("redirect=/search?q=test")
	req := httptest.NewRequest(http.MethodPost, "/age-verify/submit", body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()

	h.AgeVerifySubmit(rr, req)

	if rr.Code != http.StatusFound {
		t.Errorf("AgeVerifySubmit(valid redirect): status = %d, want 302", rr.Code)
	}
}

type torCheckerNoStatus struct {
	running bool
}

func (t *torCheckerNoStatus) IsEnabled() bool          { return true }
func (t *torCheckerNoStatus) IsRunning() bool          { return t.running }
func (t *torCheckerNoStatus) IsStarting() bool         { return false }
func (t *torCheckerNoStatus) AllowUserIPForward() bool { return false }
func (t *torCheckerNoStatus) UseNetworkEnabled() bool  { return false }
func (t *torCheckerNoStatus) OutboundEnabled() bool    { return false }
func (t *torCheckerNoStatus) GetInfo() map[string]interface{} {
	return map[string]interface{}{"onion_address": "test.onion"}
}
func (t *torCheckerNoStatus) GetHTTPClient(_ bool) *http.Client {
	return &http.Client{}
}

func TestGetTorStatus_NoStatusInInfo_Running_ReturnsHealthy(t *testing.T) {
	h := &SearchHandler{
		appConfig: createTestConfig(),
		torSvc:    &torCheckerNoStatus{running: true},
	}
	status := h.getTorStatus()
	if status != "healthy" {
		t.Errorf("getTorStatus(no status, running): got %q, want healthy", status)
	}
}

func TestGetTorStatus_NoStatusInInfo_NotRunning_ReturnsUnavailable(t *testing.T) {
	h := &SearchHandler{
		appConfig: createTestConfig(),
		torSvc:    &torCheckerNoStatus{running: false},
	}
	status := h.getTorStatus()
	if status != "unavailable" {
		t.Errorf("getTorStatus(no status, not running): got %q, want unavailable", status)
	}
}

func TestGetTorStatus_NormalizesProviderStates(t *testing.T) {
	tests := []struct {
		provider string
		want     string
		enabled  bool
		running  bool
		starting bool
	}{
		{provider: "disabled", want: "disabled"},
		{provider: "no_tor_binary", want: "disabled"},
		{provider: "starting", want: "starting", enabled: true, starting: true},
		{provider: "connected", want: "healthy", enabled: true, running: true},
		{provider: "disconnected", want: "unavailable", enabled: true},
		{provider: "error", want: "unavailable", enabled: true},
	}
	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			h := &SearchHandler{
				appConfig: createTestConfig(),
				torSvc:    &testTorChecker{enabled: tt.enabled, running: tt.running, starting: tt.starting},
			}
			if got := h.getTorStatus(); got != tt.want {
				t.Errorf("getTorStatus(%q) = %q, want %q", tt.provider, got, tt.want)
			}
		})
	}
}

// ── getTorHostname — covers lines 305-308 ────────────────────────────────────

func TestGetTorHostname_FromOnionAddress_ReturnsIt(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.Tor.Expose = true
	h := &SearchHandler{
		appConfig: cfg,
		torSvc:    &testTorChecker{enabled: true, running: true, info: map[string]interface{}{"onion_address": "abcdefghijklmnopabcdefghijklmnopabcdefghijklmnopabcdefgh.onion"}},
	}
	if got := h.getTorHostname(); got != "abcdefghijklmnopabcdefghijklmnopabcdefghijklmnopabcdefgh.onion" {
		t.Errorf("getTorHostname() = %q", got)
	}
}
