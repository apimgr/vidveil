package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestCSRFFieldRendersEscapedFirstControl(t *testing.T) {
	field := string(csrfField(`token"&<`))
	want := `<input type="hidden" name="csrf_token" value="token&#34;&amp;&lt;">`
	if field != want {
		t.Fatalf("csrfField() = %q, want %q", field, want)
	}
	if got := string(csrfField("")); got != "" {
		t.Fatalf("csrfField(empty) = %q, want empty", got)
	}
	if strings.Contains(field, "\n") {
		t.Fatalf("csrfField() contains a newline: %q", field)
	}
}

func TestCSRFErrorBackURLAcceptsOnlySameOriginReferer(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "https://example.test/server/preferences", nil)
	request.Header.Set("Referer", "https://example.test/server/preferences?section=privacy")
	if got := csrfErrorBackURL(request); got != "/server/preferences?section=privacy" {
		t.Fatalf("same-origin CSRF error back URL = %q", got)
	}
	request.Header.Set("Referer", "https://attacker.invalid/form")
	if got := csrfErrorBackURL(request); got != "/server/preferences" {
		t.Fatalf("foreign CSRF error back URL = %q, want request path", got)
	}
}

func TestRenderCSRFErrorProvidesRetryAndSafeReturnLink(t *testing.T) {
	for _, test := range []struct {
		name      string
		userAgent string
		accept    string
	}{
		{name: "browser", userAgent: "Mozilla/5.0", accept: "text/html"},
		{name: "no JavaScript browser", userAgent: "Lynx/2.9"},
	} {
		t.Run(test.name, func(t *testing.T) {
			setRealTemplatesFS(t)
			h := &SearchHandler{appConfig: config.DefaultAppConfig()}
			request := httptest.NewRequest(http.MethodPost, "http://example.test/server/preferences", nil)
			request.Header.Set("User-Agent", test.userAgent)
			request.Header.Set("Referer", "http://example.test/server/preferences?section=privacy")
			if test.accept != "" {
				request.Header.Set("Accept", test.accept)
			}
			response := httptest.NewRecorder()
			h.RenderErrorPage(response, request, http.StatusForbidden, "Forbidden", "CSRF token validation failed")
			body := response.Body.String()
			if response.Code != http.StatusForbidden || !strings.Contains(body, "Reload the page and submit the form again.") || !strings.Contains(body, `href="/server/preferences?section=privacy"`) {
				t.Fatalf("CSRF error response = %d %q", response.Code, body)
			}
			if strings.Contains(body, "<form") {
				t.Fatal("CSRF error page rendered a POST form without a validated token")
			}
		})
	}
}

func TestPageTemplatePaths(t *testing.T) {
	tests := []struct {
		name string
		want string
		ok   bool
	}{
		{name: "home", want: "template/page/index.tmpl", ok: true},
		{name: "nojs/favorites", want: "template/nojs/favorites.tmpl", ok: true},
		{name: "unknown", ok: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			file, name, ok := pageTemplatePaths(test.name)
			if file != test.want || name != test.name || ok != test.ok {
				t.Fatalf("pageTemplatePaths(%q) = (%q, %q, %t), want (%q, %q, %t)", test.name, file, name, ok, test.want, test.name, test.ok)
			}
		})
	}
}

func TestSelectedEngineParam(t *testing.T) {
	tests := []struct {
		name    string
		query   string
		parsed  []string
		engines []string
		want    string
	}{
		{name: "parsed bang engines", parsed: []string{"alpha", "beta"}, want: "alpha,beta"},
		{name: "explicit all engines", query: "?engines=", want: "__all__"},
		{name: "no explicit selection", want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/search"+test.query, nil)
			if got := selectedEngineParam(r, test.parsed, test.engines); got != test.want {
				t.Fatalf("selectedEngineParam() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestApplyHealthzStatusMode(t *testing.T) {
	var data HealthzHTMLData
	applyHealthzStatusMode(&data, "healthy", "production", "en")
	if data.StatusClass != "ok" || data.StatusText == "" || data.ModeDisplay != "Production" {
		t.Fatalf("unexpected healthy production presentation: %#v", data)
	}
}

func TestTrailingPerformerIndex(t *testing.T) {
	tests := []struct {
		name  string
		words []string
		want  int
	}{
		{name: "trailing performer phrase", words: []string{"teen", "@mia", "khalifa"}, want: 1},
		{name: "bang terminates performer mode", words: []string{"@mia", "!ph"}, want: -1},
		{name: "no performer token", words: []string{"teen", "search"}, want: -1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := trailingPerformerIndex(test.words); got != test.want {
				t.Fatalf("trailingPerformerIndex(%v) = %d, want %d", test.words, got, test.want)
			}
		})
	}
}

func TestWriteAutocompletePlain(t *testing.T) {
	response := httptest.NewRecorder()
	writeAutocompletePlain(response, "performer", "@mia kh", []string{"@Mia Khalifa"})
	want := "type: performer\nreplace: @mia kh\nsuggestions: 1\n---\n@Mia Khalifa\n"
	if got := response.Body.String(); got != want {
		t.Fatalf("writeAutocompletePlain() = %q, want %q", got, want)
	}
}
