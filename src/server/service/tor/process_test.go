// SPDX-License-Identifier: MIT
package tor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cretz/bine/control"
)

func TestWaitControlPortAcceptsLateCompleteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "control_port")
	if err := os.WriteFile(path, []byte("PORT=127.0.0.1:"), 0600); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = os.WriteFile(path, []byte("PORT=127.0.0.1:65535\n"), 0600)
	}()
	process := &torProcess{done: make(chan struct{}), output: &processOutput{}}
	address, err := waitControlPort(context.Background(), process, path, time.Second)
	if err != nil {
		t.Fatalf("waitControlPort() error = %v", err)
	}
	if address != "127.0.0.1:65535" {
		t.Fatalf("waitControlPort() = %q", address)
	}
}

func TestWaitControlPortRejectsInvalidAndPartialLines(t *testing.T) {
	for _, line := range []string{"", "PORT=127.0.0.1:0\n", "PORT=0.0.0.0:9051\n", "PORT=127.0.0.1:1234"} {
		t.Run(line, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "control_port")
			if err := os.WriteFile(path, []byte(line), 0600); err != nil {
				t.Fatal(err)
			}
			process := &torProcess{done: make(chan struct{}), output: &processOutput{}}
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
			defer cancel()
			if address, err := waitControlPort(ctx, process, path, 25*time.Millisecond); err == nil || address != "" {
				t.Fatalf("waitControlPort() = (%q, %v), want timeout", address, err)
			}
		})
	}
}

func TestWaitControlPortFailsWhenChildExits(t *testing.T) {
	done := make(chan struct{})
	close(done)
	process := &torProcess{done: done, err: errors.New("bad torrc"), output: &processOutput{}}
	if _, err := waitControlPort(context.Background(), process, filepath.Join(t.TempDir(), "missing"), time.Second); err == nil {
		t.Fatal("waitControlPort() succeeded after the Tor child exited")
	}
}

func TestRetryControlDialRetriesTransientFailure(t *testing.T) {
	attempts := 0
	want := &control.Conn{}
	conn, err := retryControlDial(context.Background(), "127.0.0.1:1", func(context.Context, string) (*control.Conn, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("control port is not ready")
		}
		return want, nil
	})
	if err != nil {
		t.Fatalf("retryControlDial() error = %v", err)
	}
	if conn != want || attempts != 2 {
		t.Fatalf("retryControlDial() = (%p, %d attempts), want (%p, 2 attempts)", conn, attempts, want)
	}
}

func TestRetryControlDialRecoversFromConnectionReset(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	serverErr := make(chan error, 1)
	go func() {
		for attempt := 0; attempt < 2; attempt++ {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				serverErr <- acceptErr
				return
			}
			if attempt == 0 {
				_ = conn.Close()
				continue
			}
			reader := bufio.NewReader(conn)
			command, readErr := reader.ReadString('\n')
			if readErr != nil {
				_ = conn.Close()
				serverErr <- readErr
				return
			}
			if command != "PROTOCOLINFO\r\n" {
				_ = conn.Close()
				serverErr <- fmt.Errorf("command = %q, want PROTOCOLINFO", command)
				return
			}
			if _, writeErr := conn.Write([]byte("250-PROTOCOLINFO 1\r\n250-AUTH METHODS=NULL\r\n250-VERSION Tor=\"0.4.9.18\"\r\n250 OK\r\n")); writeErr != nil {
				_ = conn.Close()
				serverErr <- writeErr
				return
			}
			command, readErr = reader.ReadString('\n')
			if readErr != nil {
				_ = conn.Close()
				serverErr <- readErr
				return
			}
			if command != "AUTHENTICATE\r\n" {
				_ = conn.Close()
				serverErr <- fmt.Errorf("command = %q, want AUTHENTICATE", command)
				return
			}
			_, writeErr := conn.Write([]byte("250 OK\r\n"))
			_ = conn.Close()
			serverErr <- writeErr
			return
		}
		serverErr <- errors.New("control client did not reconnect")
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := retryControlDial(ctx, listener.Addr().String(), dialControl)
	if err != nil {
		t.Fatalf("retryControlDial() error = %v", err)
	}
	_ = conn.Close()
	if err := <-serverErr; err != nil {
		t.Fatalf("mock Tor control server: %v", err)
	}
}

func TestRetryControlDialAllowsSlowControlHandshake(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	serverErr := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			serverErr <- acceptErr
			return
		}
		defer func() { _ = conn.Close() }()
		reader := bufio.NewReader(conn)
		command, readErr := reader.ReadString('\n')
		if readErr != nil {
			serverErr <- readErr
			return
		}
		if command != "PROTOCOLINFO\r\n" {
			serverErr <- fmt.Errorf("command = %q, want PROTOCOLINFO", command)
			return
		}
		time.Sleep(1200 * time.Millisecond)
		if _, writeErr := conn.Write([]byte("250-PROTOCOLINFO 1\r\n250-AUTH METHODS=NULL\r\n250-VERSION Tor=\"0.4.9.18\"\r\n250 OK\r\n")); writeErr != nil {
			serverErr <- writeErr
			return
		}
		command, readErr = reader.ReadString('\n')
		if readErr != nil {
			serverErr <- readErr
			return
		}
		if command != "AUTHENTICATE\r\n" {
			serverErr <- fmt.Errorf("command = %q, want AUTHENTICATE", command)
			return
		}
		_, writeErr := conn.Write([]byte("250 OK\r\n"))
		serverErr <- writeErr
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	conn, err := retryControlDial(ctx, listener.Addr().String(), dialControl)
	if err != nil {
		t.Fatalf("retryControlDial() error = %v", err)
	}
	_ = conn.Close()
	if err := <-serverErr; err != nil {
		t.Fatalf("mock Tor control server: %v", err)
	}
}

func TestRetryControlDialBoundsAttemptsInsideAuthenticationWindow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
	defer cancel()
	attempts := 0
	_, err := retryControlDial(ctx, "127.0.0.1:1", func(ctx context.Context, _ string) (*control.Conn, error) {
		attempts++
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("retryControlDial() error = %v, want context deadline exceeded", err)
	}
	if attempts < 2 {
		t.Fatalf("retryControlDial() made %d attempts, want retries after a per-attempt timeout", attempts)
	}
}

func TestRetryControlDialReturnsAuthenticationFailureImmediately(t *testing.T) {
	attempts := 0
	want := &textproto.Error{Code: control.StatusErrBadAuthentication, Msg: "bad authentication"}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	conn, err := retryControlDial(ctx, "127.0.0.1:1", func(context.Context, string) (*control.Conn, error) {
		attempts++
		return nil, want
	})
	var protocolErr *textproto.Error
	if conn != nil || !errors.As(err, &protocolErr) || protocolErr.Code != control.StatusErrBadAuthentication {
		t.Fatalf("retryControlDial() = (%p, %v), want immediate Tor authentication error", conn, err)
	}
	if attempts != 1 {
		t.Fatalf("retryControlDial() made %d attempts, want 1", attempts)
	}
}

func TestIsTorAuthenticationFailureOnlyMatchesStatus515(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "authentication rejected", err: &textproto.Error{Code: control.StatusErrBadAuthentication}, want: true},
		{name: "other control error", err: &textproto.Error{Code: control.StatusErrInternalError}, want: false},
		{name: "network failure", err: errors.New("connection refused"), want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isTorAuthenticationFailure(test.err); got != test.want {
				t.Fatalf("isTorAuthenticationFailure(%v) = %t, want %t", test.err, got, test.want)
			}
		})
	}
}

func TestDialControlAppliesContextDeadlineToAuthentication(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	stopServer := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(stopServer) }) }
	defer stop()
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			defer func() { _ = conn.Close() }()
			<-stopServer
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, dialErr := dialControl(ctx, listener.Addr().String())
		result <- dialErr
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("dialControl() succeeded without a Tor control response")
		}
	case <-time.After(time.Second):
		stop()
		_ = listener.Close()
		if err := <-result; err == nil {
			t.Fatal("dialControl() unexpectedly succeeded after the server closed")
		}
		t.Fatal("dialControl() exceeded its context deadline during authentication")
	}
}

func TestRetryControlDialStopsAtContextDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	conn, err := retryControlDial(ctx, "127.0.0.1:1", func(context.Context, string) (*control.Conn, error) {
		return nil, errors.New("control port is not ready")
	})
	if conn != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("retryControlDial() = (%p, %v), want nil and deadline exceeded", conn, err)
	}
}

func TestSpawnTorRemovesStaleControlPortBeforeStart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "control_port")
	if err := os.WriteFile(path, []byte("PORT=127.0.0.1:1234\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := spawnTor(context.Background(), filepath.Join(dir, "missing-tor"), "", dir)
	if err == nil {
		t.Fatal("spawnTor() unexpectedly started a missing binary")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale control_port still exists: %v", err)
	}
}

func TestWaitDescriptorUploadFiltersAddressAndReportsFailure(t *testing.T) {
	events := make(chan control.Event, 3)
	events <- &control.HSDescEvent{Action: "FAILED", Address: "another-service", Reason: "UPLOAD_REJECTED"}
	events <- &control.HSDescEvent{Action: "FAILED", Address: "testaddress", Reason: "UPLOAD_REJECTED"}
	events <- &control.HSDescEvent{Action: "UPLOADED", Address: "testaddress"}
	var failures []string
	err := waitDescriptorUpload(context.Background(), events, "testaddress.onion", func(reason string) {
		failures = append(failures, reason)
	})
	if err != nil {
		t.Fatalf("waitDescriptorUpload() error = %v", err)
	}
	if len(failures) != 1 || failures[0] != "UPLOAD_REJECTED" {
		t.Fatalf("failure callbacks = %#v", failures)
	}
}

func TestWaitDescriptorUploadHonorsTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := waitDescriptorUpload(ctx, make(chan control.Event), "testaddress.onion", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitDescriptorUpload() error = %v, want deadline exceeded", err)
	}
}
