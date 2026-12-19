// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestLocaleCatalogIsNotServedOverHTTP(t *testing.T) {
	router := chi.NewRouter()
	server := &Server{router: router}
	server.registerStaticAssetRoutes()
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/locales/fr.json", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("locale catalog status = %d, want 404", response.Code)
	}
}
