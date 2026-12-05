package handler

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestStripExternalAnchorLinks(t *testing.T) {
	input := `<p><a href="https://outside.example/policy">Policy</a> <a href='//cdn.example/page'>Page</a> <a href="/local">Local</a></p>`
	got := stripExternalAnchorLinks(input)
	for _, want := range []string{"Policy", "Page", `<a href="/local">Local</a>`} {
		if !strings.Contains(got, want) {
			t.Errorf("stripped markup %q does not contain %q", got, want)
		}
	}
	for _, unwanted := range []string{"https://outside.example", "//cdn.example"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("stripped markup %q still contains external URL %q", got, unwanted)
		}
	}
}

func TestOperatorFooterConfiguredRequiresNonblankBody(t *testing.T) {
	cfg := &config.AppConfig{}
	cfg.Server.Branding.Content.Footer = config.BrandingPageContent{
		Format: "html",
		Body:   config.LocalizedContentBody{Text: " \n\t "},
	}
	request := httptest.NewRequest("GET", "/", nil)
	request = request.WithContext(contextWithOperatorConfig(request, cfg))
	if operatorContentConfigured(request, "footer") {
		t.Fatal("whitespace-only footer was reported as configured")
	}
	cfg.Server.Branding.Content.Footer.Body.Text = "<p>Custom</p>"
	request = httptest.NewRequest("GET", "/", nil)
	request = request.WithContext(contextWithOperatorConfig(request, cfg))
	if !operatorContentConfigured(request, "footer") {
		t.Fatal("non-empty footer was not reported as configured")
	}
}

func TestShiftOperatorHeadings(t *testing.T) {
	got := shiftOperatorHeadings(`<h1 id="main">Main</h1><h2>Section</h2><h5>Small</h5>`)
	for _, want := range []string{`<h3 id="main">Main</h3>`, `<h4>Section</h4>`, `<h6>Small</h6>`} {
		if !strings.Contains(got, want) {
			t.Errorf("shifted markup %q does not contain %q", got, want)
		}
	}
}
