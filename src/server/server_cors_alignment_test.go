// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
	"github.com/go-chi/chi/v5"
)

func TestCORSMiddlewareAddsDomainOriginsToExplicitList(t *testing.T) {
	t.Setenv("DOMAIN", "learned.example.com")
	s := &Server{appConfig: &config.AppConfig{Server: config.ServerSettings{CORS: config.CORSConfig{
		AllowedOrigins: []string{"https://listed.example.com"},
	}}}}
	req := httptest.NewRequest(http.MethodGet, "http://service.example.com/api/v1/search", nil)
	req.Header.Set("Origin", "https://learned.example.com")
	res := httptest.NewRecorder()
	s.corsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(res, req)
	if got := res.Header().Get("Access-Control-Allow-Origin"); got != "https://learned.example.com" {
		t.Fatalf("DOMAIN origin = %q, want https://learned.example.com", got)
	}
	if got := res.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("learned-origin credentials = %q, want true", got)
	}
}

func TestCORSMiddlewareUsesMethodsRegisteredForRoute(t *testing.T) {
	s := &Server{
		appConfig: &config.AppConfig{Server: config.ServerSettings{CORS: config.CORSConfig{AllowedOrigins: []string{"*"}}}},
		router:    chi.NewRouter(),
	}
	s.router.Get("/api/v1/search", func(http.ResponseWriter, *http.Request) {})
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/search", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", http.MethodGet)
	res := httptest.NewRecorder()
	s.corsMiddleware(s.router).ServeHTTP(res, req)
	if res.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want %d", res.Code, http.StatusNoContent)
	}
	methods := res.Header().Get("Access-Control-Allow-Methods")
	for _, want := range []string{"GET", "HEAD", "OPTIONS"} {
		if !strings.Contains(methods, want) {
			t.Errorf("preflight methods %q do not include %s", methods, want)
		}
	}
	for _, forbidden := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if strings.Contains(methods, forbidden) {
			t.Errorf("preflight methods %q unexpectedly include %s", methods, forbidden)
		}
	}
}

func TestCORSMiddlewareUnknownRoutePreflightReturns404WithoutCORSHeaders(t *testing.T) {
	s := &Server{
		appConfig: &config.AppConfig{Server: config.ServerSettings{CORS: config.CORSConfig{AllowedOrigins: []string{"*"}}}},
		router:    chi.NewRouter(),
	}
	s.router.Get("/api/v1/search", func(http.ResponseWriter, *http.Request) {})
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/missing", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", http.MethodGet)
	res := httptest.NewRecorder()
	s.corsMiddleware(s.router).ServeHTTP(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatalf("unknown route preflight status = %d, want %d", res.Code, http.StatusNotFound)
	}
	for _, header := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Methods", "Access-Control-Allow-Headers"} {
		if got := res.Header().Get(header); got != "" {
			t.Errorf("unknown route preflight %s = %q, want no CORS header", header, got)
		}
	}
}
