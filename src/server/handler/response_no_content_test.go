// SPDX-License-Identifier: MIT
package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/apimgr/vidveil/src/common/apiroute"
)

func TestRouteResponseMiddlewareKeepsNoContentResponsesBodyless(t *testing.T) {
	route := apiroute.Route{OperationID: "testNoContent", Message: "Created successfully"}
	handler := RouteResponseMiddleware(route, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, accept := range []string{"application/json", "text/plain"} {
		t.Run(accept, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/test", nil)
			request.Header.Set("Accept", accept)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
				t.Fatalf("status/body = %d/%q, want 204 with no body", response.Code, response.Body.String())
			}
			if response.Header().Get("Content-Type") != "" || response.Header().Get("Content-Length") != "" {
				t.Fatalf("no-content headers include representation metadata: %#v", response.Header())
			}
		})
	}
}
