// SPDX-License-Identifier: MIT
// AI.md PART 23: Test coverage for handlers
package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

// createTestConfig returns a test configuration
func createTestConfig() *config.AppConfig {
	return &config.AppConfig{
		Server: config.ServerSettings{
			Branding: config.ServerBrandingConfig{
				Title:       "Test Vidveil",
				Description: "Test Description",
			},
			FQDN: "test.example.com",
			Port: "8080",
			Mode: "development",
			Database: config.DatabaseConfig{
				Driver: "none",
			},
			Contact: config.ContactConfig{Security: config.ContactRoleConfig{Email: "security@test.example.com"}},
		},
		Web: config.WebConfig{
			LLMS: config.LLMSConfig{IncludeEndpoints: true},
			UI: config.UIConfig{
				Theme: "dark",
			},
			Security: config.WebSecurityConfig{Expires: "2025-12-31T00:00:00Z"},
		},
	}
}

func isolateMaintenanceDataDir(t *testing.T) {
	t.Helper()
	t.Setenv("DATA_DIR", t.TempDir())
}

func TestHealthCheck(t *testing.T) {
	// Skip this test as HealthCheck requires engineMgr
	t.Skip("Requires engine manager initialization")
}

func TestRobotsTxt(t *testing.T) {
	t.Setenv("DOMAIN", "test.example.com")
	cfg := createTestConfig()
	// robots.txt uses the shared wildcard policy; the admin prefix is appended
	// by the handler even when absent from the deny list.
	cfg.Web.Robots = config.RobotsConfig{
		Allow: []string{"/"},
		Deny:  []string{"/search", "/api/"},
	}
	h := &SearchHandler{appConfig: cfg}

	req := httptest.NewRequest("GET", "https://test.example.com/robots.txt", nil)
	rr := httptest.NewRecorder()

	h.RobotsTxt(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("RobotsTxt returned status %d, want %d", rr.Code, http.StatusOK)
	}

	body := rr.Body.String()
	if !strings.Contains(body, "User-agent: *") {
		t.Error("RobotsTxt should contain 'User-agent: *'")
	}

	if !strings.Contains(body, "Disallow: /search") {
		t.Error("RobotsTxt should disallow /search")
	}

	if !strings.Contains(body, "Disallow: /api/") {
		t.Error("RobotsTxt should disallow /api/")
	}

	if strings.Contains(body, "Disallow: /server/admin/") {
		t.Error("RobotsTxt should not advertise a nonexistent admin route")
	}

	if !strings.Contains(body, "Sitemap:") {
		t.Error("RobotsTxt should contain Sitemap directive")
	}

	if strings.Contains(body, "User-agent: GPTBot") || strings.Contains(body, "User-agent: ClaudeBot") {
		t.Error("RobotsTxt should apply the wildcard policy without AI-specific stanzas")
	}

	contentType := rr.Header().Get("Content-Type")
	if contentType != "text/plain" {
		t.Errorf("RobotsTxt Content-Type = %s, want text/plain", contentType)
	}
}

func TestSecurityTxt(t *testing.T) {
	t.Setenv("DOMAIN", "test.example.com")
	cfg := createTestConfig()
	cfg.Server.I18N.DefaultLanguage = "fr"
	cfg.Server.I18N.AvailableLanguages = []string{"en", "fr", "de", "fr"}
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(createTestConfig()) })
	h := &SearchHandler{appConfig: cfg}

	req := httptest.NewRequest("GET", "https://test.example.com/.well-known/security.txt", nil)
	rr := httptest.NewRecorder()

	h.SecurityTxt(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("SecurityTxt returned status %d, want %d", rr.Code, http.StatusOK)
	}

	body := rr.Body.String()
	if !strings.Contains(body, "Contact:") {
		t.Error("SecurityTxt should contain 'Contact:'")
	}

	if !strings.Contains(body, "Expires:") {
		t.Error("SecurityTxt should contain 'Expires:'")
	}

	if !strings.Contains(body, "Policy: https://test.example.com/server/security/policy\n") {
		t.Errorf("SecurityTxt policy URL should use the policy page: %s", body)
	}
	if !strings.Contains(body, "Preferred-Languages: fr, en, de\n") {
		t.Errorf("SecurityTxt should list configured languages with the default first: %s", body)
	}

	contentType := rr.Header().Get("Content-Type")
	if contentType != "text/plain; charset=utf-8" {
		t.Errorf("SecurityTxt Content-Type = %s, want text/plain; charset=utf-8", contentType)
	}
}

func TestSecurityTxtOmitsSingleLanguageAndOverlayLanguageMetadata(t *testing.T) {
	cfg := createTestConfig()
	cfg.Server.I18N.DefaultLanguage = "en"
	cfg.Server.I18N.AvailableLanguages = []string{"en"}
	cfg.Server.Tor.OnionAddress = "vidveiltest.onion"
	cfg.Server.I2P.Enabled = true
	cfg.Server.I2P.Address = "vidveiltest.i2p"
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(createTestConfig()) })
	h := &SearchHandler{appConfig: cfg}

	for _, host := range []string{"example.com", "vidveiltest.onion", "vidveiltest.i2p"} {
		t.Run(host, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://"+host+"/.well-known/security.txt", nil)
			req.Host = host
			rr := httptest.NewRecorder()
			h.SecurityTxt(rr, req)
			if strings.Contains(rr.Body.String(), "Preferred-Languages:") {
				t.Errorf("single-language/overlay security.txt exposed language metadata: %s", rr.Body.String())
			}
		})
	}
}

func TestRequiredWellKnownFilesAllowDataDirectoryOverrides(t *testing.T) {
	dataDir := t.TempDir()
	wellKnownDir := filepath.Join(dataDir, "web", ".well-known")
	if err := os.MkdirAll(wellKnownDir, 0700); err != nil {
		t.Fatal(err)
	}
	h := &SearchHandler{appConfig: createTestConfig(), dataDir: dataDir}
	for _, route := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{name: "security.txt", handler: h.SecurityTxt},
		{name: "llms.txt", handler: h.LlmsTxt},
	} {
		t.Run(route.name, func(t *testing.T) {
			want := "operator override for " + route.name + "\n"
			if err := os.WriteFile(filepath.Join(wellKnownDir, route.name), []byte(want), 0600); err != nil {
				t.Fatal(err)
			}
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "https://example.com/.well-known/"+route.name, nil)
			route.handler(rr, req)
			if rr.Code != http.StatusOK || rr.Body.String() != want {
				t.Errorf("override response = (%d, %q), want (200, %q)", rr.Code, rr.Body.String(), want)
			}
		})
	}
}

func TestSecurityTxtTorVariantSuppressesClearnetURLAndOverride(t *testing.T) {
	cfg := createTestConfig()
	cfg.Web.Security.ReportURL = "https://github.com/apimgr/vidveil/security/advisories/new"
	cfg.Server.Tor.OnionAddress = "vidveiltest.onion"
	cfg.Server.Tor.ContactEmail = "security@tor.example"
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(createTestConfig()) })
	dataDir := t.TempDir()
	wellKnownDir := filepath.Join(dataDir, "web", ".well-known")
	if err := os.MkdirAll(wellKnownDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wellKnownDir, "security.txt"), []byte("Contact: https://github.com/clearnet-override\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := &SearchHandler{appConfig: cfg, dataDir: dataDir}
	req := httptest.NewRequest(http.MethodGet, "http://vidveiltest.onion/.well-known/security.txt", nil)
	req.Host = "vidveiltest.onion"
	rr := httptest.NewRecorder()
	h.SecurityTxt(rr, req)
	body := rr.Body.String()
	for _, forbidden := range []string{"github.com", "Preferred-Languages:", "https://"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("Tor security.txt contains clearnet/fingerprinting content %q: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, "Contact: mailto:security@tor.example\n") || !strings.Contains(body, "Policy: http://vidveiltest.onion/server/security/policy\n") {
		t.Errorf("Tor security.txt does not use the onion host and Tor contact: %s", body)
	}
}

func TestSitemapXML(t *testing.T) {
	t.Setenv("DOMAIN", "test.example.com")
	cfg := createTestConfig()
	cfg.Server.SEO.Sitemap.MaxURLs = 50000
	h := &SearchHandler{appConfig: cfg}

	req := httptest.NewRequest("GET", "https://test.example.com/sitemap.xml", nil)
	rr := httptest.NewRecorder()

	h.SitemapXML(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("SitemapXML returned status %d, want %d", rr.Code, http.StatusOK)
	}

	body := rr.Body.String()
	if !strings.Contains(body, "<?xml") {
		t.Error("SitemapXML should be valid XML")
	}

	if !strings.Contains(body, "<urlset") {
		t.Error("SitemapXML should contain <urlset>")
	}

	if !strings.Contains(body, "<url>") {
		t.Error("SitemapXML should contain <url> elements")
	}

	if !strings.Contains(body, "<loc>") {
		t.Error("SitemapXML should contain <loc> elements")
	}
	for _, expected := range []string{"/server/docs/swagger", "/server/docs/graphql", "/server/help/mcp", "/server/security/policy", "/server/security/thanks"} {
		if !strings.Contains(body, expected) {
			t.Errorf("SitemapXML should contain %q", expected)
		}
	}
	if strings.Contains(body, "<lastmod>") {
		t.Error("SitemapXML must omit lastmod when no accurate page modification time is available")
	}
	for _, privatePath := range []string{"/server/preferences", "/favorites", "/server/security/report/"} {
		if strings.Contains(body, privatePath) {
			t.Errorf("SitemapXML must not expose personalized path %q", privatePath)
		}
	}

	contentType := rr.Header().Get("Content-Type")
	if !strings.Contains(contentType, "application/xml") {
		t.Errorf("SitemapXML Content-Type = %s, want application/xml", contentType)
	}
}

func TestSitemapXMLHonorsConfig(t *testing.T) {
	t.Setenv("DOMAIN", "test.example.com")
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}
	rr := httptest.NewRecorder()
	h.SitemapXML(rr, httptest.NewRequest("GET", "https://test.example.com/sitemap.xml", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("always-on sitemap status = %d, want %d", rr.Code, http.StatusOK)
	}

	cfg.Server.SEO.Sitemap.MaxURLs = 1
	rr = httptest.NewRecorder()
	h.SitemapXML(rr, httptest.NewRequest("GET", "https://test.example.com/sitemap.xml", nil))
	if !strings.Contains(rr.Body.String(), "<sitemapindex") || !strings.Contains(rr.Body.String(), "https://test.example.com/sitemap-1.xml") {
		t.Fatalf("sitemap index is missing its first absolute child URL: %s", rr.Body.String())
	}

	rr = httptest.NewRecorder()
	h.SitemapChildXML(rr, httptest.NewRequest("GET", "https://test.example.com/sitemap-1.xml", nil))
	if got := rr.Code; got != http.StatusOK {
		t.Fatalf("first child sitemap status = %d, want %d", got, http.StatusOK)
	}
	if got := strings.Count(rr.Body.String(), "<url>"); got != 1 {
		t.Fatalf("first child sitemap URL count = %d, want 1", got)
	}

	rr = httptest.NewRecorder()
	h.SitemapChildXML(rr, httptest.NewRequest("GET", "https://test.example.com/sitemap-13.xml", nil))
	if got := rr.Code; got != http.StatusNotFound {
		t.Fatalf("out-of-range child sitemap status = %d, want %d", got, http.StatusNotFound)
	}

	maxInt := int(^uint(0) >> 1)
	rr = httptest.NewRecorder()
	h.SitemapChildXML(rr, httptest.NewRequest("GET", "https://test.example.com/sitemap-"+strconv.Itoa(maxInt)+".xml", nil))
	if got := rr.Code; got != http.StatusNotFound {
		t.Fatalf("maximum integer child sitemap status = %d, want %d", got, http.StatusNotFound)
	}
}

func TestRobotsDirectiveIndexesPublicSecurityPolicy(t *testing.T) {
	req := httptest.NewRequest("GET", "/server/security/policy", nil)
	if got := robotsDirective(req); got != "index,follow" {
		t.Fatalf("robots directive for public security policy = %q, want index,follow", got)
	}
}

func TestJSONResponse(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	rr := httptest.NewRecorder()
	h.jsonResponse(rr, map[string]interface{}{
		"ok":   true,
		"data": "test",
	})

	if rr.Code != http.StatusOK {
		t.Errorf("jsonResponse returned status %d, want %d", rr.Code, http.StatusOK)
	}

	contentType := rr.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("jsonResponse Content-Type = %s, want application/json", contentType)
	}

	var response map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Errorf("jsonResponse returned invalid JSON: %v", err)
	}

	// Per model.SearchResponse: API uses "ok" field, not "success"
	if response["ok"] != true {
		t.Error("jsonResponse should contain ok: true")
	}
}

func TestJSONError(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	rr := httptest.NewRecorder()
	h.jsonError(rr, "Test error", "TEST_ERROR", http.StatusBadRequest)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("jsonError returned status %d, want %d", rr.Code, http.StatusBadRequest)
	}

	contentType := rr.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("jsonError Content-Type = %s, want application/json", contentType)
	}

	var response map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Errorf("jsonError returned invalid JSON: %v", err)
	}

	// Per AI.md PART 14: Error response format
	if response["ok"] != false {
		t.Error("jsonError should contain ok: false")
	}

	// Per AI.md PART 14: error field contains the ERROR_CODE
	if response["error"] != "TEST_ERROR" {
		t.Errorf("jsonError error = %s, want 'TEST_ERROR'", response["error"])
	}

	// Per AI.md PART 14: message field contains human-readable message
	if response["message"] != "Test error" {
		t.Errorf("jsonError message = %s, want 'Test error'", response["message"])
	}
}

func TestAPISearch_MissingQuery(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	req := httptest.NewRequest("GET", "/api/v1/search", nil)
	rr := httptest.NewRecorder()

	h.APISearch(rr, req)

	// Missing query should return bad request before hitting engine manager
	if rr.Code != http.StatusBadRequest {
		t.Errorf("APISearch returned status %d, want %d", rr.Code, http.StatusBadRequest)
	}

	var response map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Errorf("APISearch returned invalid JSON: %v", err)
	}

	// Per AI.md PART 9: standard error code for validation failures
	if response["error"] != "VALIDATION_FAILED" {
		t.Errorf("APISearch error = %s, want 'VALIDATION_FAILED'", response["error"])
	}
}

func TestAPISearch_TextFormat_MissingQuery(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	req := httptest.NewRequest("GET", "/api/v1/search", nil)
	req.Header.Set("Accept", "text/plain")
	rr := httptest.NewRecorder()

	h.APISearch(rr, req)

	// Missing query should return bad request (JSON error response)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("APISearch returned status %d, want %d", rr.Code, http.StatusBadRequest)
	}
}

func TestAPIAutocomplete_Empty(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	req := httptest.NewRequest("GET", "/api/v1/autocomplete", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()

	h.APIAutocomplete(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("APIAutocomplete returned status %d, want %d", rr.Code, http.StatusOK)
	}

	var response map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Errorf("APIAutocomplete returned invalid JSON: %v", err)
	}

	// Per model.SearchResponse: API uses "ok" field, not "success"
	if response["ok"] != true {
		t.Error("APIAutocomplete should return ok: true")
	}

	payload, ok := response["data"].(map[string]interface{})
	if !ok {
		t.Fatal("APIAutocomplete should return the standard data envelope")
	}
	suggestions, ok := payload["suggestions"].([]interface{})
	if !ok {
		t.Error("APIAutocomplete should return suggestions array")
	}

	// Empty query returns popular searches
	if len(suggestions) == 0 {
		t.Error("APIAutocomplete should return popular suggestions for empty query")
	}

	// Check type is "popular"
	if payload["type"] != "popular" {
		t.Errorf("APIAutocomplete should return type 'popular' for empty query, got %v", payload["type"])
	}
}

func TestAgeVerifyMiddleware_StaticBypass(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	// Test that static files bypass age verification
	handler := h.AgeVerifyMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	}))

	testPaths := []string{
		"/static/css/style.css",
		"/static/js/app.js",
		"/api/v1/search",
		"/healthz",
		"/robots.txt",
		"/age-verify",
		"/sw.js",
		"/manifest.json",
	}

	for _, path := range testPaths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest("GET", path, nil)
			rr := httptest.NewRecorder()

			handler.ServeHTTP(rr, req)

			if rr.Code != http.StatusOK {
				t.Errorf("Path %s should bypass age verify, got status %d", path, rr.Code)
			}
		})
	}
}

func TestAgeVerifyMiddleware_RequiresVerification(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	handler := h.AgeVerifyMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Request without cookie should redirect
	req := httptest.NewRequest("GET", "/search?q=test", nil)
	rr := httptest.NewRecorder()

	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusFound {
		t.Errorf("Expected redirect status %d, got %d", http.StatusFound, rr.Code)
	}

	location := rr.Header().Get("Location")
	if !strings.HasPrefix(location, "/age-verify") {
		t.Errorf("Expected redirect to /age-verify, got %s", location)
	}
}

func TestAgeVerifyMiddleware_WithCookie(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	handler := h.AgeVerifyMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Request with valid cookie should pass through
	req := httptest.NewRequest("GET", "/search?q=test", nil)
	req.AddCookie(&http.Cookie{
		Name:  "age_verified",
		Value: "1",
	})
	rr := httptest.NewRecorder()

	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected status %d with valid cookie, got %d", http.StatusOK, rr.Code)
	}
}

func TestAgeVerifySubmit(t *testing.T) {
	cfg := createTestConfig()
	h := &SearchHandler{appConfig: cfg}

	// GET request should redirect
	req := httptest.NewRequest("GET", "/age-verify/submit", nil)
	rr := httptest.NewRecorder()
	h.AgeVerifySubmit(rr, req)
	if rr.Code != http.StatusFound {
		t.Errorf("GET AgeVerifySubmit should redirect, got %d", rr.Code)
	}

	// POST request should set cookie and redirect
	req = httptest.NewRequest("POST", "/age-verify/submit", strings.NewReader("redirect=/"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr = httptest.NewRecorder()
	h.AgeVerifySubmit(rr, req)

	if rr.Code != http.StatusFound {
		t.Errorf("POST AgeVerifySubmit should redirect, got %d", rr.Code)
	}

	// Check that cookie was set
	cookies := rr.Result().Cookies()
	found := false
	for _, c := range cookies {
		if c.Name == "age_verified" && c.Value == "1" {
			found = true
			break
		}
	}
	if !found {
		t.Error("AgeVerifySubmit should set age_verified cookie")
	}
}

func TestGetUptime(t *testing.T) {
	uptime := getUptime()
	if uptime == "" {
		t.Error("getUptime should return a non-empty string")
	}

	// Should contain time units
	hasTimeUnit := strings.Contains(uptime, "h") ||
		strings.Contains(uptime, "m") ||
		strings.Contains(uptime, "s") ||
		strings.Contains(uptime, "d")
	if !hasTimeUnit {
		t.Errorf("getUptime should contain time units, got %s", uptime)
	}
}

func TestSetTemplatesFS(t *testing.T) {
	// Just test that it doesn't panic
	// SetTemplatesFS(embed.FS{})
	// This is a basic smoke test
}

func TestNewHandler(t *testing.T) {
	cfg := createTestConfig()

	// Test handler creation
	h := NewSearchHandler(cfg, nil)

	if h == nil {
		t.Fatal("New should return non-nil handler")
	}

	if h.appConfig != cfg {
		t.Error("Handler should store config reference")
	}

	// Engine manager can be nil
	if h.engineMgr != nil {
		t.Error("Handler should have nil engine manager when passed nil")
	}
}
