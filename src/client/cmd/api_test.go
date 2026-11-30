// SPDX-License-Identifier: MIT
package cmd

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactAPITokenFields(t *testing.T) {
	body, err := redactAPITokenFields([]byte(`{"data":{"owner_token":"own_secret","linked_token":"own_linked","operator_token":"adm_secret","nested":[{"owner_token":"own_nested"}]}}`))
	if err != nil {
		t.Fatalf("redactAPITokenFields(): %v", err)
	}
	if strings.Contains(string(body), "own_secret") || strings.Contains(string(body), "own_linked") || strings.Contains(string(body), "adm_secret") || strings.Contains(string(body), "own_nested") {
		t.Fatalf("redacted response includes a token: %s", body)
	}
	var response map[string]any
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decoding redacted response: %v", err)
	}
}

func TestSupportsAPIRequestBody(t *testing.T) {
	if supportsAPIRequestBody("GET") || supportsAPIRequestBody("HEAD") {
		t.Fatal("GET and HEAD should not accept request bodies")
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if !supportsAPIRequestBody(method) {
			t.Errorf("%s should accept a JSON body", method)
		}
	}
}
