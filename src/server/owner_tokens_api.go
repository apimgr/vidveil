// SPDX-License-Identifier: MIT
// Owner token-management API routes per AI.md PART 11.
package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/server/handler"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	svcmetrics "github.com/apimgr/vidveil/src/server/service/metric"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const ownerTokenRevealCookie = "vidveil_token_view"

func (s *Server) setTokenRevocationClearSiteData(w http.ResponseWriter, logout bool) {
	if s.appConfig == nil || !s.appConfig.Web.Headers.ClearSiteDataOnTokenRevocation {
		return
	}
	w.Header().Set("Clear-Site-Data", httputil.ClearSiteDataHeader(logout && s.appConfig.Web.Headers.ClearSiteDataExecutionContexts))
}

func (s *Server) ownerTokenPrincipal(w http.ResponseWriter, r *http.Request, actionSensitive ...bool) (apitoken.Principal, bool) {
	w.Header().Set("Cache-Control", "no-store")
	path := r.URL.Path
	sensitive := strings.HasSuffix(path, "/reveal") || strings.HasSuffix(path, "/rotate") || strings.HasSuffix(path, "/restore") || (r.Method == http.MethodDelete && strings.HasSuffix(path, "/tokens/primary"))
	if len(actionSensitive) > 0 {
		sensitive = sensitive || actionSensitive[0]
	}
	strictIdentity := requestClientRateLimitIdentity(r)
	header := r.Header.Get("Authorization")
	token, bearer := bearerToken(strings.TrimSpace(header))
	if !bearer {
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		if sensitive && !s.allowStrictTokenAction(w, strictIdentity) {
			return apitoken.Principal{}, false
		}
		handler.SetBearerChallenge(w, "")
		handler.SendLocalizedError(w, r, "UNAUTHORIZED", "error.unauthorized")
		return apitoken.Principal{}, false
	}
	if s.tokenManager == nil {
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		if sensitive && !s.allowStrictTokenAction(w, strictIdentity) {
			return apitoken.Principal{}, false
		}
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return apitoken.Principal{}, false
	}
	principal, err := s.authenticateOwnerToken(r, token)
	if err != nil {
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		if sensitive && !s.allowStrictTokenAction(w, strictIdentity) {
			return apitoken.Principal{}, false
		}
		handler.SetBearerChallenge(w, "invalid_token")
		handler.SendLocalizedError(w, r, "UNAUTHORIZED", "error.unauthorized")
		return apitoken.Principal{}, false
	}
	svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
	if sensitive && !s.allowStrictTokenAction(w, "owner:"+principal.OwnerID) {
		return apitoken.Principal{}, false
	}
	if principal.Kind != "primary" {
		handler.SetBearerChallenge(w, "insufficient_scope")
		handler.SendLocalizedError(w, r, "FORBIDDEN", "error.forbidden")
		return apitoken.Principal{}, false
	}
	return principal, true
}

func (s *Server) authenticateOwnerToken(r *http.Request, token string) (apitoken.Principal, error) {
	if httputil.IsHeadRequest(r) {
		return s.tokenManager.ValidateReadOnly(r.Context(), token)
	}
	return s.tokenManager.Authenticate(r.Context(), token)
}

func (s *Server) allowStrictTokenAction(w http.ResponseWriter, identity string) bool {
	if s.tokenActionLimiter == nil || s.tokenActionLimiter.Allow(identity) {
		return true
	}
	retryAfter := 900
	if s.windowLimiter != nil {
		retryAfter = s.windowLimiter.StrictRetryAfter(identity)
	}
	writeStrictRateLimitResponse(w, retryAfter)
	return false
}

func writeStrictRateLimitResponse(w http.ResponseWriter, retryAfter int) {
	if retryAfter < 1 {
		retryAfter = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte("{\"ok\":false,\"error\":\"RATE_LIMITED\",\"message\":\"Too many requests\"}\n"))
}

const ownerTokenCookieName = apitoken.OwnerCookieName

func requestClientRateLimitIdentity(r *http.Request) string {
	clientLabel := urlvar.ClientLogLabel(r)
	if urlvar.IsTorRequest(r) {
		return clientLabel
	}
	return "ip:" + clientLabel
}

func (s *Server) ownerTokenCookieMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !httputil.IsHeadRequest(r) && s.tokenManager != nil && !strings.HasPrefix(r.URL.Path, "/api/") {
			if cookie, err := r.Cookie(ownerTokenCookieName); err == nil {
				var principal apitoken.Principal
				var authErr error
				if strings.HasSuffix(strings.TrimRight(r.URL.Path, "/"), "/server/preferences/token/restore") {
					principal, authErr = s.tokenManager.ValidateReadOnly(r.Context(), cookie.Value)
				} else {
					principal, authErr = s.tokenManager.Authenticate(r.Context(), cookie.Value)
				}
				if authErr == nil && principal.Kind == "primary" {
					s.setOwnerTokenCookie(w, r, cookie.Value)
				} else {
					http.SetCookie(w, &http.Cookie{Name: ownerTokenCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: !urlvar.IsI2PRequest(r), SameSite: http.SameSiteStrictMode})
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) ownerTokenWebPrincipal(w http.ResponseWriter, r *http.Request, sensitive bool) (apitoken.Principal, bool) {
	w.Header().Set("Cache-Control", "no-store")
	cookie, err := r.Cookie(apitoken.OwnerCookieName)
	if err != nil || s.tokenManager == nil {
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		if sensitive && !s.allowStrictTokenAction(w, requestClientRateLimitIdentity(r)) {
			return apitoken.Principal{}, false
		}
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.forbidden"), http.StatusForbidden)
		return apitoken.Principal{}, false
	}
	principal, err := s.tokenManager.Authenticate(r.Context(), cookie.Value)
	if err != nil || principal.Kind != "primary" {
		svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		if sensitive && !s.allowStrictTokenAction(w, requestClientRateLimitIdentity(r)) {
			return apitoken.Principal{}, false
		}
		http.SetCookie(w, &http.Cookie{Name: apitoken.OwnerCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: !urlvar.IsI2PRequest(r), SameSite: http.SameSiteStrictMode})
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.forbidden"), http.StatusForbidden)
		return apitoken.Principal{}, false
	}
	svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
	if sensitive && !s.allowStrictTokenAction(w, "owner:"+principal.OwnerID) {
		return apitoken.Principal{}, false
	}
	return principal, true
}

func (s *Server) setOwnerTokenCookie(w http.ResponseWriter, r *http.Request, raw string) {
	maxAge := 365 * 24 * 60 * 60
	if s.appConfig != nil {
		maxAge = apitoken.CookieMaxAge(s.appConfig.Server.Tokens.CookieMaxAge)
	}
	http.SetCookie(w, &http.Cookie{Name: apitoken.OwnerCookieName, Value: raw, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: !urlvar.IsI2PRequest(r), SameSite: http.SameSiteStrictMode})
}

func (s *Server) redirectOwnerTokenReveal(w http.ResponseWriter, r *http.Request, id string, primary bool, notice string) {
	s.redirectOwnerTokenRevealTo(w, r, id, primary, notice, "/server/preferences/tokens")
}

func (s *Server) redirectOwnerTokenRevealTo(w http.ResponseWriter, r *http.Request, id string, primary bool, notice, targetPath string) {
	if s.secretsMgr == nil || s.migrationMgr == nil || s.migrationMgr.GetAppDatabase() == nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusServiceUnavailable)
		return
	}
	key, err := s.secretsMgr.Get(r.Context(), secret.CookieSigningKey)
	if err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusServiceUnavailable)
		return
	}
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
		return
	}
	card := id
	if primary {
		card = "primary"
	}
	if targetPath != "/server/preferences/tokens" && targetPath != "/favorites" {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
		return
	}
	nonceText := hex.EncodeToString(nonce[:])
	expires := time.Now().Add(time.Minute).Unix()
	targetText := base64.RawURLEncoding.EncodeToString([]byte(targetPath))
	unsigned := fmt.Sprintf("%s.%s.%d.%s", card, nonceText, expires, targetText)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(unsigned))
	value := unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	fragment := ""
	if targetPath == "/server/preferences/tokens" {
		fragment = "#primary"
		if !primary {
			fragment = "#token-" + id
		}
	}
	pathPrefix := strings.TrimRight(urlvar.GetPathPrefix(r), "/")
	target := pathPrefix + targetPath
	if notice != "" {
		target += "?notice=" + url.QueryEscape(notice)
	}
	cookiePath := strings.TrimRight(urlvar.GetPathPrefix(r), "/") + targetPath
	http.SetCookie(w, &http.Cookie{Name: ownerTokenRevealCookie, Value: value, Path: cookiePath, MaxAge: 60, HttpOnly: true, Secure: !isI2PBackendRequest(r), SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, target+fragment, http.StatusSeeOther)
}

func (s *Server) ownerTokenRevealMiddleware(next http.Handler) http.Handler {
	return s.ownerTokenRevealMiddlewareFor("/server/preferences/tokens")(next)
}

func (s *Server) ownerTokenRevealMiddlewareFor(targetPath string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cookie, err := r.Cookie(ownerTokenRevealCookie)
			if err == nil && r.URL.Path == targetPath && !httputil.IsHeadRequest(r) {
				cookiePath := strings.TrimRight(urlvar.GetPathPrefix(r), "/") + targetPath
				http.SetCookie(w, &http.Cookie{Name: ownerTokenRevealCookie, Value: "", Path: cookiePath, MaxAge: 0, HttpOnly: true, Secure: !isI2PBackendRequest(r), SameSite: http.SameSiteStrictMode})
				if reveal, valid := s.validateOwnerTokenRevealCookie(r.Context(), cookie.Value, targetPath); valid {
					r = r.WithContext(handler.WithOwnerTokenReveal(r.Context(), reveal))
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (s *Server) validateOwnerTokenRevealCookie(ctx context.Context, value, targetPath string) (handler.OwnerTokenReveal, bool) {
	if s.secretsMgr == nil || s.migrationMgr == nil || s.migrationMgr.GetAppDatabase() == nil {
		return handler.OwnerTokenReveal{}, false
	}
	parts := strings.Split(value, ".")
	if len(parts) != 5 || parts[1] == "" {
		return handler.OwnerTokenReveal{}, false
	}
	encodedTarget, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || string(encodedTarget) != targetPath {
		return handler.OwnerTokenReveal{}, false
	}
	expires, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || expires <= time.Now().Unix() {
		return handler.OwnerTokenReveal{}, false
	}
	switch {
	case parts[0] == "primary":
	case uuid.Validate(parts[0]) == nil:
	default:
		return handler.OwnerTokenReveal{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[4])
	if err != nil {
		return handler.OwnerTokenReveal{}, false
	}
	key, err := s.secretsMgr.Get(ctx, secret.CookieSigningKey)
	if err != nil {
		return handler.OwnerTokenReveal{}, false
	}
	unsigned := strings.Join(parts[:4], ".")
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(unsigned))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return handler.OwnerTokenReveal{}, false
	}
	inserted := false
	if err := s.migrationMgr.GetAppDatabase().Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO token_view_nonces (nonce, expires_at) VALUES (?, ?)`, parts[1], expires)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		inserted = err == nil && count == 1
		return err
	}); err != nil || !inserted {
		return handler.OwnerTokenReveal{}, false
	}
	return handler.OwnerTokenReveal{ID: parts[0], Primary: parts[0] == "primary"}, true
}

func (s *Server) ownerTokenWebForget(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.SetCookie(w, &http.Cookie{Name: apitoken.OwnerCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: !urlvar.IsI2PRequest(r), SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, urlvar.BuildPageURL(r, "/server/preferences/tokens")+"#primary", http.StatusSeeOther)
}

func (s *Server) ownerTokenWebRevealPrimary(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenWebPrincipal(w, r, true)
	if !ok {
		return
	}
	s.auditOwnerToken("token.revealed", principal.OwnerID, principal.Prefix, r)
	s.redirectOwnerTokenReveal(w, r, "", true, "")
}

func (s *Server) ownerTokenWebRotatePrimary(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenWebPrincipal(w, r, true)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		if handler.IsRequestBodyTooLarge(err) {
			handler.SendRequestBodyTooLarge(w, r)
		} else {
			http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		}
		return
	}
	if httputil.FormTextValue(r, "confirm") != "rotate" {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		return
	}
	issued, err := s.tokenManager.Rotate(r.Context(), principal, principal.TokenID)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.setOwnerTokenCookie(w, r, issued.Token)
	s.auditOwnerToken("token.rotated", principal.OwnerID, issued.Prefix, r)
	s.redirectOwnerTokenReveal(w, r, "", true, "token-rotated")
}

func (s *Server) ownerTokenWebRevokePrimary(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenWebPrincipal(w, r, true)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		if handler.IsRequestBodyTooLarge(err) {
			handler.SendRequestBodyTooLarge(w, r)
		} else {
			http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		}
		return
	}
	counts, err := s.tokenManager.RevokePrimary(r.Context(), principal, httputil.FormTextValue(r, "confirm"))
	if errors.Is(err, apitoken.ErrInvalidConfirmation) {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		return
	}
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	if s.logger != nil {
		s.logger.Audit("token.revoked", principal.OwnerID, "owner", urlvar.ClientLogLabel(r), "success", map[string]interface{}{
			"owner_id": principal.OwnerID, "token_prefix": counts.Prefix, "scope": "owner",
			"tokens": counts.Tokens, "resources": counts.Resources, "source": "web",
		})
	}
	http.SetCookie(w, &http.Cookie{Name: apitoken.OwnerCookieName, Value: "", Path: "/", MaxAge: 0, HttpOnly: true, Secure: !urlvar.IsI2PRequest(r), SameSite: http.SameSiteStrictMode})
	s.setTokenRevocationClearSiteData(w, true)
	http.Redirect(w, r, urlvar.BuildPageURL(r, "/server/preferences/tokens"), http.StatusSeeOther)
}

func (s *Server) ownerTokenWebCreateLinked(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenWebPrincipal(w, r, true)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		if handler.IsRequestBodyTooLarge(err) {
			handler.SendRequestBodyTooLarge(w, r)
		} else {
			http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		}
		return
	}
	expires, err := ownerTokenExpiryFromForm(r)
	if err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		return
	}
	scope := httputil.FormTextValue(r, "scope")
	if scope == "" {
		scope = "read-write"
	}
	issued, err := s.tokenManager.CreateLinkedWithScope(r.Context(), principal, httputil.FormTextValue(r, "name"), scope, expires, s.appConfig.Server.Tokens.MaxLinked)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.created", principal.OwnerID, issued.Prefix, r)
	s.redirectOwnerTokenReveal(w, r, issued.TokenID, false, "token-created")
}

func (s *Server) ownerTokenWebLinkedID(w http.ResponseWriter, r *http.Request, sensitive bool) (apitoken.Principal, string, bool) {
	principal, ok := s.ownerTokenWebPrincipal(w, r, sensitive)
	if !ok {
		return apitoken.Principal{}, "", false
	}
	id := httputil.PathTextValue(chi.URLParam(r, "token_id"))
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 {
		http.NotFound(w, r)
		return apitoken.Principal{}, "", false
	}
	return principal, parsed.String(), true
}

func (s *Server) ownerTokenWebRevealLinked(w http.ResponseWriter, r *http.Request) {
	principal, id, ok := s.ownerTokenWebLinkedID(w, r, true)
	if !ok {
		return
	}
	linked, err := s.tokenManager.ListLinked(r.Context(), principal)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	prefix := ""
	for _, item := range linked {
		if item.ID == id {
			prefix = item.Prefix
			break
		}
	}
	if prefix == "" {
		s.ownerTokenOperationError(w, r, apitoken.ErrInvalidToken)
		return
	}
	s.auditOwnerToken("token.revealed", principal.OwnerID, prefix, r)
	s.redirectOwnerTokenReveal(w, r, id, false, "")
}

func (s *Server) ownerTokenWebRotateLinked(w http.ResponseWriter, r *http.Request) {
	principal, id, ok := s.ownerTokenWebLinkedID(w, r, true)
	if !ok {
		return
	}
	issued, err := s.tokenManager.Rotate(r.Context(), principal, id)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.rotated", principal.OwnerID, issued.Prefix, r)
	s.redirectOwnerTokenReveal(w, r, id, false, "token-rotated")
}

func (s *Server) ownerTokenWebUpdateLinked(w http.ResponseWriter, r *http.Request) {
	principal, id, ok := s.ownerTokenWebLinkedID(w, r, false)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		if handler.IsRequestBodyTooLarge(err) {
			handler.SendRequestBodyTooLarge(w, r)
		} else {
			http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		}
		return
	}
	expires, err := ownerTokenExpiryFromForm(r)
	if err != nil {
		http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.invalid_input"), http.StatusBadRequest)
		return
	}
	if err := s.tokenManager.UpdateLinked(r.Context(), principal, id, httputil.FormTextValue(r, "name"), expires); err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	http.Redirect(w, r, urlvar.BuildPageURL(r, "/server/preferences/tokens")+"?notice=token-renamed#token-"+id, http.StatusSeeOther)
}

func (s *Server) ownerTokenWebRevokeLinked(w http.ResponseWriter, r *http.Request) {
	principal, id, ok := s.ownerTokenWebLinkedID(w, r, false)
	if !ok {
		return
	}
	var prefix string
	if linked, err := s.tokenManager.ListLinked(r.Context(), principal); err == nil {
		for _, item := range linked {
			if item.ID == id {
				prefix = item.Prefix
				break
			}
		}
	}
	if err := s.tokenManager.RevokeLinked(r.Context(), principal, id); err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.revoked", principal.OwnerID, prefix, r)
	s.setTokenRevocationClearSiteData(w, false)
	http.Redirect(w, r, urlvar.BuildPageURL(r, "/server/preferences/tokens")+"?notice=token-revoked#token-"+id, http.StatusSeeOther)
}

func (s *Server) ownerTokenRestore(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.tokenManager == nil {
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	if !s.allowStrictTokenAction(w, requestClientRateLimitIdentity(r)) {
		return
	}
	targetToken, currentToken, ok := s.ownerTokenRestoreForm(w, r)
	if !ok {
		return
	}
	result, err := s.restoreOwnerToken(r, targetToken, currentToken)
	var limitErr *apitoken.RestoreLinkedTokenLimitError
	limitExceeded := errors.As(err, &limitErr)
	status := "failure"
	if err == nil || limitExceeded {
		status = "success"
	}
	svcmetrics.RecordAuthAttempt(r, "owner_token", status)
	if limitExceeded {
		s.redirectOwnerTokenRestoreLimit(w, r, limitErr)
		return
	}
	if !s.ownerTokenRestoreSucceeded(w, r, result, err) {
		return
	}
	s.finishOwnerTokenRestore(w, r, targetToken, result)
}

func (s *Server) ownerTokenRestoreForm(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	if err := r.ParseForm(); err != nil {
		if handler.IsRequestBodyTooLarge(err) {
			handler.SendRequestBodyTooLarge(w, r)
		} else {
			handler.SendLocalizedError(w, r, "BAD_REQUEST", "error.invalid_input")
		}
		return "", "", false
	}
	targetToken := strings.TrimSpace(httputil.FormTextValue(r, "token"))
	currentToken := ""
	if cookie, err := r.Cookie(ownerTokenCookieName); err == nil {
		currentToken = cookie.Value
	}
	return targetToken, currentToken, true
}

func (s *Server) restoreOwnerToken(r *http.Request, targetToken, currentToken string) (apitoken.RestoreResult, error) {
	maxLinked := 25
	if s.appConfig != nil {
		maxLinked = s.appConfig.Server.Tokens.MaxLinked
	}
	return s.tokenManager.Restore(r.Context(), targetToken, currentToken, maxLinked)
}

func (s *Server) redirectOwnerTokenRestoreLimit(w http.ResponseWriter, r *http.Request, limitErr *apitoken.RestoreLinkedTokenLimitError) {
	query := url.Values{
		"notice": {"restore-limit"},
		"count":  {strconv.Itoa(limitErr.Count)},
		"limit":  {strconv.Itoa(limitErr.Limit)},
	}
	location := urlvar.BuildPageURL(r, "/server/preferences/tokens?"+query.Encode()+"#primary")
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func (s *Server) ownerTokenRestoreSucceeded(w http.ResponseWriter, r *http.Request, result apitoken.RestoreResult, err error) bool {
	if err == nil && result.Primary.Kind == "primary" {
		return true
	}
	if handler.SendDatabaseWriteError(w, r, err) {
		return false
	}
	handler.SendLocalizedError(w, r, "FORBIDDEN", "error.forbidden")
	return false
}

func (s *Server) finishOwnerTokenRestore(w http.ResponseWriter, r *http.Request, targetToken string, result apitoken.RestoreResult) {
	s.setOwnerTokenCookie(w, r, targetToken)
	s.auditOwnerToken("token.restored", result.Primary.OwnerID, result.Primary.Prefix, r)
	location := urlvar.BuildPageURL(r, "/server/preferences/tokens") + "#primary"
	if result.Merged {
		if s.logger != nil {
			s.logger.Audit("token.merged", result.Primary.OwnerID, "owner", urlvar.ClientLogLabel(r), "success", map[string]interface{}{
				"source_owner_id":     result.PreviousOwnerID,
				"target_owner_id":     result.Primary.OwnerID,
				"source_token_prefix": result.PreviousPrefix,
				"target_token_prefix": result.Primary.Prefix,
				"moved_linked_tokens": result.MovedLinkedTokens,
				"moved_resources":     result.MovedResources,
			})
		}
		query := url.Values{"notice": {"token-merged"}, "moved": {strconv.FormatInt(result.MovedResources, 10)}}
		location = urlvar.BuildPageURL(r, "/server/preferences/tokens?"+query.Encode()+"#primary")
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// ownerTokenWebIssuePrimary creates the visitor's first anonymous identity.
func (s *Server) ownerTokenWebIssuePrimary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowStrictTokenAction(w, requestClientRateLimitIdentity(r)) {
		return
	}
	if s.tokenManager == nil {
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	if cookie, err := r.Cookie(ownerTokenCookieName); err == nil {
		_, ownerErr := s.tokenManager.ValidateOnly(r.Context(), cookie.Value)
		status := "failure"
		if ownerErr == nil {
			status = "success"
		}
		svcmetrics.RecordAuthAttempt(r, "owner_token", status)
		if s.matchesOperatorToken(cookie.Value) || ownerErr == nil {
			handler.SendLocalizedError(w, r, "CONFLICT", "error.generic")
			return
		}
	}
	issued, err := s.tokenManager.IssuePrimary(r.Context())
	if err != nil {
		if handler.SendDatabaseWriteError(w, r, err) {
			return
		}
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	s.setOwnerTokenCookie(w, r, issued.Token)
	if s.logger != nil {
		s.logger.Audit("token.created", issued.OwnerID, "owner", urlvar.ClientLogLabel(r), "success", map[string]interface{}{
			"owner_id": issued.OwnerID, "token_prefix": issued.Prefix, "source": "issue",
		})
	}
	s.redirectOwnerTokenReveal(w, r, "", true, "token-created")
}

func (s *Server) ownerTokensAPIList(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenPrincipal(w, r)
	if !ok {
		return
	}
	primary, err := s.tokenManager.PrimaryMetadata(r.Context(), principal)
	if err != nil {
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	linked, err := s.tokenManager.ListLinked(r.Context(), principal)
	if err != nil {
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	items := make([]map[string]any, 0, len(linked))
	now := time.Now().Unix()
	for _, token := range linked {
		status := "active"
		if token.RevokedAt.Valid {
			status = "revoked"
		} else if token.ExpiresAt.Valid && token.ExpiresAt.Int64 <= now {
			status = "expired"
		}
		items = append(items, ownerTokenJSON(token.ID, token.Name, "linked", token.Scope, token.Prefix, token.Suffix, token.CreatedAt, token.LastUsed, token.ExpiresAt, status))
	}
	handler.SendOK(w, map[string]any{
		"primary": ownerTokenJSON(primary.ID, "", "primary", "global", primary.Prefix, primary.Suffix, primary.CreatedAt, primary.LastUsed, sql.NullInt64{}, "active"),
		"linked":  items, "max_linked": s.appConfig.Server.Tokens.MaxLinked,
	})
}

func ownerTokenJSON(id, name, kind, scope, prefix, suffix string, created int64, lastUsed, expires sql.NullInt64, status string) map[string]any {
	var lastUsedAt, expiresAt any
	var tokenName any = name
	if kind == "primary" {
		tokenName = nil
	}
	maskedPrefix := strings.SplitN(prefix, "_", 2)[0] + "_..."
	if lastUsed.Valid {
		lastUsedAt = time.Unix(lastUsed.Int64, 0).UTC().Format(time.RFC3339)
	}
	if expires.Valid {
		expiresAt = time.Unix(expires.Int64, 0).UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"id": id, "name": tokenName, "kind": kind, "scope": scope,
		"token_masked": maskedPrefix + suffix,
		"created_at":   time.Unix(created, 0).UTC().Format(time.RFC3339),
		"last_used_at": lastUsedAt, "expires_at": expiresAt, "status": status,
	}
}

func (s *Server) linkedTokenJSON(ctx context.Context, primary apitoken.Principal, id string) (map[string]any, error) {
	linked, err := s.tokenManager.ListLinked(ctx, primary)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	for _, token := range linked {
		if token.ID != id {
			continue
		}
		status := "active"
		if token.RevokedAt.Valid {
			status = "revoked"
		} else if token.ExpiresAt.Valid && token.ExpiresAt.Int64 <= now {
			status = "expired"
		}
		return ownerTokenJSON(token.ID, token.Name, "linked", token.Scope, token.Prefix, token.Suffix, token.CreatedAt, token.LastUsed, token.ExpiresAt, status), nil
	}
	return nil, apitoken.ErrInvalidToken
}

// ownerTokensAPIIssuePrimary issues a new anonymous primary token when the
// caller does not already hold a valid operator or owner credential.
func (s *Server) ownerTokensAPIIssuePrimary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowStrictTokenAction(w, requestClientRateLimitIdentity(r)) {
		return
	}

	if raw, ok := bearerToken(strings.TrimSpace(r.Header.Get("Authorization"))); ok {
		if s.matchesOperatorToken(raw) {
			svcmetrics.RecordAuthAttempt(r, "operator_token", "success")
			handler.SendLocalizedError(w, r, "CONFLICT", "error.generic")
			return
		}
		if s.tokenManager != nil {
			if _, err := s.tokenManager.ValidateOnly(r.Context(), raw); err == nil {
				svcmetrics.RecordAuthAttempt(r, "owner_token", "success")
				handler.SendLocalizedError(w, r, "CONFLICT", "error.generic")
				return
			}
			svcmetrics.RecordAuthAttempt(r, "owner_token", "failure")
		}
	}
	if s.tokenManager == nil {
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	issued, err := s.tokenManager.IssuePrimary(r.Context())
	if err != nil {
		if handler.SendDatabaseWriteError(w, r, err) {
			return
		}
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
		return
	}
	if s.logger != nil {
		s.logger.Audit("token.created", issued.OwnerID, "owner", urlvar.ClientLogLabel(r), "success", map[string]interface{}{
			"owner_id": issued.OwnerID, "token_prefix": issued.Prefix, "source": "issue",
		})
	}
	w.WriteHeader(http.StatusCreated)
	handler.SendOK(w, map[string]string{"owner_token": issued.Token})
}

func (s *Server) ownerTokensAPICreate(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenPrincipal(w, r, true)
	if !ok {
		return
	}
	input, expires, err := decodeOwnerTokenCreate(r)
	if err != nil {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	issued, err := s.tokenManager.CreateLinkedWithScope(r.Context(), principal, input.Name, input.Scope, expires, s.appConfig.Server.Tokens.MaxLinked)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.created", principal.OwnerID, issued.Prefix, r)
	w.WriteHeader(http.StatusCreated)
	createdAt := time.Now().UTC().Unix()
	var expiresAt sql.NullInt64
	if expires != nil {
		expiresAt = sql.NullInt64{Int64: *expires, Valid: true}
	}
	result := ownerTokenJSON(issued.TokenID, strings.TrimSpace(input.Name), "linked", input.Scope, issued.Prefix, issued.Token[len(issued.Token)-4:], createdAt, sql.NullInt64{}, expiresAt, "active")
	result["linked_token"] = issued.Token
	handler.SendOK(w, result)
}

type ownerTokenCreateInput struct {
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	Expires   string `json:"expires"`
	ExpiresOn string `json:"expires_on"`
}

func decodeOwnerTokenCreate(r *http.Request) (ownerTokenCreateInput, *int64, error) {
	var input ownerTokenCreateInput
	decoder := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return input, nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return input, nil, fmt.Errorf("unexpected trailing owner-token creation data")
	}
	if err := httputil.NormalizeTextFields(&input); err != nil {
		return input, nil, err
	}
	input.Name = strings.TrimSpace(input.Name)
	if len(input.Name) < 1 || len(input.Name) > 64 || (input.Expires != "" && input.ExpiresOn != "") {
		return input, nil, fmt.Errorf("invalid owner-token name or expiry")
	}
	if input.Scope == "" {
		input.Scope = "read-write"
	}
	if input.Scope != "read" && input.Scope != "read-write" {
		return input, nil, fmt.Errorf("invalid owner-token scope")
	}
	expires, err := parseOwnerTokenExpiry(input.Expires)
	if input.ExpiresOn != "" {
		expires, err = parseOwnerTokenDate(input.ExpiresOn)
	}
	if err != nil {
		return input, nil, err
	}
	return input, expires, nil
}

func (s *Server) ownerTokensAPIRevealPrimary(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenPrincipal(w, r, true)
	if !ok {
		return
	}
	token, err := s.tokenManager.Reveal(r.Context(), principal, principal.TokenID)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.revealed", principal.OwnerID, token[:12], r)
	handler.SendOK(w, map[string]string{"token": token})
}

func (s *Server) ownerTokensAPIRotatePrimary(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenPrincipal(w, r, true)
	if !ok {
		return
	}
	issued, err := s.tokenManager.Rotate(r.Context(), principal, principal.TokenID)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.rotated", principal.OwnerID, issued.Prefix, r)
	handler.SendOK(w, map[string]string{"token": issued.Token, "prefix": issued.Prefix})
}

func (s *Server) ownerTokensAPIRevokePrimary(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.ownerTokenPrincipal(w, r, true)
	if !ok {
		return
	}
	var input struct {
		Confirm string `json:"confirm"`
	}
	decoder := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	if err := httputil.NormalizeTextFields(&input); err != nil {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	counts, err := s.tokenManager.RevokePrimary(r.Context(), principal, input.Confirm)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	if s.logger != nil {
		s.logger.Audit("token.revoked", principal.OwnerID, "owner", urlvar.ClientLogLabel(r), "success", map[string]interface{}{
			"owner_id": principal.OwnerID, "token_prefix": counts.Prefix, "scope": "owner",
			"tokens": counts.Tokens, "resources": counts.Resources, "source": "api",
		})
	}
	s.setTokenRevocationClearSiteData(w, true)
	handler.SendOK(w, map[string]int64{"tokens": counts.Tokens, "resources": counts.Resources})
}

func (s *Server) ownerTokensAPIRevealLinked(w http.ResponseWriter, r *http.Request) {
	principal, id, ok := s.ownerTokenRequestID(w, r, true)
	if !ok {
		return
	}
	token, err := s.tokenManager.Reveal(r.Context(), principal, id)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.revealed", principal.OwnerID, token[:12], r)
	result, err := s.linkedTokenJSON(r.Context(), principal, id)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	result["linked_token"] = token
	handler.SendOK(w, result)
}

func (s *Server) ownerTokensAPIRotateLinked(w http.ResponseWriter, r *http.Request) {
	principal, id, ok := s.ownerTokenRequestID(w, r, true)
	if !ok {
		return
	}
	issued, err := s.tokenManager.Rotate(r.Context(), principal, id)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.rotated", principal.OwnerID, issued.Prefix, r)
	result, err := s.linkedTokenJSON(r.Context(), principal, id)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	result["linked_token"] = issued.Token
	handler.SendOK(w, result)
}

func (s *Server) ownerTokensAPIUpdateLinked(w http.ResponseWriter, r *http.Request) {
	principal, id, ok := s.ownerTokenRequestID(w, r)
	if !ok {
		return
	}
	input, err := decodeOwnerTokenUpdate(r)
	if err != nil {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	current, err := s.linkedTokenJSON(r.Context(), principal, id)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	name, expires, err := resolveOwnerTokenUpdate(input, current)
	if err != nil {
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
		return
	}
	if err := s.tokenManager.UpdateLinked(r.Context(), principal, id, name, expires); err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	result, err := s.linkedTokenJSON(r.Context(), principal, id)
	if err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	handler.SendOK(w, result)
}

type ownerTokenUpdateInput struct {
	Name      *string `json:"name"`
	Expires   *string `json:"expires"`
	ExpiresOn *string `json:"expires_on"`
}

func decodeOwnerTokenUpdate(r *http.Request) (*ownerTokenUpdateInput, error) {
	input := &ownerTokenUpdateInput{}
	decoder := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing owner-token update data")
	}
	if err := httputil.NormalizeTextFields(input); err != nil {
		return nil, err
	}
	if input.Expires != nil && input.ExpiresOn != nil {
		return nil, fmt.Errorf("expires and expires_on cannot be combined")
	}
	return input, nil
}

func resolveOwnerTokenUpdate(input *ownerTokenUpdateInput, current map[string]interface{}) (string, *int64, error) {
	name := current["name"].(string)
	if input.Name != nil {
		name = *input.Name
	}
	if len(strings.TrimSpace(name)) < 1 || len(strings.TrimSpace(name)) > 64 {
		return "", nil, fmt.Errorf("token name must be 1 to 64 characters")
	}
	var expires *int64
	if input.Expires != nil {
		parsed, err := parseOwnerTokenExpiry(*input.Expires)
		return name, parsed, err
	}
	if input.ExpiresOn != nil {
		parsed, err := parseOwnerTokenDate(*input.ExpiresOn)
		return name, parsed, err
	}
	if currentExpiry, ok := current["expires_at"].(string); ok {
		parsed, err := time.Parse(time.RFC3339, currentExpiry)
		if err != nil {
			return "", nil, err
		}
		value := parsed.Unix()
		expires = &value
	}
	return name, expires, nil
}

func (s *Server) ownerTokensAPIRevokeLinked(w http.ResponseWriter, r *http.Request) {
	principal, id, ok := s.ownerTokenRequestID(w, r)
	if !ok {
		return
	}
	prefix := ""
	if linked, err := s.tokenManager.ListLinked(r.Context(), principal); err == nil {
		for _, token := range linked {
			if token.ID == id {
				prefix = token.Prefix
				break
			}
		}
	}
	if err := s.tokenManager.RevokeLinked(r.Context(), principal, id); err != nil {
		s.ownerTokenOperationError(w, r, err)
		return
	}
	s.auditOwnerToken("token.revoked", principal.OwnerID, prefix, r)
	s.setTokenRevocationClearSiteData(w, false)
	handler.SendOK(w, map[string]string{"id": id, "status": "revoked"})
}

func (s *Server) ownerTokenRequestID(w http.ResponseWriter, r *http.Request, actionSensitive ...bool) (apitoken.Principal, string, bool) {
	principal, ok := s.ownerTokenPrincipal(w, r, actionSensitive...)
	if !ok {
		return apitoken.Principal{}, "", false
	}
	id := httputil.PathTextValue(chi.URLParam(r, "token_id"))
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 {
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
		return apitoken.Principal{}, "", false
	}
	return principal, parsed.String(), true
}

func (s *Server) ownerTokenOperationError(w http.ResponseWriter, r *http.Request, err error) {
	if handler.SendDatabaseWriteError(w, r, err) {
		return
	}
	switch {
	case errors.Is(err, apitoken.ErrManagementForbidden):
		handler.SendLocalizedError(w, r, "FORBIDDEN", "error.forbidden")
	case errors.Is(err, apitoken.ErrInvalidToken):
		handler.SendLocalizedError(w, r, "NOT_FOUND", "error.not_found")
	case errors.Is(err, apitoken.ErrLinkedTokenLimit), errors.Is(err, apitoken.ErrDuplicateTokenName):
		handler.SendLocalizedError(w, r, "CONFLICT", "error.generic")
	case errors.Is(err, apitoken.ErrInvalidConfirmation):
		handler.SendLocalizedError(w, r, "VALIDATION_FAILED", "error.invalid_input")
	default:
		handler.SendLocalizedError(w, r, "SERVER_ERROR", "error.server")
	}
}

func (s *Server) auditOwnerToken(event, ownerID, prefix string, r *http.Request) {
	if s.logger == nil {
		return
	}
	s.logger.Audit(event, ownerID, "owner", urlvar.ClientLogLabel(r), "success", map[string]interface{}{"owner_id": ownerID, "token_prefix": prefix})
}

func parseOwnerTokenExpiry(value string) (*int64, error) {
	switch value {
	case "", "never":
		return nil, nil
	case "7d", "30d", "90d", "1y":
		duration := map[string]time.Duration{"7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour, "1y": 365 * 24 * time.Hour}[value]
		expires := time.Now().Add(duration).Unix()
		return &expires, nil
	default:
		return parseOwnerTokenDate(value)
	}
}

func parseOwnerTokenDate(value string) (*int64, error) {
	date, err := time.Parse("2006-01-02", value)
	if err != nil {
		return nil, err
	}
	today := time.Now().UTC().Format("2006-01-02")
	if value < today {
		return nil, errors.New("expiry date must be today or later in UTC")
	}
	expires := date.UTC().Add(24 * time.Hour).Unix()
	return &expires, nil
}

func ownerTokenExpiryFromForm(r *http.Request) (*int64, error) {
	if preset := httputil.FormTextValue(r, "expires_preset"); preset != "" {
		if preset == "custom" {
			date := strings.TrimSpace(httputil.FormTextValue(r, "expires_date"))
			if date == "" {
				return nil, errors.New("custom expiry date is required")
			}
			return parseOwnerTokenExpiry(date)
		}
		return parseOwnerTokenExpiry(preset)
	}
	if date := strings.TrimSpace(httputil.FormTextValue(r, "expires_date")); date != "" {
		return parseOwnerTokenExpiry(date)
	}
	return parseOwnerTokenExpiry(httputil.FormTextValue(r, "expires"))
}
