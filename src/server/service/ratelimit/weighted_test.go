// SPDX-License-Identifier: MIT
package ratelimit

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMemoryWindowRequestFirstAndWeightedRollover(t *testing.T) {
	store := NewMemoryWindowStore([]byte("installation-secret"))
	window := 10 * time.Second
	start := time.Unix(100, 0)
	for i := 0; i < 2; i++ {
		decision, err := store.Check(context.Background(), "client-a", "read", start.Add(time.Duration(i)*time.Second), 2, window, 20, window)
		if err != nil || !decision.Allowed {
			t.Fatalf("request %d: allowed=%v err=%v", i+1, decision.Allowed, err)
		}
	}
	decision, err := store.Check(context.Background(), "client-a", "read", start.Add(2*time.Second), 2, window, 20, window)
	if err != nil || decision.Allowed {
		t.Fatalf("limit request: allowed=%v err=%v", decision.Allowed, err)
	}

	rolled, err := store.Check(context.Background(), "client-b", "read", start.Add(10*time.Second), 10, window, 20, window)
	if err != nil || !rolled.Allowed {
		t.Fatalf("first request after rollover: allowed=%v err=%v", rolled.Allowed, err)
	}
	state := store.Snapshot()[rateLimitKey([]byte("installation-secret"), "client-b", "read")]
	if state.Count != 1 || state.PrevCount != 0 || state.WindowStart != start.Unix()+10 {
		t.Fatalf("unexpected first-window state: %+v", state)
	}
}

func TestReportRateLimitIsSharedAcrossTypesAndHasEmpty429(t *testing.T) {
	secret := []byte("installation-secret")
	limiter := &WindowLimiter{memory: NewMemoryWindowStore(secret)}
	limiter.reportNow = func() time.Time { return time.Unix(400, 0) }
	called := 0
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called++; w.WriteHeader(http.StatusNoContent) }))
	for i := 0; i < 11; i++ {
		path, contentType := "/api/v1/server/reports/default", "application/reports+json"
		if i == 10 {
			path, contentType = "/api/v1/server/reports/csp", "application/csp-report"
		}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("not parsed by middleware"))
		req.RemoteAddr = "203.0.113.7:4312"
		req.Header.Set("Content-Type", contentType)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if i < 10 && response.Code != http.StatusNoContent {
			t.Fatalf("report %d: status=%d", i+1, response.Code)
		}
		if i == 10 {
			if response.Code != http.StatusTooManyRequests {
				t.Fatalf("eleventh report status=%d, want 429", response.Code)
			}
			if response.Body.Len() != 0 {
				t.Fatalf("rate-limited report body is not empty: %q", response.Body.String())
			}
			if response.Header().Get("Retry-After") == "" {
				t.Fatal("rate-limited report lacks Retry-After")
			}
		}
	}
	if called != 10 {
		t.Fatalf("handler called %d times, want 10", called)
	}
	identity := "203.0.113.7"
	states := limiter.memory.Snapshot()
	if states[rateLimitKey(secret, identity, "reports_minute")].Count != 11 || states[rateLimitKey(secret, identity, "reports_burst")].Count != 11 {
		t.Fatalf("all attempts must count in both report windows: %+v", states)
	}
}

func TestReportUnsupportedMediaTypeIsPassedToHandler(t *testing.T) {
	limiter := &WindowLimiter{memory: NewMemoryWindowStore([]byte("installation-secret"))}
	called := false
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusUnsupportedMediaType)
		_, _ = io.WriteString(w, "unsupported")
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/default", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if !called || response.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("handler called=%v status=%d", called, response.Code)
	}
	if len(limiter.memory.Snapshot()) != 0 {
		t.Fatal("unsupported media type consumed report counters")
	}
}

func TestReportLimitsUseConfiguredCeilings(t *testing.T) {
	for _, test := range []struct {
		name          string
		minute, burst int
	}{
		{name: "minute ceiling", minute: 2, burst: 5},
		{name: "burst ceiling", minute: 5, burst: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			secret := []byte("installation-secret")
			limiter := &WindowLimiter{memory: NewMemoryWindowStore(secret)}
			limiter.SetReportLimits(test.minute, test.burst)
			limiter.reportNow = func() time.Time { return time.Unix(500, 0) }
			handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			for i := 0; i < 3; i++ {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/default", strings.NewReader("{}"))
				req.RemoteAddr = "203.0.113.8:4312"
				req.Header.Set("Content-Type", "application/reports+json")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				want := http.StatusNoContent
				if i == 2 {
					want = http.StatusTooManyRequests
				}
				if response.Code != want {
					t.Fatalf("configured report limit request %d status = %d, want %d", i+1, response.Code, want)
				}
			}
			states := limiter.memory.Snapshot()
			identity := "203.0.113.8"
			if states[rateLimitKey(secret, identity, "reports_minute")].Count != 3 || states[rateLimitKey(secret, identity, "reports_burst")].Count != 3 {
				t.Fatalf("configured report limits did not count the rejected attempt in both windows: %+v", states)
			}
		})
	}
}

func TestMemoryWindowKeepsPreviousWindowWeight(t *testing.T) {
	store := NewMemoryWindowStore([]byte("installation-secret"))
	window := 10 * time.Second
	start := time.Unix(200, 0)
	for i := 0; i < 2; i++ {
		if _, err := store.Check(context.Background(), "client", "write", start.Add(time.Duration(i)*time.Second), 20, window, 20, window); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Check(context.Background(), "client", "write", start.Add(10*time.Second), 20, window, 20, window); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()[rateLimitKey([]byte("installation-secret"), "client", "write")]
	if state.Count != 1 || state.PrevCount != 2 {
		t.Fatalf("previous window not retained: %+v", state)
	}
	if got := weightedCount(state, start.Add(15*time.Second), window); got != 2 {
		t.Fatalf("weighted count at half-window = %v, want 2", got)
	}
}

func TestMemoryWindowEndpointAndGlobalCounters(t *testing.T) {
	store := NewMemoryWindowStore([]byte("installation-secret"))
	now := time.Unix(300, 0)
	first, err := store.Check(context.Background(), "client", "read", now, 5, time.Minute, 2, time.Minute)
	if err != nil || !first.Allowed {
		t.Fatalf("read request: allowed=%v err=%v", first.Allowed, err)
	}
	second, err := store.Check(context.Background(), "client", "write", now, 5, time.Minute, 2, time.Minute)
	if err != nil || !second.Allowed {
		t.Fatalf("write request: allowed=%v err=%v", second.Allowed, err)
	}
	third, err := store.Check(context.Background(), "client", "health", now, 5, time.Minute, 2, time.Minute)
	if err != nil || third.Allowed {
		t.Fatalf("global ceiling request: allowed=%v err=%v", third.Allowed, err)
	}
	if got := len(store.Snapshot()); got != 4 {
		t.Fatalf("stored endpoint/global counters = %d, want 4", got)
	}
}

func TestRateLimitKeyIsOpaqueAndScoped(t *testing.T) {
	secret := []byte("installation-secret")
	key := rateLimitKey(secret, "192.0.2.10", "read")
	if strings.Contains(key, "192.0.2.10") || len(key) != 64 {
		t.Fatalf("key is not an opaque SHA-256 digest: %q", key)
	}
	if key == rateLimitKey(secret, "192.0.2.11", "read") {
		t.Fatal("different identities produced the same key")
	}
	if key == rateLimitKey(secret, "192.0.2.10", "write") {
		t.Fatal("different endpoint classes produced the same key")
	}
	if key == rateLimitKey([]byte("other-secret"), "192.0.2.10", "read") {
		t.Fatal("different installation secrets produced the same key")
	}
}
