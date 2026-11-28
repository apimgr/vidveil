// SPDX-License-Identifier: MIT
package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/database"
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

	form := url.Values{"url": {"https://example.test/video"}, "title": {"Saved video"}}
	request := httptest.NewRequest(http.MethodPost, "/favorites", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	h.FavoritesSave(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Save your owner token") {
		t.Fatalf("favorite creation response = %d %q", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `data-owner-token-value`) || !strings.Contains(response.Body.String(), `data-copy-owner-token`) || !strings.Contains(response.Body.String(), `/static/js/app.js`) {
		t.Fatalf("favorite creation page omitted the token copy control or its enhancement: %s", response.Body.String())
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

func TestSameOriginFavoritesAPIUsesOwnerCookie(t *testing.T) {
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
	add.Header.Set("Sec-Fetch-Site", "same-origin")
	add.Header.Set("Content-Type", "application/json")
	added := httptest.NewRecorder()
	h.FavoritesAPIAdd(added, add)
	if added.Code != http.StatusOK {
		t.Fatalf("same-origin add = %d %q", added.Code, added.Body.String())
	}
	var ownerCookie *http.Cookie
	for _, cookie := range added.Result().Cookies() {
		if cookie.Name == apitoken.OwnerCookieName {
			ownerCookie = cookie
		}
	}
	if ownerCookie == nil {
		t.Fatal("same-origin add did not set the server-readable owner cookie")
	}

	list := httptest.NewRequest(http.MethodGet, "/api/v1/favorites", nil)
	list.Header.Set("Sec-Fetch-Site", "same-origin")
	list.AddCookie(ownerCookie)
	listed := httptest.NewRecorder()
	h.FavoritesAPIList(listed, list)
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), "Saved video") {
		t.Fatalf("same-origin list = %d %q", listed.Code, listed.Body.String())
	}

	page := httptest.NewRequest(http.MethodGet, "/favorites", nil)
	page.Header.Set("Accept", "application/json")
	page.AddCookie(ownerCookie)
	pageResult := httptest.NewRecorder()
	h.FavoritesPage(pageResult, page)
	if pageResult.Code != http.StatusOK || !strings.Contains(pageResult.Body.String(), "Saved video") {
		t.Fatalf("server-rendered owner list = %d %q", pageResult.Code, pageResult.Body.String())
	}
}
