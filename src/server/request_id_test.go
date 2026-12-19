// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5/middleware"
)

func TestRequestIDMiddlewareValidatesPrecedenceAndPropagates(t *testing.T) {
	tests := []struct {
		name       string
		headers    map[string]string
		want       string
		wantSource string
	}{
		{name: "request ID wins", headers: map[string]string{"X-Request-ID": "550e8400-e29b-41d4-a716-446655440000", "X-Correlation-ID": "550e8400-e29b-41d4-a716-446655440001"}, want: "550e8400-e29b-41d4-a716-446655440000", wantSource: "X-Request-ID"},
		{name: "correlation fallback", headers: map[string]string{"X-Correlation-ID": "550e8400-e29b-41d4-a716-446655440001"}, want: "550e8400-e29b-41d4-a716-446655440001", wantSource: "X-Correlation-ID"},
		{name: "trace fallback", headers: map[string]string{"X-Trace-ID": "550e8400-e29b-41d4-a716-446655440002"}, want: "550e8400-e29b-41d4-a716-446655440002", wantSource: "X-Trace-ID"},
		{name: "invalid ID replaced", headers: map[string]string{"X-Request-ID": "invalid"}},
		{name: "missing ID generated"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var contextID string
			next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				contextID = middleware.GetReqID(r.Context())
			})
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			for name, value := range test.headers {
				request.Header.Set(name, value)
			}
			requestIDMiddleware(nil)(next).ServeHTTP(recorder, request)

			got := recorder.Header().Get("X-Request-ID")
			if got == "" || contextID != got {
				t.Fatalf("response ID %q and context ID %q must both be set and match", got, contextID)
			}
			if test.want != "" && got != test.want {
				t.Fatalf("request ID = %q, want %q", got, test.want)
			}
			if test.wantSource != "" && requestIDHeaderSource(request) != test.wantSource {
				t.Fatalf("request ID source = %q, want %q", requestIDHeaderSource(request), test.wantSource)
			}
			if test.want == "" && (len(got) != 36 || got[14] != '4') {
				t.Fatalf("generated request ID %q is not UUID v4", got)
			}
		})
	}
}
