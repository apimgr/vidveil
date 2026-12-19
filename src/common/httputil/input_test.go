// SPDX-License-Identifier: MIT
package httputil

import (
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestFormTextValuesTrimWhitespace(t *testing.T) {
	request := httptest.NewRequest("POST", "/?query=%20%20search%20", strings.NewReader("name=%20Alice%20"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := FormTextValue(request, "query"); got != "search" {
		t.Fatalf("FormTextValue(query) = %q, want trimmed value", got)
	}
	if got := PostFormTextValue(request, "name"); got != "Alice" {
		t.Fatalf("PostFormTextValue(name) = %q, want trimmed value", got)
	}
}

func TestNormalizeTextFieldsTrimsNestedText(t *testing.T) {
	type requestModel struct {
		Name  string            `json:"name"`
		Tags  []string          `json:"tags"`
		Prefs map[string]string `json:"prefs"`
	}
	input := requestModel{
		Name: "  Alice  ", Tags: []string{" one ", "two "},
		Prefs: map[string]string{"theme": " dark "},
	}
	if err := NormalizeTextFields(&input); err != nil {
		t.Fatalf("NormalizeTextFields: %v", err)
	}
	if input.Name != "Alice" || input.Tags[0] != "one" || input.Tags[1] != "two" || input.Prefs["theme"] != "dark" {
		t.Fatalf("text fields were not normalized: %#v", input)
	}
}

func TestNormalizeTextFieldsTrimsInterfaceValues(t *testing.T) {
	input := map[string]any{
		"name":   "  Alice  ",
		"nested": map[string]any{"label": " example "},
	}
	if err := NormalizeTextFields(&input); err != nil {
		t.Fatalf("NormalizeTextFields: %v", err)
	}
	nested, ok := input["nested"].(map[string]any)
	if !ok || input["name"] != "Alice" || nested["label"] != "example" {
		t.Fatalf("interface text fields were not normalized: %#v", input)
	}
}

func TestNormalizeTextFieldsRejectsSecretBoundaryWhitespace(t *testing.T) {
	input := struct {
		Token string `json:"token" secret:"true"`
	}{Token: " token "}
	if err := NormalizeTextFields(&input); !errors.Is(err, ErrSecretTextWhitespace) {
		t.Fatalf("NormalizeTextFields error = %v, want ErrSecretTextWhitespace", err)
	}
}

func TestSecretFormTextValueRejectsBoundaryWhitespace(t *testing.T) {
	request := httptest.NewRequest("POST", "/", strings.NewReader("password=%20secret"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if _, err := SecretFormTextValue(request, "password"); !errors.Is(err, ErrSecretTextWhitespace) {
		t.Fatalf("SecretFormTextValue error = %v, want ErrSecretTextWhitespace", err)
	}
}

func TestNormalizeTextFieldsRequiresPointer(t *testing.T) {
	if err := NormalizeTextFields(map[string]string{"key": "value"}); err == nil {
		t.Fatal("NormalizeTextFields accepted a non-pointer target")
	}
}

func TestFormTextValueUsesPostedValue(t *testing.T) {
	request := httptest.NewRequest("POST", "/", strings.NewReader(url.Values{"name": {"  Bob  "}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := FormTextValue(request, "name"); got != "Bob" {
		t.Fatalf("FormTextValue(name) = %q, want trimmed posted value", got)
	}
}

func TestQueryTextHelpersTrimParameters(t *testing.T) {
	request := httptest.NewRequest("GET", "/?name=%20Alice%20&tag=%20one%20&tag=two%20", nil)
	if got := QueryTextValue(request, "name"); got != "Alice" {
		t.Fatalf("QueryTextValue(name) = %q, want trimmed value", got)
	}
	if got, ok := QueryTextParameter(request, "tag"); !ok || len(got) != 2 || got[0] != "one" || got[1] != "two" {
		t.Fatalf("QueryTextParameter(tag) = %#v, %t, want trimmed values", got, ok)
	}
	if got := QueryTextParameters(request); got.Get("name") != "Alice" {
		t.Fatalf("QueryTextParameters(name) = %q, want trimmed value", got.Get("name"))
	}
}
