package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/database"
)

func TestFavoritesImportRejectsInvalidJSON(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/favorites/import", strings.NewReader("not-json"))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	(&SearchHandler{}).FavoritesImport(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
}

func TestFavoritesImportAPIRequiresBearerBeforeParsingInput(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/favorites/import", strings.NewReader(`<a href="https://videos.example/watch/42">video</a>`))
	request.Header.Set("Content-Type", "text/html")
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()

	(&SearchHandler{}).FavoritesImport(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated API import status = %d, body = %s; want 401", response.Code, response.Body.String())
	}
}

func TestFavoritesImportHTMLAPISkipsUnsupportedSourceWithoutFetching(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("56", 32))
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	owner, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/favorites/import", strings.NewReader(`<html><a href="https://unsupported.example/video">video</a></html>`))
	request.Header.Set("Content-Type", "text/html")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+owner.Token)
	response := httptest.NewRecorder()
	h.FavoritesImport(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("HTML API import status = %d, body = %s", response.Code, response.Body.String())
	}
	var result struct {
		Data struct {
			Imported int    `json:"imported"`
			Skipped  int    `json:"skipped"`
			Token    string `json:"owner_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode HTML API import response: %v", err)
	}
	if result.Data.Imported != 0 || result.Data.Skipped != 1 || result.Data.Token != "" {
		t.Fatalf("HTML API import result = %+v, want 0 imported, 1 skipped, and no replacement owner token", result.Data)
	}
}

func TestFavoritesImportHTMLAPISavesFetchedMetadata(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("57", 32))
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	owner, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h.favoriteMetadataFetcher = func(_ context.Context, raw string) (importFavoriteEntry, bool) {
		return importFavoriteEntry{
			URL: raw, Title: "Imported title", Description: "Imported description",
			Thumbnail: "https://cdn.example/thumb.jpg", Source: "test-engine",
		}, true
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/favorites/import", strings.NewReader(`<a href="https://videos.example/watch/42">video</a>`))
	request.Header.Set("Content-Type", "text/html")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+owner.Token)
	response := httptest.NewRecorder()
	h.FavoritesImport(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("HTML API import status = %d, body = %s", response.Code, response.Body.String())
	}
	var result struct {
		Data struct {
			Imported int    `json:"imported"`
			Skipped  int    `json:"skipped"`
			Token    string `json:"owner_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode HTML API import response: %v", err)
	}
	if result.Data.Imported != 1 || result.Data.Skipped != 0 || result.Data.Token != "" {
		t.Fatalf("HTML API import result = %+v, want 1 imported, none skipped, and no replacement owner token", result.Data)
	}
}

func TestDecodeFavoriteImportAcceptsArrayAndObject(t *testing.T) {
	for _, input := range []string{
		`[{"url":"https://example.test/video","title":"Example"}]`,
		`{"favorites":[{"url":"https://example.test/video","title":"Example"}]}`,
	} {
		entries, err := decodeFavoriteImport(strings.NewReader(input))
		if err != nil {
			t.Fatalf("decodeFavoriteImport(%s): %v", input, err)
		}
		if len(entries) != 1 || entries[0].URL != "https://example.test/video" {
			t.Fatalf("decoded entries = %+v", entries)
		}
	}
}

func TestParseFavoriteImportURLsFromTextAndHTML(t *testing.T) {
	for _, input := range []string{
		"https://videos.example/watch/1\nhttps://videos.example/watch/2\n",
		`<html><body><a href="https://videos.example/watch/1">one</a><a href="https://videos.example/watch/2">two</a></body></html>`,
	} {
		urls, err := parseFavoriteImportURLs(strings.NewReader(input))
		if err != nil {
			t.Fatalf("parseFavoriteImportURLs: %v", err)
		}
		if len(urls) != 2 || urls[0] != "https://videos.example/watch/1" || urls[1] != "https://videos.example/watch/2" {
			t.Fatalf("URLs = %#v", urls)
		}
	}
}

func TestParseFavoriteImportURLsDeduplicatesAndRejectsUserInfo(t *testing.T) {
	urls, err := parseFavoriteImportURLs(strings.NewReader("https://videos.example/watch/1\nhttps://user:pass@videos.example/watch/2\nhttps://videos.example/watch/1"))
	if err != nil {
		t.Fatalf("parseFavoriteImportURLs: %v", err)
	}
	if len(urls) != 1 || urls[0] != "https://videos.example/watch/1" {
		t.Fatalf("URLs = %#v", urls)
	}
}

func TestExtractFavoriteMetadataPrefersOpenGraph(t *testing.T) {
	body := []byte(`<html><head><title>Page title</title><meta property="og:title" content="Video title"><meta property="og:description" content="Video description"><meta property="og:image" content="/thumb.jpg"></head></html>`)
	title, description, thumbnail := extractFavoriteMetadata(body)
	if title != "Video title" || description != "Video description" || thumbnail != "/thumb.jpg" {
		t.Fatalf("metadata = %q, %q, %q", title, description, thumbnail)
	}
}

func TestFavoritesExportRequiresOwnerToken(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/favorites/export", nil)
	response := httptest.NewRecorder()

	(&SearchHandler{}).FavoritesExport(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}
}
