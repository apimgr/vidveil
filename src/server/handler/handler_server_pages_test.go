// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for renderServerTemplate main body (handler/server.go lines 90-125).
// Uses os.DirFS("..") to provide the real template filesystem from within the handler package.
package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/apiroute"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/notify"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

func simpleCaptchaFormValues(t *testing.T, h *ServerHandler, r *http.Request) string {
	t.Helper()
	id, question := h.newSimpleCaptcha(r)
	parts := strings.Fields(question)
	if len(parts) < 3 {
		t.Fatalf("invalid captcha question %q", question)
	}
	left, err := strconv.Atoi(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	right, err := strconv.Atoi(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	answer := left + right
	if parts[1] == "-" {
		answer = left - right
	}
	return "captcha_id=" + url.QueryEscape(id) + "&captcha_answer=" + strconv.Itoa(answer)
}

func addSimpleCaptcha(t *testing.T, h *ServerHandler, form url.Values) {
	t.Helper()
	if h.secretsMgr != nil {
		h.appConfig.Server.Pages.Contact.Antispam.MinFillSeconds = 0
		form.Set("form_token", h.issueContactFormToken(httptest.NewRequest(http.MethodGet, "/server/contact", nil)))
	}
	values, err := url.ParseQuery(simpleCaptchaFormValues(t, h, httptest.NewRequest(http.MethodGet, "/server/contact", nil)))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range values {
		form.Set(key, value[0])
	}
}

// setRealTemplatesFS installs the on-disk template filesystem for tests that exercise
// server page rendering. The handler package resides at src/server/handler/ so the
// parent directory src/server/ is the root of the template tree.
func setRealTemplatesFS(t *testing.T) {
	t.Helper()
	prev := templatesFS
	SetTemplatesFS(os.DirFS(".."))
	t.Cleanup(func() { templatesFS = prev })
}

func newServerHandler(t *testing.T) *ServerHandler {
	t.Helper()
	return NewServerHandler(config.DefaultAppConfig())
}

func TestServerHandler_AboutPage_Returns200(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rr := httptest.NewRecorder()
	h.AboutPage(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("AboutPage: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
	ct := rr.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/html") {
		t.Errorf("AboutPage: Content-Type=%q want text/html", ct)
	}
	if !strings.Contains(rr.Body.String(), `class="policy-link" href="/server/privacy#cookie-preferences" data-js-cookie-preferences`) {
		t.Error("AboutPage omitted the configured Manage Preferences link from the consent banner")
	}
	for _, key := range []string{"about.feature_favorites", "about.feature_owner_tokens", "about.feature_offline", "about.feature_content_safeguards", "about.feature_i2p", "about.feature_geo_desc"} {
		if translated := i18n.Translate("en", key); translated == key || !strings.Contains(rr.Body.String(), translated) {
			t.Errorf("AboutPage omitted IDEA.md feature %q", key)
		}
	}
	if docsLabel := i18n.Translate("en", "about.link_docs"); !strings.Contains(rr.Body.String(), `href="https://vidveil.readthedocs.io/"`) || !strings.Contains(rr.Body.String(), docsLabel) {
		t.Error("AboutPage omitted its documentation link")
	}
	if strings.Count(rr.Body.String(), `href="https://vidveil.readthedocs.io/"`) < 2 {
		t.Error("AboutPage footer omitted its canonical documentation link")
	}
	if strings.Contains(rr.Body.String(), "content-ID policies") || !strings.Contains(rr.Body.String(), "no durable public content records") {
		t.Error("AboutPage GeoIP summary contradicts the IDEA.md content-restriction scope")
	}
}

func TestServerHandler_AboutPage_JSONMatchesAPIResponse(t *testing.T) {
	h := newServerHandler(t)
	frontendRequest := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	frontendRequest.Header.Set("Accept", "application/json")
	frontendResponse := httptest.NewRecorder()
	h.AboutPage(frontendResponse, frontendRequest)
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/about", nil)
	apiRequest.Header.Set("Accept", "application/json")
	apiResponse := httptest.NewRecorder()
	h.APIAbout(apiResponse, apiRequest)
	if frontendResponse.Code != http.StatusOK || frontendResponse.Header().Get("Content-Type") != apiResponse.Header().Get("Content-Type") || frontendResponse.Body.String() != apiResponse.Body.String() {
		t.Errorf("About JSON response differs from paired API: frontend status=%d type=%q body=%s; API status=%d type=%q body=%s", frontendResponse.Code, frontendResponse.Header().Get("Content-Type"), frontendResponse.Body.String(), apiResponse.Code, apiResponse.Header().Get("Content-Type"), apiResponse.Body.String())
	}
}

func TestServerHandler_TextPlainPagesSetConvertedContentLength(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	pages := []struct {
		name string
		path string
		h    func(http.ResponseWriter, *http.Request)
	}{
		{name: "about", path: "/server/about", h: h.AboutPage},
		{name: "privacy", path: "/server/privacy", h: h.PrivacyPage},
		{name: "contact", path: "/server/contact", h: h.ContactPage},
		{name: "help", path: "/server/help", h: h.HelpPage},
	}
	for _, page := range pages {
		t.Run(page.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, page.path, nil)
			req.Header.Set("Accept", "text/plain")
			response := httptest.NewRecorder()
			page.h(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("%s status = %d, want %d", page.name, response.Code, http.StatusOK)
			}
			if got, want := response.Header().Get("Content-Length"), strconv.Itoa(response.Body.Len()); got != want {
				t.Errorf("%s Content-Length = %q, want %q", page.name, got, want)
			}
		})
	}
}

func TestServerHandler_AboutPage_PreservesConfiguredBaseURL(t *testing.T) {
	setRealTemplatesFS(t)
	cfg := config.DefaultAppConfig()
	cfg.Server.BaseURL = "/mounted"
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(nil) })
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/mounted/server/about", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.AboutPage(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("AboutPage with base URL: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, expected := range []string{`href="/mounted/server/privacy"`, `href="/mounted/static/css/common.css`, `href="/mounted/manifest.json?v=`} {
		if !strings.Contains(response.Body.String(), expected) {
			t.Errorf("AboutPage with base URL missing %q", expected)
		}
	}
}

func TestServerHandler_AboutPageSubstitutesOperatorVariables(t *testing.T) {
	setRealTemplatesFS(t)
	cfg := config.DefaultAppConfig()
	cfg.Server.Branding.Content.About.Format = "md"
	cfg.Server.Branding.Content.About.Body.Values = map[string]string{"en": "Project {project_name}, version {project_version}, year {current_year}."}
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.AboutPage(response, req)
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "Project vidveil, version ") || !strings.Contains(body, strconv.Itoa(time.Now().Year())) || strings.Contains(body, "{project_") || strings.Contains(body, "{current_year}") {
		t.Errorf("About operator placeholders were not substituted: status=%d body=%s", response.Code, body)
	}
}

func TestServerHandler_AboutPage_TextBrowserUsesNoJSTemplate(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	req.Header.Set("User-Agent", "Lynx/2.9.0")
	response := httptest.NewRecorder()
	h.AboutPage(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("AboutPage text browser: status=%d body=%s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `href="/server/privacy"`) || !strings.Contains(response.Body.String(), "/static/js/app.js") {
		t.Errorf("text-browser server page must retain navigation and the optional shared script: %s", response.Body.String())
	}
}

func TestServerHandler_DocumentationPages_TextBrowserUsesServerFallbacks(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)

	swaggerRequest := httptest.NewRequest(http.MethodGet, "/server/docs/swagger", nil)
	swaggerRequest.Header.Set("User-Agent", "Lynx/2.9.0")
	swaggerResponse := httptest.NewRecorder()
	h.SwaggerDocsPage(swaggerResponse, swaggerRequest)
	if swaggerResponse.Code != http.StatusOK {
		t.Fatalf("SwaggerDocsPage text browser: status=%d body=%s", swaggerResponse.Code, swaggerResponse.Body.String())
	}
	if !strings.Contains(swaggerResponse.Body.String(), "GET /api/v1/server/healthz") ||
		strings.Contains(swaggerResponse.Body.String(), "/static/vendor/swagger-ui/swagger-ui-bundle.js") ||
		strings.Contains(swaggerResponse.Body.String(), "/static/js/docs-swagger.js") {
		t.Errorf("SwaggerDocsPage text browser must show operations without tool scripts: %s", swaggerResponse.Body.String())
	}

	graphqlRequest := httptest.NewRequest(http.MethodGet, "/server/docs/graphql", nil)
	graphqlRequest.Header.Set("User-Agent", "Lynx/2.9.0")
	graphqlResponse := httptest.NewRecorder()
	h.GraphQLDocsPage(graphqlResponse, graphqlRequest)
	if graphqlResponse.Code != http.StatusOK {
		t.Fatalf("GraphQLDocsPage text browser: status=%d body=%s", graphqlResponse.Code, graphqlResponse.Body.String())
	}
	if !strings.Contains(graphqlResponse.Body.String(), `<form method="get" action="/api/v1/server/graphql">`) ||
		!strings.Contains(graphqlResponse.Body.String(), `<textarea class="textarea" id="graphql-query" name="query" required>`) ||
		strings.Contains(graphqlResponse.Body.String(), "/static/vendor/graphiql/react.production.min.js") ||
		strings.Contains(graphqlResponse.Body.String(), "/static/js/docs-graphql.js") {
		t.Errorf("GraphQLDocsPage text browser must show a query form without tool scripts: %s", graphqlResponse.Body.String())
	}
}

func TestServerHandler_ContactPage_LocalizesTextBrowserContent(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/contact?lang=fr", nil)
	req.Header.Set("User-Agent", "Lynx/2.9.0")
	response := httptest.NewRecorder()
	h.ContactPage(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("ContactPage text browser: status=%d body=%s", response.Code, response.Body.String())
	}
	want := i18n.Translate("fr", "contact.report_disclaimer")
	if !strings.Contains(response.Body.String(), want) || strings.Contains(response.Body.String(), "Use this form only") {
		t.Errorf("contact page text-browser content was not localized: %s", response.Body.String())
	}
}

func TestServerHandler_ServerPagesRenderWithoutJavaScript(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	pages := []struct {
		name string
		path string
		h    func(http.ResponseWriter, *http.Request)
	}{
		{name: "about", path: "/server/about", h: h.AboutPage},
		{name: "privacy", path: "/server/privacy", h: h.PrivacyPage},
		{name: "dpo", path: "/server/dpo", h: h.DPOPage},
		{name: "contact", path: "/server/contact", h: h.ContactPage},
		{name: "help", path: "/server/help", h: h.HelpPage},
		{name: "mcp help", path: "/server/help/mcp", h: h.HelpMCPPage},
		{name: "terms", path: "/server/terms", h: h.TermsPage},
		{name: "security", path: "/server/security", h: h.SecurityPage},
		{name: "security policy", path: "/server/security/policy", h: h.SecurityPolicyPage},
		{name: "security thanks", path: "/server/security/thanks", h: h.SecurityThanksPage},
		{name: "age verification", path: "/age-verify", h: func(w http.ResponseWriter, r *http.Request) {
			(&SearchHandler{appConfig: h.appConfig}).AgeVerifyPage(w, r)
		}},
	}
	cardSections := regexp.MustCompile(`(?s)<section\b[^>]*class="[^"]*\bsection-card\b[^"]*"[^>]*>(.*?)</section>`)
	cardHeadings := regexp.MustCompile(`<h2\b([^>]*)>`)
	cardTitleClass := regexp.MustCompile(`(?:^|\s)class="[^"]*\bsection-card-title\b[^"]*"`)
	for _, page := range pages {
		t.Run(page.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, page.path, nil)
			req.Header.Set("User-Agent", "Lynx/2.9.0")
			response := httptest.NewRecorder()
			page.h(response, req)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
			}
			body := response.Body.String()
			if !strings.Contains(body, `href="#main-content"`) || !strings.Contains(body, `href="#navigation"`) || strings.Count(body, "/static/js/app.js") != 1 {
				t.Errorf("text-browser page is missing skip links or the one shared app.js script: %s", body)
			}
			if !strings.Contains(body, `name="description"`) || !strings.Contains(body, `rel="canonical"`) {
				t.Errorf("text-browser page is missing the standard SEO metadata: %s", body)
			}
			if page.name == "age verification" && !strings.Contains(body, `content="noindex,nofollow"`) {
				t.Errorf("age verification page must remain noindex,nofollow: %s", body)
			}
			for _, card := range cardSections.FindAllStringSubmatch(body, -1) {
				for _, heading := range cardHeadings.FindAllStringSubmatch(card[1], -1) {
					if !cardTitleClass.MatchString(heading[1]) {
						t.Errorf("text-browser section card heading is missing the required title class: %s", heading[0])
					}
				}
			}
		})
	}
}

func TestAgeVerifyPage_UsesSEOHead(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	request := httptest.NewRequest(http.MethodGet, "/age-verify", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.AgeVerifyPage(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("AgeVerifyPage status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	for _, marker := range []string{
		`name="description"`, `rel="canonical"`, `property="og:title"`,
		`property="og:description"`, `property="og:url"`, `name="twitter:card"`,
		`name="twitter:title"`, `name="twitter:description"`, `content="noindex,nofollow"`,
	} {
		if !strings.Contains(response.Body.String(), marker) {
			t.Errorf("age verification page is missing SEO metadata %q: %s", marker, response.Body.String())
		}
	}
}

func TestServerHandler_AboutPage_HTTPToolGetsFormattedText(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	req.Header.Set("User-Agent", "curl/8.0")
	response := httptest.NewRecorder()
	h.AboutPage(response, req)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("AboutPage HTTP tool: status=%d type=%q", response.Code, response.Header().Get("Content-Type"))
	}
	if strings.Contains(response.Body.String(), "<html") || !strings.Contains(response.Body.String(), "About") {
		t.Errorf("HTTP tool response should be formatted plain text: %s", response.Body.String())
	}
}

func TestHealthz_TextBrowserGetsNoJSTemplate(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	req.Header.Set("User-Agent", "Lynx/2.9.0")
	response := httptest.NewRecorder()
	h.renderHealthzHTML(response, req, "healthy", http.StatusOK, "development", "1h", time.Now().Format(time.RFC3339), map[string]string{
		"database": "ok", "cache": "ok", "disk": "ok", "scheduler": "ok",
	}, nil)
	body := response.Body.String()
	for _, match := range regexp.MustCompile(`<script\b([^>]*)>`).FindAllStringSubmatch(body, -1) {
		attrs := strings.ToLower(match[1])
		if !strings.Contains(attrs, `type="application/ld+json"`) && !strings.Contains(attrs, `type="application/json"`) && !strings.Contains(attrs, `src="/static/js/app.js`) {
			t.Errorf("healthz text-browser response contains executable script tag %q", match[0])
		}
	}
	if response.Code != http.StatusOK || !strings.Contains(body, "System Health") || !strings.Contains(body, `href="#main-content"`) || !strings.Contains(body, `href="#navigation"`) {
		t.Fatalf("healthz text-browser response: status=%d body=%s", response.Code, body)
	}
	for _, expected := range []string{"📦 vidveil", `class="status-banner status-ok"`, "Server Statistics", `class="text-muted health-checked"`} {
		if !strings.Contains(body, expected) {
			t.Errorf("healthz text-browser response is missing %q", expected)
		}
	}
	for _, unexpected := range []string{"Tor::", "I2P::", "GeoIP::", "Last checked</h2>"} {
		if strings.Contains(body, unexpected) {
			t.Errorf("healthz text-browser response contains invalid markup %q", unexpected)
		}
	}
}

func TestRenderResponse_TextBrowserPagesUseStandaloneNoJSTemplates(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	pages := []string{
		"home",
		"search",
		"preferences",
		"preferences-sync",
		"owner-tokens",
		"favorites",
		"about",
		"age-verify",
		"privacy",
		"error",
	}
	for _, page := range pages {
		t.Run(page, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.Header.Set("User-Agent", "Lynx/2.8.9rel.1 libwww-FM/2.14 SSL-MM")
			response := httptest.NewRecorder()
			h.renderResponse(response, request, page, map[string]interface{}{
				"Title":           "Test page",
				"Theme":           "auto",
				"Lang":            "en",
				"Dir":             "ltr",
				"Favorites":       []Favorite{},
				"Results":         []interface{}{},
				"Page":            1,
				"TotalPages":      1,
				"Prefs":           map[string]string{},
				"Languages":       []interface{}{},
				"PreferencePages": []interface{}{},
			})
			if response.Code != http.StatusOK {
				t.Fatalf("text-browser %s status = %d, want %d; body = %s", page, response.Code, http.StatusOK, response.Body.String())
			}
			for _, marker := range []string{
				`name="description"`, `rel="canonical"`, `property="og:title"`,
				`property="og:description"`, `property="og:url"`, `name="twitter:card"`,
				`name="twitter:title"`, `name="twitter:description"`,
			} {
				if !strings.Contains(response.Body.String(), marker) {
					t.Errorf("text-browser %s is missing SEO metadata %q", page, marker)
				}
			}
			for _, match := range regexp.MustCompile(`(?is)<script\b([^>]*)>`).FindAllStringSubmatch(response.Body.String(), -1) {
				attributes := strings.ToLower(match[1])
				if !strings.Contains(attributes, `type="application/json"`) && !strings.Contains(attributes, `type="application/ld+json"`) && !strings.Contains(attributes, `src="/static/js/app.js`) {
					t.Errorf("text-browser %s rendered an executable script element: %s", page, match[0])
				}
			}
			structuredData := regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`).FindStringSubmatch(response.Body.String())
			if len(structuredData) != 2 {
				t.Fatalf("text-browser %s is missing its structured SEO data", page)
			}
			var schema map[string]interface{}
			if err := json.Unmarshal([]byte(structuredData[1]), &schema); err != nil {
				t.Fatalf("text-browser %s structured SEO data is invalid JSON: %v", page, err)
			}
			if schema["@context"] != "https://schema.org" || schema["@type"] != "WebSite" || schema["name"] != "Test page" {
				t.Errorf("text-browser %s structured SEO data = %#v", page, schema)
			}
		})
	}
}

func TestNoJSServerPageStructuredDataEscapesContent(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	request := httptest.NewRequest(http.MethodGet, "/about", nil)
	request.Header.Set("User-Agent", "Lynx/2.8.9rel.1")
	response := httptest.NewRecorder()
	injection := `</script><script>alert(1)</script>`
	h.renderResponse(response, request, "about", map[string]interface{}{
		"Title":               injection,
		"BrandingDescription": injection,
	})
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, `type="application/ld+json"`) {
		t.Fatalf("no-JS structured data response: status=%d body=%s", response.Code, body)
	}
	if strings.Contains(body, injection) {
		t.Fatalf("no-JS structured data rendered unescaped content: %s", body)
	}
}

func TestFavoritesPageUsesSharedShellAndLinksToDedicatedImport(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	for _, test := range []struct {
		name      string
		userAgent string
	}{
		{name: "browser", userAgent: "Mozilla/5.0"},
		{name: "text browser", userAgent: "Lynx/2.8.9rel.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/favorites", nil)
			request.Header.Set("User-Agent", test.userAgent)
			response := httptest.NewRecorder()
			h.renderResponse(response, request, "favorites", map[string]interface{}{
				"Title":                "Favorites",
				"Theme":                "dark",
				"Favorites":            []Favorite{{ID: 1, URL: "https://example.test/video", Title: "Saved video", Thumbnail: "https://cdn.youporn.com/thumb.jpg", PreviewURL: "https://cdn.youporn.com/preview.mp4"}},
				"HasOwner":             true,
				"CSRFToken":            "csrf-test-token",
				"JavaScriptComponents": []string{"video-previews"},
			})
			if response.Code != http.StatusOK {
				t.Fatalf("render favorites: status=%d body=%s", response.Code, response.Body.String())
			}
			body := response.Body.String()
			if test.name == "browser" && strings.Count(body, "/static/js/components/video-previews.js") != 1 {
				t.Errorf("favorites page scoped preview script count = %d, want 1", strings.Count(body, "/static/js/components/video-previews.js"))
			}
			wants := []string{
				`<main id="main-content" class="site-main page-favorites">`,
				`<div class="container container-lg stack">`,
				`<header class="page-header">`,
				`href="/favorites/import"`,
				`class="favorites-preview-controls"`,
				`/proxy/thumbnails?url=https%3A%2F%2Fcdn.youporn.com%2Fthumb.jpg`,
				`/proxy/videos?url=https%3A%2F%2Fcdn.youporn.com%2Fpreview.mp4`,
				`popovertarget="favorites-clear-popover"`,
				`id="favorites-clear-popover" popover="auto"`,
				`role="dialog" aria-labelledby="favorites-clear-confirm-heading" aria-describedby="favorites-clear-confirm-description"`,
			}
			if test.name == "browser" {
				wants = append(wants, `/static/js/components/video-previews.js`)
			}
			for _, want := range wants {
				if !strings.Contains(body, want) {
					t.Errorf("favorites page is missing %q", want)
				}
			}
			importIndex := strings.Index(body, `href="/favorites/import"`)
			exportIndex := strings.Index(body, `href="/favorites/export"`)
			clearIndex := strings.Index(body, `popovertarget="favorites-clear-popover"`)
			if importIndex < 0 || exportIndex <= importIndex || clearIndex <= exportIndex {
				t.Errorf("favorites actions are not ordered import, export, clear: import=%d export=%d clear=%d", importIndex, exportIndex, clearIndex)
			}
			for _, obsolete := range []string{"favorites-import-form", "favorites-import-urls", "favorites-import-file", `data-action="clear-favs-form"`} {
				if strings.Contains(body, obsolete) {
					t.Errorf("favorites page contains obsolete markup %q", obsolete)
				}
			}
		})
	}
}

func TestFavoritesPageHidesExportWithoutOwner(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	request := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.renderResponse(response, request, "favorites", map[string]interface{}{
		"Title":     "Favorites",
		"Favorites": []Favorite{},
		"HasOwner":  false,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("render favorites without owner: status=%d body=%s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), `href="/favorites/export"`) {
		t.Fatal("favorites page exposes an export action without an owner token")
	}
}

func TestFavoritesImportPageRendersPasteAndFileFormsInLTRAndRTL(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	for _, test := range []struct {
		name      string
		userAgent string
		lang      string
		dir       string
	}{
		{name: "browser", userAgent: "Mozilla/5.0", lang: "en", dir: "ltr"},
		{name: "text browser RTL", userAgent: "Lynx/2.8.9rel.1", lang: "ar", dir: "rtl"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/favorites/import?lang="+test.lang, nil)
			request = request.WithContext(context.WithValue(request.Context(), CSRFTokenKey, "csrf-test-token"))
			request.Header.Set("User-Agent", test.userAgent)
			response := httptest.NewRecorder()
			h.FavoritesImportPage(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("render import page: status=%d body=%s", response.Code, response.Body.String())
			}
			if !strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("render import page Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
			}
			body := response.Body.String()
			for _, want := range []string{
				`<html lang="` + test.lang + `" dir="` + test.dir + `"`,
				`components.css`,
				`public.css`,
				`name="urls"`,
				`type="file" name="file"`,
				`action="/favorites/import" method="post"`,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("import page is missing %q", want)
				}
			}
			if !strings.Contains(body, `name="csrf_token"`) {
				t.Error("import forms are missing CSRF fields")
			}
		})
	}
}

func TestOwnerTokensPage_TextBrowserUsesStandaloneNoJSTemplate(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.Header.Set("User-Agent", "Lynx/2.8.9rel.1")
	response := httptest.NewRecorder()
	h.OwnerTokensPage(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("owner token text-browser status = %d, want %d; body = %s", response.Code, http.StatusOK, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "<form") {
		t.Errorf("owner token text-browser page did not render its script-free no-JS content: %s", response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `for="owner-token-restore"`) || !strings.Contains(response.Body.String(), `id="owner-token-restore"`) {
		t.Errorf("owner token text-browser page did not associate the restore-token label with its input: %s", response.Body.String())
	}
}

func TestServerHandler_DPOPage_FallsBackToGeneralContact(t *testing.T) {
	setRealTemplatesFS(t)
	cfg := config.DefaultAppConfig()
	cfg.Server.Contact.Admin.Email = "admin@example.invalid"
	cfg.Server.Contact.General.Email = "privacy@example.invalid"
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/server/dpo", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rr := httptest.NewRecorder()
	h.DPOPage(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("DPOPage: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "privacy@example.invalid") || !strings.Contains(rr.Body.String(), `href="/server/privacy"`) || strings.Contains(rr.Body.String(), "admin@example.invalid") {
		t.Errorf("DPOPage did not apply the configured fallback safely: %s", rr.Body.String())
	}
}

func TestServerHandler_DPOPageWithoutContactShowsOnlyContactForm(t *testing.T) {
	setRealTemplatesFS(t)
	cfg := config.DefaultAppConfig()
	cfg.Server.Contact.Admin.Email = "admin@example.invalid"
	cfg.Server.Contact.General.Email = ""
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/server/dpo", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rr := httptest.NewRecorder()
	h.DPOPage(rr, req)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "admin@example.invalid") || strings.Contains(rr.Body.String(), `href="/server/contact"`) || !strings.Contains(rr.Body.String(), "No DPO email address is configured") {
		t.Errorf("DPOPage without contact: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "admin@example.invalid") {
		t.Errorf("DPOPage exposed the admin address: %s", rr.Body.String())
	}
}

func TestServerHandler_PrivacyPage_Returns200(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()
	h.PrivacyPage(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("PrivacyPage: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `<article class="privacy-policy">`) {
		t.Errorf("PrivacyPage: expected the policy content to use the semantic article wrapper; body=%s", rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "hide selected content IDs") || !strings.Contains(rr.Body.String(), "no durable public content records") {
		t.Error("PrivacyPage GeoIP disclosure contradicts the IDEA.md content-restriction scope")
	}
	if !strings.Contains(rr.Body.String(), i18n.Translate("en", "privacy.summary_not_sold_desc")) || strings.Contains(rr.Body.String(), `id="ccpa-opt-out"`) {
		t.Error("PrivacyPage omitted the no-sale CCPA notice or exposed an opt-out control while data sales are disabled")
	}
	h.appConfig.Server.Privacy.Data.Sold = true
	soldRequest := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
	soldRequest.Header.Set("Accept", "text/html")
	soldResponse := httptest.NewRecorder()
	h.PrivacyPage(soldResponse, soldRequest)
	if !strings.Contains(soldResponse.Body.String(), `id="ccpa-opt-out"`) || strings.Contains(soldResponse.Body.String(), `id="privacy-ccpa-notice"`) {
		t.Error("PrivacyPage did not show only the CCPA opt-out control when data sales are enabled")
	}
	textBrowser := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
	textBrowser.Header.Set("Accept", "text/html")
	textBrowser.Header.Set("User-Agent", "Lynx/2.9.0")
	noJS := httptest.NewRecorder()
	h.PrivacyPage(noJS, textBrowser)
	if noJS.Code != http.StatusOK || !strings.Contains(noJS.Body.String(), `<article class="privacy-policy">`) || strings.Count(noJS.Body.String(), "/static/js/app.js") != 1 {
		t.Errorf("PrivacyPage text-browser variant does not preserve the complete no-JS policy page: status=%d body=%s", noJS.Code, noJS.Body.String())
	}
	for _, locale := range []string{"en", "ar", "de", "es", "fr", "it", "ja", "zh"} {
		localizedRequest := httptest.NewRequest(http.MethodGet, "/server/privacy?lang="+locale, nil)
		localizedRequest.Header.Set("Accept", "text/html")
		localized := httptest.NewRecorder()
		h.PrivacyPage(localized, localizedRequest)
		want := i18n.Translate(locale, "privacy.geo_restriction_body")
		if localized.Code != http.StatusOK || !strings.Contains(localized.Body.String(), want) {
			t.Errorf("PrivacyPage %s GeoIP disclosure missing: status=%d", locale, localized.Code)
		}
	}
}

func TestTrackingJavaScriptRequiresConsent(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Tracking = config.TrackingConfig{Type: "google", ID: "G-ABC123"}
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/server/tracking.js", nil)
	blocked := httptest.NewRecorder()
	h.TrackingJavaScript(blocked, req)
	if blocked.Code != http.StatusNotFound || blocked.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("tracking without consent: status=%d cache=%q", blocked.Code, blocked.Header().Get("Cache-Control"))
	}

	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"analytics":true}`)})
	allowed := httptest.NewRecorder()
	h.TrackingJavaScript(allowed, req)
	if allowed.Code != http.StatusOK || !strings.Contains(allowed.Header().Get("Content-Type"), "application/javascript") || !strings.Contains(allowed.Body.String(), "G-ABC123") {
		t.Fatalf("tracking with consent: status=%d type=%q body=%q", allowed.Code, allowed.Header().Get("Content-Type"), allowed.Body.String())
	}
	optOut := httptest.NewRequest(http.MethodGet, "/server/tracking.js", nil)
	optOut.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"analytics":true}`)})
	optOut = optOut.WithContext(context.WithValue(optOut.Context(), GPCOptOutKey, true))
	blockedByGPC := httptest.NewRecorder()
	h.TrackingJavaScript(blockedByGPC, optOut)
	if blockedByGPC.Code != http.StatusNotFound {
		t.Fatalf("tracking with analytics consent and GPC: status=%d, want 404", blockedByGPC.Code)
	}
}

func TestConsentSubmitHonorsGPCWithoutWritingConsentCookie(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice=accept"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request = request.WithContext(context.WithValue(request.Context(), GPCOptOutKey, true))
	response := httptest.NewRecorder()
	NewServerHandler(config.DefaultAppConfig()).ConsentSubmit(response, request)
	if response.Code != http.StatusSeeOther || len(response.Result().Cookies()) != 0 {
		t.Fatalf("GPC consent submission = status %d cookies %#v, want redirect without cookies", response.Code, response.Result().Cookies())
	}
}

func TestConsentSubmitAcceptsOnlyDocumentedChoices(t *testing.T) {
	h := newServerHandler(t)
	request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice=accept"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Referer", "https://example.test/search?q=video&consent_required=1")
	response := httptest.NewRecorder()
	h.ConsentSubmit(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/search?q=video" {
		t.Fatalf("valid consent choice: status=%d location=%q", response.Code, response.Header().Get("Location"))
	}
	cookie := response.Result().Cookies()
	if len(cookie) == 0 || cookie[0].Name != "cookie_consent" {
		t.Fatalf("valid consent choice did not set cookie: %#v", cookie)
	}

	invalid := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice=unknown"))
	invalid.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	invalidResponse := httptest.NewRecorder()
	h.ConsentSubmit(invalidResponse, invalid)
	if invalidResponse.Code != http.StatusBadRequest {
		t.Fatalf("invalid consent choice: status=%d, want %d", invalidResponse.Code, http.StatusBadRequest)
	}
}

func TestConsentSubmitSaveUsesGranularFieldNames(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice=save&consent_preferences=on"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	NewServerHandler(config.DefaultAppConfig()).ConsentSubmit(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("save consent status = %d, want %d", response.Code, http.StatusSeeOther)
	}
	cookies := response.Result().Cookies()
	if len(cookies) == 0 || !strings.Contains(cookies[0].Value, "%22preferences%22%3Atrue") || !strings.Contains(cookies[0].Value, "%22analytics%22%3Afalse") {
		t.Fatalf("save consent cookie = %#v, want preferences on and analytics off", cookies)
	}
}

func TestConsentWithdrawalClearsBrowserCacheAndStorageWhenEnabled(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice=decline"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"essential":true,"preferences":true,"analytics":true}`)})
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	request.AddCookie(&http.Cookie{Name: "lang", Value: "fr"})
	request.AddCookie(&http.Cookie{Name: "vidveil_pref_results_per_page", Value: "50"})
	response := httptest.NewRecorder()
	NewServerHandler(config.DefaultAppConfig()).ConsentSubmit(response, request)
	if got := response.Header().Get("Clear-Site-Data"); got != `"cache", "storage"` {
		t.Fatalf("consent withdrawal Clear-Site-Data = %q, want cache and storage", got)
	}
	expired := map[string]bool{}
	for _, cookie := range response.Result().Cookies() {
		if cookie.MaxAge < 0 {
			expired[cookie.Name] = true
		}
	}
	for _, name := range []string{"theme", "lang", "vidveil_pref_results_per_page"} {
		if !expired[name] {
			t.Errorf("withdrawal did not expire %s preference cookie", name)
		}
	}
}

func TestConsentWithdrawalCanDisableClearSiteData(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Web.Headers.ClearSiteDataOnConsentWithdrawal = false
	request := httptest.NewRequest(http.MethodPost, "/server/consent", strings.NewReader("choice=decline"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"essential":true,"preferences":true,"analytics":true}`)})
	response := httptest.NewRecorder()
	NewServerHandler(cfg).ConsentSubmit(response, request)
	if got := response.Header().Get("Clear-Site-Data"); got != "" {
		t.Fatalf("disabled consent withdrawal Clear-Site-Data = %q, want empty", got)
	}
}

func TestExternalOnlyTrackingProviderOmitsInitializerAndReturnsNotFound(t *testing.T) {
	cfg := config.TrackingConfig{Type: "fathom", ID: "site-id"}
	req := httptest.NewRequest(http.MethodGet, "/server/tracking.js", nil)
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"analytics":true}`)})
	markup := string(trackingScriptMarkup(cfg, req))
	if !strings.Contains(markup, "cdn.usefathom.com/script.js") || strings.Contains(markup, "/server/tracking.js") {
		t.Fatalf("external-only tracking markup = %q", markup)
	}
	h := NewServerHandler(config.DefaultAppConfig())
	h.appConfig.Tracking = cfg
	response := httptest.NewRecorder()
	h.TrackingJavaScript(response, req)
	if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("external-only tracking endpoint: status=%d cache=%q", response.Code, response.Header().Get("Cache-Control"))
	}
}

func TestSimpleCaptchaIsSingleUse(t *testing.T) {
	h := newServerHandler(t)
	request := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	id, question := h.newSimpleCaptcha(request)
	if id == "" || question == "" {
		t.Fatal("newSimpleCaptcha returned an empty challenge")
	}
	parts := strings.Split(question, " ")
	if len(parts) != 5 {
		t.Fatalf("unexpected challenge question %q", question)
	}
	answer := ""
	left, leftErr := strconv.Atoi(parts[0])
	right, rightErr := strconv.Atoi(parts[2])
	if leftErr != nil || rightErr != nil {
		t.Fatalf("invalid arithmetic challenge %q", question)
	}
	answerValue := left + right
	if parts[1] == "-" {
		answerValue = left - right
	}
	answer = strconv.Itoa(answerValue)
	form := url.Values{"captcha_id": {id}, "captcha_answer": {answer}}
	first := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form.Encode()))
	first.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if !h.verifyCaptcha(first) {
		t.Fatal("valid captcha answer was rejected")
	}
	second := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form.Encode()))
	second.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if h.verifyCaptcha(second) {
		t.Fatal("captcha challenge was accepted more than once")
	}
}

func TestOverlayCaptchaUsesOnlySimpleProvider(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Tor.OnionAddress = "vidveil-example.onion"
	cfg.Server.Pages.Contact.Captcha = "recaptcha"
	cfg.Server.Pages.Contact.CaptchaSecretKey = "configured-secret"
	urlvar.GlobalResolver().SetAppConfig(cfg)
	t.Cleanup(func() { urlvar.GlobalResolver().SetAppConfig(nil) })
	h := NewServerHandler(cfg)
	form := url.Values{"g-recaptcha-response": {"provider-proof"}}
	request := httptest.NewRequest(http.MethodPost, "http://vidveil-example.onion/server/contact", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if h.verifyCaptcha(request) {
		t.Fatal("overlay request accepted an external CAPTCHA proof")
	}
	form = url.Values{
		"g-recaptcha-response": {"provider-proof"},
		"captcha_id":           {"unused"},
		"captcha_answer":       {"20"},
	}
	request = httptest.NewRequest(http.MethodPost, "http://vidveil-example.onion/server/contact", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if h.verifyCaptcha(request) {
		t.Fatal("overlay request accepted mixed CAPTCHA proofs")
	}

	form, err := url.ParseQuery(simpleCaptchaFormValues(t, h, httptest.NewRequest(http.MethodGet, "/server/contact", nil)))
	if err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodPost, "http://vidveil-example.onion/server/contact", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if !h.verifyCaptcha(request) {
		t.Fatal("overlay request rejected a valid simple CAPTCHA proof")
	}
}

func TestSimpleCaptchaHeadDoesNotPersistChallenge(t *testing.T) {
	h := newServerHandler(t)
	request := httptest.NewRequest(http.MethodHead, "/server/contact", nil)
	id, question := h.newSimpleCaptcha(request)
	if len(id) != 32 || question != "10 + 10 = ?" {
		t.Fatalf("HEAD challenge metadata = (%q, %q), want a 32-character id and fixed-size question", id, question)
	}
	if len(h.captchaAnswers) != 0 {
		t.Fatalf("HEAD persisted %d in-memory CAPTCHA challenges", len(h.captchaAnswers))
	}
}

func TestExternalCaptchaHasNoJavaScriptFallback(t *testing.T) {
	setRealTemplatesFS(t)
	cfg := config.DefaultAppConfig()
	cfg.Server.Pages.Contact.Captcha = "hcaptcha"
	cfg.Server.Pages.Contact.CaptchaSiteKey = "public-site-key"
	cfg.Server.Pages.Contact.CaptchaSecretKey = "private-secret-key"
	h := NewServerHandler(cfg)
	request := httptest.NewRequest(http.MethodGet, "/server/contact?type=abuse", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.ContactPage(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "<noscript>") || !strings.Contains(response.Body.String(), "captcha_fallback_answer") || !strings.Contains(response.Body.String(), "data-sitekey=\"public-site-key\"") {
		t.Fatalf("external CAPTCHA page lacks its progressive fallback: status=%d body=%s", response.Code, response.Body.String())
	}

	form := simpleCaptchaFormValues(t, h, httptest.NewRequest(http.MethodGet, "/server/contact", nil))
	request = httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if !h.verifyCaptcha(request) {
		t.Fatal("valid simple CAPTCHA fallback was rejected for external provider")
	}
}

func TestServerHandler_ContactPage_GET_Returns200(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	rr := httptest.NewRecorder()
	h.ContactPage(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("ContactPage GET: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
}

func TestServerHandler_ContactPage_RendersTypeSpecificForms(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	chooser := httptest.NewRecorder()
	chooserRequest := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	chooserRequest.Header.Set("User-Agent", "Mozilla/5.0")
	h.ContactPage(chooser, chooserRequest)
	chooserContent := contactProse(chooser.Body.String())
	if chooser.Code != http.StatusOK || regexp.MustCompile(`name="[^"]+"`).MatchString(chooserContent) {
		t.Fatalf("contact chooser must have no form fields: status=%d body=%s", chooser.Code, chooser.Body.String())
	}

	fieldPattern := regexp.MustCompile(`name="([^"]+)"`)
	for _, test := range []struct {
		typeName string
		fields   []string
		absent   []string
	}{
		{"abuse", []string{"name", "email", "type", "reported_url", "reason", "subject", "message"}, []string{"copyrighted_work", "good_faith", "accuracy", "signature", "request_kind"}},
		{"dmca", []string{"name", "email", "type", "reported_url", "copyrighted_work", "good_faith", "accuracy", "signature", "subject", "message"}, []string{"reason", "request_kind"}},
		{"privacy", []string{"name", "email", "type", "request_kind", "subject", "message"}, []string{"reported_url", "reason", "copyrighted_work", "good_faith", "accuracy", "signature"}},
	} {
		t.Run(test.typeName, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/server/contact?type="+test.typeName, nil)
			request.Header.Set("User-Agent", "Mozilla/5.0")
			h.ContactPage(response, request)
			body := contactProse(response.Body.String())
			if response.Code != http.StatusOK {
				t.Fatalf("type form status=%d body=%s", response.Code, body)
			}
			fields := map[string]bool{}
			for _, match := range fieldPattern.FindAllStringSubmatch(body, -1) {
				fields[match[1]] = true
			}
			for _, name := range test.fields {
				if !fields[name] {
					t.Errorf("type form is missing field %q", name)
				}
			}
			for _, name := range test.absent {
				if fields[name] {
					t.Errorf("type form unexpectedly includes field %q", name)
				}
			}
		})
	}
}

func TestServerHandler_ContactChooserRendersRequiredInformationSections(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	h.appConfig.Server.Contact.Abuse.Email = ""
	h.appConfig.Server.Contact.General.Email = ""
	h.appConfig.Server.Contact.Admin.Email = "admin-private@example.invalid"

	renderChooser := func() string {
		t.Helper()
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
		request.Header.Set("User-Agent", "Mozilla/5.0")
		h.ContactPage(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("contact chooser status=%d body=%s", response.Code, response.Body.String())
		}
		return response.Body.String()
	}

	body := renderChooser()
	if got := strings.Count(body, `class="section-card"`); got != 3 {
		t.Fatalf("contact chooser has %d section cards, want the chooser and exactly two informational cards", got)
	}
	for _, expected := range []string{
		`id="contact-security-issues-title">Security Issues</h2>`,
		`href="/server/security">security policy</a>`,
		`id="contact-abuse-title">Abuse Reports</h2>`,
		"To report abusive content or a terms violation, choose Report abuse above.",
		"To send a DMCA notice, choose Send a DMCA notice.",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("contact chooser missing required content %q", expected)
		}
	}
	if strings.Contains(body, "admin-private@example.invalid") || strings.Contains(body, " or email ") {
		t.Error("contact chooser exposed a private admin email or showed an email clause without a public address")
	}

	h.appConfig.Server.Contact.General.Email = "reports@example.invalid"
	body = renderChooser()
	if !strings.Contains(body, `href="mailto:reports@example.invalid">reports@example.invalid</a>`) {
		t.Error("contact chooser did not fall back to the configured general address")
	}
	if strings.Contains(body, "admin-private@example.invalid") {
		t.Error("contact chooser exposed the private admin address")
	}

	h.appConfig.Server.Contact.Abuse.Email = "abuse@example.invalid"
	body = renderChooser()
	if !strings.Contains(body, `href="mailto:abuse@example.invalid">abuse@example.invalid</a>`) || strings.Contains(body, `mailto:reports@example.invalid`) {
		t.Error("contact chooser did not prefer the configured abuse address")
	}
}

func contactProse(body string) string {
	start := strings.Index(body, `<section class="section-card" aria-labelledby="contact-card-title">`)
	if start < 0 {
		return body
	}
	body = body[start:]
	if end := strings.Index(body, "</section>"); end >= 0 {
		return body[:end]
	}
	return body
}

func TestRenderServerTemplate_UnknownTemplate_Returns500(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	h.renderServerTemplate(rr, req, "nonexistent-template", nil)
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("renderServerTemplate with unknown template: status=%d want 500", rr.Code)
	}
}

// ContactPage POST validates the report and renders the review step.
func TestServerHandler_ContactPage_POST_Returns200(t *testing.T) {
	setRealTemplatesFS(t)
	h, _ := newSecurityTestHandler(t)
	h.appConfig.Server.Pages.Contact.Antispam.MinFillSeconds = 0
	h.appConfig.Server.Contact.General.Email = "contact@example.test"
	h.SetEmailService(&recordingSecurityReportEmailSender{})
	form := url.Values{"name": {"Alice"}, "email": {"alice@example.test"}, "subject": {"hello"}, "message": {"world"}, "type": {"privacy"}, "request_kind": {"export"}}
	addSimpleCaptcha(t, h, form)
	req := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addContactOriginEvidence(req)
	rr := httptest.NewRecorder()
	h.ContactPage(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("ContactPage POST: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
}

// A valid contact submission dispatches to the general role via the wired
// notify.Dispatcher.
func TestServerHandler_ContactSubmit_DispatchesGeneral(t *testing.T) {
	setRealTemplatesFS(t)

	received := make(chan struct{}, 1)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case received <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	h, _ := newSecurityTestHandler(t)
	h.appConfig.Server.Pages.Contact.Antispam.MinFillSeconds = 0
	h.appConfig.Server.Contact.General.Email = "contact@example.test"
	h.SetEmailService(&recordingSecurityReportEmailSender{})
	contact := &config.ContactConfig{
		General: config.ContactRoleConfig{Webhooks: map[string]string{"generic": ts.URL}},
	}
	dispatcher := notify.NewDispatcher(contact, "vidveil", "1.0.0", ts.URL)
	dispatcher.SetHTTPClient(ts.Client())
	h.SetNotifyDispatcher(dispatcher)

	form := url.Values{"name": {"Alice"}, "email": {"alice@example.test"}, "subject": {"hello"}, "message": {"world"}, "type": {"privacy"}, "request_kind": {"export"}}
	rr := submitAndConfirmHTMLContact(t, h, "/server/contact", form)
	if rr.Code != http.StatusOK {
		t.Fatalf("ContactSubmit: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "Thank you") {
		t.Errorf("ContactSubmit: expected success message; body=%s", rr.Body.String())
	}
	select {
	case <-received:
	case <-time.After(3 * time.Second):
		t.Error("ContactSubmit: webhook never dispatched")
	}
}

// A submission missing the required message re-renders with an error and does
// not dispatch.
func TestServerHandler_ContactSubmit_MissingFieldsError(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)

	dispatched := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case dispatched <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	contact := &config.ContactConfig{
		General: config.ContactRoleConfig{Webhooks: map[string]string{"generic": ts.URL}},
	}
	h.SetNotifyDispatcher(notify.NewDispatcher(contact, "vidveil", "1.0.0", ts.URL))

	form := simpleCaptchaFormValues(t, h, httptest.NewRequest(http.MethodGet, "/server/contact", nil)) + "&subject=hello"
	req := httptest.NewRequest(http.MethodPost, "/server/contact", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	addContactOriginEvidence(req)
	rr := httptest.NewRecorder()
	h.ContactPage(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("ContactSubmit invalid: status=%d want 400; body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "Invalid form submission") {
		t.Errorf("ContactSubmit invalid: expected shape validation error; body=%s", rr.Body.String())
	}
	select {
	case <-dispatched:
		t.Error("ContactSubmit invalid: must not dispatch on validation failure")
	case <-time.After(300 * time.Millisecond):
	}
}

// A filled honeypot field is treated as spam: no dispatch, but a normal success
// page is returned so the bot cannot detect the rejection.
func TestServerHandler_ContactSubmit_HoneypotSilentlySucceeds(t *testing.T) {
	setRealTemplatesFS(t)
	h, _ := newSecurityTestHandler(t)

	dispatched := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case dispatched <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	contact := &config.ContactConfig{
		General: config.ContactRoleConfig{Webhooks: map[string]string{"generic": ts.URL}},
	}
	h.SetNotifyDispatcher(notify.NewDispatcher(contact, "vidveil", "1.0.0", ts.URL))

	form := url.Values{"name": {"Bot"}, "email": {"bot@example.test"}, "subject": {"hello"}, "message": {"world"}, "type": {"privacy"}, "request_kind": {"export"}, "website": {"iamabot"}}
	rr := submitAndConfirmHTMLContact(t, h, "/server/contact", form)
	if !strings.Contains(rr.Body.String(), "Thank you") {
		t.Errorf("Honeypot: expected success page; body=%s", rr.Body.String())
	}
	select {
	case <-dispatched:
		t.Error("Honeypot: must not dispatch spam")
	case <-time.After(300 * time.Millisecond):
	}
}

// HelpPage renders the server help template.
func TestServerHandler_HelpPage_Returns200(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/help", nil)
	rr := httptest.NewRecorder()
	h.HelpPage(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("HelpPage: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
}

func TestHelpPageDocumentedEndpointsExistInAPIRegistry(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	request := httptest.NewRequest(http.MethodGet, "/server/help", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.HelpPage(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("HelpPage status = %d, want %d", response.Code, http.StatusOK)
	}
	endpoints := regexp.MustCompile(`<tr><td><code>(GET|POST) ([^<]+)</code></td>`).FindAllStringSubmatch(response.Body.String(), -1)
	if len(endpoints) == 0 {
		t.Fatal("HelpPage contains no API endpoint examples")
	}
	for _, endpoint := range endpoints {
		method := endpoint[1]
		path := strings.SplitN(endpoint[2], "?", 2)[0]
		found := false
		for _, definition := range apiroute.Definitions() {
			registeredPath := strings.Replace(definition.Path, "/api/{api_version}", h.appConfig.APIBasePath(), 1)
			if definition.Method == method && registeredPath == path {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("HelpPage documents unregistered endpoint %s %s", method, path)
		}
	}
}

func TestServerHandler_HelpPage_ShowsPublishedTorAndI2PAccess(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	h.appConfig.Server.Tor.Expose = true
	h.SetTorService(&testTorChecker{
		enabled: true,
		running: true,
		info:    map[string]interface{}{"onion_address": "vidveil-example.onion"},
	})
	h.appConfig.Server.I2P.Expose = true
	h.SetI2PService(fakeI2PChecker{enabled: true, address: "vidveil-example.b32.i2p"})
	req := httptest.NewRequest(http.MethodGet, "/server/help", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rr := httptest.NewRecorder()
	h.HelpPage(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("HelpPage status = %d, want %d: %s", rr.Code, http.StatusOK, rr.Body.String())
	}
	for _, want := range []string{
		`id="tor-access"`, `data-copy="vidveil-example.onion"`,
		`id="i2p-access"`, `data-copy="vidveil-example.b32.i2p"`,
		`class="onion-address copy-value"`, `class="i2p-address copy-value"`,
		"https://www.torproject.org/download/", "https://geti2p.net/en/download", "https://i2pd.website/",
	} {
		if !strings.Contains(rr.Body.String(), want) {
			t.Errorf("help page omits published overlay access detail %q", want)
		}
	}
	if copyButtons := strings.Count(rr.Body.String(), `class="copy-btn"`); copyButtons != 7 || strings.Count(rr.Body.String(), `data-copy=`) != copyButtons || strings.Count(rr.Body.String(), `data-js-copy`) != copyButtons {
		t.Errorf("help page copy controls = %d buttons, %d copy values and %d JavaScript hooks, want seven of each", copyButtons, strings.Count(rr.Body.String(), `data-copy=`), strings.Count(rr.Body.String(), `data-js-copy`))
	}
}

// TermsPage renders the server terms-of-service template.
func TestServerHandler_TermsPage_Returns200(t *testing.T) {
	setRealTemplatesFS(t)
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/terms", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rr := httptest.NewRecorder()
	h.TermsPage(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("TermsPage: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("TermsPage: Content-Type=%q want text/html", ct)
	}
	if !strings.Contains(rr.Body.String(), "Terms of Service") {
		t.Errorf("TermsPage: body missing 'Terms of Service'")
	}
}

func TestServerHandler_TermsPage_JSONMatchesAPIResponse(t *testing.T) {
	h := newServerHandler(t)
	frontendRequest := httptest.NewRequest(http.MethodGet, "/server/terms", nil)
	frontendRequest.Header.Set("Accept", "application/json")
	frontendResponse := httptest.NewRecorder()
	h.TermsPage(frontendResponse, frontendRequest)
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/terms", nil)
	apiRequest.Header.Set("Accept", "application/json")
	apiResponse := httptest.NewRecorder()
	h.APITerms(apiResponse, apiRequest)
	if frontendResponse.Code != http.StatusOK || frontendResponse.Header().Get("Content-Type") != apiResponse.Header().Get("Content-Type") || frontendResponse.Body.String() != apiResponse.Body.String() {
		t.Errorf("Terms JSON response differs from paired API: frontend status=%d type=%q body=%s; API status=%d type=%q body=%s", frontendResponse.Code, frontendResponse.Header().Get("Content-Type"), frontendResponse.Body.String(), apiResponse.Code, apiResponse.Header().Get("Content-Type"), apiResponse.Body.String())
	}
}

func TestServerHandler_PublicPagesNegotiateJSON(t *testing.T) {
	h := newServerHandler(t)
	pages := []struct {
		name string
		path string
		h    http.HandlerFunc
	}{
		{name: "privacy", path: "/server/privacy", h: h.PrivacyPage},
		{name: "dpo", path: "/server/dpo", h: h.DPOPage},
		{name: "contact", path: "/server/contact", h: h.ContactPage},
		{name: "help", path: "/server/help", h: h.HelpPage},
		{name: "mcp help", path: "/server/help/mcp", h: h.HelpMCPPage},
		{name: "security", path: "/server/security", h: h.SecurityPage},
		{name: "security policy", path: "/server/security/policy", h: h.SecurityPolicyPage},
		{name: "security thanks", path: "/server/security/thanks", h: h.SecurityThanksPage},
	}
	for _, page := range pages {
		t.Run(page.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, page.path, nil)
			req.Header.Set("Accept", "application/json")
			response := httptest.NewRecorder()
			page.h(response, req)
			if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("page JSON negotiation: status=%d type=%q body=%s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatalf("page returned non-JSON content: %v", err)
			}
			if string(envelope["ok"]) != "true" || len(envelope["data"]) == 0 {
				t.Errorf("page returned invalid API envelope: %s", response.Body.String())
			}
		})
	}
}

func TestServerHandler_DocumentPagesNegotiateTheirAPIs(t *testing.T) {
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/server/docs/swagger", nil)
	req.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()
	h.SwaggerDocsPage(response, req)
	if response.Code != http.StatusOK || !strings.Contains(response.Header().Get("Content-Type"), "application/json") || !strings.Contains(response.Body.String(), "openapi") {
		t.Fatalf("Swagger JSON page response: status=%d type=%q body=%s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	h.SetGraphQLAPIHandler(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"health":{}}}`))
	})
	graphqlRequest := httptest.NewRequest(http.MethodGet, "/server/docs/graphql?query=%7Bhealth%7Bstatus%7D%7D", nil)
	graphqlRequest.Header.Set("Accept", "application/json")
	graphqlResponse := httptest.NewRecorder()
	h.GraphQLDocsPage(graphqlResponse, graphqlRequest)
	if graphqlResponse.Code != http.StatusOK || graphqlResponse.Body.String() != `{"data":{"health":{}}}` {
		t.Errorf("GraphQL JSON page response: status=%d body=%s", graphqlResponse.Code, graphqlResponse.Body.String())
	}
}

func TestPagesWithoutJSONRepresentationsReturn406(t *testing.T) {
	searchHandler := newRenderTestHandler()
	ownerRequest := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	ownerRequest.Header.Set("Accept", "application/json")
	ownerResponse := httptest.NewRecorder()
	searchHandler.OwnerTokensPage(ownerResponse, ownerRequest)
	if ownerResponse.Code != http.StatusNotAcceptable || ownerResponse.Body.Len() != 0 {
		t.Errorf("owner-token page JSON response: status=%d body=%s", ownerResponse.Code, ownerResponse.Body.String())
	}

	serverHandler := newServerHandler(t)
	statusRequest := httptest.NewRequest(http.MethodGet, "/server/security/report/track-id?token=token", nil)
	statusRequest.Header.Set("Accept", "application/json")
	statusResponse := httptest.NewRecorder()
	serverHandler.SecurityReportStatusPage(statusResponse, statusRequest)
	if statusResponse.Code != http.StatusNotAcceptable || statusResponse.Body.Len() != 0 {
		t.Errorf("security-report status JSON response: status=%d body=%s", statusResponse.Code, statusResponse.Body.String())
	}
}

func TestAPITermsReturnsIDEABasedMarkdown(t *testing.T) {
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/terms", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	h.APITerms(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("APITerms: status=%d type=%q body=%s", rr.Code, rr.Header().Get("Content-Type"), rr.Body.String())
	}
	var response struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Data["title"] != i18n.Translate(i18n.DefaultLocale, "terms.title") || response.Data["format"] != "markdown" {
		t.Fatalf("APITerms data=%v; want localized title and markdown format", response.Data)
	}
	for _, expected := range []string{"# ", "Eligibility", "Acceptable Use", "/server/security"} {
		if !strings.Contains(response.Data["content"], expected) {
			t.Errorf("APITerms content missing %q: %s", expected, response.Data["content"])
		}
	}
}

func TestAPITermsUsesConfiguredLocalizedSource(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Branding.Content.Terms.Format = "txt"
	cfg.Server.Branding.Content.Terms.Body.Values = map[string]string{"en": "{project_name} terms"}
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/terms", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	h.APITerms(rr, req)
	var response struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Data["format"] != "text" || response.Data["content"] != "vidveil terms" {
		t.Errorf("APITerms configured source=%v", response.Data)
	}
}

func TestAPITermsTextPlainReturnsSourceContent(t *testing.T) {
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/terms", nil)
	req.Header.Set("Accept", "text/plain")
	rr := httptest.NewRecorder()
	h.APITerms(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("APITerms text: status=%d want 200", rr.Code)
	}
	if !strings.Contains(rr.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("APITerms text: Content-Type=%q want text/plain", rr.Header().Get("Content-Type"))
	}
	if !strings.HasPrefix(rr.Body.String(), "# ") || !strings.Contains(rr.Body.String(), "Acceptable Use") {
		t.Errorf("APITerms text: body missing terms source content: %s", rr.Body.String())
	}
}

func TestAPIAboutReturnsIDEABasedMarkdown(t *testing.T) {
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/about", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	h.APIAbout(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("APIAbout: status=%d type=%q body=%s", rr.Code, rr.Header().Get("Content-Type"), rr.Body.String())
	}
	var response struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Data["title"] != "vidveil" || response.Data["format"] != "markdown" {
		t.Fatalf("APIAbout data=%v; want title and default markdown format", response.Data)
	}
	for _, expected := range []string{"privacy-respecting meta search engine", "visitor's browser", "AI-generated content", "https://github.com/apimgr/vidveil"} {
		if !strings.Contains(response.Data["content"], expected) {
			t.Errorf("APIAbout content missing %q: %s", expected, response.Data["content"])
		}
	}
}

func TestAPIAboutUsesLocalizedOperatorContentAndFormat(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Branding.Content.About.Format = "html"
	cfg.Server.Branding.Content.About.Body.Values = map[string]string{"en": "<p>{project_name} {project_version}</p>"}
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/about", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	h.APIAbout(rr, req)
	var response struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Data["format"] != "html" || !strings.Contains(response.Data["content"], "vidveil ") || strings.Contains(response.Data["content"], "{project_") {
		t.Errorf("APIAbout operator content=%v", response.Data)
	}
}

func TestAPIAboutPlainTextNegotiation(t *testing.T) {
	h := newServerHandler(t)
	for _, path := range []string{"/api/v1/server/about", "/api/v1/server/about.txt"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if !strings.HasSuffix(path, ".txt") {
				req.Header.Set("Accept", "text/plain")
			} else {
				req.Header.Set("Accept", "application/json")
			}
			rr := httptest.NewRecorder()
			h.APIAbout(rr, req)
			if rr.Code != http.StatusOK || !strings.Contains(rr.Header().Get("Content-Type"), "text/plain") || !strings.HasPrefix(rr.Body.String(), "# VidVeil") {
				t.Errorf("APIAbout plain text: status=%d type=%q body=%s", rr.Code, rr.Header().Get("Content-Type"), rr.Body.String())
			}
		})
	}
}

func TestAPIDPO_ReturnsConfiguredContactAndPrivacyURL(t *testing.T) {
	t.Setenv("DOMAIN", "dpo.example.com")
	cfg := config.DefaultAppConfig()
	cfg.Server.Contact.DPO = config.DPOContactConfig{Name: "Privacy Officer", Email: "dpo@example.invalid"}
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "https://dpo.example.com/api/v1/server/dpo", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	h.APIDPO(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"name": "Privacy Officer"`) || !strings.Contains(rr.Body.String(), `"email": "dpo@example.invalid"`) || !strings.Contains(rr.Body.String(), `"privacy_url": "http`) || !strings.Contains(rr.Body.String(), "/server/privacy") {
		t.Errorf("APIDPO response: status=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestAPIDPOWithoutContactReturnsEmptyFieldsAndNullPrivacyURLWhenUnresolved(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultAppConfig()
	cfg.Server.Contact.DPO = config.DPOContactConfig{Name: " ", Email: " "}
	cfg.Server.Contact.General.Email = ""
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/dpo", nil)
	req.Header.Set("Accept", "application/json")
	rr := httptest.NewRecorder()
	h.APIDPO(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"name": ""`) || !strings.Contains(rr.Body.String(), `"email": ""`) || !strings.Contains(rr.Body.String(), `"privacy_url": null`) {
		t.Errorf("APIDPO without contact: status=%d body=%s", rr.Code, rr.Body.String())
	}
}

// APIPrivacy text/plain path returns plain text with policy fields.
func TestAPIPrivacy_TextPlain_ReturnsText(t *testing.T) {
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/privacy", nil)
	req.Header.Set("Accept", "text/plain")
	rr := httptest.NewRecorder()
	h.APIPrivacy(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("APIPrivacy text: status=%d want 200", rr.Code)
	}
	if !strings.Contains(rr.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("APIPrivacy text: Content-Type=%q want text/plain", rr.Header().Get("Content-Type"))
	}
	if !strings.Contains(rr.Body.String(), "policy_version:") {
		t.Errorf("APIPrivacy text: body missing 'policy_version:': %s", rr.Body.String())
	}
}

func TestAPIPrivacyIncludesSanitizedOperatorExtension(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Branding.Content.Privacy = config.BrandingPageContent{
		Format: "html",
		Body: config.LocalizedContentBody{Values: map[string]string{
			"en": "<p>English privacy extension</p>",
			"fr": "<p>French privacy extension</p><script>alert(1)</script>",
		}},
	}
	h := NewServerHandler(cfg)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/privacy", nil)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "fr")
	rr := httptest.NewRecorder()
	h.APIPrivacy(rr, req)
	var response struct {
		Data struct {
			Extension string `json:"extension"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatalf("APIPrivacy returned invalid JSON: %v", err)
	}
	if !strings.Contains(response.Data.Extension, "French privacy extension") {
		t.Errorf("APIPrivacy extension = %q, want configured content", response.Data.Extension)
	}
	if strings.Contains(strings.ToLower(response.Data.Extension), "<script") {
		t.Errorf("APIPrivacy extension contains an unsanitized script element: %q", response.Data.Extension)
	}
}

// APIHelp returns the same typed data for every negotiated representation.
func TestAPIHelp_TextPlainReturnsTypedHelpData(t *testing.T) {
	h := newServerHandler(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/help", nil)
	req.Header.Set("Accept", "text/plain")
	rr := httptest.NewRecorder()
	h.APIHelp(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("APIHelp text: status=%d want 200", rr.Code)
	}
	if !strings.Contains(rr.Header().Get("Content-Type"), "application/json") {
		t.Errorf("APIHelp direct handler: Content-Type=%q want application/json", rr.Header().Get("Content-Type"))
	}
	if !strings.Contains(rr.Body.String(), `"format": "markdown"`) {
		t.Errorf("APIHelp response missing help format: %s", rr.Body.String())
	}
}

// ── Search page: no-JS / progressive-enhancement render ───────────────────────

// The browser search page MUST render real results into the visible grid so it
// works without JavaScript. Per AI.md PART 16, JavaScript enhances the page.
func TestSearchPage_NoJS_RendersResultsInVisibleGrid(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}

	req := httptest.NewRequest(http.MethodGet, "/search?q=test", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Accept", "text/html")
	rr := httptest.NewRecorder()

	data := map[string]interface{}{
		"JavaScriptComponents": []string{"video-previews"},
		"Title":                "test - VidVeil",
		"Query":                "test",
		"SearchQuery":          "test",
		"TotalResults":         1,
		"Results": []map[string]interface{}{
			{
				"URL":       "https://example.com/v",
				"Title":     "Sample Video",
				"Thumbnail": "https://cdn.example.com/x.jpg",
				"Duration":  "10:00",
				"Source":    "testsrc",
				"Views":     "1000",
			},
		},
		"SearchTime":      "42 seconds",
		"SearchSessionID": "test-session",
		"RelatedSearches": []string{},
		"SpellSuggestion": "",
		"EnginesParam":    "",
		"OpenNewTab":      true,
		"Theme":           "dark",
		"Version":         "test",
		"BuildDateTime":   "2026-01-01",
		"Page":            1,
		"PrevPage":        0,
		"NextPage":        2,
		"PrevURL":         "/search?page=1&q=test",
		"PageURL":         "/search?page=1&q=test",
		"NextURL":         "/search?page=2&q=test",
		"HasMore":         true,
		"InfiniteScroll":  false,
		"FavoriteURLs":    map[string]bool{},
		"CurrentPath":     "/search?q=test",
	}
	h.renderResponse(rr, req, "search", data)

	if rr.Code != http.StatusOK {
		t.Fatalf("search render: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()

	// 1. The server-computed result is visible in the grid (no-JS core content).
	if !strings.Contains(body, `id="video-grid"`) || !strings.Contains(body, "Sample Video") {
		t.Errorf("search render: visible #video-grid missing server result; body=%s", body)
	}
	if !strings.Contains(body, "video-card") {
		t.Errorf("search render: no .video-card rendered server-side")
	}
	if !strings.Contains(body, `data-js-video-previews`) || strings.Count(body, "/static/js/components/video-previews.js") != 1 {
		t.Errorf("search render did not request the scoped video preview component exactly once")
	}
	// 2. The "Connecting to engines" spinner is NOT the default first paint.
	if !strings.Contains(body, `id="initial-loading"`) || !strings.Contains(body, "initial-loading hidden") {
		t.Errorf("search render: initial-loading spinner must start hidden; body=%s", body)
	}
	// 4. The result count is server-rendered (works without JS).
	if !strings.Contains(body, `<span id="result-count">1</span>`) {
		t.Errorf("search render: server-rendered result count missing")
	}
	if !strings.Contains(body, `href="/search?page=2&amp;q=test"`) {
		t.Errorf("search render: server-rendered next-page link missing")
	}
	if !strings.Contains(body, `href="/search?page=1&amp;q=test" class="btn btn-secondary pagination-link pagination-current" aria-current="page">1</a>`) {
		t.Errorf("search render: server-rendered current-page link missing")
	}
	if !strings.Contains(body, `class="btn btn-secondary pagination-link pagination-prev" aria-disabled="true"`) {
		t.Errorf("search render: first page must expose a disabled previous control")
	}
	if !strings.Contains(body, `id="no-results-message"`) {
		t.Errorf("search render: server-rendered empty state missing")
	}
	if !strings.Contains(body, `data-search-session="test-session"`) {
		t.Errorf("search render: session token for infinite-scroll dedup missing")
	}
	if !strings.Contains(body, `id="search-time-container">in 42 seconds</span>`) {
		t.Errorf("search render: duration should be rendered in human-readable units; body=%s", body)
	}
	// 5. The results themselves must not be gated inside a <noscript> block
	//    (a page-wide <noscript> fallback for an unrelated control, such as
	//    the header's no-JS theme toggle, is legitimate progressive
	//    enhancement and must not trip this check).
	gridIdx := strings.Index(body, `id="video-grid"`)
	cardIdx := strings.Index(body, "Sample Video")
	if gridIdx == -1 || cardIdx == -1 || cardIdx < gridIdx || strings.Contains(body[gridIdx:cardIdx], "<noscript>") {
		t.Errorf("search render: server-rendered results must not be confined to <noscript>")
	}

	// Infinite scroll is an enhancement. A visitor with JavaScript disabled
	// still needs a server-rendered way to reach the next result page.
	data["InfiniteScroll"] = true
	noJSRecorder := httptest.NewRecorder()
	h.renderResponse(noJSRecorder, req, "search", data)
	noJSBody := noJSRecorder.Body.String()
	if !strings.Contains(noJSBody, `<noscript>`) || !strings.Contains(noJSBody, `rel="next"`) || !strings.Contains(noJSBody, `href="/search?page=2&amp;q=test"`) {
		t.Errorf("infinite-scroll preference must retain no-JS next-page navigation; body=%s", noJSBody)
	}
}

// ── RenderErrorPage (real FS success path) ────────────────────────────────────

// RenderErrorPage with a real template filesystem renders HTML and returns the given status.
func TestRenderErrorPage_RealFS_Returns404WithHTML(t *testing.T) {
	setRealTemplatesFS(t)
	cfg := config.DefaultAppConfig()
	h := &SearchHandler{appConfig: cfg}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/missing", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")

	h.RenderErrorPage(rr, req, http.StatusNotFound, "Not Found", "Resource not found")

	if rr.Code != http.StatusNotFound {
		t.Errorf("RenderErrorPage real FS: status=%d want 404", rr.Code)
	}
	ct := rr.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/html") {
		t.Errorf("RenderErrorPage real FS: Content-Type=%q want text/html", ct)
	}
}

// RenderErrorPage with a real template filesystem also covers the 500 code path.
func TestRenderErrorPage_RealFS_Returns500WithHTML(t *testing.T) {
	setRealTemplatesFS(t)
	cfg := config.DefaultAppConfig()
	h := &SearchHandler{appConfig: cfg}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/error", nil)

	h.RenderErrorPage(rr, req, http.StatusInternalServerError, "Server Error", "Internal error")

	if rr.Code != http.StatusInternalServerError {
		t.Errorf("RenderErrorPage real FS 500: status=%d want 500", rr.Code)
	}
}
