package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
