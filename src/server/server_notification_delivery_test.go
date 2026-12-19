// SPDX-License-Identifier: MIT
package server

import (
	"bufio"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/email"
	"github.com/apimgr/vidveil/src/server/service/scheduler"
)

type smtpCapture struct {
	message string
	err     error
}

func startSMTPCapture(t *testing.T) (int, <-chan smtpCapture) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal("listen for SMTP test server:", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	captures := make(chan smtpCapture, 16)
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			captureSMTPMessage(conn, captures)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port, captures
}

func captureSMTPMessage(conn net.Conn, captures chan<- smtpCapture) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(conn)
	if _, err := io.WriteString(conn, "220 localhost ESMTP\r\n"); err != nil {
		captures <- smtpCapture{err: err}
		return
	}
	var message strings.Builder
	for {
		command, err := reader.ReadString('\n')
		if err != nil {
			captures <- smtpCapture{err: err}
			return
		}
		switch {
		case strings.HasPrefix(command, "EHLO "):
			_, err = io.WriteString(conn, "250 localhost\r\n")
		case strings.HasPrefix(command, "MAIL FROM:") || strings.HasPrefix(command, "RCPT TO:"):
			_, err = io.WriteString(conn, "250 accepted\r\n")
		case strings.EqualFold(strings.TrimSpace(command), "DATA"):
			_, err = io.WriteString(conn, "354 send message\r\n")
			if err == nil {
				for {
					line, readErr := reader.ReadString('\n')
					if readErr != nil {
						captures <- smtpCapture{err: readErr}
						return
					}
					if line == ".\r\n" {
						break
					}
					message.WriteString(line)
				}
				_, err = io.WriteString(conn, "250 queued\r\n")
			}
		case strings.EqualFold(strings.TrimSpace(command), "QUIT"):
			captures <- smtpCapture{message: message.String()}
			_, err = io.WriteString(conn, "221 bye\r\n")
			if err != nil {
				return
			}
			return
		default:
			_, err = io.WriteString(conn, "250 ok\r\n")
		}
		if err != nil {
			captures <- smtpCapture{err: err}
			return
		}
	}
}

func newSMTPNotificationServer(t *testing.T, port int) *Server {
	t.Helper()
	cfg := config.DefaultAppConfig()
	cfg.Server.Contact.Admin.Email = "admin@example.test"
	cfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	cfg.Server.Notifications.Email.SMTP.Port = port
	cfg.Server.Notifications.Email.SMTP.TLS = "none"
	cfg.Server.Notifications.Email.From.Email = "server@example.test"
	cfg.Server.I18N.DefaultLanguage = "en"
	service := email.NewEmailServiceAt(cfg, t.TempDir())
	service.SetTransportAvailable(true)
	return &Server{appConfig: cfg, emailService: service}
}

func nextSMTPMessage(t *testing.T, captures <-chan smtpCapture) string {
	t.Helper()
	select {
	case capture := <-captures:
		if capture.err != nil {
			t.Fatal("SMTP delivery failed:", capture.err)
		}
		return capture.message
	case <-time.After(6 * time.Second):
		t.Fatal("timed out waiting for SMTP message")
		return ""
	}
}

func requireNoSMTPMessage(t *testing.T, captures <-chan smtpCapture) {
	t.Helper()
	select {
	case capture := <-captures:
		t.Errorf("unexpected SMTP message: err=%v message=%q", capture.err, capture.message)
	default:
	}
}

func smtpPlainBody(t *testing.T, raw string) string {
	t.Helper()
	message, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal("parse SMTP message:", err)
	}
	mediaType, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		t.Fatalf("SMTP message Content-Type = %q, err=%v", mediaType, err)
	}
	part, err := multipart.NewReader(message.Body, params["boundary"]).NextPart()
	if err != nil {
		t.Fatal("read SMTP plain-text part:", err)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(part))
	if err != nil {
		t.Fatal("decode SMTP plain-text part:", err)
	}
	return string(body)
}

func TestMaintenanceRecoveryEmailTranslatesCauseAndStatus(t *testing.T) {
	for _, test := range []struct {
		cause string
		label string
	}{
		{cause: "self_healing", label: "Automatic recovery"},
		{cause: "operator_restart", label: "Operator restart"},
	} {
		t.Run(test.cause, func(t *testing.T) {
			port, captures := startSMTPCapture(t)
			server := newSMTPNotificationServer(t, port)
			server.NotifyMaintenance(false, test.cause, time.Minute)
			body := smtpPlainBody(t, nextSMTPMessage(t, captures))
			requireNoSMTPMessage(t, captures)
			for _, want := range []string{test.label, "System Degraded"} {
				if !strings.Contains(body, want) {
					t.Errorf("maintenance recovery message omitted %q: %q", want, body)
				}
			}
			if strings.Contains(body, test.cause) || strings.Contains(body, "{recovered_at}") {
				t.Errorf("maintenance recovery message contains an untranslated value or unresolved placeholder: %q", body)
			}
		})
	}
}

func TestMaintenanceRecoveryEmailHonorsExitSwitch(t *testing.T) {
	port, captures := startSMTPCapture(t)
	server := newSMTPNotificationServer(t, port)
	server.appConfig.Server.Maintenance.Notify.OnExit = false
	server.NotifyMaintenance(false, "self_healing", time.Minute)
	requireNoSMTPMessage(t, captures)
}

func TestBackupCompleteEmailIncludesArchiveMetadata(t *testing.T) {
	port, captures := startSMTPCapture(t)
	server := newSMTPNotificationServer(t, port)
	server.appConfig.Server.Notifications.Email.Events.BackupComplete = true
	server.NotifyBackupComplete("vidveil-20261215.tar.gz", "42 MiB")
	body := smtpPlainBody(t, nextSMTPMessage(t, captures))
	requireNoSMTPMessage(t, captures)
	for _, want := range []string{"vidveil-20261215.tar.gz", "42 MiB"} {
		if !strings.Contains(body, want) {
			t.Errorf("backup completion message omitted %q: %q", want, body)
		}
	}
}

func TestSSLExpirationEmailCadence(t *testing.T) {
	port, captures := startSMTPCapture(t)
	server := newSMTPNotificationServer(t, port)
	server.appConfig.Server.Notifications.Email.Events.SSLExpiring = true
	expiry := time.Date(2027, time.January, 15, 12, 0, 0, 0, time.UTC)
	for _, days := range []int{30, 14, 7, 3, 1} {
		server.NotifySSLExpiring("vidveil.example.test", days, expiry)
	}
	for _, wantDays := range []string{"7", "3", "1"} {
		body := smtpPlainBody(t, nextSMTPMessage(t, captures))
		if !strings.Contains(body, "vidveil.example.test") || !strings.Contains(body, "Expires in: "+wantDays+" days") {
			t.Errorf("SSL expiration message for %s days was incorrect: %q", wantDays, body)
		}
	}
	requireNoSMTPMessage(t, captures)
}

func TestDatabaseRecoveryEmailUsesSpecifiedReplayVariable(t *testing.T) {
	port, captures := startSMTPCapture(t)
	server := newSMTPNotificationServer(t, port)
	server.handleDatabaseMirrorLifecycle("db.recovered", map[string]interface{}{
		"duration":        "2m",
		"replayed_writes": 7,
		"conflicts":       1,
	})
	body := smtpPlainBody(t, nextSMTPMessage(t, captures))
	requireNoSMTPMessage(t, captures)
	for _, want := range []string{"Outage duration: 2m", "Writes replayed: 7", "Conflicts (remote values kept): 1"} {
		if !strings.Contains(body, want) {
			t.Errorf("database recovery message omitted %q: %q", want, body)
		}
	}
	if strings.Contains(body, "{replayed}") || strings.Contains(body, "{replayed_writes}") {
		t.Errorf("database recovery message contains an unresolved replay placeholder: %q", body)
	}
}

func TestScheduledFailureEmailThrottleAndSuccessReset(t *testing.T) {
	server := &Server{}
	start := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	if !server.allowScheduledFailureEmail("token_cleanup", start) {
		t.Fatal("first failure email was suppressed")
	}
	server.recordScheduledFailureEmail("token_cleanup", start)
	if server.allowScheduledFailureEmail("token_cleanup", start.Add(24*time.Hour-time.Second)) {
		t.Fatal("failure email was allowed before 24 hours elapsed")
	}
	if !server.allowScheduledFailureEmail("token_cleanup", start.Add(24*time.Hour)) {
		t.Fatal("failure email was suppressed after 24 hours")
	}
	server.recordScheduledFailureEmail("token_cleanup", start.Add(24*time.Hour))
	server.handleScheduledTaskCompletion(scheduler.ScheduledTask{ID: "token_cleanup"}, scheduler.TaskHistory{Result: "success"})
	if !server.allowScheduledFailureEmail("token_cleanup", start.Add(24*time.Hour+time.Second)) {
		t.Fatal("successful run did not reset the scheduled failure email limit")
	}
}

func TestScheduledFailureEmailIsThrottledUntilTaskSucceeds(t *testing.T) {
	port, captures := startSMTPCapture(t)
	server := newSMTPNotificationServer(t, port)
	task := scheduler.ScheduledTask{ID: "token_cleanup", Name: "Token Cleanup", NextRun: time.Now().Add(time.Hour)}
	failure := scheduler.TaskHistory{Result: "failed", Error: "storage unavailable"}
	server.handleScheduledTaskCompletion(task, failure)
	if body := smtpPlainBody(t, nextSMTPMessage(t, captures)); !strings.Contains(body, "storage unavailable") {
		t.Fatalf("first failure email omitted the failure reason: %q", body)
	}
	server.handleScheduledTaskCompletion(task, failure)
	requireNoSMTPMessage(t, captures)
	server.handleScheduledTaskCompletion(task, scheduler.TaskHistory{Result: "success"})
	server.handleScheduledTaskCompletion(task, failure)
	if body := smtpPlainBody(t, nextSMTPMessage(t, captures)); !strings.Contains(body, "storage unavailable") {
		t.Fatalf("failure email after recovery omitted the failure reason: %q", body)
	}
	requireNoSMTPMessage(t, captures)
}
