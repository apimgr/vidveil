// SPDX-License-Identifier: MIT
// AI.md PART 16: Favorites — server-side storage. Progressive enhancement per
// AI.md PART 16 ("If it works without JavaScript, ship it. Add JavaScript
// only to enhance") and PART 32's cookie-vs-localStorage split (cookies are
// server-read/authoritative — "anything the server reads to render pages";
// localStorage is JS-only, "never load-bearing"). The owner-token cookie
// carries the owner credential; the favorite rows themselves live in
// server.db, read and written by the server on every request, so the whole
// feature (view/add/remove/clear/export/import) works with JavaScript
// disabled. JS is layered on top only for instant feedback, no reload.
package handler

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/server/model"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	svcmetrics "github.com/apimgr/vidveil/src/server/service/metric"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	"github.com/go-chi/chi/v5"
)

// Favorite is one server-stored favorite row.
type Favorite struct {
	ID          int64     `json:"id"`
	URL         string    `json:"url"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Thumbnail   string    `json:"thumbnail,omitempty"`
	PreviewURL  string    `json:"preview_url,omitempty"`
	Source      string    `json:"source,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

const favoritePageMediaRefreshTimeout = 4 * time.Second

// ownerID resolves the owner for a bearer token or owner cookie and issues
// a primary token when the caller first creates a resource.
func (h *SearchHandler) ownerID(w http.ResponseWriter, r *http.Request, create bool, apiOnly bool) (string, string) {
	if h.tokenManager == nil {
		log.Printf("owner token manager is unavailable while resolving favorite ownership")
		return "", ""
	}
	if httputil.IsHeadRequest(r) {
		return h.ownerIDForHeadRequest(r, create, apiOnly)
	}
	if ownerID, token, handled := h.ownerIDFromBearer(w, r, create, apiOnly); handled {
		return ownerID, token
	}
	if apiOnly {
		if create {
			return h.issuePrimaryOwner(w, r, true)
		}
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		return "", ""
	}
	return h.ownerIDFromBrowser(w, r, create)
}

func (h *SearchHandler) ownerIDForHeadRequest(r *http.Request, create, apiOnly bool) (string, string) {
	if create {
		return "", ""
	}
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		raw := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		if h.isOperatorToken(raw) {
			svcmetrics.RecordAuthAttempt(r, "operator_token", "success")
			return "*", ""
		}
		principal, err := h.tokenManager.ValidateReadOnly(r.Context(), raw)
		if err == nil {
			svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
			return principal.OwnerID, ""
		}
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		return "", ""
	}
	if apiOnly {
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		return "", ""
	}
	if cookie, err := r.Cookie(apitoken.OwnerCookieName); err == nil && cookie.Value != "" {
		principal, authErr := h.tokenManager.ValidateReadOnly(r.Context(), cookie.Value)
		if authErr == nil && principal.Kind == "primary" {
			svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
			return principal.OwnerID, ""
		}
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
	}
	return "", ""
}

func (h *SearchHandler) ownerIDFromBearer(w http.ResponseWriter, r *http.Request, create, apiOnly bool) (string, string, bool) {
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		raw := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		if h.isOperatorToken(raw) {
			svcmetrics.RecordAuthAttempt(r, "operator_token", "success")
			if create {
				ownerID, token := h.issuePrimaryOwner(w, r, apiOnly)
				return ownerID, token, true
			}
			return "*", "", true
		}
		principal, err := h.tokenManager.Authenticate(r.Context(), raw)
		if err == nil {
			svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
			return principal.OwnerID, "", true
		}
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		return "", "", true
	}
	return "", "", false
}

func (h *SearchHandler) ownerIDFromBrowser(w http.ResponseWriter, r *http.Request, create bool) (string, string) {
	if c, err := r.Cookie(apitoken.OwnerCookieName); err == nil && c.Value != "" {
		principal, authErr := h.tokenManager.Authenticate(r.Context(), c.Value)
		if authErr == nil && principal.Kind == "primary" {
			svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
			h.setOwnerCookie(w, r, c.Value)
			return principal.OwnerID, ""
		}
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		http.SetCookie(w, &http.Cookie{Name: apitoken.OwnerCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: !urlvar.IsI2PRequest(r), SameSite: http.SameSiteStrictMode})
	}
	legacy, _ := r.Cookie("visitor_id")
	if !create && legacy == nil {
		return "", ""
	}
	ownerID, raw := h.issuePrimaryOwner(w, r, false)
	if ownerID == "" {
		return "", ""
	}
	if legacy != nil && legacy.Value != "" && h.store != nil {
		_ = h.store.Write(r.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(r.Context(), `UPDATE favorites SET owner_id = ? WHERE visitor_id = ? AND owner_id LIKE 'legacy-favorite-%'`, ownerID, legacy.Value)
			return err
		})
		http.SetCookie(w, &http.Cookie{Name: "visitor_id", Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: !urlvar.IsI2PRequest(r), SameSite: http.SameSiteStrictMode})
	}
	return ownerID, raw
}

// apiOwnerID keeps API ownership strictly Bearer-based. Web forms use the
// owner cookie through the frontend routes, never through /api/**.
func (h *SearchHandler) apiOwnerID(w http.ResponseWriter, r *http.Request, create bool) (string, string) {
	return h.ownerID(w, r, create, true)
}

func (h *SearchHandler) ownerWriteScopeAllowed(w http.ResponseWriter, r *http.Request) bool {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(header, "Bearer ") || h.tokenManager == nil {
		return true
	}
	raw := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if h.isOperatorToken(raw) {
		return true
	}
	principal, err := h.tokenManager.Authenticate(r.Context(), raw)
	if err != nil || principal.Scope != "read" {
		return true
	}
	svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
	SetBearerChallenge(w, "insufficient_scope")
	h.sendNegotiatedLocalizedError(w, r, "FORBIDDEN", "error.forbidden")
	return false
}

func (h *SearchHandler) isOperatorToken(raw string) bool {
	if h.appConfig == nil || h.appConfig.Server.Token == "" || raw == "" {
		return false
	}
	want := sha256.Sum256([]byte(h.appConfig.Server.Token))
	got := sha256.Sum256([]byte(raw))
	return subtle.ConstantTimeCompare(want[:], got[:]) == 1
}

func ownerIdentityFailureCode(r *http.Request) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Authorization"))), "bearer ") {
		return "UNAUTHORIZED"
	}
	return "SERVER_ERROR"
}

func sendFavoriteBearerFailure(w http.ResponseWriter, r *http.Request) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(header), "bearer ") && strings.TrimSpace(header[len("Bearer "):]) != "" {
		SetBearerChallenge(w, "invalid_token")
	} else {
		SetBearerChallenge(w, "")
	}
	SendLocalizedError(w, r, "UNAUTHORIZED", "error.unauthorized")
}

func (h *SearchHandler) issuePrimaryOwner(w http.ResponseWriter, r *http.Request, apiOnly bool) (string, string) {
	issued, err := h.tokenManager.IssuePrimary(r.Context())
	if err != nil {
		log.Printf("owner token issuance failed: %v", err)
		return "", ""
	}
	if h.ownerAudit != nil {
		h.ownerAudit.Audit("token.created", issued.OwnerID, "owner", urlvar.ClientLogLabel(r), "success", map[string]interface{}{"owner_id": issued.OwnerID, "token_prefix": issued.Prefix})
	}
	if !apiOnly {
		h.setOwnerCookie(w, r, issued.Token)
	}
	return issued.OwnerID, issued.Token
}

func (h *SearchHandler) setOwnerCookie(w http.ResponseWriter, r *http.Request, token string) {
	maxAge := apitoken.CookieMaxAge(h.appConfig.Server.Tokens.CookieMaxAge)
	http.SetCookie(w, &http.Cookie{Name: apitoken.OwnerCookieName, Value: token, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: !urlvar.IsI2PRequest(r), SameSite: http.SameSiteStrictMode})
}

// listFavorites reads all favorites for a visitor, newest first.
func (h *SearchHandler) listFavorites(ownerID string) ([]Favorite, error) {
	if h.store == nil || ownerID == "" {
		return nil, sql.ErrConnDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := `SELECT id, url, title, description, thumbnail, preview_url, source, created_at FROM favorites WHERE owner_id = ? ORDER BY created_at DESC`
	args := []any{ownerID}
	if ownerID == "*" {
		query = `SELECT id, url, title, description, thumbnail, preview_url, source, created_at FROM favorites ORDER BY created_at DESC`
		args = nil
	}
	var out []Favorite
	err := h.store.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		rows, err := db.QueryContext(readCtx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var f Favorite
			var description, thumb, preview, source sql.NullString
			if err := rows.Scan(&f.ID, &f.URL, &f.Title, &description, &thumb, &preview, &source, &f.CreatedAt); err != nil {
				return err
			}
			f.Description = description.String
			if !model.IsValidVideoMetadata(f.Title, f.Description) {
				continue
			}
			f.Thumbnail = thumb.String
			f.PreviewURL = preview.String
			f.Source = source.String
			out = append(out, f)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (h *SearchHandler) refreshFavoriteMedia(ctx context.Context, ownerID string, favorites []Favorite) []Favorite {
	if h.store == nil || ownerID == "" || ownerID == "*" || len(favorites) == 0 {
		return favorites
	}
	entries := make([]importFavoriteEntry, 0, len(favorites))
	indices := make([]int, 0, len(favorites))
	for index, favorite := range favorites {
		entries = append(entries, importFavoriteEntry{
			URL: favorite.URL, Title: favorite.Title, Description: favorite.Description,
			Thumbnail: favorite.Thumbnail, PreviewURL: favorite.PreviewURL, Source: favorite.Source,
		})
		indices = append(indices, index)
	}
	if len(entries) == 0 {
		return favorites
	}
	metadataByURL := make(map[string]importFavoriteEntry, len(entries))
	for _, entry := range h.enrichFavoriteMedia(ctx, entries, true) {
		metadataByURL[entry.URL] = entry
	}
	updates := make(map[int]importFavoriteEntry, len(indices))
	for position, favoriteIndex := range indices {
		if metadata, ok := metadataByURL[favorites[favoriteIndex].URL]; ok &&
			(metadata.Thumbnail != favorites[favoriteIndex].Thumbnail || metadata.PreviewURL != favorites[favoriteIndex].PreviewURL) {
			updates[position] = metadata
		}
	}
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := h.store.Write(writeCtx, func(tx *sql.Tx) error {
		for position, entry := range updates {
			favoriteIndex := indices[position]
			if _, err := tx.ExecContext(writeCtx, `UPDATE favorites SET thumbnail = COALESCE(NULLIF(?, ''), thumbnail), preview_url = COALESCE(NULLIF(?, ''), preview_url) WHERE id = ? AND owner_id = ?`, entry.Thumbnail, entry.PreviewURL, favorites[favoriteIndex].ID, ownerID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return favorites
	}
	for position, entry := range updates {
		favoriteIndex := indices[position]
		favorites[favoriteIndex].Thumbnail = entry.Thumbnail
		favorites[favoriteIndex].PreviewURL = entry.PreviewURL
	}
	return favorites
}

// addFavorite inserts a favorite for an owner. Duplicate url (per the
// UNIQUE(visitor_id, url) compatibility constraint) is treated as success — favoriting an
// already-favorited video is idempotent, not an error.
func (h *SearchHandler) addFavorite(ownerID, url, title, description, thumbnail, previewURL, source string) error {
	if h.store == nil || ownerID == "" {
		return sql.ErrConnDone
	}
	if url == "" || title == "" {
		return sql.ErrNoRows
	}
	if !model.IsValidVideoMetadata(title, description) {
		return sql.ErrNoRows
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	return h.store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO favorites (owner_id, visitor_id, url, title, description, thumbnail, preview_url, source) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(visitor_id, url) DO UPDATE SET description = COALESCE(NULLIF(favorites.description, ''), NULLIF(excluded.description, '')), thumbnail = COALESCE(NULLIF(favorites.thumbnail, ''), NULLIF(excluded.thumbnail, '')), preview_url = COALESCE(NULLIF(favorites.preview_url, ''), NULLIF(excluded.preview_url, ''))`, ownerID, ownerID, url, title, description, thumbnail, previewURL, source)
		return err
	})
}

// removeFavorite deletes one favorite by id, scoped to its owner.
func (h *SearchHandler) removeFavorite(ownerID string, id int64) error {
	if h.store == nil || ownerID == "" {
		return sql.ErrConnDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := `DELETE FROM favorites WHERE id = ? AND owner_id = ?`
	args := []any{id, ownerID}
	if ownerID == "*" {
		query = `DELETE FROM favorites WHERE id = ?`
		args = []any{id}
	}
	return h.store.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err })
}

// removeFavoriteByURL deletes one favorite by URL, scoped to the visitor —
// used by the no-JS favorite-toggle form on the search results page, which
// only knows the video URL, not the row id.
func (h *SearchHandler) removeFavoriteByURL(ownerID, url string) error {
	if h.store == nil || ownerID == "" {
		return sql.ErrConnDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := `DELETE FROM favorites WHERE url = ? AND owner_id = ?`
	args := []any{url, ownerID}
	if ownerID == "*" {
		query = `DELETE FROM favorites WHERE url = ?`
		args = []any{url}
	}
	return h.store.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err })
}

// clearFavorites deletes every favorite belonging to an owner.
func (h *SearchHandler) clearFavorites(ownerID string) error {
	if h.store == nil || ownerID == "" {
		return sql.ErrConnDone
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	query := `DELETE FROM favorites WHERE owner_id = ?`
	args := []any{ownerID}
	if ownerID == "*" {
		query = `DELETE FROM favorites`
		args = nil
	}
	return h.store.Write(ctx, func(tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err })
}

// FavoritesPage handles GET /favorites — the no-JS-first favorites list.
// Server queries and renders the actual data (AI.md PART 16: "the server
// does the work, the client displays the result"); JavaScript adds preview
// playback to the server-rendered cards.
func (h *SearchHandler) FavoritesPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	ownerID, _ := h.ownerID(w, r, false, false)
	favs, err := h.listFavorites(ownerID)
	if err != nil {
		favs = nil
	}

	switch detectResponseFormat(r) {
	case "application/json":
		SendOK(w, map[string]interface{}{"favorites": favs})

	default:
		componentScripts := []string(nil)
		if len(favs) > 0 {
			componentScripts = []string{"video-previews"}
		}
		if !httputil.IsHeadRequest(r) {
			refreshCtx, cancelRefresh := context.WithTimeout(r.Context(), favoritePageMediaRefreshTimeout)
			favs = h.refreshFavoriteMedia(refreshCtx, ownerID, favs)
			cancelRefresh()
		}
		tokenReveal := ""
		if reveal, ok := OwnerTokenRevealFromContext(r.Context()); ok && reveal.Primary && ownerID != "" {
			if cookie, err := r.Cookie(apitoken.OwnerCookieName); err == nil {
				tokenReveal = cookie.Value
			}
		}
		h.renderResponse(w, r, "favorites", map[string]interface{}{
			"JavaScriptComponents": componentScripts,
			"Title":                "Favorites - " + h.appConfig.Server.Branding.Title,
			"Theme":                h.getRequestTheme(r),
			"ActiveNav":            "favorites",
			"Favorites":            favs,
			"HasOwner":             ownerID != "",
			"OpenNewTab":           h.getRequestOpenNewTab(r),
			"AutoplayPreview":      preferenceCookieValue(r, "vidveil_pref_autoplay_preview", "1") == "1",
			"PreviewDelay":         preferenceCookieValue(r, "vidveil_pref_preview_delay", "0"),
			"TokenReveal":          tokenReveal,
			"BuildDateTime":        BuildDateTime(),
		})
	}
}

// FavoritesImportPage renders the no-JS import form without creating an owner.
func (h *SearchHandler) FavoritesImportPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	h.renderResponse(w, r, "favorites-import", map[string]interface{}{
		"Title":     "Import favorites - " + h.appConfig.Server.Branding.Title,
		"Theme":     h.getRequestTheme(r),
		"ActiveNav": "favorites",
	})
}

// FavoritesSave handles POST /favorites — the single no-JS mutation endpoint
// for add/remove/clear, dispatched via the `_method` hidden field per
// frontend-rules.md ("HTML forms with `_method` hidden field for
// PUT/PATCH/DELETE"). No `_method` field means "add". Always redirects back
// to /favorites (POST-redirect-GET) so no-JS clients get a fresh server
// render, and returns JSON for JS/API callers.
func (h *SearchHandler) FavoritesSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Redirect(w, r, "/favorites", http.StatusFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		if IsRequestBodyTooLarge(err) {
			h.RequestBodyTooLarge(w, r)
		} else {
			SendLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
		}
		return
	}
	if !h.ownerWriteScopeAllowed(w, r) {
		return
	}
	if !h.validFavoriteSaveMetadata(w, r) {
		return
	}
	ownerID, newToken := h.ownerID(w, r, httputil.FormTextValue(r, "_method") != "DELETE", false)
	if ownerID == "" {
		h.sendNegotiatedLocalizedError(w, r, ownerIdentityFailureCode(r), "error.generic")
		return
	}
	opErr := h.applyFavoriteSave(ownerID, r)
	h.respondFavoriteSave(w, r, newToken, opErr)
}

func (h *SearchHandler) validFavoriteSaveMetadata(w http.ResponseWriter, r *http.Request) bool {
	if httputil.FormTextValue(r, "_method") != "DELETE" && !model.IsValidVideoMetadata(httputil.FormTextValue(r, "title"), httputil.FormTextValue(r, "description")) {
		h.sendNegotiatedLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return false
	}
	return true
}

func (h *SearchHandler) applyFavoriteSave(ownerID string, r *http.Request) error {
	switch httputil.FormTextValue(r, "_method") {
	case "DELETE":
		if idStr := httputil.FormTextValue(r, "id"); idStr != "" {
			id, err := strconv.ParseInt(idStr, 10, 64)
			if err != nil {
				return nil
			}
			return h.removeFavorite(ownerID, id)
		} else if url := httputil.FormTextValue(r, "url"); url != "" {
			return h.removeFavoriteByURL(ownerID, url)
		}
		return h.clearFavorites(ownerID)
	}
	return h.addFavorite(ownerID, httputil.FormTextValue(r, "url"), httputil.FormTextValue(r, "title"), httputil.FormTextValue(r, "description"), normalizeFavoriteMediaURL(httputil.FormTextValue(r, "thumbnail"), ""), normalizeFavoriteMediaURL(httputil.FormTextValue(r, "preview_url"), ""), httputil.FormTextValue(r, "source"))
}

func (h *SearchHandler) respondFavoriteSave(w http.ResponseWriter, r *http.Request, newToken string, opErr error) {
	if detectResponseFormat(r) == "application/json" || isOurCliClient(r) {
		if opErr != nil {
			if sendDatabaseWriteError(w, r, opErr) {
				return
			}
			SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
			return
		}
		result := map[string]interface{}{"message": "ok"}
		if newToken != "" {
			result["owner_token"] = newToken
		}
		SendOK(w, result)
		return
	}
	if opErr != nil {
		if sendDatabaseWriteError(w, r, opErr) {
			return
		}
		h.sendNegotiatedLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	if newToken != "" {
		if h.ownerTokenDelivery != nil {
			h.ownerTokenDelivery(w, r, newToken)
			return
		}
		http.Redirect(w, r, "/server/preferences/tokens#primary", http.StatusSeeOther)
		return
	}

	// The favorite-toggle form on the search results page (and any other
	// non-/favorites page) submits a same-origin relative "redirect" field so
	// the visitor lands back where they were, not on /favorites. Only a
	// same-origin relative path is ever honored (open-redirect guard);
	// safeLocalRedirect also rejects protocol-relative "//host" and "/\host".
	redirectTo := "/favorites"
	if rt := safeLocalRedirect(httputil.FormTextValue(r, "redirect")); rt != "/" {
		redirectTo = rt
	}
	http.Redirect(w, r, redirectTo, http.StatusFound)
}

// FavoritesExport handles GET /favorites/export — downloads the visitor's
// favorites as a JSON file, matching the shape FavoritesImport accepts.
func (h *SearchHandler) FavoritesExport(w http.ResponseWriter, r *http.Request) {
	ownerID, _ := h.ownerID(w, r, false, false)
	if ownerID == "" {
		h.sendNegotiatedLocalizedError(w, r, "FORBIDDEN", "error.forbidden")
		return
	}
	favs, err := h.listFavorites(ownerID)
	if err != nil {
		h.sendNegotiatedLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="favorites.json"`)
	WriteJSON(w, http.StatusOK, favs)
}

// importFavoriteEntry is the shape accepted by FavoritesImport, matching
// FavoritesExport's output and Favorite's JSON tags.
type importFavoriteEntry struct {
	URL         string `json:"url"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Thumbnail   string `json:"thumbnail"`
	PreviewURL  string `json:"preview_url,omitempty"`
	Source      string `json:"source"`
}

// FavoritesImport handles POST /favorites/import — restores favorites from a
// previously exported JSON file (multipart form field "file") or a raw JSON
// body for API callers. Existing favorites are kept; imported entries are
// added alongside them (duplicates by url are ignored per the INSERT OR
// IGNORE in addFavorite).
func (h *SearchHandler) FavoritesImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Redirect(w, r, "/favorites", http.StatusFound)
		return
	}
	if !h.ownerWriteScopeAllowed(w, r) {
		return
	}
	apiOnly := strings.HasPrefix(r.URL.Path, "/api/")
	ownerID, ownerToken := h.favoriteImportOwner(w, r, apiOnly)
	if apiOnly && ownerID == "" {
		sendFavoriteBearerFailure(w, r)
		return
	}
	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	content, ok := h.readFavoriteImportContent(w, r, contentType)
	if !ok {
		return
	}
	entries, urlCount, ok := h.parseFavoriteImportContent(w, r, content, contentType)
	if !ok {
		return
	}
	entries, ok = h.normalizeFavoriteImportEntries(w, r, entries)
	if !ok {
		return
	}
	enrichCtx, cancelEnrich := context.WithTimeout(r.Context(), 60*time.Second)
	entries = h.enrichFavoriteMedia(enrichCtx, entries, false)
	cancelEnrich()
	ownerID, ownerToken, ok = h.ensureFavoriteImportOwner(w, r, apiOnly, ownerID, ownerToken, entries)
	if !ok {
		return
	}
	if !h.writeFavoriteImport(w, r, ownerID, entries) {
		return
	}
	h.respondFavoriteImport(w, r, apiOnly, urlCount, entries, ownerToken)
}

func (h *SearchHandler) favoriteImportOwner(w http.ResponseWriter, r *http.Request, apiOnly bool) (string, string) {
	if apiOnly {
		ownerID, _ := h.apiOwnerID(w, r, false)
		return ownerID, ""
	}
	return "", ""
}

func (h *SearchHandler) readFavoriteImportContent(w http.ResponseWriter, r *http.Request, contentType string) ([]byte, bool) {
	var content []byte
	if strings.HasPrefix(contentType, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxFavoriteImportBytes)
		if err := r.ParseMultipartForm(maxFavoriteImportBytes); err != nil {
			if IsRequestBodyTooLarge(err) {
				h.RequestBodyTooLarge(w, r)
			} else {
				h.sendNegotiatedLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
			}
			return nil, false
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		if file, _, err := r.FormFile("file"); err == nil {
			content, err = io.ReadAll(io.LimitReader(file, maxFavoriteImportBytes+1))
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				h.sendNegotiatedLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
				return nil, false
			}
		} else {
			content = []byte(httputil.FormTextValue(r, "urls"))
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxFavoriteImportBytes)
		var err error
		content, err = io.ReadAll(r.Body)
		if err != nil {
			if IsRequestBodyTooLarge(err) {
				h.RequestBodyTooLarge(w, r)
			} else {
				h.sendNegotiatedLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
			}
			return nil, false
		}
	}
	if len(content) > maxFavoriteImportBytes {
		h.RequestBodyTooLarge(w, r)
		return nil, false
	}
	return content, true
}

func (h *SearchHandler) parseFavoriteImportContent(w http.ResponseWriter, r *http.Request, content []byte, contentType string) ([]importFavoriteEntry, int, bool) {
	var entries []importFavoriteEntry
	urlCount := 0
	trimmed := strings.TrimSpace(string(content))
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") || strings.Contains(contentType, "application/json") {
		var err error
		entries, err = decodeFavoriteImport(strings.NewReader(trimmed))
		if err != nil {
			h.sendNegotiatedLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
			return nil, 0, false
		}
		urlCount = len(entries)
	} else {
		urls, err := parseFavoriteImportURLs(strings.NewReader(string(content)))
		if err != nil {
			h.sendNegotiatedLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
			return nil, 0, false
		}
		urlCount = len(urls)
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		entries = h.importFavoriteURLs(ctx, urls)
		cancel()
	}
	return entries, urlCount, true
}

func (h *SearchHandler) normalizeFavoriteImportEntries(w http.ResponseWriter, r *http.Request, entries []importFavoriteEntry) ([]importFavoriteEntry, bool) {
	validEntries := entries[:0]
	for i := range entries {
		entry := entries[i]
		if entry.URL == "" || entry.Title == "" {
			h.sendNegotiatedLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
			return nil, false
		}
		if !model.IsValidVideoMetadata(entry.Title, entry.Description) {
			continue
		}
		entry.Thumbnail = normalizeFavoriteMediaURL(entry.Thumbnail, entry.URL)
		entry.PreviewURL = normalizeFavoriteMediaURL(entry.PreviewURL, entry.URL)
		validEntries = append(validEntries, entry)
	}
	return validEntries, true
}

func (h *SearchHandler) ensureFavoriteImportOwner(w http.ResponseWriter, r *http.Request, apiOnly bool, ownerID, ownerToken string, entries []importFavoriteEntry) (string, string, bool) {
	if !apiOnly && len(entries) > 0 {
		ownerID, ownerToken = h.ownerID(w, r, true, false)
	}
	if ownerID == "" && (apiOnly || len(entries) > 0) {
		h.sendNegotiatedLocalizedError(w, r, ownerIdentityFailureCode(r), "error.generic")
		return "", "", false
	}
	return ownerID, ownerToken, true
}

func (h *SearchHandler) writeFavoriteImport(w http.ResponseWriter, r *http.Request, ownerID string, entries []importFavoriteEntry) bool {
	if h.store == nil {
		h.sendNegotiatedLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if len(entries) > 0 {
		if err := h.store.Write(ctx, func(tx *sql.Tx) error {
			for _, entry := range entries {
				if _, err := tx.ExecContext(ctx, `INSERT INTO favorites (owner_id, visitor_id, url, title, description, thumbnail, preview_url, source) VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(visitor_id, url) DO UPDATE SET thumbnail = COALESCE(NULLIF(favorites.thumbnail, ''), NULLIF(excluded.thumbnail, '')), preview_url = COALESCE(NULLIF(favorites.preview_url, ''), NULLIF(excluded.preview_url, ''))`, ownerID, ownerID, entry.URL, entry.Title, entry.Description, entry.Thumbnail, entry.PreviewURL, entry.Source); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			if sendDatabaseWriteError(w, r, err) {
				return false
			}
			h.sendNegotiatedLocalizedError(w, r, "SERVER_ERROR", "error.server")
			return false
		}
	}
	return true
}

func (h *SearchHandler) respondFavoriteImport(w http.ResponseWriter, r *http.Request, apiOnly bool, urlCount int, entries []importFavoriteEntry, ownerToken string) {
	if detectResponseFormat(r) == "application/json" || isOurCliClient(r) {
		result := map[string]interface{}{"imported": len(entries)}
		if urlCount > 0 {
			result["skipped"] = urlCount - len(entries)
		}
		if ownerToken != "" {
			result["owner_token"] = ownerToken
		}
		SendOK(w, result)
		return
	}
	if ownerToken != "" {
		if h.ownerTokenImportDelivery != nil {
			h.ownerTokenImportDelivery(w, r, ownerToken)
			return
		}
		http.Redirect(w, r, "/favorites", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/favorites", http.StatusSeeOther)
}

func decodeFavoriteImport(reader io.Reader) ([]importFavoriteEntry, error) {
	decoder := json.NewDecoder(reader)
	var payload json.RawMessage
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	var entries []importFavoriteEntry
	trimmed := strings.TrimSpace(string(payload))
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal(payload, &entries); err != nil {
			return nil, err
		}
	} else {
		var wrapped struct {
			Favorites []importFavoriteEntry `json:"favorites"`
		}
		if err := json.Unmarshal(payload, &wrapped); err != nil {
			return nil, err
		}
		if wrapped.Favorites == nil {
			return nil, fmt.Errorf("favorites array is required")
		}
		entries = wrapped.Favorites
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("favorites JSON must contain one value")
	}
	if err := httputil.NormalizeTextFields(&entries); err != nil {
		return nil, fmt.Errorf("normalize favorite text fields: %w", err)
	}
	return entries, nil
}

// FavoritesAPIList handles GET /api/{api_version}/favorites.
func (h *SearchHandler) FavoritesAPIList(w http.ResponseWriter, r *http.Request) {
	ownerID, _ := h.apiOwnerID(w, r, false)
	if ownerID == "" {
		sendFavoriteBearerFailure(w, r)
		return
	}
	favs, err := h.listFavorites(ownerID)
	if err != nil {
		SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	if favs == nil {
		favs = []Favorite{}
	}
	SendOK(w, map[string]interface{}{"favorites": favs})
}

// FavoritesAPIAdd handles POST /api/{api_version}/favorites.
func (h *SearchHandler) FavoritesAPIAdd(w http.ResponseWriter, r *http.Request) {
	if !h.ownerWriteScopeAllowed(w, r) {
		return
	}
	var in importFavoriteEntry
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		SendLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
		return
	}
	if err := httputil.NormalizeTextFields(&in); err != nil {
		SendLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
		return
	}
	if strings.TrimSpace(in.URL) == "" || strings.TrimSpace(in.Title) == "" || !model.IsValidVideoMetadata(in.Title, in.Description) {
		SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	ownerID, raw := h.apiOwnerID(w, r, true)
	if ownerID == "" {
		if ownerIdentityFailureCode(r) == "UNAUTHORIZED" {
			sendFavoriteBearerFailure(w, r)
			return
		}
		SendLocalizedError(w, r, ownerIdentityFailureCode(r), "error.generic")
		return
	}
	if err := h.addFavorite(ownerID, in.URL, in.Title, in.Description, normalizeFavoriteMediaURL(in.Thumbnail, in.URL), normalizeFavoriteMediaURL(in.PreviewURL, in.URL), in.Source); err != nil {
		if sendDatabaseWriteError(w, r, err) {
			return
		}
		SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	favorites, err := h.listFavorites(ownerID)
	if err != nil {
		SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	favorite := favoriteByURL(favorites, in.URL)
	if favorite == nil {
		SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	result := map[string]interface{}{"favorite": favorite}
	if raw != "" {
		result["owner_token"] = raw
	}
	SendCreated(w, result)
}

func favoriteByURL(favorites []Favorite, targetURL string) *Favorite {
	for index := range favorites {
		if favorites[index].URL == targetURL {
			return &favorites[index]
		}
	}
	return nil
}

// FavoritesAPIRemove handles DELETE /api/{api_version}/favorites/{id}.
func (h *SearchHandler) FavoritesAPIRemove(w http.ResponseWriter, r *http.Request) {
	if !h.ownerWriteScopeAllowed(w, r) {
		return
	}
	id, err := strconv.ParseInt(httputil.PathTextValue(chi.URLParam(r, "id")), 10, 64)
	if err != nil {
		SendLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
		return
	}
	ownerID, _ := h.apiOwnerID(w, r, false)
	if ownerID == "" {
		sendFavoriteBearerFailure(w, r)
		return
	}
	if err := h.removeFavorite(ownerID, id); err != nil {
		if sendDatabaseWriteError(w, r, err) {
			return
		}
		SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	SendOK(w, map[string]interface{}{"message": "removed"})
}

// FavoritesAPIClear handles DELETE /api/{api_version}/favorites.
func (h *SearchHandler) FavoritesAPIClear(w http.ResponseWriter, r *http.Request) {
	if !h.ownerWriteScopeAllowed(w, r) {
		return
	}
	ownerID, _ := h.apiOwnerID(w, r, false)
	if ownerID == "" {
		sendFavoriteBearerFailure(w, r)
		return
	}
	if err := h.clearFavorites(ownerID); err != nil {
		if sendDatabaseWriteError(w, r, err) {
			return
		}
		SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	SendOK(w, map[string]interface{}{"message": "cleared"})
}
