// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/version"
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

func TestToastContainersAreNamedPoliteRegions(t *testing.T) {
	const productionAttributes = `id="toast-container" class="toast-container" role="region" aria-label="Notifications" aria-live="polite"`
	const componentContainer = `<div id="toast-container" class="toast-container" role="region" aria-label="{{ t "footer.notifications" }}" aria-live="polite">`
	const galleryExample = `<div class="toast-container" role="region" aria-label="Notifications" aria-live="polite">`
	s := newTestServer(t)

	pageRecorder := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	pageRequest.Header.Set("Accept", "text/html")
	pageRequest.Header.Set("User-Agent", "Mozilla/5.0")
	pageRequest.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
	s.router.ServeHTTP(pageRecorder, pageRequest)
	if pageRecorder.Code != http.StatusOK {
		t.Fatalf("about page status = %d, want %d", pageRecorder.Code, http.StatusOK)
	}
	if strings.Count(pageRecorder.Body.String(), `id="toast-container"`) != 1 || !strings.Contains(pageRecorder.Body.String(), productionAttributes) {
		t.Error("public page toast container must be a single named polite region")
	}

	galleryRecorder := httptest.NewRecorder()
	s.handleDebugComponents(galleryRecorder, httptest.NewRequest(http.MethodGet, "/debug/components?gallery=1&theme=dark&dir=ltr", nil))
	if galleryRecorder.Code != http.StatusOK {
		t.Fatalf("component gallery status = %d, want %d", galleryRecorder.Code, http.StatusOK)
	}
	if strings.Contains(galleryRecorder.Body.String(), `id="toast-container"`) || !strings.Contains(galleryRecorder.Body.String(), galleryExample) {
		t.Error("component gallery toast example must be a single named polite region")
	}

	componentTemplate, err := embeddedFS.ReadFile("template/component/toast.tmpl")
	if err != nil {
		t.Fatalf("read toast component template: %v", err)
	}
	if !strings.Contains(string(componentTemplate), componentContainer) {
		t.Error("toast component template must define the named polite region")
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
		`/static/css/common.css?v=` + version.AssetStamp(),
		`/static/css/components.css?v=` + version.AssetStamp(),
		`aria-invalid="true"`,
		`aria-busy="true"`,
		`aria-sort="ascending"`,
		`popovertarget="gallery-popover"`,
		`class="search-history is-visible"`,
		`id="recent-searches-gallery"`,
	} {
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("gallery frame does not contain %q", want)
		}
	}
}

func TestDebugComponentsUsesResolvedDocumentLanguage(t *testing.T) {
	s := newTestServer(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/debug/components?gallery=1&theme=light&dir=rtl", nil)
	request.Header.Set("Accept-Language", "ar")
	s.handleDebugComponents(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("gallery frame status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if !strings.Contains(recorder.Body.String(), `<html lang="ar" dir="rtl" class="theme-light"`) {
		t.Fatalf("gallery frame did not use the resolved language: %s", recorder.Body.String())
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
