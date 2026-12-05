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
	if got.Title != paths.ProjectName || got.Description == "" || got.Actions == nil || len(got.Actions) != 0 || got.Sections == nil || len(got.Sections) != 0 {
		t.Fatalf("homepageContent() = %#v, want project name, localized description, and empty sections", got)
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
					{ID: "search", Label: "Search", URL: "/search?q=sample"},
					{ID: "example", Label: "Example", URL: "https://example.com/videos"},
				},
			}}},
			valid: true,
		},
		{name: "too many actions", content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "one", URL: "/one"}, {ID: "two", URL: "/two"}, {ID: "three", URL: "/three"}}}},
		{name: "duplicate action IDs", content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "same", URL: "/one"}, {ID: "same", URL: "/two"}}}},
		{name: "invalid action URL", content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "action", URL: "//example.com"}}}},
		{name: "second action primary", content: apiroute.HomepageData{Actions: []apiroute.HomepageAction{{ID: "one", URL: "/one", Primary: true}, {ID: "two", URL: "/two", Primary: true}}}},
		{name: "duplicate section IDs", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news"}, {ID: "news"}}}},
		{name: "invalid section ID", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "News Section"}}}},
		{name: "missing item ID", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{URL: "/search"}}}}}},
		{name: "duplicate item IDs", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{ID: "same", URL: "/search"}, {ID: "same", URL: "/about"}}}}}},
		{name: "invalid item ID", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{ID: "Search item", URL: "/search"}}}}}},
		{name: "scheme relative URL", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{URL: "//example.com"}}}}}},
		{name: "non HTTPS URL", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{URL: "http://example.com"}}}}}},
		{name: "relative URL", content: apiroute.HomepageData{Sections: []apiroute.HomepageSection{{ID: "news", Items: []apiroute.HomepageItem{{URL: "videos/1"}}}}}},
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

func TestAPIHomepageEnvelope(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&SearchHandler{}).APIHomepage(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/homepage", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var response struct {
		OK   bool `json:"ok"`
		Data struct {
			Title       string                     `json:"title"`
			Description string                     `json:"description"`
			Actions     []apiroute.HomepageAction  `json:"actions"`
			Sections    []apiroute.HomepageSection `json:"sections"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !response.OK || response.Data.Title != paths.ProjectName || response.Data.Description == "" || !reflect.DeepEqual(response.Data.Actions, []apiroute.HomepageAction{}) || !reflect.DeepEqual(response.Data.Sections, []apiroute.HomepageSection{}) {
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
		`<header class="page-header text-center">`,
		`<h1 class="page-title">` + paths.ProjectName + `</h1>`,
		`class="page-lead"`,
		`id="homepage-section-search"`,
		`data-action="search-submit"`,
		`id="search-input"`,
		`class="search-wrapper"`,
		`aria-autocomplete="list"`,
		`id="autocomplete-dropdown"`,
		`id="search-history"`,
		`name="q"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("homepage is missing %q", want)
		}
	}
	for _, unwanted := range []string{"engine-stats", "bang-hint", "API v1.0 - Live"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("homepage contains content outside its data contract: %q", unwanted)
		}
	}
}
