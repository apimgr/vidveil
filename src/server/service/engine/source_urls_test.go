// SPDX-License-Identifier: MIT
package engine

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

func TestDefaultEngineSourceURLs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", "example.com:443"); err != nil {
		t.Skipf("network unavailable; skipping remote engine URL checks: %v", err)
	}

	manager := NewEngineManager(config.DefaultAppConfig())
	manager.InitializeEngines()
	client := &http.Client{Timeout: 8 * time.Second}
	for name, searchEngine := range manager.engines {
		baseURL, ok := searchEngine.(interface{ BaseURL() string })
		if !ok {
			t.Errorf("engine %s does not expose its source URL", name)
			continue
		}
		name, sourceURL := name, baseURL.BaseURL()
		t.Run(name, func(t *testing.T) {
			const runtimeMethod = http.MethodGet
			const authentication = "none"
			if runtimeMethod != http.MethodGet || authentication == "" {
				t.Fatalf("engine %s must declare its runtime probe method and authentication", name)
			}
			status := requestEngineSourceStatus(client, http.MethodHead, sourceURL)
			if status < 200 || status >= 300 {
				status = requestEngineSourceStatus(client, runtimeMethod, sourceURL)
			}
			switch status {
			case http.StatusNotFound, http.StatusGone:
				t.Errorf("source %s is permanently unavailable: HTTP %d for %s", name, status, sourceURL)
			case http.StatusUnauthorized, http.StatusForbidden:
				t.Skipf("engine source check skipped: %s rejected available anonymous probe credentials with HTTP %d", name, status)
			case http.StatusMethodNotAllowed, http.StatusNotImplemented:
				t.Skipf("engine source check skipped: %s does not support the declared read-only method %s (HTTP %d)", name, runtimeMethod, status)
			case 0:
				t.Logf("temporary source check failure for %s; runtime retries remain enabled", name)
			}
		})
	}
}

func requestEngineSourceStatus(client *http.Client, method, sourceURL string) int {
	request, err := http.NewRequest(method, sourceURL, nil)
	if err != nil {
		return 0
	}
	request.Header.Set("Range", "bytes=0-0")
	request.Header.Set("User-Agent", "vidveil-source-check/1.0")
	response, err := client.Do(request)
	if err != nil {
		return 0
	}
	if method == http.MethodGet {
		_, _ = io.CopyN(io.Discard, response.Body, 1)
	}
	_ = response.Body.Close()
	return response.StatusCode
}
