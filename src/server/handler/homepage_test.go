// SPDX-License-Identifier: MIT
package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/apiroute"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/engine"
)

func TestHomepageContentDefaults(t *testing.T) {
	got, err := homepageContent(httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatalf("homepageContent() error = %v", err)
	}
	if got.Title != "Video Search" || got.Description == "" || got.LeadComponent != "Search and suggestions" || got.Actions == nil || len(got.Actions) != 0 || got.Stats == nil || len(got.Stats) != 0 || len(got.Sections) != 1 || got.Sections[0].Component != "Recent searches" {
		t.Fatalf("homepageContent() = %#v, want the declared search tool and recent-search component", got)
	}
}

func TestHomepageContentUsesRequestLocale(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/?lang=es", nil)
	got, err := homepageContent(request)
	if err != nil {
		t.Fatalf("homepageContent() error = %v", err)
	}
	want := i18n.Translate("es", "homepage.description")
	if got.Description != want || got.Description == i18n.Translate("en", "homepage.description") {
		t.Fatalf("homepage description = %q, want Spanish translation %q", got.Description, want)
	}
}

func TestValidateHomepageContent(t *testing.T) {
	tests := []struct {
		name    string
		content apiroute.HomepageData
		valid   bool
	}{
		{
			name: "valid same-origin and HTTPS URLs",
			content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "search", Label: "Search", URL: "/search", Primary: true}}, Sections: []apiroute.HomepageSection{{
				ID: "featured-videos",
				Items: []apiroute.HomepageItem{
					{ID: "search", Label: "Search", URL: homepageTestURL("/search?q=sample")},
					{ID: "example", Label: "Example", URL: homepageTestURL("https://example.com/videos")},
				},
			}}},
			valid: true,
		},
		{name: "valid untitled component section", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "recent-searches", Component: "Recent searches"}}}, valid: true},
		{name: "component section rejects content fields", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "recent-searches", Component: "Recent searches", Title: "Recent searches"}}}},
		{name: "too many actions", content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "one", URL: "/one"}, {ID: "two", URL: "/two"}, {ID: "three", URL: "/three"}}}},
		{name: "duplicate action IDs", content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "same", URL: "/one"}, {ID: "same", URL: "/two"}}}},
		{name: "invalid action URL", content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "action", URL: "//example.com"}}}},
		{name: "second action primary", content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "one", URL: "/one", Primary: true}, {ID: "two", URL: "/two", Primary: true}}}},
		{name: "duplicate section IDs", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news"}, {ID: "news"}}}},
		{name: "invalid section ID", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "News Section"}}}},
		{name: "feature item without URL", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{ID: "privacy"}}}}}, valid: true},
		{name: "missing item ID", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{URL: homepageTestURL("/search")}}}}}},
		{name: "duplicate item IDs", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{ID: "same", URL: homepageTestURL("/search")}, {ID: "same", URL: homepageTestURL("/about")}}}}}},
		{name: "invalid item ID", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{ID: "Search item", URL: homepageTestURL("/search")}}}}}},
		{name: "scheme relative URL", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{URL: homepageTestURL("//example.com")}}}}}},
		{name: "non HTTPS URL", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{URL: homepageTestURL("http://example.com")}}}}}},
		{name: "relative URL", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{URL: homepageTestURL("videos/1")}}}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := validateHomepageContent(test.content, "en")
			if (err == nil) != test.valid {
				t.Fatalf("validateHomepageContent() error = %v, valid = %v", err, test.valid)
			}
		})
	}
}

func homepageTestURL(value string) *string { return &value }

func TestAPIHomepageEnvelope(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&SearchHandler{}).APIHomepage(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/homepage", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var response struct {
		OK   bool `json:"ok"`
		Data struct {
			Title         string                     `json:"title"`
			Description   string                     `json:"description"`
			LeadComponent string                     `json:"lead_component"`
			Actions       []apiroute.HomepageAction  `json:"actions"`
			Stats         []apiroute.HomepageStat    `json:"stats"`
			Sections      []apiroute.HomepageSection `json:"sections"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	wantSections := []apiroute.HomepageSection{{ID: "recent-searches", Component: "Recent searches"}}
	if !response.OK || response.Data.Title != "Video Search" || response.Data.Description == "" || response.Data.LeadComponent != "Search and suggestions" || !reflect.DeepEqual(response.Data.Actions, []apiroute.HomepageAction{}) || !reflect.DeepEqual(response.Data.Stats, []apiroute.HomepageStat{}) || !reflect.DeepEqual(response.Data.Sections, wantSections) {
		t.Fatalf("response = %#v, want successful homepage defaults", response)
	}
}

func TestHomepageHTMLUsesCatalogContract(t *testing.T) {
	previousTemplatesFS := templatesFS
	templatesFS = os.DirFS("..")
	t.Cleanup(func() { templatesFS = previousTemplatesFS })
	cfg := config.DefaultAppConfig()
	handler := NewSearchHandler(cfg, engine.NewEngineManager(cfg))
	recorder := httptest.NewRecorder()
	handler.HomePage(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, want := range []string{
		`<main id="main-content" class="site-main page-home">`,
		`<div class="container stack">`,
		`<header class="page-header page-header--hero text-center stack">`,
		`<h1 class="page-title">Video Search</h1>`,
		`class="page-lead"`,
		`class="search-form search-form--lead"`,
		`class="search-form-row"`,
		`data-action="search-submit"`,
		`id="homepage-search-q"`,
		`class="input input-lg search-form-input"`,
		`aria-autocomplete="list"`,
		`id="autocomplete-dropdown"`,
		`id="homepage-section-recent-searches"`,
		`data-home-history`,
		`name="q"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("homepage is missing %q", want)
		}
	}
	if strings.Contains(body, `class="section-card`) || strings.Contains(body, `homepage-section-title-recent-searches`) {
		t.Error("tool homepage wrapped a functional component in a card or heading")
	}
	for _, unwanted := range []string{"engine-stats", "bang-hint", "API v1.0 - Live"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("homepage contains content outside its data contract: %q", unwanted)
		}
	}
}

func TestNoJSHomepageFeatureWithoutURLIsNotLinked(t *testing.T) {
	previousTemplatesFS := templatesFS
	templatesFS = os.DirFS("..")
	t.Cleanup(func() { templatesFS = previousTemplatesFS })
	cfg := config.DefaultAppConfig()
	handler := NewSearchHandler(cfg, engine.NewEngineManager(cfg))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("User-Agent", "lynx")
	data := map[string]interface{}{
		"Title":       paths.ProjectName,
		"Description": "Privacy-first video search",
		"Sections": []apiroute.HomepageSection{{
			ID:    "features",
			Title: "Features",
			Items: []apiroute.HomepageItem{{ID: "search", Label: "Search"}},
		}},
	}
	recorder := httptest.NewRecorder()
	handler.renderResponseStatus(recorder, request, "home", data, http.StatusOK)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), `<div class="hub-link" id="homepage-item-features-search">`) || strings.Contains(recorder.Body.String(), `href=""`) {
		t.Fatalf("no-JS homepage rendered a feature without a URL as a link: %s", recorder.Body.String())
	}
}

func TestNoJSHomepageExplainsBrowserOnlyRecentSearches(t *testing.T) {
	previousTemplatesFS := templatesFS
	templatesFS = os.DirFS("..")
	t.Cleanup(func() { templatesFS = previousTemplatesFS })
	cfg := config.DefaultAppConfig()
	handler := NewSearchHandler(cfg, engine.NewEngineManager(cfg))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("User-Agent", "lynx")
	recorder := httptest.NewRecorder()
	handler.HomePage(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("no-JS homepage status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), i18n.Translate("en", "home.history_unavailable")) {
		t.Fatalf("no-JS homepage omitted the browser-only history notice: %s", recorder.Body.String())
	}
}
