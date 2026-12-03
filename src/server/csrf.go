// SPDX-License-Identifier: MIT
// CSRF middleware — double-submit cookie pattern per AI.md PART 16 → CSRF Protection.
//
// Token lifecycle:
//   - On each request, if no csrf_token cookie exists (or it is invalid), a new token
//     is generated and set as a SameSite=Strict, HttpOnly=false cookie.
//   - On POST/PUT/PATCH/DELETE: the cookie value is compared against the value in the
//     X-CSRF-Token header (or the csrf_token form field). Mismatch → 403 Forbidden.
//   - Bypass conditions (any one bypasses validation):
//   - Method is GET, HEAD, or OPTIONS
//   - Request targets an API route, or Authorization: Bearer … is present
//   - Request is a WebSocket upgrade
//   - Path matches an exempt_paths glob in config
//
// Cookie posture:
//   - csrf_token: SameSite=Strict, HttpOnly=false (form JS must read it), Secure per config
//   - session cookie: SameSite=Strict per AI.md PART 16 → Cookie Posture
package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/authpad"
	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/handler"
	mcpserver "github.com/apimgr/vidveil/src/server/mcp"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

// newCSRFMiddleware returns a middleware that implements the double-submit cookie
// pattern for CSRF protection per AI.md PART 16 → CSRF Protection.
func newCSRFMiddleware(cfg config.CSRFConfig, logger *logging.AppLogger, secretManager *secret.Manager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") || isMCPPath(r.URL.Path) || mcpserver.IsInternalDispatch(r.Context()) {
				next.ServeHTTP(w, r)
				return
			}
		if httputil.IsHeadRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
			if secretManager == nil {
				http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
				return
			}

			// Determine whether the Secure flag should be set on the CSRF cookie.
			secureCookie := csrfSecureFlag(cfg.Secure, r)

			// Read the existing CSRF cookie value (may be empty).
			existingToken := ""
			if c, err := r.Cookie(csrfTokenCookieName); err == nil {
				existingToken = c.Value
			}

			var csrfSecret []byte
			tokenValid := existingToken != ""
			{
				var err error
				csrfSecret, err = secretManager.Get(r.Context(), secret.CSRFTokenSecret)
				if err != nil {
					http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
					return
				}
				if tokenValid {
					ownerToken := csrfOwnerToken(r)
					tokenValid, err = secretManager.ValidateDerivedWithPrevious(r.Context(), secret.CSRFTokenSecret, func(key []byte) bool {
						return csrfSignedTokenValid(existingToken, key, ownerToken)
					})
					if err != nil {
						http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
						return
					}
				}
			}

			// Validate the token — only when all bypass conditions are absent.
			if !csrfBypass(cfg, r) {
				authStart := time.Now()
				if !tokenValid {
					authpad.Wait(authStart)
					csrfDeny(w, r, "token_absent", r.URL.Path, logger)
					return
				}
				// Accept token from header or form field (double-submit pattern).
				submitted := r.Header.Get(csrfTokenHeaderName)
				if submitted == "" {
					// r.FormValue self-dispatches to ParseMultipartForm (multipart
					// bodies, e.g. the favorites-import form) or ParseForm
					// (urlencoded bodies) as needed. It must NOT be preceded by an
					// explicit r.ParseForm() call — that would set r.Form from the
					// (empty) URL query alone and permanently block the multipart
					// fallback (FormValue only self-parses when r.Form == nil),
					// causing every multipart CSRF submission to be rejected.
					submitted = httputil.FormTextValue(r, csrfTokenCookieName)
				}
				// Constant-time comparison per AI.md PART 11 (CSRF tokens are credentials).
				if !csrfCanonicalToken(submitted) || !csrfCanonicalToken(existingToken) || subtle.ConstantTimeCompare([]byte(submitted), []byte(existingToken)) != 1 {
					authpad.Wait(authStart)
					csrfDeny(w, r, "token_mismatch", r.URL.Path, logger)
					return
				}
				authpad.Wait(authStart)
			}

			// Ensure a CSRF cookie is always present on the response.
			// Reissue when missing or revoked; otherwise keep the token stable.
			token := existingToken
			if !tokenValid && !httputil.IsHeadRequest(r) {
				token = csrfSignedTokenFrom(rand.Reader, csrfSecret, csrfOwnerToken(r))
				if token == "" {
					http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
					return
				}
				http.SetCookie(w, &http.Cookie{
					Name:  csrfTokenCookieName,
					Value: token,
					Path:  "/",
					// session-scoped (no persistent CSRF cookies)
					MaxAge: 0,
					Secure: secureCookie,
					// forms must read this value
					HttpOnly: false,
					SameSite: http.SameSiteStrictMode,
				})
			}

			// Store the token in the request context so templates can embed it.
			// Uses handler.CSRFTokenKey so the handler package can read it without
			// creating a circular import (server already imports handler).
			ctx := context.WithValue(r.Context(), handler.CSRFTokenKey, token)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// csrfBypass returns true when CSRF validation should be skipped for this request.
func csrfBypass(cfg config.CSRFConfig, r *http.Request) bool {
	// Safe methods never mutate state.
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if isMCPPath(r.URL.Path) {
		return true
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	if mcpserver.IsInternalDispatch(r.Context()) {
		return true
	}

	// Bearer callers authenticate via a credential, not ambient cookies.
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		return true
	}

	// WebSocket upgrade: auth happens at the connection level.
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return true
	}

	// Operator-declared exempt paths (OAuth callbacks, webhook receivers).
	for _, pattern := range cfg.ExemptPaths {
		if csrfPathMatches(pattern, r.URL.Path) {
			return true
		}
	}

	return false
}

func isMCPPath(path string) bool {
	if path == "/mcp" || path == "/api/mcp" {
		return true
	}
	parts := strings.Split(path, "/")
	if len(parts) != 5 || parts[1] != "api" || len(parts[2]) < 2 || parts[2][0] != 'v' || parts[3] != "server" || parts[4] != "mcp" {
		return false
	}
	for _, digit := range parts[2][1:] {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

// csrfPathMatches checks whether path matches the given glob pattern.
// Uses filepath.Match semantics; leading /api/{api_version}/ wildcards are honoured.
func csrfPathMatches(pattern, urlPath string) bool {
	matched, err := filepath.Match(pattern, urlPath)
	if err != nil {
		return false
	}
	return matched
}

// csrfDeny writes a 403 Forbidden with the canonical CSRF error body per PART 14
// and logs the failure to the security log per AI.md PART 11.
func csrfDeny(w http.ResponseWriter, r *http.Request, reason, endpoint string, logger *logging.AppLogger) {
	if logger != nil {
		clientIP := urlvar.ResolveClientIP(r)
		// Per AI.md PART 31, Tor requests key security-log entries on the
		// exported circuit ID (or the "tor" sentinel) instead of the Tor
		// daemon's loopback address.
		if urlvar.IsTorRequest(r) {
			clientIP = urlvar.TorClientLabel(r)
		}
		logger.Security("security.csrf_failure", clientIP, map[string]interface{}{
			"endpoint": endpoint,
			"method":   r.Method,
			"reason":   reason,
		})
	}
	const message = "CSRF token validation failed"
	accept := r.Header.Get("Accept")
	// Per AI.md PART 16 → CSRF Protection: JSON only for API/Bearer-style
	// clients; browser/frontend requests get content-negotiated text or HTML
	// instead of a raw JSON body (no-JS-first, PART 16).
	wantsJSON := strings.HasPrefix(r.URL.Path, "/api/") || strings.Contains(accept, "application/json")
	if wantsJSON {
		handler.WriteJSON(w, http.StatusForbidden, map[string]interface{}{
			"ok":      false,
			"error":   "CSRF_FAILED",
			"message": message,
		})
		return
	}
	if strings.Contains(accept, "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, "403 Forbidden: %s\n", message)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><title>403 Forbidden</title></head><body><h1>403 Forbidden</h1><p>%s</p></body></html>`, message)
}

const (
	csrfTokenCookieName = "csrf_token"
	csrfTokenHeaderName = "X-CSRF-Token"
	csrfTokenBytes      = 64
	csrfNonceBytes      = 32
	csrfDomainSeparator = "csrf-v1\x00"
)

func csrfOwnerToken(r *http.Request) string {
	cookie, err := r.Cookie(apitoken.OwnerCookieName)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func csrfSignedTokenFrom(random io.Reader, key []byte, ownerToken string) string {
	if len(key) == 0 {
		return ""
	}
	data := make([]byte, csrfTokenBytes)
	if _, err := io.ReadFull(random, data[:csrfNonceBytes]); err != nil {
		return ""
	}
	copy(data[csrfNonceBytes:], csrfTokenMAC(key, ownerToken, data[:csrfNonceBytes]))
	return base64.RawURLEncoding.EncodeToString(data)
}

func csrfSignedTokenValid(token string, key []byte, ownerToken string) bool {
	if len(key) == 0 || !csrfCanonicalToken(token) {
		return false
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(data) != csrfTokenBytes {
		return false
	}
	return subtle.ConstantTimeCompare(data[csrfNonceBytes:], csrfTokenMAC(key, ownerToken, data[:csrfNonceBytes])) == 1
}

func csrfCanonicalToken(token string) bool {
	if len(token) != 86 {
		return false
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	return err == nil && len(data) == csrfTokenBytes && base64.RawURLEncoding.EncodeToString(data) == token
}

func csrfTokenMAC(key []byte, ownerToken string, nonce []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(csrfDomainSeparator))
	for _, part := range [][]byte{[]byte(ownerToken), nonce} {
		var length [4]byte
		binary.BigEndian.PutUint32(length[:], uint32(len(part)))
		_, _ = mac.Write(length[:])
		_, _ = mac.Write(part)
	}
	return mac.Sum(nil)
}

// csrfSecureFlag resolves the CSRF cookie Secure flag from the "auto"|"true"|"false" config value.
func csrfSecureFlag(setting string, r *http.Request) bool {
	switch strings.ToLower(setting) {
	case "true":
		return true
	case "false":
		return false
	default:
		// "auto": set Secure when the request arrived over HTTPS.
		return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
	}
}
