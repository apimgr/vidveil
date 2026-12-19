// SPDX-License-Identifier: MIT
package emailtemplates

import (
	"reflect"
	"strings"
	"testing"

	"github.com/apimgr/vidveil/src/common/i18n"
)

func TestEmbeddedTemplateInventoryIncludesMaintenanceNotifications(t *testing.T) {
	want := []string{
		"backup_complete",
		"backup_failed",
		"database_error",
		"database_recovered",
		"disk_low",
		"maintenance_entered",
		"maintenance_recovered",
		"scheduler_error",
		"security_alert",
		"security_report_ack",
		"security_report_status",
		"self_healing_exhausted",
		"shutdown",
		"ssl_expiring",
		"ssl_renewal_failed",
		"ssl_renewed",
		"startup",
		"test",
		"update_available",
		"update_failed",
		"update_installed",
		"update_staged",
	}
	if got := Names(); !reflect.DeepEqual(got, want) {
		t.Fatalf("embedded templates = %v, want AI.md inventory %v", got, want)
	}
}

func TestMaintenanceEmailDefaultsIncludeRequiredContext(t *testing.T) {
	for name, required := range map[string][]string{
		"maintenance_entered":    {"{reason}"},
		"maintenance_recovered":  {"{cause}", "{recovered_at}", "{status}"},
		"self_healing_exhausted": {"{reason}", "{attempts}"},
	} {
		bodyKey := "email.template." + name + ".body"
		body := i18n.Translate("en", bodyKey)
		if body == bodyKey {
			t.Fatalf("missing embedded English translation %s", bodyKey)
		}
		for _, variable := range required {
			if !strings.Contains(body, variable) {
				t.Errorf("%s is missing required variable %s", bodyKey, variable)
			}
		}
	}
}

func TestEmbeddedTemplateCopyResolvesThroughTranslationKeys(t *testing.T) {
	for _, name := range Names() {
		if name == "security_report_ack" || name == "security_report_status" {
			continue
		}
		content, err := Files.ReadFile(name + ".txt")
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(content), "Subject: {localized_subject}\n---\n{localized_body}") {
			t.Errorf("%s does not use resolved translation variables", name)
		}
		for _, part := range []string{"subject", "body"} {
			key := "email.template." + name + "." + part
			if value := i18n.Translate("en", key); value == key {
				t.Errorf("missing embedded English translation %s", key)
			}
		}
	}
}

func TestSSLTemplatesUsePublicAndCertificateDomainVariables(t *testing.T) {
	for name, required := range map[string][]string{
		"ssl_expiring.txt":       {"{fqdn}", "{certificate_domain}", "{expires_in}", "{expiry_date}"},
		"ssl_renewed.txt":        {"{fqdn}", "{certificate_domain}", "{valid_until}"},
		"ssl_renewal_failed.txt": {"{fqdn}", "{certificate_domain}", "{error}", "{expires_in}", "{expiry_date}", "{next_retry}"},
	} {
		bodyKey := "email.template." + strings.TrimSuffix(name, ".txt") + ".body"
		content := i18n.Translate("en", bodyKey)
		if content == bodyKey {
			t.Fatalf("missing default English body %s", bodyKey)
		}
		for _, variable := range required {
			if !strings.Contains(content, variable) {
				t.Errorf("%s missing %s", name, variable)
			}
		}
		if strings.Contains(content, "{domain}") {
			t.Errorf("%s uses deprecated ambiguous domain variable", name)
		}
	}
}

func TestAlertTranslationsRetainRequiredVariables(t *testing.T) {
	for name, required := range map[string][]string{
		"database_error":     {"{since}", "{error}"},
		"database_recovered": {"{duration}", "{replayed}", "{conflicts}"},
		"disk_low":           {"{path}", "{used_percent}", "{free}", "{threshold_percent}"},
	} {
		for _, part := range []string{"subject", "body"} {
			key := "email.template." + name + "." + part
			value := i18n.Translate("en", key)
			if value == key {
				t.Errorf("missing English translation %s", key)
				continue
			}
			if part == "body" {
				for _, variable := range required {
					if !strings.Contains(value, variable) {
						t.Errorf("%s is missing required variable %s", key, variable)
					}
				}
			}
		}
	}
}

func TestSecurityReportMaintainerEnvelopeIsLocalized(t *testing.T) {
	subject := i18n.TranslateFormat("en", "email.security_report_maintainer.subject", "severity", "high", "component", "API", "tracking_id", "sec_0123456789abcdef")
	for _, value := range []string{"high", "API", "sec_0123456789abcdef"} {
		if !strings.Contains(subject, value) {
			t.Errorf("localized maintainer subject %q is missing %q", subject, value)
		}
	}
	warning := i18n.Translate("en", "email.security_report_maintainer.aes_warning")
	if !strings.Contains(warning, "AES-256-GCM ciphertext") {
		t.Errorf("localized AES attachment warning is incomplete: %q", warning)
	}
}

func TestMaintenanceRecoveredTemplateIsEmbedded(t *testing.T) {
	content, err := Files.ReadFile("maintenance_recovered.txt")
	if err != nil {
		t.Fatalf("read maintenance recovery template: %v", err)
	}
	template := string(content)
	for _, required := range []string{
		"{localized_subject}",
		"{localized_body}",
	} {
		if !strings.Contains(template, required) {
			t.Errorf("maintenance recovery template missing %q", required)
		}
	}
	for _, required := range []string{
		"Maintenance Recovered - {app_name}",
		"{cause}",
		"{recovered_at}",
		"{status}",
	} {
		if !strings.Contains(i18n.Translate("en", "email.template.maintenance_recovered.subject"), required) && !strings.Contains(i18n.Translate("en", "email.template.maintenance_recovered.body"), required) {
			t.Errorf("English maintenance recovery translation missing %q", required)
		}
	}
}

func TestSecurityReportTemplatesAreEmbeddedAndContentSafe(t *testing.T) {
	for name, required := range map[string][]string{
		"security_report_ack.txt":    {"{ack_subject}", "{ack_intro}", "{tracking_id_label}", "{tracking_id}", "{status_url_label}", "{status_url}", "{status_page_notice}"},
		"security_report_status.txt": {"{tracking_id}", "{status}", "{cve_line}"},
	} {
		content, err := Files.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, variable := range required {
			if !strings.Contains(string(content), variable) {
				t.Errorf("%s missing %s", name, variable)
			}
		}
		if strings.Contains(strings.ToLower(string(content)), "report_body") || strings.Contains(strings.ToLower(string(content)), "researcher_comment") {
			t.Errorf("%s references confidential report content", name)
		}
	}
}
