// SPDX-License-Identifier: MIT
package apitoken

import (
	"strings"
	"testing"
)

func TestEncryptDecryptToken(t *testing.T) {
	key := strings.Repeat("04", 32)
	token := "own_" + strings.Repeat("a", 32)
	stored, err := EncryptToken(key, token)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, token) {
		t.Fatal("encrypted token contains plaintext")
	}
	got, err := DecryptToken(key, stored)
	if err != nil {
		t.Fatal(err)
	}
	if got != token {
		t.Fatalf("DecryptToken() = %q, want original token", got)
	}
	if _, err := DecryptToken(strings.Repeat("05", 32), stored); err == nil {
		t.Fatal("DecryptToken() accepted the wrong key")
	}
}
