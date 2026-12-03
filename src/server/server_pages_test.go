// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for /server/about, /server/privacy, /server/contact page routes.
// These hit the renderServerTemplate main body (lines 90-125 of handler/server.go).
package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/i18n"
)

func TestServerPage_About_Returns200(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("GET /server/about: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
	ct := rr.Header().Get("Content-Type")
	if !strings.Contains(ct, "text/html") {
		t.Errorf("GET /server/about: Content-Type=%q want text/html", ct)
	}
	for _, expected := range []string{
		`<a href="https://db-ip.com/">IP Geolocation by DB-IP</a>`,
	} {
		if !strings.Contains(rr.Body.String(), expected) {
			t.Errorf("GET /server/about: missing required attribution %q", expected)
		}
	}
}

func TestHomepageAPIAndHTMLShareCanonicalContent(t *testing.T) {
	s := newTestServer(t)

	apiResponse := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/homepage?lang=es", nil)
	apiRequest.Header.Set("Accept", "application/json")
	s.router.ServeHTTP(apiResponse, apiRequest)
	if apiResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/homepage: status=%d body=%s", apiResponse.Code, apiResponse.Body.String())
	}
	var payload struct {
		OK   bool `json:"ok"`
		Data struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			Sections    []any  `json:"sections"`
		} `json:"data"`
	}
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode homepage response: %v", err)
	}
	if !payload.OK || payload.Data.Title != "vidveil" || payload.Data.Description != i18n.Translate("es", "homepage.description") || payload.Data.Sections == nil || len(payload.Data.Sections) != 0 {
		t.Fatalf("homepage API data = %+v, want the canonical default model", payload.Data)
	}

	pageResponse := httptest.NewRecorder()
	pageRequest := httptest.NewRequest(http.MethodGet, "/?lang=es", nil)
	pageRequest.Header.Set("Accept", "text/html")
	pageRequest.Header.Set("User-Agent", "Mozilla/5.0")
	pageRequest.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
	s.router.ServeHTTP(pageResponse, pageRequest)
	if pageResponse.Code != http.StatusOK {
		t.Fatalf("GET /: status=%d body=%s", pageResponse.Code, pageResponse.Body.String())
	}
	body := pageResponse.Body.String()
	for _, expected := range []string{
		`<main class="page-home container" id="main-content" role="main">`,
		`<h1 class="page-title home-title">` + i18n.Translate("es", "nav.home") + `</h1>`,
		`<p class="tagline home-description">` + payload.Data.Description + `</p>`,
		`<form action="/search" method="get"`,
		`name="q"`,
		`role="group" aria-label="` + i18n.Translate("es", "a11y.service_stats") + `"`,
		`href="/static/css/common.css`,
		`href="/static/css/components.css`,
		`href="/static/css/public.css`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("GET /: homepage missing %q", expected)
		}
	}
	if strings.Contains(body, `<p class="tagline home-description"></p>`) || strings.Contains(body, `class="engine-stats" role="contentinfo"`) {
		t.Error("GET /: empty description or nested contentinfo landmark was rendered")
	}

	noJSResponse := httptest.NewRecorder()
	noJSRequest := httptest.NewRequest(http.MethodGet, "/?lang=es", nil)
	noJSRequest.Header.Set("Accept", "text/html")
	noJSRequest.Header.Set("User-Agent", "Lynx/2.9.2")
	noJSRequest.AddCookie(&http.Cookie{Name: "age_verified", Value: "1"})
	s.router.ServeHTTP(noJSResponse, noJSRequest)
	if noJSResponse.Code != http.StatusOK {
		t.Fatalf("GET / as text browser: status=%d body=%s", noJSResponse.Code, noJSResponse.Body.String())
	}
	noJSBody := noJSResponse.Body.String()
	for _, expected := range []string{`id="filter-duration"`, `id="filter-quality"`, `id="filter-sort"`, `id="filter-engines"`} {
		if !strings.Contains(noJSBody, expected) {
			t.Errorf("no-JavaScript homepage missing native search control %q", expected)
		}
	}
	if strings.Contains(noJSBody, `class="engine-stats" role="contentinfo"`) || strings.Contains(noJSBody, `<p class="home-description"></p>`) {
		t.Error("no-JavaScript homepage rendered an empty description or nested contentinfo landmark")
	}
}

func TestServerPage_Privacy_Returns200(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/privacy", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("GET /server/privacy: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
}

func TestServerPage_Help_UsesCurrentProjectGuidance(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/help", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /server/help: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, "Preferences are stored in browser cookies") {
		t.Error("GET /server/help: missing accurate browser preference storage guidance")
	}
	if strings.Contains(body, "example.com/thumb.jpg") {
		t.Error("GET /server/help: contains a generic thumbnail proxy URL")
	}
}

func TestServerPage_Contact_Returns200(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/contact", nil)
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("GET /server/contact: status=%d want 200; body=%s", rr.Code, rr.Body.String())
	}
}
