// SPDX-License-Identifier: MIT
// AI.md PART 16: sitemap routes remain registered even when splitting is not needed.
package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestSitemapChildRouteIsRegisteredAndNotFoundWhenUnsplit(t *testing.T) {
	server := newTestServer(t)
	registered := false
	if err := chi.Walk(server.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet && normalizeContractRoute(route) == "/sitemap-{n}.xml" {
			registered = true
		}
		return nil
	}); err != nil {
		t.Fatalf("walk server routes: %v", err)
	}
	if !registered {
		t.Fatal("GET /sitemap-{n}.xml is not registered")
	}

	response := httptest.NewRecorder()
	server.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sitemap-1.xml", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("GET /sitemap-1.xml status = %d, want 404 while the sitemap is unsplit", response.Code)
	}
}
