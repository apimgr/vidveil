// SPDX-License-Identifier: MIT
package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/model"
)

func TestPageRegistryDrivesHubLinksAndHelpPayload(t *testing.T) {
	setRealTemplatesFS(t)
	search := newRenderTestHandler()
	preferences := httptest.NewRecorder()
	preferencesRequest := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	preferencesRequest.Header.Set("User-Agent", "Mozilla/5.0")
	search.PreferencesPage(preferences, preferencesRequest)
	if strings.Contains(preferences.Body.String(), `class="theme-toggle-form"`) {
		t.Error("preferences page must omit the separate header theme form")
	}
	for _, page := range pagesForHub("preferences", config.DefaultAppConfig()) {
		if got := strings.Count(preferences.Body.String(), `href="`+page.Path+`"`); got != 1 {
			t.Errorf("preferences hub link count for %q = %d, want 1", page.Path, got)
		}
	}

	server := newServerHandler(t)
	server.appConfig.Server.Pages.Help.Content = config.LocalizedContentBody{
		Values: map[string]string{"fr": "Guide de VidVeil", "default": "Default guide"},
		Order:  []string{"fr", "default"},
	}
	help := httptest.NewRecorder()
	helpRequest := httptest.NewRequest(http.MethodGet, "/server/help?lang=fr", nil)
	helpRequest.Header.Set("User-Agent", "Mozilla/5.0")
	server.HelpPage(help, helpRequest)
	if !strings.Contains(help.Body.String(), "Guide de VidVeil") {
		t.Error("help HTML did not render localized Markdown content")
	}
	if !strings.Contains(help.Body.String(), `class="theme-toggle-form"`) {
		t.Error("help page must retain the header theme form")
	}
	if copyButtons := strings.Count(help.Body.String(), `class="copy-btn"`); copyButtons != 3 || strings.Count(help.Body.String(), `data-copy=`) != copyButtons || strings.Count(help.Body.String(), `data-js-copy`) != copyButtons {
		t.Errorf("help page copy controls = %d buttons, %d copy values and %d JavaScript hooks, want three of each", copyButtons, strings.Count(help.Body.String(), `data-copy=`), strings.Count(help.Body.String(), `data-js-copy`))
	}
	pages := pagesForHub("help", config.DefaultAppConfig())
	for _, page := range pages {
		if got := strings.Count(help.Body.String(), `href="`+page.Path+`"`); got != 1 {
			t.Errorf("help hub link count for %q = %d, want 1", page.Path, got)
		}
	}
	payload := pagePayload(pages, "en")
	if len(payload) != len(pages) {
		t.Fatalf("API help page payload has %d pages, want %d", len(payload), len(pages))
	}
	for i, page := range pages {
		if payload[i]["path"] != page.Path || payload[i]["title"] == "" || len(payload[i]) != 2 {
			t.Errorf("API help page payload[%d] = %#v", i, payload[i])
		}
	}
	apiHelp := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/help?lang=fr", nil)
	apiRequest.Header.Set("Accept", "application/json")
	server.APIHelp(apiHelp, apiRequest)
	if apiHelp.Code != http.StatusOK || !strings.Contains(apiHelp.Body.String(), `"pages"`) {
		t.Fatalf("API help omitted registered pages: %d %s", apiHelp.Code, apiHelp.Body.String())
	}
	for _, page := range pages {
		if !strings.Contains(apiHelp.Body.String(), `"`+page.Path+`"`) {
			t.Errorf("API help omitted registered page %q", page.Path)
		}
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(apiHelp.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data["format"] != "markdown" || envelope.Data["title"] == "" || envelope.Data["content"] != "Guide de VidVeil" {
		t.Errorf("API help data = %#v", envelope.Data)
	}
	apiPages, ok := envelope.Data["pages"].([]any)
	if !ok || len(apiPages) != len(pages) {
		t.Fatalf("API help pages = %#v, want %d entries", envelope.Data["pages"], len(pages))
	}
	for _, value := range apiPages {
		page, ok := value.(map[string]any)
		if !ok || len(page) != 2 || page["title"] == nil || page["path"] == nil {
			t.Errorf("API help page fields = %#v, want exactly title and path", value)
		}
	}
	fallback := httptest.NewRecorder()
	server.appConfig.Server.Pages.Help.Content = config.LocalizedContentBody{
		Values: map[string]string{"fr": "Guide de VidVeil"},
		Order:  []string{"fr"},
	}
	fallbackRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/help?lang=es", nil)
	fallbackRequest.Header.Set("Accept", "application/json")
	server.APIHelp(fallback, fallbackRequest)
	if !strings.Contains(fallback.Body.String(), config.DefaultHelpContent) {
		t.Errorf("API help missing-locale fallback did not use built-in content: %s", fallback.Body.String())
	}
}

func TestInteractiveAPIDocumentationPagesUseDistinctHeadingLevels(t *testing.T) {
	setRealTemplatesFS(t)
	handler := newServerHandler(t)
	tests := []struct {
		name       string
		render     func(http.ResponseWriter, *http.Request)
		heading    string
		endpointID string
		endpoint   string
	}{{
		name:       "GraphQL",
		render:     handler.GraphQLDocsPage,
		heading:    "GraphiQL",
		endpointID: `id="graphiql"`,
		endpoint:   "/api/v1/server/graphql",
	}, {
		name:       "Swagger",
		render:     handler.SwaggerDocsPage,
		heading:    "Swagger UI",
		endpointID: `id="swagger-ui"`,
		endpoint:   "/api/v1/server/swagger",
	}}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/server/docs/"+strings.ToLower(test.name), nil)
			request.Header.Set("User-Agent", "Mozilla/5.0")
			test.render(response, request)
			body := response.Body.String()
			if response.Code != http.StatusOK {
				t.Fatalf("page status = %d, want %d: %s", response.Code, http.StatusOK, body)
			}
			if got := strings.Count(body, "<h1"); got != 1 {
				t.Errorf("page has %d level-one headings, want exactly one", got)
			}
			if !strings.Contains(body, "<h1 class=\"page-title\">API Documentation</h1>") || !strings.Contains(body, "<h2 class=\"section-card-title\"") || !strings.Contains(body, ">"+test.heading+"</h2>") {
				t.Errorf("page headings do not distinguish the document title from the explorer title: %s", body)
			}
			if !strings.Contains(body, test.endpointID) || !strings.Contains(body, `href="`+test.endpoint+`"`) {
				t.Errorf("page or its no-JavaScript fallback is missing endpoint %q: %s", test.endpoint, body)
			}
			noJSStart := strings.Index(body, `<noscript>`)
			noJSEnd := strings.Index(body, `</noscript>`)
			if noJSStart < 0 || noJSEnd <= noJSStart {
				t.Errorf("no-JavaScript fallback is missing: %s", body)
			} else if fallback := body[noJSStart:noJSEnd]; !strings.Contains(fallback, `class="section-card" aria-labelledby="`) || !strings.Contains(fallback, i18n.Translate("en", "docs.javascript_required")) {
				t.Errorf("no-JavaScript fallback is not a labelled section card with guidance: %s", body)
			}
		})
	}
}

func TestSearchPageRendersServerProvidedSourcesWithoutJavaScript(t *testing.T) {
	setRealTemplatesFS(t)
	handler := newRenderTestHandler()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/search?q=amateur", nil)
	request.Header.Set("User-Agent", "Mozilla/5.0")
	data := map[string]interface{}{
		"Title":              "Search results",
		"Lang":               "en",
		"Dir":                "ltr",
		"Theme":              "dark",
		"Query":              "amateur",
		"TotalResults":       0,
		"SearchTime":         "0 seconds",
		"Page":               1,
		"HasMore":            false,
		"InfiniteScroll":     false,
		"Results":            []model.VideoResult{},
		"FavoriteURLs":       map[string]bool{},
		"ResultCountFormats": []string{},
		"Sources": []struct {
			Name        string
			DisplayName string
			Selected    bool
		}{{Name: "alpha", DisplayName: "Alpha Source", Selected: true}, {Name: "beta", DisplayName: "Beta Source"}},
		"AllSourcesSelected": false,
	}
	handler.renderTemplate(response, request, "search", data)
	body := response.Body.String()
	if response.Code != http.StatusOK {
		t.Fatalf("search page status = %d, want %d: %s", response.Code, http.StatusOK, body)
	}
	for _, expected := range []string{
		`name="engines" value="__none__"`,
		`type="checkbox" name="engines" value="alpha" checked`,
		`<span class="source-option-label">Alpha Source</span>`,
		`type="checkbox" name="engines" value="beta"`,
		`<span class="source-option-label">Beta Source</span>`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("search page is missing server-rendered source control %q", expected)
		}
	}
	if strings.Contains(body, `id="source-all" checked`) {
		t.Error("All Sources checkbox should be unchecked when an explicit partial selection is active")
	}
}

func TestSearchPageExplainsWhenNoSourcesAreAvailable(t *testing.T) {
	setRealTemplatesFS(t)
	handler := newRenderTestHandler()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/search?q=amateur", nil)
	data := map[string]interface{}{
		"Title":              "Search results",
		"Lang":               "en",
		"Dir":                "ltr",
		"Theme":              "dark",
		"Query":              "amateur",
		"TotalResults":       0,
		"SearchTime":         "0 seconds",
		"Page":               1,
		"HasMore":            false,
		"InfiniteScroll":     false,
		"Results":            []model.VideoResult{},
		"FavoriteURLs":       map[string]bool{},
		"ResultCountFormats": []string{},
		"Sources": []struct {
			Name        string
			DisplayName string
			Selected    bool
		}{},
	}
	handler.renderTemplate(response, request, "search", data)
	if response.Code != http.StatusOK {
		t.Fatalf("search page status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "No search sources are currently available.") {
		t.Error("search page did not provide a useful localized empty-sources message")
	}
}
