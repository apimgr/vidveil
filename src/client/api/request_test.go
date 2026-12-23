// SPDX-License-Identifier: MIT
package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/client/paths"
)

func TestDoAPIRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prefix/api/v1/stats" || r.URL.Query().Get("period") != "day" {
			t.Errorf("request URL = %q, want /prefix/api/v1/stats?period=day", r.URL.RequestURI())
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("authorization = %q, want bearer token", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewAPIClient(server.URL+"/prefix/", "secret", 5, "v1")
	response, err := client.DoAPIRequest(http.MethodGet, "/api/v1/stats?period=day", nil)
	if err != nil {
		t.Fatalf("DoAPIRequest(): %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusNoContent)
	}
}

func TestDoAPIRequestRejectsUnsafeInput(t *testing.T) {
	client := NewAPIClient("https://example.test", "", 5, "v1")
	tests := []struct {
		name   string
		method string
		path   string
	}{
		{name: "unsupported method", method: http.MethodConnect, path: "/api/v1/stats"},
		{name: "outside API", method: http.MethodGet, path: "/server/preferences"},
		{name: "absolute URL", method: http.MethodGet, path: "https://other.test/api/v1/stats"},
		{name: "path traversal", method: http.MethodGet, path: "/api/v1/../private"},
		{name: "encoded traversal", method: http.MethodGet, path: "/api/v1/%2e%2e/private"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if response, err := client.DoAPIRequest(test.method, test.path, nil); err == nil {
				if response != nil {
					_ = response.Body.Close()
				}
				t.Fatal("DoAPIRequest() succeeded for unsafe input")
			}
		})
	}
}

func TestDoAPIRequestRetriesIdempotentTransientResponses(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		if request.Method != http.MethodGet {
			t.Errorf("request method = %q, want GET", request.Method)
		}
		if requests < 3 {
			writer.Header().Set("Retry-After", "0")
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewAPIClient(server.URL, "", 5, "v1")
	client.SetRetryPolicy(2, 0)
	response, err := client.DoAPIRequest(http.MethodGet, "/api/v1/stats", nil)
	if err != nil {
		t.Fatalf("DoAPIRequest(): %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusNoContent)
	}
	if requests != 3 {
		t.Fatalf("request count = %d, want 3", requests)
	}
}

func TestRetryDelayForPreservesLargeRetryAfterSeconds(t *testing.T) {
	client := NewAPIClient("https://example.test", "", 5, "v1")
	client.SetRetryPolicy(3, time.Second)
	response := &http.Response{Header: http.Header{"Retry-After": []string{"999999999999999999999999999999999999999"}}}
	want := time.Duration(int64(^uint64(0)>>1)/int64(time.Second)) * time.Second
	if got := client.retryDelayFor(0, response); got != want {
		t.Fatalf("retryDelayFor() = %v, want %v", got, want)
	}
}

func TestRetryDelayForUsesHalfToFullJitter(t *testing.T) {
	client := NewAPIClient("https://example.test", "", 5, "v1")
	client.SetRetryPolicy(3, time.Second)
	for range 100 {
		if got := client.retryDelayFor(0, nil); got < 500*time.Millisecond || got > time.Second {
			t.Fatalf("retryDelayFor() = %v, want [500ms, 1s]", got)
		}
	}
}

func TestIsRetryableErrorRequiresTypedNetworkFailure(t *testing.T) {
	if !isRetryableError(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}) {
		t.Fatal("typed connection refusal should be retryable")
	}
	if isRetryableError(&url.Error{Op: "Get", URL: "https://example.test", Err: errors.New("redirect blocked")}) {
		t.Fatal("non-network URL error should not be retryable")
	}
}

func TestDoRequestReturnsLastResponseWhenRetryWaitExceedsDeadline(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests++
		writer.Header().Set("Retry-After", "1")
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client := NewAPIClient(server.URL, "", 5, "v1")
	client.SetRetryPolicy(3, time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.doRequest(request)
	if err != nil {
		t.Fatalf("doRequest() error = %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusServiceUnavailable || requests != 1 {
		t.Fatalf("response status/requests = %d/%d, want 503/1", response.StatusCode, requests)
	}
}

func TestRetryDelayForCapsConfiguredBaseDelay(t *testing.T) {
	client := NewAPIClient("https://example.test", "", 5, "v1")
	client.SetRetryPolicy(3, time.Hour)
	if got := client.retryDelayFor(0, nil); got != 30*time.Second {
		t.Fatalf("retryDelayFor() = %v, want 30s", got)
	}
}

func TestDoAPIRequestDoesNotRetryNonIdempotentPost(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests++
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := NewAPIClient(server.URL, "", 5, "v1")
	client.SetRetryPolicy(3, 0)
	response, err := client.DoAPIRequest(http.MethodPost, "/api/v1/search", strings.NewReader(`{"query":"test"}`))
	if err != nil {
		t.Fatalf("DoAPIRequest(): %v", err)
	}
	_ = response.Body.Close()
	if requests != 1 {
		t.Fatalf("request count = %d, want 1", requests)
	}
}

func TestAutodiscoverReadsOnlyDocumentedMetadataEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/autodiscover" {
			t.Errorf("request path = %q, want /api/autodiscover", request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"ok":true,"data":{"name":"vidveil","version":"1.2.3","api":{"current_version":"v1"},"urls":["https://vidveil.example.test"],"cli_versions":{}}}`)
	}))
	defer server.Close()

	client := NewAPIClient(server.URL, "", 5, "v1")
	discovery, err := client.Autodiscover()
	if err != nil {
		t.Fatalf("Autodiscover(): %v", err)
	}
	if !discovery.Ok || discovery.Name != "vidveil" || discovery.Version != "1.2.3" || discovery.API.CurrentVersion != "v1" {
		t.Fatalf("Autodiscover() = %+v, want documented VidVeil metadata", discovery)
	}
	if len(discovery.URLs) != 1 || discovery.URLs[0] != "https://vidveil.example.test" {
		t.Fatalf("Autodiscover() URLs = %v, want the documented public origin", discovery.URLs)
	}
}

func TestDoAPIRequestCanStreamBinaryResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "binary")
	}))
	defer server.Close()

	client := NewAPIClient(server.URL, "", 5, "v1")
	response, err := client.DoAPIRequest(http.MethodGet, "/api/v1/proxy/videos", nil)
	if err != nil {
		t.Fatalf("DoAPIRequest(): %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("content type = %q", response.Header.Get("Content-Type"))
	}
}

func TestCaptureIssuedOwnerToken(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", root)
	} else {
		t.Setenv("HOME", root)
	}
	client := NewAPIClient("https://example.test", "", 5, "v1")
	if err := client.CaptureIssuedOwnerToken([]byte(`{"ok":true,"data":{"owner_token":"own_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"}}`)); err != nil {
		t.Fatalf("CaptureIssuedOwnerToken(): %v", err)
	}
	if client.token != "own_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456" {
		t.Fatal("issued token was not applied to the API client")
	}
	tokenPath := paths.TokenFile()
	content, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("reading token file: %v", err)
	}
	if string(content) != client.token {
		t.Fatal("issued token was not persisted")
	}
}

func TestSaveIssuedLinkedTokenRequiresAndUsesExplicitPrivateFile(t *testing.T) {
	token := "own_ABCDEFGHIJKLMNOPQRSTUVWXYZ123456"
	responseBody := []byte(`{"ok":true,"data":{"linked_token":"` + token + `"}}`)
	if err := SaveIssuedLinkedToken(responseBody, ""); err == nil {
		t.Fatal("SaveIssuedLinkedToken() without a path succeeded")
	}
	tokenDir := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tokenDir, 0o700); err != nil {
			t.Fatal("make private token directory:", err)
		}
	}
	tokenPath := filepath.Join(tokenDir, "linked-token")
	if err := SaveIssuedLinkedToken(responseBody, tokenPath); err != nil {
		t.Fatalf("SaveIssuedLinkedToken(): %v", err)
	}
	content, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("reading linked token file: %v", err)
	}
	if string(content) != token {
		t.Fatal("linked token file does not contain the issued token")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(tokenPath)
		if err != nil {
			t.Fatalf("stat linked token file: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("linked token file mode = %o, want 600", info.Mode().Perm())
		}
	}
}

func TestPersistBinaryResponseWritesPrivateFile(t *testing.T) {
	outputDir := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Chmod(outputDir, 0o700); err != nil {
			t.Fatal("make private output directory:", err)
		}
	}
	outputPath := filepath.Join(outputDir, "response.bin")
	if err := PersistBinaryResponse(outputPath, strings.NewReader("binary data")); err != nil {
		t.Fatalf("PersistBinaryResponse(): %v", err)
	}
	content, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatalf("reading binary output: %v", err)
	}
	if string(content) != "binary data" {
		t.Fatalf("binary output = %q, want binary data", content)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(outputPath)
		if err != nil {
			t.Fatalf("stat binary output: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("binary output mode = %o, want 600", info.Mode().Perm())
		}
	}
}

func TestPrivateFileWritersRejectSymlinks(t *testing.T) {
	for _, writer := range []struct {
		name string
		call func(string) error
	}{
		{name: "token", call: func(path string) error { return PersistTokenFile(path, "secret-token") }},
		{name: "binary", call: func(path string) error { return PersistBinaryResponse(path, strings.NewReader("binary data")) }},
	} {
		t.Run(writer.name, func(t *testing.T) {
			dir := t.TempDir()
			target := dir + "/unrelated"
			if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
				t.Fatal("create target:", err)
			}
			link := dir + "/output"
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("create symlink: %v", err)
			}
			if err := writer.call(link); err == nil {
				t.Fatal("private file writer accepted a symbolic link")
			}
			content, err := os.ReadFile(target)
			if err != nil {
				t.Fatal("read target:", err)
			}
			if string(content) != "keep" {
				t.Fatalf("symlink target changed to %q", content)
			}
		})
	}
}

func TestPrivateFileWritersRejectSharedDirectories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory modes are not Windows ACLs")
	}
	for _, writer := range []struct {
		name string
		call func(string) error
	}{
		{name: "token", call: func(path string) error { return PersistTokenFile(path, "secret-token") }},
		{name: "binary", call: func(path string) error { return PersistBinaryResponse(path, strings.NewReader("binary data")) }},
	} {
		t.Run(writer.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal("make shared-mode fixture:", err)
			}
			outputPath := filepath.Join(dir, "output")
			if err := writer.call(outputPath); err == nil {
				t.Fatal("private file writer accepted a shared directory")
			}
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatal("stat shared-mode directory:", err)
			}
			if info.Mode().Perm() != 0o755 {
				t.Fatalf("shared-mode directory changed to %04o, want 0755", info.Mode().Perm())
			}
			if _, err := os.Lstat(outputPath); !os.IsNotExist(err) {
				t.Fatalf("output file exists after refusing shared directory: err=%v", err)
			}
		})
	}
}
