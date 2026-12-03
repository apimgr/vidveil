// SPDX-License-Identifier: MIT
package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOfflineVariantUsesOnlyRenderedPreferences(t *testing.T) {
	request := httptest.NewRequest("GET", "/server/about", nil)
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: "analytics=true"})
	request.AddCookie(&http.Cookie{Name: "vidveil_owner_token_secret", Value: "private-token"})
	variant := offlineVariant("dark", "en", request)
	if !strings.HasPrefix(variant, "dark.en.") || len(strings.TrimPrefix(variant, "dark.en.")) != 64 {
		t.Fatalf("offline variant %q does not contain theme, locale, and a fixed-size consent digest", variant)
	}
	if strings.Contains(variant, "private-token") || strings.Contains(variant, "analytics=true") {
		t.Fatalf("offline variant exposed cookie data: %q", variant)
	}
	if got := offlineVariant("light", "en", request); got == variant {
		t.Fatal("theme change did not produce a distinct offline variant")
	}
	if got := offlineVariant("dark", "fr", request); got == variant {
		t.Fatal("locale change did not produce a distinct offline variant")
	}
	changedConsent := httptest.NewRequest("GET", "/server/about", nil)
	changedConsent.AddCookie(&http.Cookie{Name: "cookie_consent", Value: "analytics=false"})
	if got := offlineVariant("dark", "en", changedConsent); got == variant {
		t.Fatal("consent change did not produce a distinct offline variant")
	}
}
