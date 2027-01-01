package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/database"
)

func TestFavoritesExportFixtureImportsAndRendersMedia(t *testing.T) {
	fixture, err := os.ReadFile("../../../tests/testdata/favorites-export.json")
	if err != nil {
		t.Fatalf("read favorites export fixture: %v", err)
	}
	var entries []importFavoriteEntry
	if err := json.Unmarshal(fixture, &entries); err != nil {
		t.Fatalf("decode favorites export fixture: %v", err)
	}
	if len(entries) != 103 {
		t.Fatalf("fixture entry count = %d, want 103", len(entries))
	}
	missingThumbnails, missingPreviews := 0, 0
	for index, entry := range entries {
		if entry.Thumbnail == "" {
			missingThumbnails++
		}
		if entry.PreviewURL == "" {
			missingPreviews++
		}
		for _, mediaURL := range []string{entry.Thumbnail, entry.PreviewURL} {
			if mediaURL == "" {
				continue
			}
			parsed, parseErr := url.Parse(mediaURL)
			if parseErr != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
				t.Fatalf("fixture entry %d has an invalid media URL", index+1)
			}
		}
	}
	if missingThumbnails != 1 || missingPreviews != 43 {
		t.Fatalf("fixture missing media counts = (%d thumbnails, %d previews), want (1, 43)", missingThumbnails, missingPreviews)
	}
	reportedVideoURL := "https://www.youporn.com/watch/14979543/girlfriendsfilms-busty-teen-seduced-shy-best-friend/"
	var reportedVideoThumbnail string
	for index := range entries {
		if entries[index].URL == reportedVideoURL {
			reportedVideoThumbnail = entries[index].Thumbnail
			entries[index].Thumbnail = ""
			break
		}
	}
	if reportedVideoThumbnail == "" {
		t.Fatal("reported YouPorn favorite is missing its fixture thumbnail")
	}
	fixture, err = json.Marshal(entries)
	if err != nil {
		t.Fatalf("encode fixture with missing reported thumbnail: %v", err)
	}

	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("58", 32))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	var reportedMetadataFetches atomic.Int32
	h.favoriteMetadataFetcher = func(_ context.Context, pageURL string) (importFavoriteEntry, bool) {
		if pageURL != reportedVideoURL {
			return importFavoriteEntry{}, false
		}
		reportedMetadataFetches.Add(1)
		return importFavoriteEntry{URL: pageURL, Thumbnail: reportedVideoThumbnail}, true
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/favorites/import", strings.NewReader(string(fixture)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+owner.Token)
	response := httptest.NewRecorder()
	h.FavoritesImport(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("fixture import status = %d", response.Code)
	}
	var imported struct {
		Data struct {
			Imported int `json:"imported"`
			Skipped  int `json:"skipped"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &imported); err != nil {
		t.Fatal("decode fixture import response")
	}
	if imported.Data.Imported != len(entries) || imported.Data.Skipped != 0 {
		t.Fatalf("fixture import counts = (%d, %d), want (%d, 0)", imported.Data.Imported, imported.Data.Skipped, len(entries))
	}

	setRealTemplatesFS(t)
	pageRequest := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	pageRequest.Header.Set("Accept", "text/html")
	pageRequest.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
	pageResponse := httptest.NewRecorder()
	h.FavoritesPage(pageResponse, pageRequest)
	if pageResponse.Code != http.StatusOK {
		t.Fatalf("fixture favorites page status = %d", pageResponse.Code)
	}
	body := pageResponse.Body.String()
	if got := strings.Count(body, `class="thumb-static"`); got != len(entries) {
		t.Errorf("rendered thumbnail elements = %d, want %d", got, len(entries))
	}
	if got := strings.Count(body, `class="thumb-preview"`); got != len(entries)-missingPreviews {
		t.Errorf("rendered preview videos = %d, want %d", got, len(entries)-missingPreviews)
	}
	if got := strings.Count(body, "data-preview="); got != len(entries)-missingPreviews {
		t.Errorf("rendered preview activation targets = %d, want %d", got, len(entries)-missingPreviews)
	}
	if got := strings.Count(body, `class="favorites-preview-controls"`); got != len(entries)-missingPreviews {
		t.Errorf("rendered no-JavaScript preview controls = %d, want %d", got, len(entries)-missingPreviews)
	}
	if !strings.Contains(body, "/static/images/placeholder.svg") {
		t.Error("favorites page did not show the standard placeholder for the missing thumbnail")
	}

	noJSRequest := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	noJSRequest.Header.Set("User-Agent", "Lynx/2.9.0")
	noJSRequest.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
	noJSResponse := httptest.NewRecorder()
	h.FavoritesPage(noJSResponse, noJSRequest)
	noJSBody := noJSResponse.Body.String()
	if noJSResponse.Code != http.StatusOK || strings.Contains(noJSBody, "/static/js/components/video-previews.js") {
		t.Fatalf("no-JavaScript favorites page status=%d or loaded JavaScript", noJSResponse.Code)
	}
	if got := strings.Count(noJSBody, `class="thumb-static"`); got != len(entries) {
		t.Errorf("no-JavaScript thumbnail elements = %d, want %d", got, len(entries))
	}
	if got := strings.Count(noJSBody, "/proxy/videos?url="); got != len(entries)-missingPreviews {
		t.Errorf("no-JavaScript proxied preview sources = %d, want %d", got, len(entries)-missingPreviews)
	}
	if got := strings.Count(noJSBody, `class="favorites-preview-controls"`); got != len(entries)-missingPreviews {
		t.Errorf("no-JavaScript preview controls = %d, want %d", got, len(entries)-missingPreviews)
	}

	savedFavorites, err := h.listFavorites(owner.OwnerID)
	if err != nil {
		t.Fatal("list imported fixture favorites")
	}
	if len(savedFavorites) != len(entries) {
		t.Fatalf("saved favorite count = %d, want %d", len(savedFavorites), len(entries))
	}
	exportRequest := httptest.NewRequest(http.MethodGet, "/favorites/export", nil)
	exportRequest.Header.Set("Accept", "application/json")
	exportRequest.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
	exportResponse := httptest.NewRecorder()
	h.FavoritesExport(exportResponse, exportRequest)
	if exportResponse.Code != http.StatusOK || !strings.Contains(exportResponse.Header().Get("Content-Disposition"), "favorites.json") {
		t.Fatalf("fixture export status=%d disposition=%q", exportResponse.Code, exportResponse.Header().Get("Content-Disposition"))
	}
	var exportedEntries []importFavoriteEntry
	if err := json.Unmarshal(exportResponse.Body.Bytes(), &exportedEntries); err != nil {
		t.Fatalf("decode fixture export: %v", err)
	}
	if len(exportedEntries) != len(entries) {
		t.Fatalf("exported fixture entry count = %d, want %d", len(exportedEntries), len(entries))
	}
	savedByURL := make(map[string]Favorite, len(savedFavorites))
	for _, favorite := range savedFavorites {
		savedByURL[favorite.URL] = favorite
	}
	for _, entry := range entries {
		favorite, ok := savedByURL[entry.URL]
		wantThumbnail := entry.Thumbnail
		if entry.URL == reportedVideoURL {
			wantThumbnail = reportedVideoThumbnail
		}
		if !ok || favorite.Thumbnail != wantThumbnail || favorite.PreviewURL != entry.PreviewURL {
			t.Errorf("favorite media for %q was not preserved by import", entry.URL)
		}
	}
	if reportedMetadataFetches.Load() == 0 {
		t.Fatal("reported YouPorn metadata was not fetched to fill its missing thumbnail")
	}
	reportedVideo, ok := savedByURL[reportedVideoURL]
	if !ok || reportedVideo.Thumbnail == "" {
		t.Fatal("reported YouPorn favorite or its saved thumbnail is missing from the fixture")
	}
	if thumbnailURL := url.QueryEscape(reportedVideo.Thumbnail); !strings.Contains(body, thumbnailURL) {
		t.Error("favorites page did not render the reported YouPorn thumbnail through the proxy")
	}
	searchResults := make([]model.VideoResult, 0, len(savedFavorites))
	for _, entry := range savedFavorites {
		searchResults = append(searchResults, model.VideoResult{
			Title: entry.Title, URL: entry.URL, Thumbnail: entry.Thumbnail,
			PreviewURL: entry.PreviewURL, Source: entry.Source,
			Description: entry.Description,
		})
	}
	searchRequest := httptest.NewRequest(http.MethodGet, "/search?q=fixture", nil)
	searchRequest.Header.Set("Accept", "text/html")
	searchResponse := httptest.NewRecorder()
	searchState := searchPageRequest{query: "fixture", searchQuery: "fixture", page: 1}
	searchView := htmlSearchView{
		results: &model.SearchResponse{
			Data:       model.SearchData{Results: searchResults},
			Pagination: model.PaginationData{Total: len(searchResults)},
		},
		pageResults: searchResults, favoriteURLs: map[string]bool{},
		resultCountFormats: []string{},
	}
	h.renderResponse(searchResponse, searchRequest, "search", h.htmlSearchTemplateData(searchRequest, searchState, searchView))
	if searchResponse.Code != http.StatusOK {
		t.Fatalf("fixture search result page status = %d", searchResponse.Code)
	}
	searchBody := searchResponse.Body.String()
	if got := strings.Count(searchBody, `class="thumb-static"`); got < len(entries) {
		t.Errorf("search result thumbnail elements = %d, want at least %d", got, len(entries))
	}
	if got := strings.Count(searchBody, "data-preview="); got != len(entries)-missingPreviews {
		t.Errorf("search result preview activation targets = %d, want %d", got, len(entries)-missingPreviews)
	}
	if !strings.Contains(searchBody, "/static/images/placeholder.svg") {
		t.Error("search results did not show the standard placeholder for the missing thumbnail")
	}
	if thumbnailURL := url.QueryEscape(reportedVideo.Thumbnail); !strings.Contains(searchBody, thumbnailURL) {
		t.Error("search results did not render the reported YouPorn thumbnail through the proxy")
	}
}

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
	if err := schema.GetAppDatabase().Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO favorites (owner_id, visitor_id, url, title) VALUES (?, ?, ?, ?)`, owner.OwnerID, owner.OwnerID, "https://videos.example/watch/42", "Old title")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.favoriteMetadataFetcher = func(_ context.Context, raw string) (importFavoriteEntry, bool) {
		return importFavoriteEntry{
			URL: raw, Title: "Imported title", Description: "Imported description",
			Thumbnail: "https://cdn.youporn.com/thumb.jpg", PreviewURL: "https://cdn.youporn.com/preview.mp4", Source: "test-engine",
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
	var previewURL string
	if err := schema.GetAppDatabase().Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(ctx, `SELECT preview_url FROM favorites WHERE url = ?`, "https://videos.example/watch/42").Scan(&previewURL)
	}); err != nil {
		t.Fatal(err)
	}
	if previewURL != "https://cdn.youporn.com/preview.mp4" {
		t.Fatalf("saved favorite preview URL = %q", previewURL)
	}
}

func TestFavoritesJSONImportSkipsUnavailableAndFillsMissingMedia(t *testing.T) {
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
	owner, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	h.favoriteMetadataFetcher = func(_ context.Context, raw string) (importFavoriteEntry, bool) {
		return importFavoriteEntry{
			URL:        raw,
			Title:      "Fetched title",
			Thumbnail:  "https://cdn.youporn.com/thumb.jpg",
			PreviewURL: "https://cdn.youporn.com/preview.mp4",
		}, true
	}
	payload := `[{"url":"https://www.youporn.com/watch/1","title":"Available video","source":"youporn"},{"url":"https://www.youporn.com/watch/2","title":"Inactive Video | Youporn","source":"youporn"},{"url":"https://www.youporn.com/watch/3","title":"Another scene","description":"This video has been removed.","source":"youporn"}]`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/favorites/import", strings.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+owner.Token)
	response := httptest.NewRecorder()
	h.FavoritesImport(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("import status = %d, body = %s", response.Code, response.Body.String())
	}
	var result struct {
		Data struct {
			Imported int `json:"imported"`
			Skipped  int `json:"skipped"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Data.Imported != 1 || result.Data.Skipped != 2 {
		t.Fatalf("import result = %+v, want one imported and two skipped", result.Data)
	}
	var title, thumbnail, preview string
	if err := schema.GetAppDatabase().QueryRow(`SELECT title, thumbnail, preview_url FROM favorites WHERE owner_id = ?`, owner.OwnerID).Scan(&title, &thumbnail, &preview); err != nil {
		t.Fatal(err)
	}
	if title != "Available video" || thumbnail != "https://cdn.youporn.com/thumb.jpg" || preview != "https://cdn.youporn.com/preview.mp4" {
		t.Fatalf("saved favorite metadata = (%q, %q, %q)", title, thumbnail, preview)
	}
}

func TestFavoritesPageRefreshesStaleSavedMediaMetadata(t *testing.T) {
	setRealTemplatesFS(t)
	const favoriteCount = maxFavoriteImportURLs + 1
	lastURL := fmt.Sprintf("https://www.youporn.com/watch/%d", favoriteCount)
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("59", 32))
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
	if err := schema.GetAppDatabase().Write(context.Background(), func(tx *sql.Tx) error {
		for index := range favoriteCount {
			url := fmt.Sprintf("https://www.youporn.com/watch/%d", index+1)
			thumbnail := "https://cdn.youporn.com/expired.jpg"
			preview := "https://cdn.youporn.com/expired-preview.mp4"
			if index == 0 {
				thumbnail = ""
				preview = ""
			}
			if _, err := tx.Exec(`INSERT INTO favorites (owner_id, visitor_id, url, title, thumbnail, preview_url) VALUES (?, ?, ?, ?, ?, ?)`, owner.OwnerID, owner.OwnerID, url, "Saved video", thumbnail, preview); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int32
	var refreshBudget atomic.Int64
	h.favoriteMetadataFetcher = func(ctx context.Context, raw string) (importFavoriteEntry, bool) {
		fetched.Add(1)
		if deadline, ok := ctx.Deadline(); ok {
			refreshBudget.Store(time.Until(deadline).Milliseconds())
		}
		return importFavoriteEntry{URL: raw, Thumbnail: "https://cdn.youporn.com/thumb.jpg", PreviewURL: "https://cdn.youporn.com/preview.mp4"}, true
	}
	headRequest := httptest.NewRequest(http.MethodHead, "/favorites", nil)
	headRequest.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
	headResponse := httptest.NewRecorder()
	h.FavoritesPage(headResponse, headRequest)
	if got := fetched.Load(); got != 0 {
		t.Fatalf("HEAD metadata fetches = %d, want 0", got)
	}
	var thumbnail, preview string
	if err := schema.GetAppDatabase().QueryRow(`SELECT thumbnail, preview_url FROM favorites WHERE owner_id = ? AND url = ?`, owner.OwnerID, lastURL).Scan(&thumbnail, &preview); err != nil {
		t.Fatal(err)
	}
	if thumbnail != "https://cdn.youporn.com/expired.jpg" || preview != "https://cdn.youporn.com/expired-preview.mp4" {
		t.Fatalf("HEAD changed saved media metadata to (%q, %q)", thumbnail, preview)
	}

	request := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	request.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
	response := httptest.NewRecorder()
	h.FavoritesPage(response, request)
	if budget := refreshBudget.Load(); budget <= 0 || budget > favoritePageMediaRefreshTimeout.Milliseconds() {
		t.Errorf("favorite media refresh budget = %dms, want 1-%dms", budget, favoritePageMediaRefreshTimeout.Milliseconds())
	}
	if response.Code != http.StatusOK {
		t.Fatalf("favorites page status = %d, body = %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "https%3A%2F%2Fcdn.youporn.com%2Fthumb.jpg") || strings.Contains(response.Body.String(), "expired.jpg") {
		t.Fatal("favorites page did not render refreshed thumbnail metadata")
	}
	if !strings.Contains(response.Body.String(), "/proxy/thumbnails?url=https%3A%2F%2Fcdn.youporn.com%2Fthumb.jpg") ||
		!strings.Contains(response.Body.String(), `data-fallback="/static/images/placeholder.svg?v=`+version.AssetStamp()+`"`) ||
		!strings.Contains(response.Body.String(), "/proxy/videos?url=https%3A%2F%2Fcdn.youporn.com%2Fpreview.mp4") {
		t.Fatal("favorites cards must use proxied refreshed media and the standard thumbnail fallback")
	}
	if !strings.Contains(response.Body.String(), "/static/js/components/video-previews.js") {
		t.Fatal("favorites page did not load the video preview component")
	}
	if got := fetched.Load(); got != favoriteCount {
		t.Fatalf("metadata fetches = %d, want %d", got, favoriteCount)
	}
	if err := schema.GetAppDatabase().QueryRow(`SELECT thumbnail, preview_url FROM favorites WHERE owner_id = ? AND url = ?`, owner.OwnerID, lastURL).Scan(&thumbnail, &preview); err != nil {
		t.Fatal(err)
	}
	if thumbnail != "https://cdn.youporn.com/thumb.jpg" || preview != "https://cdn.youporn.com/preview.mp4" {
		t.Fatalf("saved media metadata = (%q, %q), want fetched thumbnail and preview", thumbnail, preview)
	}
}

func TestImportFavoriteURLsUsesBoundedParallelFetchesAndPreservesOrder(t *testing.T) {
	const urlCount = 32
	h := &SearchHandler{}
	var active atomic.Int32
	var maxActive atomic.Int32
	h.favoriteMetadataFetcher = func(_ context.Context, raw string) (importFavoriteEntry, bool) {
		current := active.Add(1)
		for previous := maxActive.Load(); current > previous; previous = maxActive.Load() {
			if maxActive.CompareAndSwap(previous, current) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		active.Add(-1)
		return importFavoriteEntry{URL: raw, Title: raw}, true
	}
	urls := make([]string, urlCount)
	for index := range urls {
		urls[index] = fmt.Sprintf("https://example.test/video/%d", index)
	}

	entries := h.importFavoriteURLs(context.Background(), urls)
	if len(entries) != urlCount {
		t.Fatalf("imported entries = %d, want %d", len(entries), urlCount)
	}
	if got := maxActive.Load(); got < 2 || got > maxFavoriteImportConcurrency {
		t.Fatalf("peak concurrent fetches = %d, want 2 through %d", got, maxFavoriteImportConcurrency)
	}
	for index, entry := range entries {
		if entry.URL != urls[index] {
			t.Fatalf("entry %d URL = %q, want %q", index, entry.URL, urls[index])
		}
	}
}

func TestFavoritesImportWebFormRedirectsAfterPastedURLs(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("58", 32))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	h.favoriteMetadataFetcher = func(_ context.Context, _ string) (importFavoriteEntry, bool) {
		return importFavoriteEntry{}, false
	}

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("urls", "https://unsupported.example/video"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/favorites/import", &body)
	request.Header.Set("Content-Type", form.FormDataContentType())
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
	response := httptest.NewRecorder()
	h.FavoritesImport(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/favorites" {
		t.Fatalf("pasted URL import: status=%d location=%q body=%s", response.Code, response.Header().Get("Location"), response.Body.String())
	}
}

func TestFavoritesImportNewOwnerUsesImportTokenDelivery(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("59", 32))
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	var deliveredToken string
	legacyDeliveryUsed := false
	h.SetOwnerTokenImportDelivery(func(w http.ResponseWriter, r *http.Request, token string) {
		deliveredToken = token
		http.Redirect(w, r, "/favorites", http.StatusSeeOther)
	})
	h.SetOwnerTokenDelivery(func(http.ResponseWriter, *http.Request, string) {
		legacyDeliveryUsed = true
	})
	request := httptest.NewRequest(http.MethodPost, "/favorites/import", strings.NewReader(`[{"url":"https://videos.example/watch/7","title":"Imported"}]`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	h.FavoritesImport(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/favorites" {
		t.Fatalf("new-owner import: status=%d location=%q body=%s", response.Code, response.Header().Get("Location"), response.Body.String())
	}
	if deliveredToken == "" || legacyDeliveryUsed {
		t.Fatalf("new-owner import token delivery: import=%t old=%t", deliveredToken != "", legacyDeliveryUsed)
	}
}

func TestFavoritesPageRevealsImportedPrimaryTokenOnlyWithViewContext(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("60", 32))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	setRealTemplatesFS(t)
	request := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
	request = request.WithContext(WithOwnerTokenReveal(request.Context(), OwnerTokenReveal{ID: "primary", Primary: true}))
	response := httptest.NewRecorder()
	h.FavoritesPage(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("reveal page: status=%d cache=%q", response.Code, response.Header().Get("Cache-Control"))
	}
	if !strings.Contains(response.Body.String(), owner.Token) || !strings.Contains(response.Body.String(), "data-copy-owner-token") {
		t.Fatal("one-use favorites page did not render the token and copy control")
	}
	request = httptest.NewRequest(http.MethodGet, "/favorites", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
	response = httptest.NewRecorder()
	h.FavoritesPage(response, request)
	if strings.Contains(response.Body.String(), owner.Token) {
		t.Fatal("ordinary favorites page exposed the owner token")
	}
}

func TestFavoritesPageLinksFollowOpenNewTabPreference(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("61", 32))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	if err := h.addFavorite(owner.OwnerID, "https://example.test/video", "Saved video", "", "", "", "example"); err != nil {
		t.Fatal(err)
	}
	setRealTemplatesFS(t)

	for _, test := range []struct {
		name       string
		userAgent  string
		preference string
		wantTarget bool
	}{
		{name: "same tab browser", userAgent: "Mozilla/5.0", preference: "0", wantTarget: false},
		{name: "new tab browser", userAgent: "Mozilla/5.0", preference: "1", wantTarget: true},
		{name: "same tab no-JS", userAgent: "Lynx/2.8.9rel.1", preference: "0", wantTarget: false},
		{name: "new tab no-JS", userAgent: "Lynx/2.8.9rel.1", preference: "1", wantTarget: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/favorites", nil)
			request.Header.Set("Accept", "text/html")
			request.Header.Set("User-Agent", test.userAgent)
			request.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: owner.Token})
			request.AddCookie(&http.Cookie{Name: openNewTabCookieName, Value: test.preference})
			response := httptest.NewRecorder()
			h.FavoritesPage(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("favorites page status = %d, body = %s", response.Code, response.Body.String())
			}
			link := `href="https://example.test/video"`
			if test.wantTarget {
				link += ` target="_blank"`
			} else {
				link += ` rel="noopener noreferrer nofollow"`
			}
			if !strings.Contains(response.Body.String(), link) {
				t.Fatalf("favorite link missing preference-specific attributes %q", link)
			}
		})
	}
}

func TestFavoritesImportEmptyPasteDoesNotCreateOwner(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	request := httptest.NewRequest(http.MethodPost, "/favorites/import", strings.NewReader(""))
	request.Header.Set("Content-Type", "text/plain")
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	h.FavoritesImport(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/favorites" {
		t.Fatalf("empty import: status=%d location=%q body=%s", response.Code, response.Header().Get("Location"), response.Body.String())
	}
	var owners int
	if err := schema.GetAppDatabase().Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM owners WHERE id <> 'system'`).Scan(&owners)
	}); err != nil {
		t.Fatal(err)
	}
	if owners != 0 {
		t.Fatalf("empty import created %d owners, want 0", owners)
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

func TestParseFavoriteImportURLsAcceptsValidUnknownSourceURL(t *testing.T) {
	urls, err := parseFavoriteImportURLs(strings.NewReader("https://vid3k.example/watch/1\r\n"))
	if err != nil {
		t.Fatalf("parseFavoriteImportURLs: %v", err)
	}
	if len(urls) != 1 || urls[0] != "https://vid3k.example/watch/1" {
		t.Fatalf("valid unknown-source URL was rejected: %#v", urls)
	}
}

func TestExtractFavoriteMetadataPrefersOpenGraph(t *testing.T) {
	body := []byte(`<html><head><title>Page title</title><meta property="og:title" content="Video title"><meta property="og:description" content="Video description"><meta property="og:image" content="/thumb.jpg"><meta property="og:video:secure_url" content="//cdn.youporn.com/preview.mp4"></head></html>`)
	title, description, thumbnail, preview := extractFavoriteMetadata(body)
	if title != "Video title" || description != "Video description" || thumbnail != "/thumb.jpg" || preview != "//cdn.youporn.com/preview.mp4" {
		t.Fatalf("metadata = %q, %q, %q, %q", title, description, thumbnail, preview)
	}
}

func TestNormalizeFavoriteMediaURLResolvesOnlyApprovedHTTPSHosts(t *testing.T) {
	if got := normalizeFavoriteMediaURL("//cdn.youporn.com/thumb.jpg", "https://www.youporn.com/watch/1"); got != "https://cdn.youporn.com/thumb.jpg" {
		t.Fatalf("resolved media URL = %q", got)
	}
	for _, raw := range []string{
		"http://cdn.youporn.com/thumb.jpg",
		"https://not-allowed.example/thumb.jpg",
		"https://127.0.0.1/thumb.jpg",
	} {
		if got := normalizeFavoriteMediaURL(raw, ""); got != "" {
			t.Errorf("unsafe media URL %q normalized to %q", raw, got)
		}
	}
}

func TestFavoritesExportRequiresOwnerToken(t *testing.T) {
	setRealTemplatesFS(t)
	request := httptest.NewRequest(http.MethodGet, "/favorites/export", nil)
	request.Header.Set("Accept", "text/html")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()

	newAPITestHandler().FavoritesExport(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}
	if contentType := response.Header().Get("Content-Type"); !strings.Contains(contentType, "text/html") {
		t.Fatalf("content type = %q, want themed HTML", contentType)
	}
	if !strings.Contains(response.Body.String(), `id="error-code"`) {
		t.Fatalf("response did not render the themed forbidden page: %s", response.Body.String())
	}
}

func TestFavoritesExportForbiddenJSONUsesCanonicalEnvelope(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/favorites/export", nil)
	request.Header.Set("Accept", "application/json")
	response := httptest.NewRecorder()

	(&SearchHandler{}).FavoritesExport(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusForbidden)
	}
	if contentType := response.Header().Get("Content-Type"); !strings.Contains(contentType, "application/json") {
		t.Fatalf("content type = %q, want JSON", contentType)
	}
	var body struct {
		OK      bool   `json:"ok"`
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode JSON error: %v", err)
	}
	if body.OK || body.Error != "FORBIDDEN" || body.Message == "" {
		t.Fatalf("error body = %+v, want canonical FORBIDDEN envelope", body)
	}
}
