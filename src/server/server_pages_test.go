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
	"github.com/apimgr/vidveil/src/config"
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

func TestServerPage_AboutKeepsDBIPAttributionOnTor(t *testing.T) {
	s := newTestServerWithOptions(t, func(cfg *config.AppConfig) {
		cfg.Server.Tor.OnionAddress = "vidveil-example.onion"
	})
	req := httptest.NewRequest(http.MethodGet, "http://vidveil-example.onion/server/about", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rr := httptest.NewRecorder()
	s.router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /server/about on Tor: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), `<a href="https://db-ip.com/">IP Geolocation by DB-IP</a>`) {
		t.Fatal("GET /server/about on Tor omitted the required linked DB-IP attribution")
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
			Title         string `json:"title"`
			Description   string `json:"description"`
			LeadComponent string `json:"lead_component"`
			Sections      []any  `json:"sections"`
		} `json:"data"`
	}
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode homepage response: %v", err)
	}
	if !payload.OK || payload.Data.Title != i18n.Translate("es", "homepage.title") || payload.Data.Description != i18n.Translate("es", "homepage.description") || payload.Data.LeadComponent != "Search and suggestions" || payload.Data.Sections == nil || len(payload.Data.Sections) != 1 {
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
		`<main id="main-content" class="site-main page-home">`,
		`<div class="container stack">`,
		`<header class="page-header page-header--hero text-center stack">`,
		`<h1 class="page-title">` + payload.Data.Title + `</h1>`,
		`<p class="page-lead">` + payload.Data.Description + `</p>`,
		`class="search-form search-form--lead"`,
		`id="homepage-search-q"`,
		`class="search-form-row"`,
		`id="homepage-section-recent-searches"`,
		`data-home-history`,
		`name="q"`,
		`href="/static/css/common.css`,
		`href="/static/css/components.css`,
		`href="/static/css/public.css`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("GET /: homepage missing %q", expected)
		}
	}
	if strings.Contains(body, `class="section-card`) || strings.Contains(body, `homepage-section-title-recent-searches`) {
		t.Error("GET /: tool homepage wrapped a functional component in a card or heading")
	}
	for _, unwanted := range []string{"engine-stats", "bang-hint"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("GET /: homepage contains content outside its data contract: %q", unwanted)
		}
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
	for _, expected := range []string{
		`<main id="main-content" class="site-main page-home">`,
		`<header class="page-header page-header--hero text-center stack">`,
		`<h1 class="page-title">` + payload.Data.Title + `</h1>`,
		`<p class="page-lead">` + payload.Data.Description + `</p>`,
		`class="search-form search-form--lead"`,
		`id="homepage-search-q"`,
		`name="q"`,
	} {
		if !strings.Contains(noJSBody, expected) {
			t.Errorf("no-JavaScript homepage missing native search control %q", expected)
		}
	}
	for _, unwanted := range []string{"engine-stats", "bang-hint"} {
		if strings.Contains(noJSBody, unwanted) {
			t.Errorf("no-JavaScript homepage contains content outside its data contract: %q", unwanted)
		}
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
	for _, expected := range []string{
		`<section class="section-card install-card" id="install"`,
		`data-install-action hidden`,
		"Chrome and Edge:",
		"Safari on iOS:",
		"Safari on macOS:",
		"Firefox on Android:",
		"Firefox on desktop:",
		"There is no app store, no account, and no extra permission.",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("GET /server/help: missing install contract content %q", expected)
		}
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
