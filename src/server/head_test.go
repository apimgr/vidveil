// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/go-chi/chi/v5"
)

func TestHeadRoutingUsesGetHandlerWithoutBodyOrCookies(t *testing.T) {
	router := chi.NewRouter()
	s := &Server{router: router}
	router.Use(headResponseMiddleware)
	router.Use(s.headRoutingMiddleware)
	router.Get("/resource", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !httputil.IsHeadRequest(r) {
			t.Errorf("routed HEAD request = method %q, head marker %t", r.Method, httputil.IsHeadRequest(r))
		}
		w.Header().Set("Content-Type", "text/plain")
		http.SetCookie(w, &http.Cookie{Name: "refresh", Value: "token"})
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("representation"))
	})

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodHead, "/resource", nil))
	if response.Code != http.StatusAccepted || response.Body.Len() != 0 {
		t.Fatalf("HEAD response = status %d, body %q", response.Code, response.Body.String())
	}
	if response.Header().Get("Content-Type") != "text/plain" || response.Header().Get("Content-Length") != "" {
		t.Errorf("HEAD representation headers = %#v", response.Header())
	}
	if response.Header().Get("Set-Cookie") != "" {
		t.Errorf("HEAD response set a cookie: %q", response.Header().Get("Set-Cookie"))
	}
}
