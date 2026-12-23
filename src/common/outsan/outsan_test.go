// SPDX-License-Identifier: MIT
package outsan

import (
	"html/template"
	"strings"
	"testing"
)

func TestSanitize_RedactsSensitiveQueryParams(t *testing.T) {
	in := map[string]interface{}{
		"url": "https://example.com/reset?token=abc123&user=bob",
	}
	out := Sanitize(in, false).(map[string]interface{})
	got := out["url"].(string)
	if strings.Contains(got, "abc123") {
		t.Fatalf("expected token redacted, got %q", got)
	}
	if !strings.Contains(got, "user=bob") {
		t.Fatalf("expected non-sensitive param preserved, got %q", got)
	}
}

func TestRedactURL_RedactsCredentialsInRelativeRequestURI(t *testing.T) {
	got := RedactURL("/api/v1/debug?token=operator-secret&format=json")
	if strings.Contains(got, "operator-secret") {
		t.Fatalf("operator token leaked in redacted URI: %q", got)
	}
	if !strings.Contains(got, "format=json") {
		t.Fatalf("non-sensitive query parameter was lost: %q", got)
	}
}

func TestRedactURL_RemovesURLUserInfo(t *testing.T) {
	got := RedactURL("https://user:password@example.com/path?token=secret")
	if strings.Contains(got, "user") || strings.Contains(got, "password") || strings.Contains(got, "secret") {
		t.Fatalf("URL credentials leaked in redacted output: %q", got)
	}
	if !strings.Contains(got, "example.com/path") {
		t.Fatalf("safe URL components were lost: %q", got)
	}
}

func TestSanitize_StripsInternalIP(t *testing.T) {
	in := map[string]interface{}{
		"message": "connection failed to 10.0.0.5 during handshake",
	}
	out := Sanitize(in, false).(map[string]interface{})
	got := out["message"].(string)
	if strings.Contains(got, "10.0.0.5") {
		t.Fatalf("expected internal IP redacted, got %q", got)
	}
}

func TestSanitize_StripsInternalPath(t *testing.T) {
	in := map[string]interface{}{
		"message": "failed to open /etc/vidveil/server.yml: permission denied",
	}
	out := Sanitize(in, false).(map[string]interface{})
	got := out["message"].(string)
	if strings.Contains(got, "/etc/vidveil/server.yml") {
		t.Fatalf("expected filesystem path redacted, got %q", got)
	}
}

func TestSanitize_TruncatesMessageField(t *testing.T) {
	in := map[string]interface{}{
		"message": strings.Repeat("a", 500),
	}
	out := Sanitize(in, false).(map[string]interface{})
	got := out["message"].(string)
	if len([]rune(got)) > messageFieldLimit+1 {
		t.Fatalf("expected message truncated to %d runes, got %d", messageFieldLimit, len([]rune(got)))
	}
}

func TestSanitize_DoesNotTruncateOrdinaryLongContent(t *testing.T) {
	longTitle := strings.Repeat("b", 500)
	in := map[string]interface{}{
		"title": longTitle,
	}
	out := Sanitize(in, false).(map[string]interface{})
	got := out["title"].(string)
	if got != longTitle {
		t.Fatalf("expected ordinary long field untouched, got len %d want %d", len(got), len(longTitle))
	}
}

func TestSanitize_StripsDevOnlyFieldsInProduction(t *testing.T) {
	in := map[string]interface{}{
		"ok":           true,
		"_debug":       map[string]interface{}{"stack": "trace here"},
		"_internal_id": "private",
		"__schema":     map[string]interface{}{"queryType": "Query"},
		"__typename":   "Query",
	}
	out := Sanitize(in, true).(map[string]interface{})
	if _, ok := out["_debug"]; ok {
		t.Fatalf("expected _debug stripped in production, got %v", out)
	}
	if _, ok := out["_internal_id"]; ok {
		t.Fatalf("expected _internal_id stripped in production, got %v", out)
	}
	if out["__typename"] != "Query" || out["__schema"].(map[string]interface{})["queryType"] != "Query" {
		t.Fatalf("expected GraphQL introspection fields preserved in production, got %v", out)
	}
	out = Sanitize(in, false).(map[string]interface{})
	if _, ok := out["_debug"]; !ok {
		t.Fatalf("expected _debug preserved in dev mode, got %v", out)
	}
}

func TestSanitize_RecursesIntoArrays(t *testing.T) {
	in := map[string]interface{}{
		"data": []interface{}{
			map[string]interface{}{"url": "https://x/y?token=secret1"},
			map[string]interface{}{"url": "https://x/y?token=secret2"},
		},
	}
	out := Sanitize(in, false).(map[string]interface{})
	items := out["data"].([]interface{})
	for _, item := range items {
		u := item.(map[string]interface{})["url"].(string)
		if strings.Contains(u, "secret1") || strings.Contains(u, "secret2") {
			t.Fatalf("expected token redacted inside array element, got %q", u)
		}
	}
}

func TestSanitizeValue_PreservesTemplateTypesAndRedactsFields(t *testing.T) {
	type view struct {
		Message string        `json:"message"`
		URL     string        `json:"url"`
		Body    template.HTML `json:"body"`
		Debug   string        `json:"_debug,omitempty"`
		Private string        `json:"private" dev_only:"true"`
	}
	in := view{
		Message: "failed at /etc/vidveil/server.yml on 10.0.0.5",
		URL:     "https://example.test/watch?token=secret&video=1",
		Body:    template.HTML("<p>served from /var/lib/vidveil</p>"),
		Debug:   "internal trace",
		Private: "internal value",
	}
	out := SanitizeValue(in, false).(view)
	if strings.Contains(out.Message, "/etc/vidveil/server.yml") || strings.Contains(out.Message, "10.0.0.5") {
		t.Fatalf("message was not sanitized: %q", out.Message)
	}
	if strings.Contains(out.URL, "token=secret") || !strings.Contains(out.URL, "video=1") {
		t.Fatalf("URL was not sanitized: %q", out.URL)
	}
	if strings.Contains(string(out.Body), "/var/lib/vidveil") {
		t.Fatalf("template.HTML was not sanitized: %q", out.Body)
	}
	if out.Debug != "internal trace" {
		t.Fatalf("debug field changed outside production: %q", out.Debug)
	}
	prod := SanitizeValue(in, true).(view)
	if prod.Debug != "" || prod.Private != "" {
		t.Fatalf("production retained dev-only fields: %#v", prod)
	}
}
