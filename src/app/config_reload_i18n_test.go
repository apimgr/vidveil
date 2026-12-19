// SPDX-License-Identifier: MIT
package app

import (
	"net/http/httptest"
	"testing"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/config"
)

func TestApplyReloadedLocaleConfigUpdatesConfiguredFallback(t *testing.T) {
	translator := i18n.GlobalTranslator()
	previousLocales := translator.AvailableLocales()
	previousFallback := translator.FallbackLocale()
	t.Cleanup(func() {
		translator.SetLocaleConfig(previousLocales, previousFallback)
	})

	appConfig := config.DefaultAppConfig()
	appConfig.Server.I18N = config.I18NConfig{
		DefaultLanguage:    "de",
		AvailableLanguages: []string{"en", "de"},
	}
	applyReloadedLocaleConfig(appConfig)

	request := httptest.NewRequest("GET", "/?lang=unsupported", nil)
	if got := translator.GetLocale(request); got != i18n.DefaultLocale {
		t.Fatalf("unsupported query locale resolved to %q, want English %q", got, i18n.DefaultLocale)
	}
	request = httptest.NewRequest("GET", "/", nil)
	request.Header.Set("Accept-Language", "unsupported")
	if got := translator.GetLocale(request); got != "de" {
		t.Fatalf("unsupported Accept-Language resolved to %q, want configured fallback de", got)
	}
}
