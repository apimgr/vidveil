// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/mode"
	"github.com/go-chi/chi/v5"
)

func TestDebugComponentsRendersThemeAndDirectionGallery(t *testing.T) {
	s := newTestServer(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/debug/components", nil)
	s.handleDebugComponents(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("gallery status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	for _, want := range []string{
		`data-theme="dark" dir="ltr"`,
		`data-theme="dark" dir="rtl"`,
		`data-theme="light" dir="ltr"`,
		`data-theme="light" dir="rtl"`,
		`/debug/components?gallery=1&amp;theme=dark&amp;dir=ltr`,
		`Component gallery</h1>`,
	} {
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("gallery does not contain %q", want)
		}
	}
}

func TestDebugComponentsRendersSelectedThemeAndDirection(t *testing.T) {
	s := newTestServer(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/debug/components?gallery=1&theme=light&dir=rtl", nil)
	s.handleDebugComponents(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("gallery frame status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	for _, want := range []string{
		`<html lang="en" dir="rtl" class="theme-light" data-theme="light">`,
		`/static/css/common.css`,
		`/static/css/components.css`,
		`aria-invalid="true"`,
		`aria-busy="true"`,
		`aria-sort="ascending"`,
		`popovertarget="gallery-popover"`,
	} {
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("gallery frame does not contain %q", want)
		}
	}
}

func TestDebugError500UsesNormalThemedErrorRenderer(t *testing.T) {
	s := newTestServer(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/debug/error500", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	s.handleDebugError500(recorder, request)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("error trigger status = %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
	if !strings.Contains(recorder.Body.String(), "Server Error") || !strings.Contains(recorder.Body.String(), "theme-light") {
		t.Fatalf("error trigger did not use the themed error page: %s", recorder.Body.String())
	}
}

func TestDebugGalleryRoutesStayBehindOperatorAuthentication(t *testing.T) {
	wasEnabled := mode.IsDebugEnabled()
	mode.SetDebug(true)
	t.Cleanup(func() { mode.SetDebug(wasEnabled) })

	s := newTestServer(t)
	router := chi.NewRouter()
	s.registerDebugRoutes(router)

	for _, path := range []string{"/debug/components", "/debug/error500"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s status = %d, want %d", path, recorder.Code, http.StatusUnauthorized)
		}
	}
}
