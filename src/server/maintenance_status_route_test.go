// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStandaloneOperatorStatusRouteIsNotMounted(t *testing.T) {
	server := newTestServer(t)
	endpoint := server.appConfig.APIBasePath() + "/status"
	request := httptest.NewRequest(http.MethodGet, endpoint, nil)
	response := httptest.NewRecorder()
	server.router.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("standalone status endpoint = %d, want 404: %s", response.Code, response.Body.String())
	}
}
