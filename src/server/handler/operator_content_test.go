package handler

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/markdown"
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

func TestRelevelOperatorHTMLHeadings(t *testing.T) {
	got := markdown.RelevelHTMLHeadings(`<h2 id="main">Main</h2>`)
	if !strings.Contains(got, `<h3 id="main">Main</h3>`) {
		t.Fatalf("shallowest HTML heading did not become h3: %q", got)
	}
	got = markdown.RelevelHTMLHeadings(`<h1>Main</h1><h4>Skipped</h4><h6>Capped</h6>`)
	for _, want := range []string{`<h3>Main</h3>`, `<h4>Skipped</h4>`, `<h5>Capped</h5>`} {
		if !strings.Contains(got, want) {
			t.Errorf("releveled markup %q does not contain %q", got, want)
		}
	}
}

func TestOperatorHTMLRelevelsAndSanitizesConfiguredFragment(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Branding.Content.About = config.BrandingPageContent{
		Format: "html",
		Body:   config.LocalizedContentBody{Text: `<h2>Main</h2><h5>Detail</h5><script>alert(1)</script>`},
	}
	request := httptest.NewRequest("GET", "/server/about", nil)
	request = request.WithContext(contextWithOperatorConfig(request, cfg))
	got := string(operatorHTML(request, "about"))
	for _, want := range []string{"<h3>Main</h3>", "<h4>Detail</h4>"} {
		if !strings.Contains(got, want) {
			t.Errorf("operator fragment %q does not contain %q", got, want)
		}
	}
	if strings.Contains(got, "<script") {
		t.Fatalf("operator fragment retained a script: %q", got)
	}
}
