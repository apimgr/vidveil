// SPDX-License-Identifier: MIT
// AI.md PART 28: Coverage tests for sendEmail, sendTLS, and autodetectSMTP.
// All tests target early-error / connection-refused paths — no real SMTP server needed.
package email

import (
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestTransportAvailabilityIsServiceOwned(t *testing.T) {
	service := NewEmailService(config.DefaultAppConfig())
	if service.TransportAvailable() {
		t.Fatal("new email service reports transport available before an SMTP test")
	}
	service.SetTransportAvailable(true)
	if !service.TransportAvailable() {
		t.Fatal("email service did not retain successful SMTP availability")
	}
	service.SetTransportAvailable(false)
	if service.TransportAvailable() {
		t.Fatal("email service did not clear SMTP availability after a failed test")
	}
}

func TestOperatorEventEmailDefaultsAndOverrides(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	service := NewEmailService(appConfig)
	service.SetTransportAvailable(true)
	for name, want := range map[string]bool{
		"backup_complete":  false,
		"backup_failed":    true,
		"ssl_renewed":      false,
		"startup":          false,
		"shutdown":         false,
		"security_alert":   true,
		"scheduler_error":  true,
		"update_available": false,
		"update_installed": true,
	} {
		if got := service.eventEmailEnabled(name, nil); got != want {
			t.Errorf("eventEmailEnabled(%q) = %t, want %t", name, got, want)
		}
	}
	if !service.eventEmailEnabled("security_alert", map[string]string{"event": "Security issue"}) {
		t.Fatal("generic security alert ignored the default-on security_alert switch")
	}
	if err := service.Send("backup_complete", "admin@example.test", nil); err != nil {
		t.Fatalf("disabled backup_complete email attempted delivery: %v", err)
	}
	appConfig.Server.Notifications.Email.Events.SecurityAlert = false
	if !service.eventEmailEnabled("security_alert", map[string]string{"event": "Abuse Detection"}) {
		t.Fatal("automatic abuse-detection email was suppressed by the security_alert switch")
	}
	if service.eventEmailEnabled("security_alert", map[string]string{"event": "IP blocked"}) {
		t.Fatal("IP-block email ignored the default-off ip_blocked switch")
	}
	appConfig.Server.Notifications.Email.Events.SSLRenewed = true
	if !service.eventEmailEnabled("ssl_renewed", nil) {
		t.Fatal("SSL-renewed email did not honor explicit enablement")
	}
	appConfig.Server.Notifications.Email.Events.IPBlocked = true
	if !service.eventEmailEnabled("security_alert", map[string]string{"event": "IP blocked"}) {
		t.Fatal("IP-block email did not honor explicit ip_blocked enablement")
	}
}

func TestRuntimeSMTPOverridesEmptyConfigWithoutPersisting(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	t.Setenv("SMTP_PORT", "")
	t.Setenv("SMTP_TLS", "")
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = ""
	service := NewEmailService(appCfg)
	service.SetRuntimeSMTP("relay.internal", 2525)

	host, port, _, _, _, _, _ := service.effectiveEmailConfig()
	if host != "relay.internal" || port != 2525 {
		t.Fatalf("runtime SMTP = %s:%d, want relay.internal:2525", host, port)
	}
	if appCfg.Server.Notifications.Email.SMTP.Host != "" {
		t.Fatal("runtime SMTP discovery changed the configured host")
	}
}

func TestEmailGlobalIdentityUsesDetectedDomain(t *testing.T) {
	t.Setenv("DOMAIN", "mail.example.test")
	appCfg := config.DefaultAppConfig()
	appCfg.Server.FQDN = "stale-config.example.test"
	appCfg.Server.Port = "80"
	service := NewEmailService(appCfg)

	vars := service.getGlobalVars()
	if vars["fqdn"] != "mail.example.test" {
		t.Fatalf("email fqdn = %q, want detected DOMAIN", vars["fqdn"])
	}
	if vars["app_url"] != "http://mail.example.test" {
		t.Fatalf("email app_url = %q, want detected public URL", vars["app_url"])
	}
	_, _, _, _, from, _, _ := service.effectiveEmailConfig()
	if from != "no-reply@mail.example.test" {
		t.Fatalf("default sender = %q, want detected FQDN", from)
	}
}

// ── sendEmail — "no SMTP host configured, autodetect fails" early-return ─────

func TestSendEmail_NoHostAutodetectFails_ReturnsError(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = ""
	appCfg.Server.FQDN = "127.0.0.1"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)
	err := s.sendEmail("to@example.com", "subject", "body")
	if err == nil {
		t.Error("sendEmail(no host, autodetect fails): expected error, got nil")
	}
}

// ── sendEmail — host empty → autodetect runs but port 1 is unreachable ───────

func TestSendEmail_AutodetectNoReachableHost(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = ""
	appCfg.Server.FQDN = "127.0.0.1"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.sendEmail("to@example.com", "subject", "body")
	if err == nil {
		t.Error("sendEmail(autodetect, no reachable host): expected error, got nil")
	}
}

// ── sendEmail — STARTTLS path, connection refused (covers smtp.SendMail call) ─

func TestSendEmail_StarttlsConnRefused(t *testing.T) {
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	appCfg.Server.Notifications.Email.SMTP.Port = 1
	appCfg.Server.Notifications.Email.SMTP.TLS = "starttls"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.sendEmail("to@example.com", "subject", "body")
	if err == nil {
		t.Error("sendEmail STARTTLS conn-refused: expected error, got nil")
	}
}

// ── sendEmail — "none" TLS mode covers the smtp.SendMail branch ──────────────

func TestSendEmail_TLSModeNone_ConnRefused(t *testing.T) {
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	appCfg.Server.Notifications.Email.SMTP.Port = 1
	appCfg.Server.Notifications.Email.SMTP.TLS = "none"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.sendEmail("to@example.com", "subject", "body")
	if err == nil {
		t.Error("sendEmail TLS=none conn-refused: expected error, got nil")
	}
}

// ── sendEmail — port 465 → implicit TLS → sendTLS path ───────────────────────

func TestSendEmail_ImplicitTLS_Port465_ConnRefused(t *testing.T) {
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	appCfg.Server.Notifications.Email.SMTP.Port = 465
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.sendEmail("to@example.com", "subject", "body")
	if err == nil {
		t.Error("sendEmail port 465 / sendTLS conn-refused: expected error, got nil")
	}
}

// ── sendEmail — explicit tls mode → sendTLS path ─────────────────────────────

func TestSendEmail_ExplicitTLSMode_ConnRefused(t *testing.T) {
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	appCfg.Server.Notifications.Email.SMTP.Port = 1
	appCfg.Server.Notifications.Email.SMTP.TLS = "tls"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.sendEmail("to@example.com", "subject", "body")
	if err == nil {
		t.Error("sendEmail TLS=tls conn-refused: expected error, got nil")
	}
}

// ── sendEmail with auth (username set) ───────────────────────────────────────

func TestSendEmail_WithUsername_ConnRefused(t *testing.T) {
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	appCfg.Server.Notifications.Email.SMTP.Port = 1
	appCfg.Server.Notifications.Email.SMTP.Username = "user@example.com"
	appCfg.Server.Notifications.Email.SMTP.Password = "pass"
	appCfg.Server.Notifications.Email.SMTP.TLS = "starttls"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.sendEmail("to@example.com", "subject", "body")
	if err == nil {
		t.Error("sendEmail with auth conn-refused: expected error, got nil")
	}
}

// ── sendEmail — from-name path (covers "Name <email>" formatting) ─────────────

func TestSendEmail_WithFromName_ConnRefused(t *testing.T) {
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	appCfg.Server.Notifications.Email.SMTP.Port = 1
	appCfg.Server.Notifications.Email.SMTP.TLS = "starttls"
	appCfg.Server.Notifications.Email.From.Name = "VidVeil"
	appCfg.Server.Notifications.Email.From.Email = "no-reply@example.com"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.sendEmail("to@example.com", "subject", "body")
	if err == nil {
		t.Error("sendEmail with from-name conn-refused: expected error, got nil")
	}
}

// ── sendTLS directly: conn refused at tls.Dial ───────────────────────────────

func TestSendTLS_ConnRefused(t *testing.T) {
	appCfg := config.DefaultAppConfig()
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.deliverSMTP("127.0.0.1", 1, "", "", "from@example.com", "to@example.com", "tls", []byte("msg"))
	if err == nil {
		t.Error("sendTLS conn-refused: expected error, got nil")
	}
}

// ── autodetectSMTP (method): FQDN set to localhost, port 1 is unreachable ────

func TestAutodetectSMTP_ViaServiceMethod(t *testing.T) {
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = ""
	appCfg.Server.FQDN = "127.0.0.1"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.sendEmail("to@example.com", "subj", "body")
	if err == nil {
		t.Error("autodetectSMTP (conn refused): expected error, got nil")
	}
}

// ── Send — full template flow (covers parseTemplate, applyVars, getGlobalVars) ──

func TestSend_EnabledValidTemplate_CoversFlow(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = ""
	appCfg.Server.FQDN = "127.0.0.1"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.Send("test", "to@example.com", map[string]string{"name": "Tester"})
	if err == nil {
		t.Error("Send(no SMTP host): expected error, got nil")
	}
}

func TestSend_EnabledValidTemplate_WithVars_CoversApplyVars(t *testing.T) {
	t.Setenv("SMTP_HOST", "")
	appCfg := config.DefaultAppConfig()
	appCfg.Server.Notifications.Email.SMTP.Host = ""
	appCfg.Server.FQDN = "127.0.0.1"
	s := NewEmailService(appCfg)
	s.SetTransportAvailable(true)

	err := s.Send("security_alert", "to@example.com", map[string]string{"event": "test event"})
	if err == nil {
		t.Error("Send security_alert (no SMTP host): expected error, got nil")
	}
}
