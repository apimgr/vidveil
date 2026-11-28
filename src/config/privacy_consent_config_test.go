// SPDX-License-Identifier: MIT
package config

import "testing"

func TestPrivacyConsentConfigDefaultsAndValidation(t *testing.T) {
	cfg := DefaultAppConfig()
	consent := &cfg.Server.Privacy.Consent
	if !consent.ShowUntilAcknowledged {
		t.Fatal("show_until_acknowledged default = false, want true")
	}
	if !consent.ShowPreferences {
		t.Fatal("show_preferences default = false, want true")
	}
	if consent.PreferencesText != "Manage Preferences" {
		t.Fatalf("preferences_text default = %q, want Manage Preferences", consent.PreferencesText)
	}

	consent.ShowUntilAcknowledged = false
	consent.ShowPreferences = false
	validateConfig(cfg)
	if !consent.ShowUntilAcknowledged {
		t.Error("validation did not restore show_until_acknowledged to true")
	}
	if consent.ShowPreferences {
		t.Error("validation changed the configurable show_preferences setting")
	}
}
