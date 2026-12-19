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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/email"
	"github.com/apimgr/vidveil/src/server/service/logging"
)

func TestConfiguredIPBlockNotificationDeliversWhenEnabled(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal("listen for SMTP test server:", err)
	}
	defer func() { _ = listener.Close() }()

	type smtpResult struct {
		message string
		err     error
	}
	result := make(chan smtpResult, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			result <- smtpResult{err: acceptErr}
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		reader := bufio.NewReader(conn)
		if _, err := io.WriteString(conn, "220 localhost ESMTP\r\n"); err != nil {
			result <- smtpResult{err: err}
			return
		}
		var message strings.Builder
		for {
			command, readErr := reader.ReadString('\n')
			if readErr != nil {
				result <- smtpResult{err: readErr}
				return
			}
			switch {
			case strings.HasPrefix(command, "EHLO "):
				_, err = io.WriteString(conn, "250-localhost\r\n250 SIZE 100000\r\n")
			case strings.HasPrefix(command, "MAIL FROM:") || strings.HasPrefix(command, "RCPT TO:"):
				_, err = io.WriteString(conn, "250 accepted\r\n")
			case strings.EqualFold(strings.TrimSpace(command), "DATA"):
				_, err = io.WriteString(conn, "354 send message\r\n")
				if err == nil {
					for {
						line, lineErr := reader.ReadString('\n')
						if lineErr != nil {
							result <- smtpResult{err: lineErr}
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
				_, err = io.WriteString(conn, "221 bye\r\n")
				result <- smtpResult{message: message.String(), err: err}
				return
			default:
				_, err = io.WriteString(conn, "250 ok\r\n")
			}
			if err != nil {
				result <- smtpResult{err: err}
				return
			}
		}
	}()

	cfg := config.DefaultAppConfig()
	cfg.Server.FQDN = "vidveil.example.test"
	cfg.Server.Contact.Admin.Email = "admin@example.test"
	cfg.Server.Notifications.Email.Events.IPBlocked = true
	cfg.Server.Notifications.Email.SMTP.Host = "127.0.0.1"
	cfg.Server.Notifications.Email.SMTP.Port = listener.Addr().(*net.TCPAddr).Port
	cfg.Server.Notifications.Email.SMTP.TLS = "none"
	cfg.Server.Notifications.Email.From.Email = "server@example.test"
	service := email.NewEmailServiceAt(cfg, t.TempDir())
	service.SetTransportAvailable(true)
	server := &Server{appConfig: cfg, emailService: service}
	server.NotifyIPBlocked("198.51.100.0/24", "scraper network")

	select {
	case got := <-result:
		if got.err != nil {
			t.Fatal("SMTP delivery failed:", got.err)
		}
		message, err := mail.ReadMessage(strings.NewReader(got.message))
		if err != nil {
			t.Fatal("parse delivered message:", err)
		}
		if message.Header.Get("To") != "admin@example.test" {
			t.Errorf("delivered To = %q, want admin@example.test", message.Header.Get("To"))
		}
		if message.Header.Get("Subject") != "Security Alert - vidveil" {
			t.Errorf("delivered Subject = %q, want security alert subject", message.Header.Get("Subject"))
		}
		mediaType, params, err := mime.ParseMediaType(message.Header.Get("Content-Type"))
		if err != nil || mediaType != "multipart/alternative" {
			t.Fatalf("delivered Content-Type = %q, err=%v", mediaType, err)
		}
		parts := multipart.NewReader(message.Body, params["boundary"])
		plainPart, err := parts.NextPart()
		if err != nil {
			t.Fatal("read delivered plain-text part:", err)
		}
		plainBody, err := io.ReadAll(quotedprintable.NewReader(plainPart))
		if err != nil {
			t.Fatal("decode delivered plain-text part:", err)
		}
		for _, want := range []string{"IP blocked", "198.51.100.0/24", "scraper network"} {
			if !strings.Contains(string(plainBody), want) {
				t.Errorf("delivered plain-text body omitted %q: %q", want, plainBody)
			}
		}
	case <-time.After(6 * time.Second):
		t.Fatal("configured IP block notification was not delivered through SMTP on port " + strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	}
}

func TestConfiguredIPBlockNotificationsWriteOperatorLogsAndAuditEvents(t *testing.T) {
	logDir := t.TempDir()
	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Server.Enabled = true
	cfg.Server.Logs.Server.Filename = filepath.Join(logDir, "server.log")
	cfg.Server.Logs.Audit.Enabled = true
	cfg.Server.Logs.Audit.Filename = filepath.Join(logDir, "audit.log")
	logger, err := logging.NewAppLogger(cfg)
	if err != nil {
		t.Fatalf("create test logger: %v", err)
	}
	defer logger.Close()
	s := &Server{appConfig: cfg, logger: logger}
	s.NotifyIPBlocked("198.51.100.0/24", "scraper network")
	s.NotifyIPUnblocked("198.51.100.0/24", "removed from configured block list")

	serverLog, err := os.ReadFile(cfg.Server.Logs.Server.Filename)
	if err != nil {
		t.Fatalf("read server log: %v", err)
	}
	if !strings.Contains(string(serverLog), "IP blocked") || !strings.Contains(string(serverLog), "198.51.xxx.xxx") {
		t.Fatalf("server log omitted the block warning: %s", serverLog)
	}
	auditLog, err := os.ReadFile(cfg.Server.Logs.Audit.Filename)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	for _, event := range []string{"security.ip_blocked", "security.ip_unblocked", "scraper network", "permanent"} {
		if !strings.Contains(string(auditLog), event) {
			t.Errorf("audit log omitted %q: %s", event, auditLog)
		}
	}
}
