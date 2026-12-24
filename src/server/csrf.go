// SPDX-License-Identifier: MIT
// CSRF middleware — double-submit cookie pattern per AI.md PART 16 → CSRF Protection.
//
// Token lifecycle:
//   - On each request, if no csrf_token cookie exists (or it is invalid), a new token
//     is generated and set as a SameSite=Strict, HttpOnly=false cookie.
//   - On POST/PUT/PATCH/DELETE: the cookie value is compared against the value in the
//     X-CSRF-Token header (or the csrf_token form field). Mismatch → 403 Forbidden.
//   - Bypass conditions (any one bypasses validation):
//   - Method is not POST, PUT, PATCH, or DELETE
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
func newCSRFMiddleware(cfg config.CSRFConfig, logger *logging.AppLogger, secretManager *secret.Manager, renderers ...func(http.ResponseWriter, *http.Request, int, string, string)) func(http.Handler) http.Handler {
	var renderErrorPage func(http.ResponseWriter, *http.Request, int, string, string)
	if len(renderers) > 0 {
		renderErrorPage = renderers[0]
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serveCSRFRequest(w, r, next, cfg, logger, secretManager, renderErrorPage)
		})
	}
}

type csrfCookieState struct {
	existingToken string
	secret        []byte
	valid         bool
	secureCookie  bool
}

func serveCSRFRequest(w http.ResponseWriter, r *http.Request, next http.Handler, cfg config.CSRFConfig, logger *logging.AppLogger, secretManager *secret.Manager, renderErrorPage func(http.ResponseWriter, *http.Request, int, string, string)) {
	if csrfRequestOutsideScope(r) {
		next.ServeHTTP(w, r)
		return
	}
	if httputil.IsHeadRequest(r) {
		serveCSRFHeadRequest(w, r, next)
		return
	}
	if secretManager == nil {
		writeCSRFInternalError(w, r)
		return
	}
	state, err := loadCSRFCookieState(r, cfg, secretManager)
	if err != nil {
		writeCSRFInternalError(w, r)
		return
	}
	if !csrfBypass(cfg, r) && !validateCSRFRequest(w, r, logger, state, renderErrorPage) {
		return
	}
	token, ok := issueCSRFCookie(w, r, state)
	if !ok {
		writeCSRFInternalError(w, r)
		return
	}
	ctx := context.WithValue(r.Context(), handler.CSRFTokenKey, token)
	next.ServeHTTP(w, r.WithContext(ctx))
}

func csrfRequestOutsideScope(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/") || isMCPPath(r.URL.Path) || mcpserver.IsInternalDispatch(r.Context())
}

func serveCSRFHeadRequest(w http.ResponseWriter, r *http.Request, next http.Handler) {
	// Keep rendered form lengths stable without issuing a credential.
	ctx := context.WithValue(r.Context(), handler.CSRFTokenKey, strings.Repeat("A", csrfTokenEncodedLen))
	next.ServeHTTP(w, r.WithContext(ctx))
}

func writeCSRFInternalError(w http.ResponseWriter, r *http.Request) {
	http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
}

func loadCSRFCookieState(r *http.Request, cfg config.CSRFConfig, secretManager *secret.Manager) (csrfCookieState, error) {
	state := csrfCookieState{secureCookie: csrfSecureFlag(cfg.Secure, r)}
	if cookie, err := r.Cookie(csrfTokenCookieName); err == nil {
		state.existingToken = cookie.Value
	}
	state.valid = state.existingToken != ""
	var err error
	state.secret, err = secretManager.Get(r.Context(), secret.CSRFTokenSecret)
	if err != nil || !state.valid {
		return state, err
	}
	ownerToken := csrfOwnerToken(r)
	state.valid, err = secretManager.ValidateDerivedWithPrevious(r.Context(), secret.CSRFTokenSecret, func(key []byte) bool {
		return csrfSignedTokenValid(state.existingToken, key, ownerToken)
	})
	return state, err
}

func validateCSRFRequest(w http.ResponseWriter, r *http.Request, logger *logging.AppLogger, state csrfCookieState, renderErrorPage func(http.ResponseWriter, *http.Request, int, string, string)) bool {
	authStart := time.Now()
	if !state.valid {
		authpad.Wait(authStart)
		csrfDeny(w, r, "token_absent", r.URL.Path, logger, renderErrorPage)
		return false
	}
	submittedHeaders := []string{r.Header.Get(csrfTokenHeaderName), r.Header.Get(csrfXSRFTokenHeaderName)}
	hasSubmittedHeader := false
	validSubmittedToken := true
	for _, submitted := range submittedHeaders {
		if submitted == "" {
			continue
		}
		hasSubmittedHeader = true
		validSubmittedToken = csrfTokensMatch(submitted, state.existingToken) && validSubmittedToken
	}
	if !hasSubmittedHeader {
		// FormTextValue parses multipart bodies itself; ParseForm first blocks its
		// multipart fallback when the request query is empty.
		submitted := httputil.FormTextValue(r, csrfTokenCookieName)
		validSubmittedToken = csrfTokensMatch(submitted, state.existingToken)
	}
	if !validSubmittedToken {
		authpad.Wait(authStart)
		csrfDeny(w, r, "token_mismatch", r.URL.Path, logger, renderErrorPage)
		return false
	}
	authpad.Wait(authStart)
	return true
}

func csrfTokensMatch(submitted, cookie string) bool {
	return csrfCanonicalToken(submitted) && csrfCanonicalToken(cookie) && subtle.ConstantTimeCompare([]byte(submitted), []byte(cookie)) == 1
}

func issueCSRFCookie(w http.ResponseWriter, r *http.Request, state csrfCookieState) (string, bool) {
	if state.valid || httputil.IsHeadRequest(r) {
		return state.existingToken, true
	}
	token := csrfSignedTokenFrom(rand.Reader, state.secret, csrfOwnerToken(r))
	if token == "" {
		return "", false
	}
	http.SetCookie(w, &http.Cookie{
		Name:     csrfTokenCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   0,
		Secure:   state.secureCookie,
		HttpOnly: false,
		SameSite: http.SameSiteStrictMode,
	})
	return token, true
}

// csrfBypass returns true when CSRF validation should be skipped for this request.
func csrfBypass(cfg config.CSRFConfig, r *http.Request) bool {
	// Only methods that can mutate frontend state require CSRF validation.
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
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
func csrfDeny(w http.ResponseWriter, r *http.Request, reason, endpoint string, logger *logging.AppLogger, renderers ...func(http.ResponseWriter, *http.Request, int, string, string)) {
	if logger != nil {
		clientIP := urlvar.ClientLogLabel(r)
		logger.Security("security.csrf_failure", clientIP, map[string]interface{}{
			"endpoint": endpoint,
			"method":   r.Method,
			"reason":   reason,
		})
	}
	const message = "CSRF token validation failed"
	var renderErrorPage func(http.ResponseWriter, *http.Request, int, string, string)
	if len(renderers) > 0 {
		renderErrorPage = renderers[0]
	}
	if strings.Contains(r.Header.Get("Accept"), "text/html") && renderErrorPage != nil {
		renderErrorPage(w, r, http.StatusForbidden, "Forbidden", message)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "text/plain") && !strings.Contains(r.Header.Get("Accept"), "application/json") {
		http.Error(w, message, http.StatusForbidden)
		return
	}
	handler.WriteJSON(w, http.StatusForbidden, map[string]interface{}{
		"ok":      false,
		"error":   "CSRF_FAILED",
		"message": message,
		"_debug": map[string]interface{}{
			"check":          reason,
			"endpoint":       endpoint,
			"method":         r.Method,
			"request_origin": r.Header.Get("Origin"),
			"request_host":   r.Host,
		},
	})
}

const (
	csrfTokenCookieName     = "csrf_token"
	csrfTokenHeaderName     = "X-CSRF-Token"
	csrfXSRFTokenHeaderName = "X-XSRF-Token"
	csrfTokenBytes          = 64
	csrfNonceBytes          = 32
	csrfTokenEncodedLen     = 86
	csrfDomainSeparator     = "csrf-v1\x00"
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
	if urlvar.IsI2PRequest(r) {
		return false
	}
	switch strings.ToLower(setting) {
	case "true":
		return true
	case "false":
		return false
	default:
		return urlvar.SecureCookieRequest(r)
	}
}
