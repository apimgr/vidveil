// SPDX-License-Identifier: MIT
package email

import (
	"bufio"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

// newTestEmailService constructs an EmailService without calling GetAppPaths,
// safe for use in tests with no filesystem side effects.
func newTestEmailService(t *testing.T) *EmailService {
	t.Helper()
	cfg := config.DefaultAppConfig()
	return &EmailService{
		appConfig:   cfg,
		templateDir: t.TempDir(),
	}
}

func TestBuildRawAttachmentMessageEncodesEncryptedPayloadSafely(t *testing.T) {
	message, err := BuildRawAttachmentMessage("Vidveil", "server@example.com", "security@example.com", "Security report", "Encrypted attachment.", "sec_123.enc", "application/octet-stream", []byte("ciphertext"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(message)
	for _, want := range []string{"multipart/mixed", "Content-Disposition: attachment; filename=sec_123.enc", "Y2lwaGVydGV4dA=="} {
		if !strings.Contains(text, want) {
			t.Fatalf("MIME message missing %q", want)
		}
	}
	if _, err := BuildRawAttachmentMessage("", "server@example.com", "security@example.com", "subject", "body", "../private.txt", "application/octet-stream", []byte("ciphertext")); err != nil {
		t.Fatalf("safe basename should be accepted: %v", err)
	}
	if _, err := BuildRawAttachmentMessage("Vidveil", "server@example.com", "security@example.net", "subject", "body", "x\r\nBcc: bad", "application/octet-stream", []byte("ciphertext")); err == nil {
		t.Fatal("expected attachment header injection to be rejected")
	}
}

func TestBuildEmailMessageUsesRFC5322AndAlternativeParts(t *testing.T) {
	message, err := buildEmailMessage("Vidveil – service", "server@example.com", "security@example.net", "Résumé received", "Plain body", "researcher@example.net")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(strings.NewReader(string(message)))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"From", "To", "Subject", "Date", "Message-Id", "Auto-Submitted", "MIME-Version", "Content-Type", "Reply-To"} {
		if parsed.Header.Get(name) == "" {
			t.Errorf("missing required %s header", name)
		}
	}
	messageID := strings.Trim(parsed.Header.Get("Message-Id"), "<>")
	if _, domain, ok := strings.Cut(messageID, "@"); !ok || domain != config.GetFQDN() {
		t.Errorf("Message-ID = %q, want application FQDN %q", parsed.Header.Get("Message-Id"), config.GetFQDN())
	}
	if got := parsed.Header.Get("Auto-Submitted"); got != "auto-generated" {
		t.Errorf("Auto-Submitted = %q, want auto-generated", got)
	}
	decoded, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	if err != nil || decoded != "Résumé received" {
		t.Errorf("decoded subject = %q, err=%v", decoded, err)
	}
	from, err := mail.ParseAddress(parsed.Header.Get("From"))
	if err != nil || from.Name != "Vidveil – service" || from.Address != "server@example.com" {
		t.Errorf("parsed From = %#v, err=%v", from, err)
	}
	mediaType, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/alternative" {
		t.Fatalf("Content-Type = %q, %v", mediaType, err)
	}
	reader := multipart.NewReader(parsed.Body, params["boundary"])
	part, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if got := part.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/plain;") {
		t.Fatalf("first MIME part is %q, want text/plain", got)
	}
	plain, err := io.ReadAll(part)
	if err != nil || len(strings.TrimSpace(string(plain))) == 0 {
		t.Fatalf("plain-text body is empty: %q, %v", plain, err)
	}
	part, err = reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if got := part.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/html;") {
		t.Fatalf("second MIME part is %q, want text/html", got)
	}
}

func TestBuildEmailMessageRejectsHeaderInjection(t *testing.T) {
	for name, fields := range map[string][6]string{
		"recipient":   {"Vidveil", "server@example.com", "person@example.net\r\nBcc: attacker@example.net", "subject", "body", ""},
		"subject":     {"Vidveil", "server@example.com", "person@example.net", "subject\nBcc: attacker@example.net", "body", ""},
		"sender name": {"Vidveil\r\nBcc: attacker@example.net", "server@example.com", "person@example.net", "subject", "body", ""},
		"reply-to":    {"Vidveil", "server@example.com", "person@example.net", "subject", "body", "person@example.net\r\nBcc: attacker@example.net"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := buildEmailMessage(fields[0], fields[1], fields[2], fields[3], fields[4], fields[5]); err == nil {
				t.Fatal("expected header injection to be rejected")
			}
		})
	}
}

func TestRenderExpandsVariablesInsideLocalizedTemplateBody(t *testing.T) {
	service := newTestEmailService(t)
	_, body, err := service.Render("security_alert", map[string]string{
		"event":   "IP blocked",
		"ip":      "198.51.100.0/24",
		"details": "scraper network",
	})
	if err != nil {
		t.Fatal("render localized security alert:", err)
	}
	for _, want := range []string{"IP blocked", "198.51.100.0/24", "scraper network"} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered security alert omitted %q: %q", want, body)
		}
	}
}

func TestApplyVarsPreservesNewlinesForHeaderValidation(t *testing.T) {
	svc := newTestEmailService(t)
	value := "safe\r\nBcc: attacker@example.net"
	if got := svc.applyVars("Subject: {value}", map[string]string{"value": value}); got != "Subject: "+value {
		t.Fatalf("applyVars = %q, want original value retained for rejection", got)
	}
	if _, err := buildEmailMessage("Vidveil", "server@example.com", "person@example.net", value, "body", ""); err == nil {
		t.Fatal("message builder accepted injected subject")
	}
}

func TestSMTPTLSVerificationSkipsOnlyPrivateIPLiterals(t *testing.T) {
	for _, test := range []struct {
		host  string
		skips bool
	}{
		{host: "10.1.2.3", skips: true},
		{host: "172.20.1.2", skips: true},
		{host: "192.168.1.2", skips: true},
		{host: "100.64.1.2", skips: true},
		{host: "127.0.0.1", skips: true},
		{host: "169.254.1.2", skips: true},
		{host: "[::1]", skips: true},
		{host: "fc00::1", skips: true},
		{host: "fe80::1", skips: true},
		{host: "203.0.113.1", skips: false},
		{host: "smtp.example.com", skips: false},
		{host: "localhost", skips: false},
	} {
		t.Run(test.host, func(t *testing.T) {
			if got := smtpTLSConfig(test.host).InsecureSkipVerify; got != test.skips {
				t.Errorf("InsecureSkipVerify = %t, want %t", got, test.skips)
			}
		})
	}
}

func TestSMTPHostnameResolvingToLoopbackStillVerifiesCertificates(t *testing.T) {
	addresses, err := net.LookupIP("localhost")
	if err != nil {
		t.Fatalf("resolve localhost test fixture: %v", err)
	}
	for _, address := range addresses {
		if address.IsLoopback() {
			if smtpTLSConfig("localhost").InsecureSkipVerify {
				t.Fatal("hostname resolving to a private address disabled certificate verification")
			}
			return
		}
	}
	t.Fatal("localhost test fixture did not resolve to a loopback address")
}

func TestAutoTLSModeUsesImplicitTLSOnlyOn465(t *testing.T) {
	for _, test := range []struct {
		port int
		want string
	}{
		{port: 25, want: "auto-starttls"},
		{port: 587, want: "auto-starttls"},
		{port: 2525, want: "auto-starttls"},
		{port: 465, want: "tls"},
	} {
		if got := resolveAutoTLSMode("auto", test.port); got != test.want {
			t.Errorf("auto mode on port %d = %q, want %q", test.port, got, test.want)
		}
	}
}

func TestAutoTLSHandshakeStartsPlainAndUpgradesOnlyWhenOffered(t *testing.T) {
	for _, offerStartTLS := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain_when_unavailable", true: "upgrade_when_offered"}[offerStartTLS], func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			seen := make(chan string, 1)
			go func() {
				conn, acceptErr := listener.Accept()
				if acceptErr != nil {
					seen <- "accept error: " + acceptErr.Error()
					return
				}
				defer func() { _ = conn.Close() }()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				_, _ = io.WriteString(conn, "220 localhost ESMTP\r\n")
				reader := bufio.NewReader(conn)
				hello, readErr := reader.ReadString('\n')
				if readErr != nil {
					seen <- "read EHLO: " + readErr.Error()
					return
				}
				if !strings.HasPrefix(hello, "EHLO ") {
					seen <- "unexpected first command: " + hello
					return
				}
				if offerStartTLS {
					_, _ = io.WriteString(conn, "250-localhost\r\n250-STARTTLS\r\n250 SIZE 1000\r\n")
					command, commandErr := reader.ReadString('\n')
					if commandErr != nil || !strings.EqualFold(strings.TrimSpace(command), "STARTTLS") {
						seen <- "missing STARTTLS command: " + command
						return
					}
					_, _ = io.WriteString(conn, "220 begin TLS\r\n")
					first, readErr := reader.ReadByte()
					if readErr != nil {
						seen <- "read TLS record: " + readErr.Error()
						return
					}
					seen <- string([]byte{first})
					return
				}
				_, _ = io.WriteString(conn, "250 localhost\r\n")
				command, commandErr := reader.ReadString('\n')
				if commandErr == nil {
					_, _ = io.WriteString(conn, "221 bye\r\n")
				}
				seen <- "plain EHLO: " + command
			}()

			port := listener.Addr().(*net.TCPAddr).Port
			connected := testSMTPConnectionMode("127.0.0.1", port, "auto")
			result := <-seen
			if offerStartTLS {
				if connected {
					t.Fatal("handshake unexpectedly succeeded without completing TLS")
				}
				if result != string([]byte{0x16}) {
					t.Fatalf("first post-STARTTLS byte = %q, want TLS record byte 0x16", result)
				}
				return
			}
			if !connected {
				t.Fatalf("plain SMTP handshake failed; server observed %q", result)
			}
			if !strings.HasPrefix(result, "plain EHLO: ") {
				t.Fatalf("server observation = %q, want plain EHLO", result)
			}
		})
	}
}

func TestAutoTLSOnPort465StartsWithTLSRecord(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:465")
	if err != nil {
		t.Skipf("cannot bind SMTP test port 465: %v", err)
	}
	defer func() { _ = listener.Close() }()
	type firstRecord struct {
		byte byte
		err  error
	}
	firstByte := make(chan firstRecord, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			firstByte <- firstRecord{err: acceptErr}
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		var record [1]byte
		if _, readErr := io.ReadFull(conn, record[:]); readErr == nil {
			firstByte <- firstRecord{byte: record[0]}
		} else {
			firstByte <- firstRecord{err: readErr}
		}
	}()
	if testSMTPConnectionMode("127.0.0.1", 465, "auto") {
		t.Fatal("TLS handshake unexpectedly succeeded against a one-byte test server")
	}
	select {
	case got := <-firstByte:
		if got.err != nil {
			t.Fatalf("read first SMTP byte: %v", got.err)
		}
		if got.byte != 0x16 {
			t.Fatalf("first byte = 0x%02x, want TLS handshake record 0x16", got.byte)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for the SMTP TLS record")
	}
}

func TestRequiredSTARTTLSFailsWhenServerDoesNotOfferIt(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	commandSeen := make(chan string, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			commandSeen <- "accept error: " + acceptErr.Error()
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = io.WriteString(conn, "220 localhost ESMTP\r\n")
		reader := bufio.NewReader(conn)
		if _, readErr := reader.ReadString('\n'); readErr != nil {
			commandSeen <- "read EHLO: " + readErr.Error()
			return
		}
		_, _ = io.WriteString(conn, "250 localhost\r\n")
		command, readErr := reader.ReadString('\n')
		if readErr == nil {
			_, _ = io.WriteString(conn, "221 bye\r\n")
		}
		commandSeen <- strings.TrimSpace(command)
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	if testSMTPConnectionMode("127.0.0.1", port, "starttls") {
		t.Fatal("required STARTTLS unexpectedly succeeded without an advertised extension")
	}
	if command := <-commandSeen; command != "QUIT" {
		t.Fatalf("command after EHLO = %q, want clean QUIT without plaintext fallback", command)
	}
}

func TestSMTPAuthIsNeverSentWithoutTLS(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	commandSeen := make(chan string, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			commandSeen <- "accept error: " + acceptErr.Error()
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = io.WriteString(conn, "220 localhost ESMTP\r\n")
		reader := bufio.NewReader(conn)
		if _, readErr := reader.ReadString('\n'); readErr != nil {
			commandSeen <- "read EHLO: " + readErr.Error()
			return
		}
		_, _ = io.WriteString(conn, "250 localhost\r\n")
		command, readErr := reader.ReadString('\n')
		if readErr == nil {
			_, _ = io.WriteString(conn, "221 bye\r\n")
		}
		commandSeen <- strings.TrimSpace(command)
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	err = (&EmailService{}).deliverSMTPWithTimeout("127.0.0.1", port, "username", "password", "from@example.test", "to@example.test", "auto", []byte("message"), 3*time.Second)
	if err == nil {
		t.Fatal("SMTP send unexpectedly succeeded without TLS")
	}
	if command := <-commandSeen; command != "QUIT" {
		t.Fatalf("command after EHLO = %q, want QUIT and no AUTH", command)
	}
}

// --- parseTemplate ---

func TestParseTemplate_ValidFormat(t *testing.T) {
	svc := newTestEmailService(t)
	subject, body := svc.parseTemplate("Subject: Hello\n---\nBody text")
	if subject != "Hello" {
		t.Errorf("parseTemplate subject = %q, want %q", subject, "Hello")
	}
	if body != "Body text" {
		t.Errorf("parseTemplate body = %q, want %q", body, "Body text")
	}
}

func TestParseTemplate_NoSeparator(t *testing.T) {
	svc := newTestEmailService(t)
	input := "Subject: Hello\nBody text"
	subject, body := svc.parseTemplate(input)
	if subject != "Notification" {
		t.Errorf("parseTemplate subject = %q, want %q", subject, "Notification")
	}
	if body != input {
		t.Errorf("parseTemplate body = %q, want full input", body)
	}
}

func TestParseTemplate_NoSubjectPrefix(t *testing.T) {
	svc := newTestEmailService(t)
	subject, body := svc.parseTemplate("Not a subject line\n---\nBody")
	if subject != "Notification" {
		t.Errorf("parseTemplate subject = %q, want %q", subject, "Notification")
	}
	if body != "Body" {
		t.Errorf("parseTemplate body = %q, want %q", body, "Body")
	}
}

func TestParseTemplate_WhitespaceTrimmed(t *testing.T) {
	svc := newTestEmailService(t)
	subject, body := svc.parseTemplate("Subject:  Trimmed  \n---\n  Body with spaces  ")
	// Subject: prefix is exactly "Subject: " so leading space becomes part of subject value
	if !strings.Contains(subject, "Trimmed") {
		t.Errorf("parseTemplate subject %q does not contain trimmed value", subject)
	}
	if strings.HasPrefix(body, " ") || strings.HasSuffix(body, " ") {
		t.Errorf("parseTemplate body %q has leading/trailing whitespace", body)
	}
}

func TestParseTemplate_EmptyInput(t *testing.T) {
	svc := newTestEmailService(t)
	subject, body := svc.parseTemplate("")
	if subject != "Notification" {
		t.Errorf("parseTemplate empty input subject = %q, want %q", subject, "Notification")
	}
	if body != "" {
		t.Errorf("parseTemplate empty input body = %q, want empty", body)
	}
}

func TestParseTemplate_MultilineBody(t *testing.T) {
	svc := newTestEmailService(t)
	subject, body := svc.parseTemplate("Subject: Multi\n---\nLine one\nLine two\nLine three")
	if subject != "Multi" {
		t.Errorf("parseTemplate subject = %q, want %q", subject, "Multi")
	}
	if !strings.Contains(body, "Line one") || !strings.Contains(body, "Line three") {
		t.Errorf("parseTemplate body %q missing expected lines", body)
	}
}

func TestSecurityReportResearcherAcknowledgmentContainsOnlyTrackingIDAndStatusURL(t *testing.T) {
	svc := newTestEmailService(t)
	svc.appConfig.Server.I18N.DefaultLanguage = "en"
	const trackingID = "sec_0123456789abcdef"
	const statusURL = "https://example.com/server/security/report/sec_0123456789abcdef?token=secret"
	subject, body, err := svc.Render("security_report_ack", map[string]string{
		"tracking_id": trackingID,
		"status_url":  statusURL,
		"locale":      "es",
	})
	if err != nil {
		t.Fatalf("render acknowledgment template: %v", err)
	}
	if !strings.Contains(subject, "Informe de seguridad recibido") {
		t.Fatalf("acknowledgment subject is not localized: %q", subject)
	}
	if !strings.Contains(body, "ID de seguimiento: "+trackingID) || !strings.Contains(body, "URL del estado: "+statusURL) {
		t.Fatalf("acknowledgment body does not include only the tracking link: %q", body)
	}
	if strings.Contains(body, "{tracking_id}") || strings.Contains(body, "{status_url}") {
		t.Fatalf("acknowledgment contains unresolved placeholders: %q", body)
	}
	if strings.Contains(body, "report body") || strings.Contains(body, "secret report") {
		t.Fatalf("acknowledgment leaked report content: %q", body)
	}
}

// --- applyVars ---

func TestApplyVars_BasicSubstitution(t *testing.T) {
	svc := newTestEmailService(t)
	result := svc.applyVars("{name} visited {site}", map[string]string{
		"name": "Alice",
		"site": "example.com",
	})
	if result != "Alice visited example.com" {
		t.Errorf("applyVars = %q, want %q", result, "Alice visited example.com")
	}
}

func TestApplyVars_MissingVarUsesNA(t *testing.T) {
	svc := newTestEmailService(t)
	input := "Hello {missing}"
	result := svc.applyVars(input, map[string]string{"other": "value"})
	if result != "Hello n/a" {
		t.Errorf("applyVars with missing var = %q, want %q", result, "Hello n/a")
	}
}

func TestApplyVars_EmptyVarsMap(t *testing.T) {
	svc := newTestEmailService(t)
	input := "No {substitution} here"
	result := svc.applyVars(input, map[string]string{})
	if result != "No n/a here" {
		t.Errorf("applyVars empty map = %q, want %q", result, "No n/a here")
	}
}

func TestApplyVars_NilVarsMap(t *testing.T) {
	svc := newTestEmailService(t)
	input := "No {substitution} here"
	result := svc.applyVars(input, nil)
	if result != "No n/a here" {
		t.Errorf("applyVars nil map = %q, want %q", result, "No n/a here")
	}
}

func TestApplyVars_MultipleOccurrencesOfSameVar(t *testing.T) {
	svc := newTestEmailService(t)
	result := svc.applyVars("{x} and {x} and {x}", map[string]string{"x": "go"})
	if result != "go and go and go" {
		t.Errorf("applyVars multiple occurrences = %q, want %q", result, "go and go and go")
	}
}

func TestApplyVars_EmptyValue(t *testing.T) {
	svc := newTestEmailService(t)
	result := svc.applyVars("before {empty} after", map[string]string{"empty": ""})
	if result != "before n/a after" {
		t.Errorf("applyVars empty value = %q, want %q", result, "before n/a after")
	}
}

// --- getGlobalVars ---

func TestGetGlobalVars_RequiredKeys(t *testing.T) {
	svc := newTestEmailService(t)
	vars := svc.getGlobalVars()
	for _, key := range []string{"app_name", "app_url"} {
		if _, ok := vars[key]; !ok {
			t.Errorf("getGlobalVars missing key %q", key)
		}
	}
}

func TestGetGlobalVars_HTTPSchemeWhenSSLDisabled(t *testing.T) {
	svc := newTestEmailService(t)
	svc.appConfig.Server.SSL.Enabled = false
	svc.appConfig.Server.SSL.LetsEncrypt.Enabled = false
	vars := svc.getGlobalVars()
	if !strings.HasPrefix(vars["app_url"], "http://") {
		t.Errorf("app_url = %q, want http:// prefix when SSL disabled", vars["app_url"])
	}
}

func TestGetGlobalVars_HTTPSSchemeWhenSSLEnabled(t *testing.T) {
	svc := newTestEmailService(t)
	svc.appConfig.Server.SSL.Enabled = true
	vars := svc.getGlobalVars()
	if !strings.HasPrefix(vars["app_url"], "https://") {
		t.Errorf("app_url = %q, want https:// prefix when SSL enabled", vars["app_url"])
	}
}

func TestGetGlobalVars_LetsEncryptDoesNotEnableTLSByItself(t *testing.T) {
	svc := newTestEmailService(t)
	svc.appConfig.Server.SSL.Enabled = false
	svc.appConfig.Server.SSL.LetsEncrypt.Enabled = true
	vars := svc.getGlobalVars()
	if !strings.HasPrefix(vars["app_url"], "http://") {
		t.Errorf("app_url = %q, want http:// while server.ssl.enabled is false", vars["app_url"])
	}
}

func TestGetGlobalVars_OmitsPort80(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	svc := newTestEmailService(t)
	svc.appConfig.Server.SSL.Enabled = false
	svc.appConfig.Server.Port = "80"
	svc.appConfig.Server.FQDN = "example.com"
	vars := svc.getGlobalVars()
	if strings.Contains(vars["app_url"], ":80") {
		t.Errorf("app_url = %q should not include port 80", vars["app_url"])
	}
}

func TestGetGlobalVars_OmitsPort443(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	svc := newTestEmailService(t)
	svc.appConfig.Server.SSL.Enabled = true
	svc.appConfig.Server.Port = "443"
	svc.appConfig.Server.FQDN = "example.com"
	vars := svc.getGlobalVars()
	if strings.Contains(vars["app_url"], ":443") {
		t.Errorf("app_url = %q should not include port 443", vars["app_url"])
	}
}

func TestGetGlobalVars_IncludesCustomPort(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	svc := newTestEmailService(t)
	svc.appConfig.Server.SSL.Enabled = false
	svc.appConfig.Server.Port = "8080"
	svc.appConfig.Server.FQDN = "example.com"
	vars := svc.getGlobalVars()
	if !strings.Contains(vars["app_url"], ":8080") {
		t.Errorf("app_url = %q should include custom port 8080", vars["app_url"])
	}
}

// --- GetTemplateList ---

func TestGetTemplateList_NonNil(t *testing.T) {
	svc := newTestEmailService(t)
	list := svc.GetTemplateList()
	if list == nil {
		t.Fatal("GetTemplateList() returned nil")
	}
}

func TestGetTemplateList_ContainsKnownTemplates(t *testing.T) {
	svc := newTestEmailService(t)
	list := svc.GetTemplateList()

	found := make(map[string]bool, len(list))
	for _, name := range list {
		found[name] = true
	}

	// These defaults are embedded at src/server/template/email.
	for _, name := range []string{
		"security_alert",
		"backup_complete",
		"backup_failed",
		"ssl_expiring",
		"ssl_renewed",
		"scheduler_error",
		"test",
	} {
		if !found[name] {
			t.Errorf("GetTemplateList() missing expected template %q", name)
		}
	}
}

func TestEmbeddedEmailTemplatesValidate(t *testing.T) {
	svc := newTestEmailService(t)
	for _, name := range svc.GetTemplateList() {
		t.Run(name, func(t *testing.T) {
			content, err := svc.GetTemplate(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateTemplate(content); err != nil {
				t.Errorf("embedded template is invalid: %v", err)
			}
		})
	}
}

func TestDryRunTemplatesResolvesMissingEventVariables(t *testing.T) {
	svc := newTestEmailService(t)
	previews, validationErrors := svc.DryRunTemplates()
	if len(validationErrors) > 0 {
		t.Fatalf("DryRunTemplates errors = %v", validationErrors)
	}
	if len(previews) == 0 {
		t.Fatal("DryRunTemplates returned no previews")
	}
	for _, preview := range previews {
		if templateVariablePattern.MatchString(preview.Subject) || templateVariablePattern.MatchString(preview.Body) {
			t.Errorf("template %s preview contains an unresolved variable: subject=%q body=%q", preview.Name, preview.Subject, preview.Body)
		}
	}
}

func TestValidateTemplateRejectsUnknownVariablesAndEmptyContent(t *testing.T) {
	for name, content := range map[string]string{
		"unknown variable":  "Subject: Test\n---\nHello {unknown}",
		"empty subject":     "Subject: \n---\nHello",
		"empty body":        "Subject: Test\n---\n  ",
		"missing separator": "Subject: Test\nHello",
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateTemplate(content); err == nil {
				t.Fatal("expected invalid template to be rejected")
			}
		})
	}
}

// --- GetTemplate ---

func TestGetTemplate_KnownTemplate(t *testing.T) {
	svc := newTestEmailService(t)
	content, err := svc.GetTemplate("test")
	if err != nil {
		t.Fatalf("GetTemplate(%q) error = %v", "test", err)
	}
	if content == "" {
		t.Errorf("GetTemplate(%q) returned empty content", "test")
	}
}

func TestGetTemplate_UnknownTemplateReturnsError(t *testing.T) {
	svc := newTestEmailService(t)
	_, err := svc.GetTemplate("nonexistent_template_xyz")
	if err == nil {
		t.Error("GetTemplate with unknown name should return error, got nil")
	}
}

func TestGetTemplate_AllKnownTemplatesReadable(t *testing.T) {
	svc := newTestEmailService(t)
	for _, name := range []string{
		"security_alert",
		"backup_complete",
		"backup_failed",
		"ssl_expiring",
		"ssl_renewed",
		"scheduler_error",
		"test",
	} {
		content, err := svc.GetTemplate(name)
		if err != nil {
			t.Errorf("GetTemplate(%q) error = %v", name, err)
		}
		if content == "" {
			t.Errorf("GetTemplate(%q) returned empty content", name)
		}
	}
}

// --- SaveTemplate / IsCustomTemplate / ResetTemplate ---

func TestSaveTemplate_CreatesFile(t *testing.T) {
	svc := newTestEmailService(t)
	if err := svc.SaveTemplate("mytest", "Subject: Hi\n---\nHello"); err != nil {
		t.Fatalf("SaveTemplate error = %v", err)
	}
	if !svc.IsCustomTemplate("mytest") {
		t.Error("IsCustomTemplate should be true after SaveTemplate")
	}
}

func TestIsCustomTemplate_FalseForNonexistent(t *testing.T) {
	svc := newTestEmailService(t)
	if svc.IsCustomTemplate("no_such_template") {
		t.Error("IsCustomTemplate should be false for nonexistent template")
	}
}

func TestIsCustomTemplate_FalseForDefaultOnly(t *testing.T) {
	svc := newTestEmailService(t)
	// "test" exists as a default but has not been saved as custom
	if svc.IsCustomTemplate("test") {
		t.Error("IsCustomTemplate should be false when only a default exists")
	}
}

func TestResetTemplate_RemovesCustomFile(t *testing.T) {
	svc := newTestEmailService(t)
	if err := svc.SaveTemplate("reset_me", "Subject: Reset\n---\nReset body"); err != nil {
		t.Fatalf("SaveTemplate error = %v", err)
	}
	if err := svc.ResetTemplate("reset_me"); err != nil {
		t.Fatalf("ResetTemplate error = %v", err)
	}
	if svc.IsCustomTemplate("reset_me") {
		t.Error("IsCustomTemplate should be false after ResetTemplate")
	}
}

func TestResetTemplate_NonexistentIsNoOp(t *testing.T) {
	svc := newTestEmailService(t)
	if err := svc.ResetTemplate("never_existed"); err != nil {
		t.Errorf("ResetTemplate on nonexistent should not error, got %v", err)
	}
}

func TestResetTemplate_IdempotentDoubleReset(t *testing.T) {
	svc := newTestEmailService(t)
	if err := svc.SaveTemplate("double", "Subject: Double reset\n---\nBody"); err != nil {
		t.Fatalf("SaveTemplate error = %v", err)
	}
	if err := svc.ResetTemplate("double"); err != nil {
		t.Fatalf("first ResetTemplate error = %v", err)
	}
	if err := svc.ResetTemplate("double"); err != nil {
		t.Errorf("second ResetTemplate should be no-op, got %v", err)
	}
}

func TestSaveTemplate_CustomOverridesDefault(t *testing.T) {
	svc := newTestEmailService(t)
	customContent := "Subject: Custom\n---\nCustom body"
	if err := svc.SaveTemplate("test", customContent); err != nil {
		t.Fatalf("SaveTemplate error = %v", err)
	}
	got, err := svc.GetTemplate("test")
	if err != nil {
		t.Fatalf("GetTemplate after save error = %v", err)
	}
	if got != customContent+"\n" {
		t.Errorf("GetTemplate returned %q, want custom content %q with a final newline", got, customContent)
	}
}

func TestResetTemplate_FallsBackToDefault(t *testing.T) {
	svc := newTestEmailService(t)
	original, err := svc.GetTemplate("test")
	if err != nil {
		t.Fatalf("GetTemplate original error = %v", err)
	}

	if err := svc.SaveTemplate("test", "Subject: Override\n---\nOverride body"); err != nil {
		t.Fatalf("SaveTemplate error = %v", err)
	}
	if err := svc.ResetTemplate("test"); err != nil {
		t.Fatalf("ResetTemplate error = %v", err)
	}

	restored, err := svc.GetTemplate("test")
	if err != nil {
		t.Fatalf("GetTemplate after reset error = %v", err)
	}
	if restored != original {
		t.Errorf("GetTemplate after reset = %q, want original %q", restored, original)
	}
}
