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
	if h.tokenManager != nil {
		if cookie, err := r.Cookie(apitoken.OwnerCookieName); err == nil {
			var principal apitoken.Principal
			var authErr error
			if httputil.IsHeadRequest(r) {
				principal, authErr = h.tokenManager.ValidateReadOnly(r.Context(), cookie.Value)
			} else {
				principal, authErr = h.tokenManager.Authenticate(r.Context(), cookie.Value)
			}
			status := "failure"
			if authErr == nil {
				status = "success"
			}
			svcmetrics.RecordAuthAttempt(r, "owner_token", status)
			if authErr == nil && principal.Kind == "primary" {
				reveal, _ := r.Context().Value(ownerTokenRevealContextKey{}).(OwnerTokenReveal)
				revealedToken := ""
				if reveal.Primary {
					revealedToken, authErr = h.tokenManager.Reveal(r.Context(), principal, principal.TokenID)
				} else if reveal.ID != "" {
					revealedToken, authErr = h.tokenManager.Reveal(r.Context(), principal, reveal.ID)
				}
				if authErr != nil {
					writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
					return
				}
				primary, metaErr := h.tokenManager.PrimaryMetadata(r.Context(), principal)
				if metaErr != nil {
					writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
					return
				}
				linked, listErr := h.tokenManager.ListLinked(r.Context(), principal)
				if listErr != nil {
					writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
					return
				}
				var linkedCount, resourceCount int64
				if h.store == nil {
					writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
					return
				}
				if countErr := h.store.Read(r.Context(), func(ctx context.Context, reader dbstore.Reader) error {
					if err := reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ? AND kind = 'linked'`, principal.OwnerID).Scan(&linkedCount); err != nil {
						return err
					}
					return reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM favorites WHERE owner_id = ?`, principal.OwnerID).Scan(&resourceCount)
				}); countErr != nil {
					writeGuaranteedErrorPage(w, r, http.StatusInternalServerError)
					return
				}
				data["TokensEnabled"] = true
				data["LinkedTokenCount"] = linkedCount
				data["ResourceCount"] = resourceCount
				data["PrimaryToken"] = ownerTokenPageItem{
					TokenPrefix: maskedOwnerTokenPrefix(primary.Prefix),
					Suffix:      primary.Suffix,
					Created:     time.Unix(primary.CreatedAt, 0).UTC().Format(time.RFC3339),
					LastUsed:    formatOwnerTokenTime(primary.LastUsed),
				}
				if reveal.Primary {
					item := data["PrimaryToken"].(ownerTokenPageItem)
					item.Revealed = revealedToken
					data["PrimaryToken"] = item
				}
				items := make([]ownerTokenPageItem, 0, len(linked))
				now := time.Now().Unix()
				for _, token := range linked {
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
						Scope:    token.Scope,
						Created:  time.Unix(token.CreatedAt, 0).UTC().Format(time.RFC3339),
						LastUsed: formatOwnerTokenTime(token.LastUsed), Expires: expires, Status: status,
						RevealURL: fmt.Sprintf("%s/server/preferences/tokens/%s/reveal", ownerTokenPathPrefix(r), token.ID),
						RotateURL: fmt.Sprintf("%s/server/preferences/tokens/%s/rotate", ownerTokenPathPrefix(r), token.ID),
						UpdateURL: fmt.Sprintf("%s/server/preferences/tokens/%s/update", ownerTokenPathPrefix(r), token.ID),
						RevokeURL: fmt.Sprintf("%s/server/preferences/tokens/%s/revoke", ownerTokenPathPrefix(r), token.ID),
					}
					if !reveal.Primary && reveal.ID == token.ID {
						item.Revealed = revealedToken
					}
					items = append(items, item)
				}
				data["LinkedTokens"] = items
			}
		}
	}
	h.renderResponse(w, r, "owner-tokens", data)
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
