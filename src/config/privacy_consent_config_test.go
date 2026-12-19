// SPDX-License-Identifier: MIT
package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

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
	if consent.PolicyVersion != "1" || consent.PolicyText != "Privacy Policy" || consent.PolicyURL != "/server/privacy" {
		t.Fatalf("consent policy defaults are incomplete: %+v", consent)
	}
	if consent.ButtonsAccept != "I Agree" || consent.ButtonsDecline != "Decline" {
		t.Fatalf("consent button defaults are incomplete: %+v", consent)
	}
	if !cfg.Server.Privacy.Cookies.PreferencesEnabled || !cfg.Server.Privacy.Cookies.AnalyticsEnabled {
		t.Fatalf("cookie category offer defaults are incorrect: %+v", cfg.Server.Privacy.Cookies)
	}
	if got := cfg.Server.Privacy.GetRetentionPeriod("en"); got == "" || got == "privacy.retention.period" {
		t.Fatalf("empty retention period did not resolve built-in text: %q", got)
	}
	consent.Message = ""
	consent.PolicyText = ""
	consent.ButtonsAccept = ""
	consent.ButtonsDecline = ""
	consent.PreferencesText = ""
	resolved := cfg.Server.Privacy.GetConsentBanner("en")
	if resolved.Message == "" || resolved.PolicyText == "" || resolved.AcceptText == "" || resolved.DeclineText == "" || resolved.PreferencesText == "" {
		t.Fatalf("empty consent text did not resolve locale defaults: %+v", resolved)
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
	if consent.PreferencesText != "" {
		t.Errorf("validation replaced empty localized preferences text: %q", consent.PreferencesText)
	}
}

func TestPrivacyRetentionPeriodSupportsLocalizedMap(t *testing.T) {
	cfg := DefaultAppConfig()
	cfg.Server.Privacy.Retention.Period = LocalizedContentBody{
		Values: map[string]string{"fr": "Texte français", "default": "Default text"},
	}
	if got := cfg.Server.Privacy.GetRetentionPeriod("fr"); got != "Texte français" {
		t.Fatalf("French retention text = %q", got)
	}
	if got := cfg.Server.Privacy.GetRetentionPeriod("de"); got != "Default text" {
		t.Fatalf("default retention text = %q", got)
	}
}

func TestPrivacySemanticLimitsRestoreDefaults(t *testing.T) {
	t.Run("consent text and policy fields", func(t *testing.T) {
		cfg := DefaultAppConfig()
		defaults := DefaultAppConfig()
		cfg.Server.Privacy.Consent.Message = strings.Repeat("x", 2001)
		cfg.Server.Privacy.Consent.PolicyText = strings.Repeat("x", 81)
		cfg.Server.Privacy.Consent.PolicyVersion = "invalid/1"
		cfg.Server.Privacy.Consent.PolicyURL = "//outside.example/privacy"
		validatePrivacyConfig(&cfg.Server.Privacy, defaults.Server.Privacy, cfg)
		if cfg.Server.Privacy.Consent.Message != defaults.Server.Privacy.Consent.Message ||
			cfg.Server.Privacy.Consent.PolicyText != defaults.Server.Privacy.Consent.PolicyText ||
			cfg.Server.Privacy.Consent.PolicyVersion != defaults.Server.Privacy.Consent.PolicyVersion ||
			cfg.Server.Privacy.Consent.PolicyURL != defaults.Server.Privacy.Consent.PolicyURL {
			t.Fatalf("invalid consent settings were not reset: %+v", cfg.Server.Privacy.Consent)
		}
	})
	t.Run("retention and sharing bounds", func(t *testing.T) {
		cfg := DefaultAppConfig()
		defaults := DefaultAppConfig()
		cfg.Server.Privacy.Retention.Period = LocalizedContentBody{Values: map[string]string{"fr": strings.Repeat("x", 2001)}}
		cfg.Server.Privacy.Data.Sharing[0].Data = strings.Repeat("x", 501)
		validatePrivacyConfig(&cfg.Server.Privacy, defaults.Server.Privacy, cfg)
		if cfg.Server.Privacy.Retention.Period.Values != nil || cfg.Server.Privacy.Retention.Period.Text != defaults.Server.Privacy.Retention.Period.Text {
			t.Fatalf("invalid retention period was not reset: %+v", cfg.Server.Privacy.Retention.Period)
		}
		if len(cfg.Server.Privacy.Data.Sharing) != len(defaults.Server.Privacy.Data.Sharing) {
			t.Fatalf("invalid sharing entries were not reset: %+v", cfg.Server.Privacy.Data.Sharing)
		}
	})
	t.Run("third party services", func(t *testing.T) {
		cfg := DefaultAppConfig()
		defaults := DefaultAppConfig()
		cfg.Server.Privacy.ThirdParty.Services = []ThirdPartyService{{Name: "Analytics", Purpose: "Metrics", DataSent: "Usage", PolicyURL: "http://example.test/privacy"}}
		validatePrivacyConfig(&cfg.Server.Privacy, defaults.Server.Privacy, cfg)
		if len(cfg.Server.Privacy.ThirdParty.Services) != 0 {
			t.Fatalf("invalid third-party services were not reset: %+v", cfg.Server.Privacy.ThirdParty.Services)
		}
	})
}

func TestPrivacySemanticInvalidValueFallsThroughToLowerLayer(t *testing.T) {
	var lower, layer yaml.Node
	if err := yaml.Unmarshal([]byte("privacy:\n  consent:\n    message: lower-priority message\n"), &lower); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte("privacy:\n  consent:\n    message: \""+strings.Repeat("x", 2001)+"\"\n"), &layer); err != nil {
		t.Fatal(err)
	}
	if err := discardInvalidConfigLayer(lower.Content[0], layer.Content[0], "server.d/20-privacy.yml", nil); err != nil {
		t.Fatalf("discard invalid privacy value: %v", err)
	}
	merged, err := cloneYAMLNode(lower.Content[0])
	if err != nil {
		t.Fatal(err)
	}
	mergeYAMLNodes(merged, layer.Content[0])
	data, err := yaml.Marshal(merged)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultAppConfig()
	if err := UnmarshalConfigYAML(data, cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Server.Privacy.Consent.Message; got != "lower-priority message" {
		t.Fatalf("privacy consent message = %q, want lower-priority value", got)
	}
}
