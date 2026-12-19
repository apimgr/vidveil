// SPDX-License-Identifier: MIT
package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func TestAPIResponseCacheReusesSuccessfulJSONGet(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"ok":true,"data":{"value":"cached"}}`)
	}))
	defer server.Close()

	client := NewAPIClient(server.URL, "", 5, "v1")
	client.SetResponseCache(filepath.Join(t.TempDir(), "cache"), time.Minute, 1024)

	for index := 0; index < 2; index++ {
		response, err := client.DoAPIRequest(http.MethodGet, "/api/v1/health", nil)
		if err != nil {
			t.Fatalf("request %d: %v", index+1, err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatalf("read response %d: %v", index+1, err)
		}
		if string(body) != `{"ok":true,"data":{"value":"cached"}}` {
			t.Fatalf("response %d body = %q", index+1, body)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("server requests = %d, want cached second request", got)
	}
}

func TestAPIResponseCacheSeparatesTokensAndDoesNotCacheUnsafeResponses(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		if request.Method == http.MethodPost || request.Header.Get("Authorization") == "Bearer rejected" {
			writer.WriteHeader(http.StatusUnauthorized)
		}
		_, _ = io.WriteString(writer, `{"ok":true}`)
	}))
	defer server.Close()

	cacheDir := filepath.Join(t.TempDir(), "cache")
	for _, token := range []string{"owner-one", "owner-two", "owner-one", "rejected", "rejected"} {
		client := NewAPIClient(server.URL, token, 5, "v1")
		client.SetResponseCache(cacheDir, time.Minute, 1024)
		response, err := client.DoAPIRequest(http.MethodGet, "/api/v1/favorites", nil)
		if err != nil {
			t.Fatalf("GET request: %v", err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}
	client := NewAPIClient(server.URL, "owner-one", 5, "v1")
	client.SetResponseCache(cacheDir, time.Minute, 1024)
	for index := 0; index < 2; index++ {
		response, err := client.DoAPIRequest(http.MethodPost, "/api/v1/favorites", nil)
		if err != nil {
			t.Fatalf("POST request: %v", err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}
	if got := requests.Load(); got != 6 {
		t.Fatalf("server requests = %d, want separate tokens and uncached failures/POSTs", got)
	}
}

func TestAPIResponseCacheHonorsNoStoreAndConfiguredLimit(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/api/v1/private" {
			writer.Header().Set("Cache-Control", "public, no-store")
		}
		_, _ = io.WriteString(writer, `{"ok":true}`)
	}))
	defer server.Close()

	client := NewAPIClient(server.URL, "", 5, "v1")
	client.SetResponseCache(filepath.Join(t.TempDir(), "cache"), time.Minute, 8)
	for _, path := range []string{"/api/v1/private", "/api/v1/too-large"} {
		for attempt := 0; attempt < 2; attempt++ {
			response, err := client.DoAPIRequest(http.MethodGet, path, nil)
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil || string(body) != `{"ok":true}` {
				t.Fatalf("GET %s body = %q, error = %v", path, body, err)
			}
		}
	}
	if got := requests.Load(); got != 4 {
		t.Fatalf("server requests = %d, want no-store and oversized responses uncached", got)
	}
}

func TestAPIResponseCacheEvictsOldEntriesToRespectMaximumSize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"ok":true,"value":"a response large enough to exercise eviction"}`)
	}))
	defer server.Close()

	cacheDir := filepath.Join(t.TempDir(), "cache")
	client := NewAPIClient(server.URL, "", 5, "v1")
	client.SetResponseCache(cacheDir, time.Minute, 512)
	for index := 0; index < 6; index++ {
		response, err := client.DoAPIRequest(http.MethodGet, "/api/v1/items/"+strconv.Itoa(index), nil)
		if err != nil {
			t.Fatalf("GET item %d: %v", index, err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("read cache directory: %v", err)
	}
	var total int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatalf("stat cache entry: %v", err)
		}
		total += info.Size()
	}
	if total > 512 || len(entries) == 6 {
		t.Fatalf("cache retained %d entries totaling %d bytes above 512-byte cap", len(entries), total)
	}
}
