// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWithPublicOfflineCacheEligibility(t *testing.T) {
	testCases := []struct {
		name       string
		method     string
		accept     string
		fetchMode  string
		fetchDest  string
		authorize  string
		cookie     string
		wantHeader bool
	}{
		{name: "public navigation", method: http.MethodGet, accept: "text/html", wantHeader: true},
		{name: "fetch document", method: http.MethodGet, fetchMode: "navigate", fetchDest: "document", wantHeader: true},
		{name: "non navigation", method: http.MethodGet, accept: "application/json"},
		{name: "post", method: http.MethodPost, accept: "text/html"},
		{name: "bearer credential", method: http.MethodGet, accept: "text/html", authorize: "Bearer secret"},
		{name: "owner cookie", method: http.MethodGet, accept: "text/html", cookie: "vidveil_owner_token_ab5213f6=secret"},
		{name: "session cookie", method: http.MethodGet, accept: "text/html", cookie: "vidveil_session=secret"},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			handlerCalled := false
			next := withPublicOfflineCache(func(w http.ResponseWriter, _ *http.Request) {
				handlerCalled = true
				w.WriteHeader(http.StatusOK)
			})
			request := httptest.NewRequest(testCase.method, "/server/about", nil)
			if testCase.accept != "" {
				request.Header.Set("Accept", testCase.accept)
			}
			if testCase.fetchMode != "" {
				request.Header.Set("Sec-Fetch-Mode", testCase.fetchMode)
			}
			if testCase.fetchDest != "" {
				request.Header.Set("Sec-Fetch-Dest", testCase.fetchDest)
			}
			if testCase.authorize != "" {
				request.Header.Set("Authorization", testCase.authorize)
			}
			if testCase.cookie != "" {
				request.Header.Set("Cookie", testCase.cookie)
			}
			response := httptest.NewRecorder()
			next(response, request)
			if !handlerCalled {
				t.Fatal("wrapped page handler was not called")
			}
			gotHeader := response.Header().Get("X-Offline-Cache") == "public"
			if gotHeader != testCase.wantHeader {
				t.Errorf("X-Offline-Cache public = %t, want %t", gotHeader, testCase.wantHeader)
			}
			if testCase.wantHeader {
				if got := response.Header().Get("Vary"); got != "Cookie, Accept-Language" {
					t.Errorf("Vary = %q, want Cookie, Accept-Language", got)
				}
				if got := response.Header().Get("Cache-Control"); got != "no-store" {
					t.Errorf("Cache-Control = %q, want no-store", got)
				}
			}
		})
	}
}
