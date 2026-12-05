// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestBuildCSPHeaderUpgradesInsecureRequestsOnlyForHTTPS(t *testing.T) {
	tests := []struct {
		name    string
		request string
		ssl     bool
		want    bool
	}{
		{name: "plain HTTP", request: "http://vidveil.example/", want: false},
		{name: "HTTPS request", request: "https://vidveil.example/", want: true},
		{name: "SSL enabled", request: "http://vidveil.example/", ssl: true, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Server{appConfig: &config.AppConfig{Server: config.ServerSettings{
				SSL: config.SSLConfig{Enabled: tt.ssl},
			}}}
			policy := s.buildCSPHeader(httptest.NewRequest("GET", tt.request, nil))
			if !strings.Contains(policy, "font-src 'self' data: https:") {
				t.Errorf("CSP font source policy is missing data: fonts: %q", policy)
			}
			got := strings.Contains(policy, "upgrade-insecure-requests;")
			if got != tt.want {
				t.Errorf("upgrade-insecure-requests present = %t, want %t; policy=%q", got, tt.want, policy)
			}
		})
	}
}

func TestBuildCSPHeaderLimitsThirdPartyScriptsToConfiguredAndConsentedProviders(t *testing.T) {
	s := &Server{appConfig: &config.AppConfig{
		Server: config.ServerSettings{
			Tracking: config.TrackingConfig{Type: "google", ID: "G-test"},
			Pages:    config.ServerPagesConfig{Contact: config.ServerContactPagesConfig{Captcha: "recaptcha"}},
		},
		Web: config.WebConfig{CSP: config.CSPConfig{
			ScriptSrcExtra:    "https://extra.example",
			ScriptSrcOverride: "'self' https://override.example",
		}},
	}}

	withoutConsent := s.buildCSPHeader(httptest.NewRequest("GET", "https://vidveil.example/server/about", nil))
	for _, forbidden := range []string{"www.googletagmanager.com", "www.google.com", "extra.example", "override.example"} {
		if strings.Contains(withoutConsent, forbidden) {
			t.Errorf("CSP includes %q without consent or on an unrelated page: %q", forbidden, withoutConsent)
		}
	}

	consentedRequest := httptest.NewRequest("GET", "https://vidveil.example/server/about", nil)
	consentedRequest.AddCookie(&http.Cookie{Name: "cookie_consent", Value: url.QueryEscape(`{"analytics":true}`)})
	consented := s.buildCSPHeader(consentedRequest)
	if !strings.Contains(consented, "https://www.googletagmanager.com") {
		t.Errorf("consented analytics provider is absent from CSP: %q", consented)
	}

	contact := s.buildCSPHeader(httptest.NewRequest("GET", "https://vidveil.example/server/contact", nil))
	if !strings.Contains(contact, "https://www.google.com") {
		t.Errorf("contact CAPTCHA provider is absent from contact CSP: %q", contact)
	}
	otherPage := s.buildCSPHeader(httptest.NewRequest("GET", "https://vidveil.example/server/help", nil))
	if strings.Contains(otherPage, "https://www.google.com") {
		t.Errorf("contact CAPTCHA provider appears on unrelated page: %q", otherPage)
	}
}

func TestBuildCSPHeaderAllowsOnlyNarrowScriptOverrides(t *testing.T) {
	for _, tt := range []struct {
		name     string
		override string
		want     string
	}{
		{name: "nonce hardening", override: "'self' 'nonce-{request_nonce}' 'strict-dynamic'", want: "'nonce-{request_nonce}'"},
		{name: "external source rejected", override: "'self' https://evil.example", want: "script-src 'self';"},
		{name: "unsafe inline rejected", override: "'self' 'unsafe-inline'", want: "script-src 'self';"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &Server{appConfig: &config.AppConfig{Web: config.WebConfig{CSP: config.CSPConfig{ScriptSrcOverride: tt.override}}}}
			policy := s.buildCSPHeader(httptest.NewRequest("GET", "https://vidveil.example/", nil))
			if !strings.Contains(policy, tt.want) {
				t.Errorf("script-src policy = %q, want substring %q", policy, tt.want)
			}
		})
	}
}
