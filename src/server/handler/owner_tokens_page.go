// SPDX-License-Identifier: MIT
package handler

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	svcmetrics "github.com/apimgr/vidveil/src/server/service/metric"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

type ownerTokenPageItem struct {
	ID          string
	Name        string
	Scope       string
	TokenPrefix string
	Suffix      string
	Created     string
	LastUsed    string
	Expires     string
	Status      string
	Revealed    string
	RevealURL   string
	RotateURL   string
	UpdateURL   string
	RevokeURL   string
}

type OwnerTokenReveal struct {
	ID      string
	Primary bool
}

type ownerTokenRevealContextKey struct{}

func ownerTokenPathPrefix(r *http.Request) string {
	prefix := urlvar.GetPathPrefix(r)
	if prefix == "/" {
		return ""
	}
	return strings.TrimRight(prefix, "/")
}

func WithOwnerTokenReveal(ctx context.Context, reveal OwnerTokenReveal) context.Context {
	return context.WithValue(ctx, ownerTokenRevealContextKey{}, reveal)
}

func OwnerTokenRevealFromContext(ctx context.Context) (OwnerTokenReveal, bool) {
	reveal, ok := ctx.Value(ownerTokenRevealContextKey{}).(OwnerTokenReveal)
	return reveal, ok
}

// OwnerTokensPage renders token management separately from the single
// preferences form. Without a valid primary owner cookie, only restoration is
// available.
func (h *SearchHandler) OwnerTokensPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if detectResponseFormat(r) == "application/json" {
		writeNoJSONRepresentation(w)
		return
	}
	data := map[string]interface{}{
		"Title":            "Owner tokens - " + h.appConfig.Server.Branding.Title,
		"ActiveNav":        "preferences",
		"NoJSTemplate":     "nojs/owner-tokens",
		"TokensEnabled":    false,
		"PrimaryToken":     ownerTokenPageItem{},
		"LinkedTokens":     []ownerTokenPageItem{},
		"LinkedTokenCount": int64(0),
		"ResourceCount":    int64(0),
		"PathPrefix":       ownerTokenPathPrefix(r),
	}
	h.populateOwnerTokenPageNotice(r, data)
	if !h.populateOwnerTokenPage(w, r, data) {
		return
	}
	h.renderResponse(w, r, "owner-tokens", data)
}

func (h *SearchHandler) populateOwnerTokenPageNotice(r *http.Request, data map[string]interface{}) {
	noticeKeys := map[string]string{
		"token-created": "owner_tokens.notice_created",
		"token-rotated": "owner_tokens.notice_rotated",
		"token-renamed": "owner_tokens.notice_renamed",
		"token-revoked": "owner_tokens.notice_revoked",
	}
	locale := i18n.DetectLocale(r)
	notice := httputil.QueryTextValue(r, "notice")
	if key, ok := noticeKeys[notice]; ok {
		data["Notice"] = i18n.Translate(locale, key)
	} else if notice == "token-merged" {
		if moved, err := strconv.ParseInt(httputil.QueryTextValue(r, "moved"), 10, 64); err == nil && moved >= 0 {
			resources := i18n.Translate(locale, "owner_tokens.resource_items")
			data["Notice"] = i18n.TranslateFormat(locale, "owner_tokens.notice_merged", "moved", moved, "resources", resources)
		}
	} else if notice == "restore-limit" {
		count, countErr := strconv.Atoi(httputil.QueryTextValue(r, "count"))
		limit, limitErr := strconv.Atoi(httputil.QueryTextValue(r, "limit"))
		if countErr == nil && limitErr == nil && count > 0 && limit >= 0 {
			data["Notice"] = i18n.TranslateFormat(locale, "owner_tokens.notice_restore_limit", "count", count, "limit", limit)
			data["NoticeError"] = true
		}
	}
}

func (h *SearchHandler) populateOwnerTokenPage(w http.ResponseWriter, r *http.Request, data map[string]interface{}) bool {
	if h.tokenManager == nil {
		return true
	}
	cookie, err := r.Cookie(apitoken.OwnerCookieName)
	if err != nil {
		return true
	}
	principal, authErr := h.authenticateOwnerTokenPage(r, cookie.Value)
	status := "failure"
	if authErr == nil {
		status = "success"
	}
	svcmetrics.RecordAuthAttempt(r, "owner_token", status)
	if authErr != nil || principal.Kind != "primary" {
		return true
	}
	page, err := h.loadOwnerTokenPageState(r, principal)
	if err != nil {
		writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
		return false
	}
	data["TokensEnabled"] = true
	data["LinkedTokenCount"] = page.linkedCount
	data["ResourceCount"] = page.resourceCount
	data["PrimaryToken"] = page.primary
	data["LinkedTokens"] = page.linked
	return true
}

func (h *SearchHandler) authenticateOwnerTokenPage(r *http.Request, token string) (apitoken.Principal, error) {
	if httputil.IsHeadRequest(r) {
		return h.tokenManager.ValidateReadOnly(r.Context(), token)
	}
	return h.tokenManager.Authenticate(r.Context(), token)
}

type ownerTokenPageState struct {
	primary       ownerTokenPageItem
	linked        []ownerTokenPageItem
	linkedCount   int64
	resourceCount int64
}

func (h *SearchHandler) loadOwnerTokenPageState(r *http.Request, principal apitoken.Principal) (ownerTokenPageState, error) {
	reveal, _ := r.Context().Value(ownerTokenRevealContextKey{}).(OwnerTokenReveal)
	revealedToken, err := h.revealOwnerTokenPageValue(r, principal, reveal)
	if err != nil {
		return ownerTokenPageState{}, err
	}
	primary, err := h.tokenManager.PrimaryMetadata(r.Context(), principal)
	if err != nil {
		return ownerTokenPageState{}, err
	}
	linked, err := h.tokenManager.ListLinked(r.Context(), principal)
	if err != nil {
		return ownerTokenPageState{}, err
	}
	counts, err := h.ownerTokenPageCounts(r.Context(), principal.OwnerID)
	if err != nil {
		return ownerTokenPageState{}, err
	}
	return ownerTokenPageState{
		primary:       ownerTokenPrimaryPageItem(primary, reveal, revealedToken),
		linked:        ownerTokenLinkedPageItems(r, linked, reveal, revealedToken),
		linkedCount:   counts[0],
		resourceCount: counts[1],
	}, nil
}

func (h *SearchHandler) revealOwnerTokenPageValue(r *http.Request, principal apitoken.Principal, reveal OwnerTokenReveal) (string, error) {
	if reveal.Primary {
		return h.tokenManager.Reveal(r.Context(), principal, principal.TokenID)
	}
	if reveal.ID != "" {
		return h.tokenManager.Reveal(r.Context(), principal, reveal.ID)
	}
	return "", nil
}

func (h *SearchHandler) ownerTokenPageCounts(ctx context.Context, ownerID string) ([2]int64, error) {
	if h.store == nil {
		return [2]int64{}, sql.ErrConnDone
	}
	var counts [2]int64
	err := h.store.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		if err := reader.QueryRowContext(readCtx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ? AND kind = 'linked'`, ownerID).Scan(&counts[0]); err != nil {
			return err
		}
		return reader.QueryRowContext(readCtx, `SELECT COUNT(*) FROM favorites WHERE owner_id = ?`, ownerID).Scan(&counts[1])
	})
	return counts, err
}

func ownerTokenPrimaryPageItem(primary apitoken.PrimaryTokenMetadata, reveal OwnerTokenReveal, revealedToken string) ownerTokenPageItem {
	item := ownerTokenPageItem{
		TokenPrefix: maskedOwnerTokenPrefix(primary.Prefix),
		Suffix:      primary.Suffix,
		Created:     time.Unix(primary.CreatedAt, 0).UTC().Format(time.RFC3339),
		LastUsed:    formatOwnerTokenTime(primary.LastUsed),
	}
	if reveal.Primary {
		item.Revealed = revealedToken
	}
	return item
}

func ownerTokenLinkedPageItems(r *http.Request, linked []apitoken.LinkedToken, reveal OwnerTokenReveal, revealedToken string) []ownerTokenPageItem {
	items := make([]ownerTokenPageItem, 0, len(linked))
	now := time.Now().Unix()
	prefix := ownerTokenPathPrefix(r)
	for _, token := range linked {
		items = append(items, ownerTokenLinkedPageItem(token, prefix, now, reveal, revealedToken))
	}
	return items
}

func ownerTokenLinkedPageItem(token apitoken.LinkedToken, prefix string, now int64, reveal OwnerTokenReveal, revealedToken string) ownerTokenPageItem {
	status, expires := "active", "never"
	if token.RevokedAt.Valid {
		status = "revoked"
	} else if token.ExpiresAt.Valid {
		expires = time.Unix(token.ExpiresAt.Int64, 0).UTC().Format("2006-01-02")
		if token.ExpiresAt.Int64 <= now {
			status = "expired"
		}
	}
	item := ownerTokenPageItem{
		ID: token.ID, Name: token.Name, TokenPrefix: maskedOwnerTokenPrefix(token.Prefix), Suffix: token.Suffix,
		Scope: token.Scope, Created: time.Unix(token.CreatedAt, 0).UTC().Format(time.RFC3339),
		LastUsed: formatOwnerTokenTime(token.LastUsed), Expires: expires, Status: status,
		RevealURL: fmt.Sprintf("%s/server/preferences/tokens/%s/reveal", prefix, token.ID),
		RotateURL: fmt.Sprintf("%s/server/preferences/tokens/%s/rotate", prefix, token.ID),
		UpdateURL: fmt.Sprintf("%s/server/preferences/tokens/%s/update", prefix, token.ID),
		RevokeURL: fmt.Sprintf("%s/server/preferences/tokens/%s/revoke", prefix, token.ID),
	}
	if !reveal.Primary && reveal.ID == token.ID {
		item.Revealed = revealedToken
	}
	return item
}

func maskedOwnerTokenPrefix(prefix string) string {
	if strings.HasPrefix(prefix, "tok_") {
		return "tok_"
	}
	return "own_"
}

func formatOwnerTokenTime(value sql.NullInt64) string {
	if !value.Valid {
		return ""
	}
	return time.Unix(value.Int64, 0).UTC().Format(time.RFC3339)
}
