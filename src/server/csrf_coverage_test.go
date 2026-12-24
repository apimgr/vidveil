// SPDX-License-Identifier: MIT
// AI.md PART 16 (CSRF Protection) / PART 14 (CSRF_FAILED): deterministic coverage
// for the CSRF middleware, its bypass logic, the token generator, and the
// Secure-flag resolver. All paths run without a server, root, or network.
package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/secret"
)

type failingCSRFReader struct{}

func (failingCSRFReader) Read([]byte) (int, error) { return 0, errors.New("random source unavailable") }

func csrfTestConfig() config.CSRFConfig {
	return config.CSRFConfig{
		Enabled:     true,
		Secure:      "auto",
		ExemptPaths: []string{"/api/v1/webhooks/*"},
	}
}

func csrfTestSecretManager(t *testing.T) *secret.Manager {
	t.Helper()
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = schema.Close() })
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager := secret.NewManager(schema.GetAppDatabase())
	if err := manager.EnsureSecrets(context.Background()); err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestCSRFSignedTokenHasCanonicalEncodingAndOwnerBinding(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	token := csrfSignedTokenFrom(strings.NewReader(strings.Repeat("x", 32)), key, "owner-a")
	if len(token) != 86 || !csrfCanonicalToken(token) || !csrfSignedTokenValid(token, key, "owner-a") {
		t.Fatalf("signed token is not a valid canonical 86-character token")
	}
	if csrfSignedTokenValid(token, key, "owner-b") || csrfSignedTokenValid(token, []byte(strings.Repeat("z", 32)), "owner-a") {
		t.Fatal("signed CSRF token validated outside its key and owner context")
	}
	data, _ := base64.RawURLEncoding.DecodeString(token)
	if len(data) != 64 {
		t.Fatalf("decoded token length = %d, want 64", len(data))
	}
}

func TestCSRFSignedTokenValidatesOnlyWithSigningSecret(t *testing.T) {
	key := []byte(strings.Repeat("k", 32))
	token := csrfSignedTokenFrom(strings.NewReader(strings.Repeat("x", 32)), key, "")
	if token == "" || !csrfSignedTokenValid(token, key, "") {
		t.Fatalf("signed CSRF token did not validate with its signing key")
	}
	if csrfSignedTokenValid(token, []byte(strings.Repeat("z", 32)), "") {
		t.Fatal("signed CSRF token validated with a different key")
	}
	if csrfSignedTokenValid(token+"x", key, "") {
		t.Fatal("tampered CSRF token validated")
	}
}

func TestCSRFSignedTokenFailsClosed(t *testing.T) {
	if token := csrfSignedTokenFrom(failingCSRFReader{}, []byte("key"), ""); token != "" {
		t.Fatalf("signed token = %q, want empty token when randomness fails", token)
	}
	if token := csrfSignedTokenFrom(strings.NewReader(strings.Repeat("x", 32)), nil, ""); token != "" {
		t.Fatalf("signed token = %q, want empty token without a key", token)
	}
}

func TestCSRFMiddlewareSignsAndReissuesTokensAfterSecretRotation(t *testing.T) {
	schema, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = schema.Close() }()
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	manager := secret.NewManager(schema.GetAppDatabase())
	if err := manager.EnsureSecrets(context.Background()); err != nil {
		t.Fatal(err)
	}
	middleware := newCSRFMiddleware(csrfTestConfig(), nil, manager)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	get := httptest.NewRecorder()
	middleware.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/", nil))
	cookie := get.Result().Cookies()[0]
	key, err := manager.Get(context.Background(), secret.CSRFTokenSecret)
	if err != nil {
		t.Fatal(err)
	}
	if !csrfSignedTokenValid(cookie.Value, key, "") {
		t.Fatal("middleware issued a CSRF token not signed by csrf_token_secret")
	}

	if err := manager.RotateImmediately(context.Background(), secret.CSRFTokenSecret); err != nil {
		t.Fatal(err)
	}
	post := httptest.NewRequest(http.MethodPost, "/", nil)
	post.AddCookie(cookie)
	post.Header.Set("X-CSRF-Token", cookie.Value)
	rejected := httptest.NewRecorder()
	middleware.ServeHTTP(rejected, post)
	if rejected.Code != http.StatusForbidden {
		t.Fatalf("POST with a revoked CSRF token status = %d, want 403", rejected.Code)
	}

	refresh := httptest.NewRequest(http.MethodGet, "/", nil)
	refresh.AddCookie(cookie)
	refreshed := httptest.NewRecorder()
	middleware.ServeHTTP(refreshed, refresh)
	newCookie := refreshed.Result().Cookies()[0]
	newKey, err := manager.Get(context.Background(), secret.CSRFTokenSecret)
	if err != nil {
		t.Fatal(err)
	}
	if newCookie.Value == cookie.Value || !csrfSignedTokenValid(newCookie.Value, newKey, "") {
		t.Fatal("GET did not replace the revoked CSRF cookie with a token signed by the current secret")
	}
}

func TestCSRFMiddlewareAcceptsXSRFTokenHeaderAlias(t *testing.T) {
	manager := csrfTestSecretManager(t)
	middleware := newCSRFMiddleware(csrfTestConfig(), nil, manager)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	get := httptest.NewRecorder()
	middleware.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/", nil))
	cookies := get.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("GET did not issue a CSRF cookie")
	}
	post := httptest.NewRequest(http.MethodPost, "/server/preferences", nil)
	post.AddCookie(cookies[0])
	post.Header.Set("X-XSRF-Token", cookies[0].Value)
	response := httptest.NewRecorder()
	middleware.ServeHTTP(response, post)
	if response.Code != http.StatusNoContent {
		t.Fatalf("POST with X-XSRF-Token status = %d, want %d", response.Code, http.StatusNoContent)
	}
}

// TestCsrfSecureFlag covers the true/false/auto branches, including both auto
// signals (TLS and X-Forwarded-Proto).
func TestCsrfSecureFlag(t *testing.T) {
	if !csrfSecureFlag("true", httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Error(`secure "true" should be true`)
	}
	if csrfSecureFlag("false", httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Error(`secure "false" should be false`)
	}
	// auto over plain HTTP -> false
	if csrfSecureFlag("auto", httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Error(`auto over http should be false`)
	}
	// auto with forwarded-proto https -> true
	rFwd := httptest.NewRequest(http.MethodGet, "/", nil)
	rFwd.RemoteAddr = "127.0.0.1:1234"
	rFwd.Header.Set("X-Forwarded-Proto", "https")
	if !csrfSecureFlag("auto", rFwd) {
		t.Error(`auto with X-Forwarded-Proto=https should be true`)
	}
	// A forwarded scheme from an untrusted peer is ignored.
	rSpoofed := httptest.NewRequest(http.MethodGet, "/", nil)
	rSpoofed.Header.Set("X-Forwarded-Proto", "https")
	if csrfSecureFlag("auto", rSpoofed) {
		t.Error("auto should ignore X-Forwarded-Proto from an untrusted peer")
	}
}

// TestCsrfBypass covers every bypass condition and the non-bypass fall-through.
func TestCsrfBypass(t *testing.T) {
	cfg := csrfTestConfig()

	// Only the four mutating methods enter CSRF validation.
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodConnect} {
		if !csrfBypass(cfg, httptest.NewRequest(m, "/x", nil)) {
			t.Errorf("method %s should bypass", m)
		}
	}

	// Bearer token bypasses.
	rB := httptest.NewRequest(http.MethodPost, "/x", nil)
	rB.Header.Set("Authorization", "Bearer abc")
	if !csrfBypass(cfg, rB) {
		t.Error("bearer auth should bypass")
	}

	// Backend API routes never use CSRF, including anonymous endpoints.
	rAPI := httptest.NewRequest(http.MethodPost, "/api/v1/favorites", nil)
	if !csrfBypass(cfg, rAPI) {
		t.Error("API routes should bypass CSRF")
	}
	// A non-Bearer token header is not an authentication or CSRF bypass.
	rA := httptest.NewRequest(http.MethodPost, "/x", nil)
	rA.Header.Set("X-API-Token", "tok")
	if csrfBypass(cfg, rA) {
		t.Error("X-API-Token should not bypass")
	}

	// WebSocket upgrade bypasses.
	rW := httptest.NewRequest(http.MethodPost, "/x", nil)
	rW.Header.Set("Upgrade", "websocket")
	if !csrfBypass(cfg, rW) {
		t.Error("websocket upgrade should bypass")
	}

	// Exempt path bypasses.
	rE := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/stripe", nil)
	if !csrfBypass(cfg, rE) {
		t.Error("exempt path should bypass")
	}

	// Each mutating frontend method enters CSRF validation unless another
	// bypass condition applies.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		r := httptest.NewRequest(method, "/settings", nil)
		if csrfBypass(cfg, r) {
			t.Errorf("non-exempt %s without a bypass condition should not bypass", method)
		}
	}
}

// TestCsrfMiddleware_SafeMethodSetsCookie verifies a GET request passes through
// and receives a fresh CSRF cookie.
func TestCsrfMiddleware_SafeMethodSetsCookie(t *testing.T) {
	mw := newCSRFMiddleware(csrfTestConfig(), nil, csrfTestSecretManager(t))
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	mw(next).ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Header().Get("Set-Cookie"), "csrf_token=") {
		t.Errorf("expected csrf_token cookie, got %q", w.Header().Get("Set-Cookie"))
	}
}

// TestCsrfMiddleware_PostTokenAbsentDenied verifies an authenticated POST with no
// CSRF cookie is denied with 403.
func TestCsrfMiddleware_PostTokenAbsentDenied(t *testing.T) {
	mw := newCSRFMiddleware(csrfTestConfig(), nil, csrfTestSecretManager(t))
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	r := httptest.NewRequest(http.MethodPost, "/settings", nil)
	w := httptest.NewRecorder()
	mw(next).ServeHTTP(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	if called {
		t.Error("next handler should not run on CSRF denial")
	}
}

// TestCsrfMiddleware_PostTokenMismatchDenied verifies a submitted token that does
// not match the cookie is denied.
func TestCsrfMiddleware_PostTokenMismatchDenied(t *testing.T) {
	mw := newCSRFMiddleware(csrfTestConfig(), nil, csrfTestSecretManager(t))
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	r := httptest.NewRequest(http.MethodPost, "/settings", nil)
	r.AddCookie(&http.Cookie{Name: "csrf_token", Value: "cookievalue"})
	r.Header.Set("X-CSRF-Token", "different")
	w := httptest.NewRecorder()
	mw(next).ServeHTTP(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
}

// TestCsrfMiddleware_PostTokenMatchAllowed verifies a matching header token passes
// validation and reaches the next handler.
func TestCsrfMiddleware_PostTokenMatchAllowed(t *testing.T) {
	manager := csrfTestSecretManager(t)
	mw := newCSRFMiddleware(csrfTestConfig(), nil, manager)
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	r := httptest.NewRequest(http.MethodPost, "/settings", nil)
	key, err := manager.Get(context.Background(), secret.CSRFTokenSecret)
	if err != nil {
		t.Fatal(err)
	}
	token := csrfSignedTokenFrom(strings.NewReader(strings.Repeat("x", 32)), key, "")
	r.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: token})
	r.Header.Set(csrfTokenHeaderName, token)
	w := httptest.NewRecorder()
	mw(next).ServeHTTP(w, r)

	if !called {
		t.Fatal("next handler should run when tokens match")
	}
	if w.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", w.Code)
	}
}

// TestCsrfMiddleware_PostTokenMatchViaForm verifies the form-field fallback path
// (no header, token supplied as a form value).
func TestCsrfMiddleware_PostTokenMatchViaForm(t *testing.T) {
	manager := csrfTestSecretManager(t)
	mw := newCSRFMiddleware(csrfTestConfig(), nil, manager)
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })
	key, err := manager.Get(context.Background(), secret.CSRFTokenSecret)
	if err != nil {
		t.Fatal(err)
	}
	token := csrfSignedTokenFrom(strings.NewReader(strings.Repeat("x", 32)), key, "")
	body := strings.NewReader("csrf_token=" + token)
	r := httptest.NewRequest(http.MethodPost, "/settings", body)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: token})
	w := httptest.NewRecorder()
	mw(next).ServeHTTP(w, r)

	if !called {
		t.Fatal("next handler should run when form token matches")
	}
}

func TestCsrfMiddleware_PostTokenMatchViaMultipartForm(t *testing.T) {
	manager := csrfTestSecretManager(t)
	mw := newCSRFMiddleware(csrfTestConfig(), nil, manager)
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart form: %v", err)
			return
		}
		if got := r.FormValue("csrf_token"); got == "" {
			t.Error("multipart csrf_token field is missing")
		}
		if _, _, err := r.FormFile("file"); err != nil {
			t.Errorf("multipart upload is missing: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	key, err := manager.Get(context.Background(), secret.CSRFTokenSecret)
	if err != nil {
		t.Fatal(err)
	}
	token := csrfSignedTokenFrom(strings.NewReader(strings.Repeat("x", 32)), key, "")
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("csrf_token", token); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("file", "favorites.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(`[]`)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/favorites/import", &body)
	r.Header.Set("Content-Type", writer.FormDataContentType())
	r.AddCookie(&http.Cookie{Name: csrfTokenCookieName, Value: token})
	w := httptest.NewRecorder()
	mw(next).ServeHTTP(w, r)
	if !called {
		t.Fatalf("multipart submission was rejected before its handler: status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Code != http.StatusNoContent {
		t.Errorf("status = %d, want 204", w.Code)
	}
}
