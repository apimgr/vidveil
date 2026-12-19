package handler

import (
	"net/http/httptest"
	"testing"
)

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
