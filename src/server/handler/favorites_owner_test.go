// SPDX-License-Identifier: MIT
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/go-chi/chi/v5"
)

func TestFavoritesIssueOwnerTokenAndScopeFavorites(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("cd", 32))
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	h.SetOwnerTokenDelivery(func(w http.ResponseWriter, r *http.Request, _ string) {
		http.Redirect(w, r, "/server/preferences/tokens#primary", http.StatusSeeOther)
	})

	form := url.Values{"url": {"https://example.test/video"}, "title": {"Saved video"}}
	request := httptest.NewRequest(http.MethodPost, "/favorites", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.FavoritesSave(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/server/preferences/tokens#primary" {
		t.Fatalf("favorite creation response = %d %q", response.Code, response.Header().Get("Location"))
	}
	var ownerCookie *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == apitoken.OwnerCookieName {
			ownerCookie = cookie
		}
	}
	if ownerCookie == nil || !ownerCookie.HttpOnly || !ownerCookie.Secure || ownerCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("favorite creation owner cookie = %#v", ownerCookie)
	}
	if _, err := manager.Authenticate(context.Background(), ownerCookie.Value); err != nil {
		t.Fatalf("issued cookie token is invalid: %v", err)
	}
	setRealTemplatesFS(t)
	preferencesPage := httptest.NewRequest(http.MethodGet, "/server/preferences", nil)
	preferencesPage.Header.Set("Accept", "text/html")
	preferencesPage.AddCookie(ownerCookie)
	preferencesResponse := httptest.NewRecorder()
	h.PreferencesPage(preferencesResponse, preferencesPage)
	preferencesHTML := preferencesResponse.Body.String()
	if preferencesResponse.Code != http.StatusOK {
		t.Fatalf("preferences page status = %d: %s", preferencesResponse.Code, preferencesHTML)
	}
	if !strings.Contains(preferencesHTML, `href="/server/preferences/tokens"`) || strings.Contains(preferencesHTML, ownerCookie.Value[:12]) || strings.Contains(preferencesHTML, `action="/server/preferences/token/reveal"`) {
		t.Fatalf("preferences page should link to separate token management without exposing tokens: %s", preferencesHTML)
	}

	list := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	list.Header.Set("Accept", "application/json")
	list.AddCookie(ownerCookie)
	listed := httptest.NewRecorder()
	h.FavoritesPage(listed, list)
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), "Saved video") {
		t.Fatalf("owner favorite list = %d %q", listed.Code, listed.Body.String())
	}
	setRealTemplatesFS(t)
	webList := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	webList.Header.Set("Accept", "text/html")
	webList.AddCookie(ownerCookie)
	webListed := httptest.NewRecorder()
	h.FavoritesPage(webListed, webList)
	if webListed.Code != http.StatusOK || !strings.Contains(webListed.Body.String(), "Saved video") {
		t.Fatalf("server-rendered owner favorite list = %d %q", webListed.Code, webListed.Body.String())
	}

	other := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	other.Header.Set("Accept", "application/json")
	private := httptest.NewRecorder()
	h.FavoritesPage(private, other)
	if private.Code != http.StatusOK || strings.Contains(private.Body.String(), "Saved video") {
		t.Fatalf("unowned favorite list = %d %q", private.Code, private.Body.String())
	}
	operator := httptest.NewRequest(http.MethodGet, "/api/v1/favorites", nil)
	operator.Header.Set("Authorization", "Bearer "+h.appConfig.Server.Token)
	global := httptest.NewRecorder()
	h.FavoritesAPIList(global, operator)
	if global.Code != http.StatusOK || !strings.Contains(global.Body.String(), "Saved video") {
		t.Fatalf("operator favorite list = %d %q", global.Code, global.Body.String())
	}
}

func TestFavoritesSaveRejectsUnavailableVideoBeforeCreatingOwner(t *testing.T) {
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
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	var ownersBefore int
	if err := schema.GetAppDatabase().QueryRow(`SELECT COUNT(*) FROM owners`).Scan(&ownersBefore); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"url": {"https://example.test/video"}, "title": {"Video Disabled - Example"}}
	request := httptest.NewRequest(http.MethodPost, "/favorites", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.FavoritesSave(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unavailable video save status = %d, body = %s", response.Code, response.Body.String())
	}
	var owners, favorites int
	if err := schema.GetAppDatabase().QueryRow(`SELECT COUNT(*) FROM owners`).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if err := schema.GetAppDatabase().QueryRow(`SELECT COUNT(*) FROM favorites`).Scan(&favorites); err != nil {
		t.Fatal(err)
	}
	if owners != ownersBefore || favorites != 0 {
		t.Fatalf("unavailable video changed owners from %d to %d and favorites to %d", ownersBefore, owners, favorites)
	}
}

func TestListFavoritesOmitsUnavailableSavedVideos(t *testing.T) {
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
	owner, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, favorite := range []struct {
		url         string
		title       string
		description string
	}{
		{url: "https://example.test/valid", title: "Available video"},
		{url: "https://example.test/disabled", title: "Video Disabled - Example"},
		{url: "https://example.test/removed", title: "Another scene", description: "This video has been removed."},
	} {
		if _, err := schema.GetAppDatabase().Exec(`INSERT INTO favorites (owner_id, visitor_id, url, title, description) VALUES (?, ?, ?, ?, ?)`, owner.OwnerID, owner.OwnerID, favorite.url, favorite.title, favorite.description); err != nil {
			t.Fatal(err)
		}
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	favorites, err := h.listFavorites(owner.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	if len(favorites) != 1 || favorites[0].Title != "Available video" {
		t.Fatalf("favorites after invalid rows were pruned = %+v", favorites)
	}
}

func TestReadScopedLinkedTokenCannotWriteFavorites(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("ef", 32))
	if err != nil {
		t.Fatal(err)
	}
	primaryToken, err := manager.IssuePrimary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	primary, err := manager.Authenticate(context.Background(), primaryToken.Token)
	if err != nil {
		t.Fatal(err)
	}
	linked, err := manager.CreateLinkedWithScope(context.Background(), primary, "read-only", "read", nil, 25)
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/favorites", strings.NewReader(`{"url":"https://example.test/video","title":"Saved video"}`))
	request.Header.Set("Authorization", "Bearer "+linked.Token)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	h.FavoritesAPIAdd(response, request)
	if response.Code != http.StatusForbidden || response.Header().Get("WWW-Authenticate") != `Bearer error="insufficient_scope"` {
		t.Fatalf("read-scoped mutation response = %d %q", response.Code, response.Body.String())
	}
}

func TestFavoritesWebCreateSetsOwnerCookieForServerRenderedReads(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("12", 32))
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)
	form := url.Values{"url": {"https://example.test/web-video"}, "title": {"Browser favorite"}}
	request := httptest.NewRequest(http.MethodPost, "/favorites", strings.NewReader(form.Encode()))
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.FavoritesSave(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("browser favorite create = %d %q", response.Code, response.Body.String())
	}
	var ownerCookie *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == apitoken.OwnerCookieName {
			ownerCookie = cookie
		}
	}
	if ownerCookie == nil || !ownerCookie.HttpOnly || !ownerCookie.Secure || ownerCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("browser create owner cookie = %#v", ownerCookie)
	}
	list := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	list.Header.Set("Accept", "text/html")
	list.AddCookie(ownerCookie)
	setRealTemplatesFS(t)
	listed := httptest.NewRecorder()
	h.FavoritesPage(listed, list)
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), "Browser favorite") {
		t.Fatalf("server-rendered favorites after browser create = %d %q", listed.Code, listed.Body.String())
	}
}

func TestFavoritesAPIUsesBearerOnlyAndCreatesOwnerToken(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	h := newAPITestHandler()
	h.SetDatabase(schema.GetAppDatabase())
	h.SetOwnerTokenManager(manager)

	add := httptest.NewRequest(http.MethodPost, "/api/v1/favorites", strings.NewReader(`{"url":"https://example.test/video","title":"Saved video"}`))
	add.Header.Set("Content-Type", "application/json")
	added := httptest.NewRecorder()
	h.FavoritesAPIAdd(added, add)
	if added.Code != http.StatusCreated {
		t.Fatalf("anonymous API add = %d %q", added.Code, added.Body.String())
	}
	if len(added.Result().Cookies()) != 0 {
		t.Fatalf("API add set ambient cookies: %#v", added.Result().Cookies())
	}
	var envelope struct {
		Data struct {
			OwnerToken string `json:"owner_token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(added.Body.Bytes(), &envelope); err != nil || envelope.Data.OwnerToken == "" {
		t.Fatalf("anonymous API add omitted owner token: %v, %s", err, added.Body.String())
	}

	list := httptest.NewRequest(http.MethodGet, "/api/v1/favorites", nil)
	list.Header.Set("Sec-Fetch-Site", "same-origin")
	list.AddCookie(&http.Cookie{Name: apitoken.OwnerCookieName, Value: envelope.Data.OwnerToken})
	listed := httptest.NewRecorder()
	h.FavoritesAPIList(listed, list)
	if listed.Code != http.StatusUnauthorized {
		t.Fatalf("cookie-only API list = %d %q, want 401", listed.Code, listed.Body.String())
	}

	list = httptest.NewRequest(http.MethodGet, "/api/v1/favorites", nil)
	list.Header.Set("Authorization", "Bearer "+envelope.Data.OwnerToken)
	listed = httptest.NewRecorder()
	h.FavoritesAPIList(listed, list)
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), "Saved video") {
		t.Fatalf("Bearer API list = %d %q", listed.Code, listed.Body.String())
	}
}

func TestFavoritesAPIRemoveAndClear(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager, err := apitoken.NewManager(schema.GetAppDatabase(), strings.Repeat("34", 32))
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

	add := func(url, title string) int64 {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/favorites", strings.NewReader(fmt.Sprintf(`{"url":%q,"title":%q}`, url, title)))
		request.Header.Set("Authorization", "Bearer "+owner.Token)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		h.FavoritesAPIAdd(response, request)
		if response.Code != http.StatusCreated {
			t.Fatalf("add favorite %q: status = %d, body = %s", title, response.Code, response.Body.String())
		}
		var result struct {
			Data struct {
				Favorite Favorite `json:"favorite"`
			} `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode added favorite: %v", err)
		}
		return result.Data.Favorite.ID
	}

	firstID := add("https://example.test/first", "First favorite")
	add("https://example.test/second", "Second favorite")
	router := chi.NewRouter()
	router.Delete("/api/v1/favorites/{id}", h.FavoritesAPIRemove)
	router.Delete("/api/v1/favorites", h.FavoritesAPIClear)
	remove := httptest.NewRequest(http.MethodDelete, "/api/v1/favorites/"+fmt.Sprint(firstID), nil)
	remove.Header.Set("Authorization", "Bearer "+owner.Token)
	removed := httptest.NewRecorder()
	router.ServeHTTP(removed, remove)
	if removed.Code != http.StatusOK {
		t.Fatalf("remove favorite: status = %d, body = %s", removed.Code, removed.Body.String())
	}

	list := httptest.NewRequest(http.MethodGet, "/api/v1/favorites", nil)
	list.Header.Set("Authorization", "Bearer "+owner.Token)
	listed := httptest.NewRecorder()
	h.FavoritesAPIList(listed, list)
	if listed.Code != http.StatusOK || strings.Contains(listed.Body.String(), "First favorite") || !strings.Contains(listed.Body.String(), "Second favorite") {
		t.Fatalf("favorites after remove: status = %d, body = %s", listed.Code, listed.Body.String())
	}

	clear := httptest.NewRequest(http.MethodDelete, "/api/v1/favorites", nil)
	clear.Header.Set("Authorization", "Bearer "+owner.Token)
	cleared := httptest.NewRecorder()
	router.ServeHTTP(cleared, clear)
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear favorites: status = %d, body = %s", cleared.Code, cleared.Body.String())
	}
	listed = httptest.NewRecorder()
	h.FavoritesAPIList(listed, list)
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), `"favorites": []`) {
		t.Fatalf("favorites after clear: status = %d, body = %s", listed.Code, listed.Body.String())
	}
}
