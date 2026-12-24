// SPDX-License-Identifier: MIT
package handler

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestHomepageAutocompleteTemplatesStayInsideForm(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.HomePage(response, req)
	if response.Code != 200 {
		t.Fatalf("homepage status = %d, want 200", response.Code)
	}
	body := response.Body.String()
	formStart := strings.Index(body, `<form action="/search" method="get" class="search-form search-form--lead"`)
	if formStart < 0 {
		t.Fatalf("homepage search form is missing: %s", body)
	}
	formEnd := strings.Index(body[formStart:], "</form>")
	if formEnd < 0 {
		t.Fatalf("homepage search form is not closed: %s", body)
	}
	form := body[formStart : formStart+formEnd]
	if !strings.Contains(form, `id="autocomplete-bang-template"`) || !strings.Contains(form, `id="autocomplete-search-template"`) || !strings.Contains(form, `id="autocomplete-performer-template"`) {
		t.Errorf("autocomplete templates must be inside the homepage search form: %s", form)
	}
}

func TestSearchPageDataIslandsStayInsideMain(t *testing.T) {
	setRealTemplatesFS(t)
	h := &SearchHandler{appConfig: config.DefaultAppConfig()}
	req := httptest.NewRequest("GET", "/search?q=example", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	h.renderResponse(response, req, "search", map[string]interface{}{
		"Title": "example", "Query": "example", "SearchQuery": "example",
		"Results": []map[string]interface{}{}, "RelatedSearches": []string{}, "TotalResults": 0,
		"FavoriteURLs": map[string]bool{}, "Theme": "dark", "Page": 1,
	})
	if response.Code != 200 {
		t.Fatalf("search page status = %d, want 200", response.Code)
	}
	body := response.Body.String()
	mainStart := strings.Index(body, `<main `)
	mainEnd := strings.Index(body, `</main>`)
	if mainStart < 0 || mainEnd < mainStart {
		t.Fatalf("search page main landmark is missing: %s", body)
	}
	main := body[mainStart:mainEnd]
	if strings.Count(main, `class="container container-lg"`) != 1 {
		t.Errorf("search page must wrap its content in exactly one .container.container-lg: %s", main)
	}
	for _, id := range []string{"autocomplete-bang-template", "autocomplete-search-template", "autocomplete-performer-template", "search-i18n"} {
		if !strings.Contains(main, `id="`+id+`"`) {
			t.Errorf("search data island %q must be inside main", id)
		}
	}
}
