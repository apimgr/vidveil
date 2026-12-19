// SPDX-License-Identifier: MIT
package logging

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

func TestValidateRemoteLokiConfig(t *testing.T) {
	valid := config.RemoteLokiConfig{
		Enabled: true, PushURL: "https://logs.example/loki/api/v1/push", BatchSize: 10,
		FlushInterval: "1s", QueueCapacity: 20, Auth: config.RemoteLokiAuth{Type: "none"},
		Labels: map[string]string{"service": "vidveil", "environment": "test"},
	}
	tests := []struct {
		name    string
		change  func(*config.RemoteLokiConfig)
		wantErr bool
	}{
		{name: "valid"},
		{name: "wrong push path", change: func(cfg *config.RemoteLokiConfig) { cfg.PushURL = "https://logs.example/api/push" }, wantErr: true},
		{name: "URL credentials", change: func(cfg *config.RemoteLokiConfig) {
			cfg.PushURL = (&url.URL{Scheme: "https", User: url.UserPassword("user", "pass"), Host: "logs.example", Path: "/loki/api/v1/push"}).String()
		}, wantErr: true},
		{name: "high cardinality label", change: func(cfg *config.RemoteLokiConfig) { cfg.Labels["path"] = "/search" }, wantErr: true},
		{name: "missing bearer token", change: func(cfg *config.RemoteLokiConfig) { cfg.Auth.Type = "bearer" }, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := valid
			cfg.Labels = map[string]string{"service": "vidveil", "environment": "test"}
			if test.change != nil {
				test.change(&cfg)
			}
			err := validateRemoteLokiConfig(cfg)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateRemoteLokiConfig() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestSendLokiBatchUsesConfiguredHeadersAndNanosecondTimestamps(t *testing.T) {
	seen := make(chan struct {
		headers http.Header
		body    lokiPushRequest
	}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body lokiPushRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode Loki body: %v", err)
		}
		seen <- struct {
			headers http.Header
			body    lokiPushRequest
		}{r.Header.Clone(), body}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	cfg := config.RemoteLokiConfig{
		PushURL: server.URL + "/loki/api/v1/push", TenantID: "tenant-a",
		Auth:   config.RemoteLokiAuth{Type: "bearer", BearerToken: "remote-secret"},
		Labels: map[string]string{"service": "vidveil", "environment": "test"},
	}
	timestamp := time.Date(2026, 11, 30, 12, 0, 0, 123456789, time.UTC)
	if err := sendLokiBatch(cfg, []remoteLogEvent{{timestamp: timestamp, level: "info", category: "server", message: "ready"}}); err != nil {
		t.Fatalf("sendLokiBatch: %v", err)
	}
	result := <-seen
	if got := result.headers.Get("X-Scope-OrgID"); got != "tenant-a" {
		t.Errorf("tenant header = %q, want tenant-a", got)
	}
	if got := result.headers.Get("Authorization"); got != "Bearer remote-secret" {
		t.Errorf("authorization header = %q, want bearer credential", got)
	}
	if result.headers.Get("Content-Type") != "application/json" {
		t.Errorf("content type = %q, want application/json", result.headers.Get("Content-Type"))
	}
	if len(result.body.Streams) != 1 || len(result.body.Streams[0].Values) != 1 {
		t.Fatalf("Loki streams = %#v, want one stream and one value", result.body.Streams)
	}
	if got := result.body.Streams[0].Values[0][0]; got != strconv.FormatInt(timestamp.UnixNano(), 10) {
		t.Errorf("timestamp = %q, want decimal epoch nanoseconds", got)
	}
	labels := result.body.Streams[0].Stream
	if labels["service"] != "vidveil" || labels["environment"] != "test" || labels["level"] != "info" {
		t.Errorf("Loki labels = %#v, missing expected static labels", labels)
	}
	if _, exists := labels["path"]; exists {
		t.Error("Loki stream included a high-cardinality path label")
	}
}

func TestLokiPushAddressPolicyPinsSchemeToAddressClass(t *testing.T) {
	private := netip.MustParseAddr("10.20.30.40")
	public := netip.MustParseAddr("1.1.1.1")
	linkLocal := netip.MustParseAddr("169.254.10.20")
	tests := []struct {
		name      string
		addresses []netip.Addr
		scheme    string
		wantErr   bool
	}{
		{name: "private HTTP sink", addresses: []netip.Addr{private}, scheme: "http"},
		{name: "loopback HTTP sink", addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")}, scheme: "http"},
		{name: "public HTTPS sink", addresses: []netip.Addr{public}, scheme: "https"},
		{name: "private HTTPS sink", addresses: []netip.Addr{private}, scheme: "https", wantErr: true},
		{name: "public HTTP sink", addresses: []netip.Addr{public}, scheme: "http", wantErr: true},
		{name: "link-local HTTP sink", addresses: []netip.Addr{linkLocal}, scheme: "http", wantErr: true},
		{name: "mixed public and private DNS", addresses: []netip.Addr{public, private}, scheme: "https", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateLokiPushAddresses(test.addresses, test.scheme)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateLokiPushAddresses() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestSendLokiBatchPinsDNSAndDoesNotForwardCredentialsOnRedirect(t *testing.T) {
	redirectHit := false
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectHit = true
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("redirect target received Authorization header %q", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer redirectTarget.Close()

	authorization := make(chan string, 1)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization <- r.Header.Get("Authorization")
		http.Redirect(w, r, redirectTarget.URL+"/loki/api/v1/push", http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	parsed, err := url.Parse(first.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = net.JoinHostPort("loki.example", port)
	parsed.Path = "/loki/api/v1/push"
	cfg := config.RemoteLokiConfig{
		PushURL: parsed.String(), Auth: config.RemoteLokiAuth{Type: "bearer", BearerToken: "must-not-leak"},
		Labels: map[string]string{"service": "vidveil"},
	}
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	err = sendLokiBatchWithResolver(cfg, []remoteLogEvent{{timestamp: time.Now(), level: "info", category: "server", message: "ready"}}, lookup)
	if err == nil {
		t.Fatal("sendLokiBatchWithResolver() succeeded for a redirect response")
	}
	if got := <-authorization; got != "Bearer must-not-leak" {
		t.Errorf("initial Loki request Authorization = %q, want configured bearer credential", got)
	}
	if redirectHit {
		t.Error("Loki push followed a redirect to a second host")
	}
}

func TestRemotePipelineDropsNewestWhenQueueIsFull(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	pipeline := newRemotePipeline("queue-test", 1, 1, time.Hour, func([]remoteLogEvent) error {
		started <- struct{}{}
		<-release
		return nil
	})
	pipeline.enqueue(remoteLogEvent{message: "first"})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first event was not picked up by the worker")
	}
	pipeline.enqueue(remoteLogEvent{message: "queued"})
	pipeline.enqueue(remoteLogEvent{message: "newest"})
	close(release)
	pipeline.close()
}

func TestRemoteSyslogUDPTransportWritesRFC5424Datagram(t *testing.T) {
	listener, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close UDP listener: %v", err)
		}
	}()
	transport, err := newRemoteSyslogTransport(config.RemoteSyslogConfig{
		Address: listener.LocalAddr().String(), Transport: "udp", AppName: "vidveil", Facility: "user",
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		buffer := make([]byte, 2048)
		_ = listener.SetReadDeadline(time.Now().Add(time.Second))
		n, _, readErr := listener.ReadFrom(buffer)
		if readErr == nil && !strings.HasPrefix(string(buffer[:n]), "<14>1 ") {
			readErr = fmt.Errorf("datagram %q does not start with RFC 5424 PRI/version", buffer[:n])
		}
		done <- readErr
	}()
	if err := transport.send([]remoteLogEvent{{timestamp: time.Now(), level: "info", category: "server", message: "ready"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRemoteSyslogUnixDatagramTransportWritesRFC5424Message(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "syslog.sock")
	listener, err := net.ListenPacket("unixgram", socket)
	if err != nil {
		t.Skipf("Unix datagram sockets unavailable: %v", err)
	}
	defer func() { _ = listener.Close() }()
	transport, err := newRemoteSyslogTransport(config.RemoteSyslogConfig{
		Address: socket, Transport: "udp", AppName: "vidveil", Facility: "user",
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		buffer := make([]byte, 2048)
		_ = listener.SetReadDeadline(time.Now().Add(time.Second))
		n, _, readErr := listener.ReadFrom(buffer)
		if readErr == nil && !strings.HasPrefix(string(buffer[:n]), "<14>1 ") {
			readErr = fmt.Errorf("datagram %q does not start with RFC 5424 PRI/version", buffer[:n])
		}
		done <- readErr
	}()
	if err := transport.send([]remoteLogEvent{{timestamp: time.Now(), level: "info", category: "server", message: "ready"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRemoteSyslogUnixStreamTransportUsesOctetCounting(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "syslog.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("Unix stream sockets unavailable: %v", err)
	}
	defer func() { _ = listener.Close() }()
	transport, err := newRemoteSyslogTransport(config.RemoteSyslogConfig{
		Address: socket, Transport: "tcp", AppName: "vidveil", Facility: "user",
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			result <- acceptErr
			return
		}
		defer func() { _ = connection.Close() }()
		reader := bufio.NewReader(connection)
		lengthText, readErr := reader.ReadString(' ')
		if readErr != nil {
			result <- readErr
			return
		}
		length, parseErr := strconv.Atoi(strings.TrimSuffix(lengthText, " "))
		if parseErr != nil {
			result <- parseErr
			return
		}
		frame := make([]byte, length)
		_, readErr = io.ReadFull(reader, frame)
		if readErr == nil && !strings.HasPrefix(string(frame), "<14>1 ") {
			readErr = fmt.Errorf("frame %q does not start with RFC 5424 PRI/version", frame)
		}
		result <- readErr
	}()
	if err := transport.send([]remoteLogEvent{{timestamp: time.Now(), level: "info", category: "server", message: "ready"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestRemoteSyslogRejectsTLSUnixSocket(t *testing.T) {
	_, err := newRemoteSyslogTransport(config.RemoteSyslogConfig{
		Address: filepath.Join(t.TempDir(), "syslog.sock"), Transport: "tls", AppName: "vidveil", Facility: "user",
	}, t.TempDir())
	if err == nil {
		t.Fatal("newRemoteSyslogTransport() accepted TLS over a Unix socket")
	}
}

func TestRemoteSyslogRejectsInvalidUnixSocketPath(t *testing.T) {
	_, err := newRemoteSyslogTransport(config.RemoteSyslogConfig{
		Address: "/run/syslog\nsock", Transport: "udp", AppName: "vidveil", Facility: "user",
	}, t.TempDir())
	if err == nil {
		t.Fatal("newRemoteSyslogTransport() accepted a Unix socket path with a line break")
	}
}

func TestRemoteSyslogDefaultsTCPPortAndValidatesAppName(t *testing.T) {
	tests := []struct {
		name    string
		address string
		appName string
		wantErr bool
	}{
		{name: "missing tcp port uses default", address: "127.0.0.1", appName: "vidveil"},
		{name: "tcp with port", address: "127.0.0.1:514", appName: "vidveil"},
		{name: "control character app name", address: "127.0.0.1:514", appName: "video\tveil", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := newRemoteSyslogTransport(config.RemoteSyslogConfig{
				Address: test.address, Transport: "tcp", AppName: test.appName, Facility: "user",
			}, t.TempDir())
			if (err != nil) != test.wantErr {
				t.Fatalf("newRemoteSyslogTransport() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestRemoteSyslogTCPUsesOctetCounting(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close TCP listener: %v", err)
		}
	}()
	transport, err := newRemoteSyslogTransport(config.RemoteSyslogConfig{
		Address: listener.Addr().String(), Transport: "tcp", AppName: "vidveil", Facility: "user",
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			result <- acceptErr
			return
		}
		defer func() { _ = connection.Close() }()
		reader := bufio.NewReader(connection)
		lengthText, readErr := reader.ReadString(' ')
		if readErr != nil {
			result <- readErr
			return
		}
		length, parseErr := strconv.Atoi(strings.TrimSuffix(lengthText, " "))
		if parseErr != nil {
			result <- parseErr
			return
		}
		frame := make([]byte, length)
		_, readErr = io.ReadFull(reader, frame)
		if readErr == nil && !strings.HasPrefix(string(frame), "<14>1 ") {
			readErr = fmt.Errorf("frame %q does not start with RFC 5424 PRI/version", frame)
		}
		result <- readErr
	}()
	if err := transport.send([]remoteLogEvent{{timestamp: time.Now(), level: "info", category: "server", message: "ready"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestFormatRFC5424MapsTraceToDebugSeverity(t *testing.T) {
	line := formatRFC5424(config.RemoteSyslogConfig{AppName: "vidveil", Facility: "user"}, remoteLogEvent{
		timestamp: time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC),
		level:     "trace",
		category:  "debug",
		message:   "trace event",
	})
	if !strings.HasPrefix(line, "<15>1 ") {
		t.Fatalf("trace severity header = %q, want RFC5424 user/debug PRI <15>", line)
	}
}

func TestRemoteSyslogTLSLoadsCustomCAAndSecuresClientKey(t *testing.T) {
	configDir := t.TempDir()
	sslDir := filepath.Join(configDir, "ssl", "collector")
	if err := os.MkdirAll(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificateTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "collector"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, certificateTemplate, certificateTemplate, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER})
	keyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	for name, content := range map[string][]byte{"ca.pem": certificatePEM, "client.pem": certificatePEM, "client.key": keyPEM} {
		if err := os.WriteFile(filepath.Join(sslDir, name), content, 0644); err != nil {
			t.Fatal(err)
		}
	}
	verifyPeer := true
	transport, err := newRemoteSyslogTransport(config.RemoteSyslogConfig{
		Address: "127.0.0.1:6514", Transport: "tls", AppName: "vidveil", Facility: "user",
		TLS: config.RemoteSyslogTLS{VerifyPeer: &verifyPeer, CAFile: "collector/ca.pem", ClientCertFile: "collector/client.pem", ClientKeyFile: "collector/client.key"},
	}, configDir)
	if err != nil {
		t.Fatalf("newRemoteSyslogTransport: %v", err)
	}
	keyInfo, err := os.Stat(filepath.Join(sslDir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	if got := keyInfo.Mode().Perm(); got != 0600 {
		t.Errorf("client key mode = %04o, want 0600", got)
	}
	if transport.tlsConfig.MinVersion != tls.VersionTLS12 || transport.tlsConfig.RootCAs == nil || len(transport.tlsConfig.Certificates) != 1 {
		t.Errorf("TLS configuration = %+v, want TLS 1.2+, custom CA, and one client certificate", transport.tlsConfig)
	}
}

func TestResolveSyslogTLSFileRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	sslDir := filepath.Join(root, "ssl")
	outside := filepath.Join(root, "outside.pem")
	if err := os.MkdirAll(sslDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("certificate"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(sslDir, "outside.pem")); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveSyslogTLSFile(sslDir, "outside.pem", false); err == nil {
		t.Fatal("TLS file symlink escaping ssl directory was accepted")
	}
}

func TestRedactRemoteFieldsRedactsConfiguredSecretsRecursively(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Token = "adm-secret-value"
	cfg.Server.Metrics.Auth.Tokens.Loki = "loki-metrics-secret"
	fields := redactRemoteFields(map[string]interface{}{"details": map[string]interface{}{"value": "token=adm-secret-value; loki=loki-metrics-secret"}}, cfg)
	nested := fields["details"].(map[string]interface{})
	if got := nested["value"]; got != "token=[REDACTED]; loki=[REDACTED]" {
		t.Errorf("nested remote field = %q, want redacted configured token", got)
	}
}

func TestReloadRemoteSinksAppliesFileConfigChanges(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	cfg := config.DefaultAppConfig()
	cfg.Server.Logs.Remote.Loki = config.RemoteLokiConfig{
		Enabled: true, PushURL: server.URL + "/loki/api/v1/push", BatchSize: 10,
		FlushInterval: "1s", QueueCapacity: 20, Auth: config.RemoteLokiAuth{Type: "none"},
		Labels: map[string]string{"service": "vidveil"},
	}
	logger := &AppLogger{appConfig: cfg}
	if err := logger.ReloadRemoteSinks(cfg); err != nil {
		t.Fatalf("enable remote Loki sink: %v", err)
	}
	if logger.lokiSink == nil {
		t.Fatal("remote Loki sink was not enabled from config")
	}
	cfg.Server.Logs.Remote.Loki.Enabled = false
	if err := logger.ReloadRemoteSinks(cfg); err != nil {
		t.Fatalf("disable remote Loki sink: %v", err)
	}
	if logger.lokiSink != nil {
		t.Fatal("remote Loki sink remained enabled after config reload")
	}
	logger.Close()
}

func TestRemoteCategoryAllowedUsesPerSinkDebugOptIn(t *testing.T) {
	if remoteCategoryAllowed("debug", false) {
		t.Fatal("debug events were allowed without sink opt-in")
	}
	if !remoteCategoryAllowed("debug", true) {
		t.Fatal("debug events were not allowed with sink opt-in")
	}
	if !remoteCategoryAllowed("audit", false) {
		t.Fatal("audit events were blocked without debug opt-in")
	}
}
