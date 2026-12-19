// SPDX-License-Identifier: MIT
package ratelimit

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
)

func newAuthBudgetTestLimiter() *WindowLimiter {
	now := time.Now().UTC()
	limiter := &WindowLimiter{
		rules: WindowRules{
			Read:         config.RateLimitClassConfig{Requests: 100, Window: 60},
			Write:        config.RateLimitClassConfig{Requests: 100, Window: 60},
			Health:       config.RateLimitClassConfig{Requests: 100, Window: 60},
			Strict:       config.RateLimitClassConfig{Requests: 100, Window: 60},
			AuthFailures: config.RateLimitClassConfig{Requests: 5, Window: 900, PrefixRequests: 20, GlobalRequests: 1},
			GlobalBurst:  100,
		},
		memory:      NewMemoryWindowStore([]byte("auth-budget-test-key")),
		cacheConfig: config.CacheConfig{Type: "redis"},
		identity: func(*http.Request) (string, string) {
			return "192.0.2.1", "192.0.2.1"
		},
		nextRetry: now.Add(time.Hour),
	}
	limiter.fallback.Store(true)
	return limiter
}

func TestWindowLimiterGlobalAuthFailureBudgetLimitsOnlyFailures(t *testing.T) {
	limiter := newAuthBudgetTestLimiter()
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer valid" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("invalid credentials"))
	})
	handler := limiter.Middleware(next)

	firstRequest := httptest.NewRequest(http.MethodGet, "/api/v1/private", nil)
	firstRequest.Header.Set("Authorization", "Bearer invalid")
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, firstRequest)
	if first.Code != http.StatusUnauthorized {
		t.Fatalf("first invalid request status = %d, want 401", first.Code)
	}
	secondRequest := httptest.NewRequest(http.MethodGet, "/api/v1/private", nil)
	secondRequest.Header.Set("Authorization", "Bearer invalid")
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, secondRequest)
	if second.Code != http.StatusTooManyRequests || second.Header().Get("Retry-After") == "" {
		t.Fatalf("over-budget failure status = %d, Retry-After = %q; want 429 with Retry-After", second.Code, second.Header().Get("Retry-After"))
	}
	if second.Body.Len() == 0 || second.Body.String() == "invalid credentials" {
		t.Fatalf("over-budget response body = %q, want rate-limit response", second.Body.String())
	}
	validRequest := httptest.NewRequest(http.MethodGet, "/api/v1/private", nil)
	validRequest.Header.Set("Authorization", "Bearer valid")
	valid := httptest.NewRecorder()
	handler.ServeHTTP(valid, validRequest)
	if valid.Code != http.StatusOK {
		t.Fatalf("valid request status = %d, want 200 despite exhausted failed-auth budget", valid.Code)
	}
}

func TestWindowLimiterPrefixAuthFailureBudgetUsesSameWindow(t *testing.T) {
	limiter := newAuthBudgetTestLimiter()
	limiter.rules.AuthFailures.PrefixRequests = 1
	now := time.Now().UTC()
	if _, limited, err := limiter.recordAuthFailureBudget(context.Background(), "192.0.2.1", "own_1234", true, now, 15*time.Minute); err != nil || limited {
		t.Fatalf("first prefix-budget failure = (limited %t, err %v), want allowed", limited, err)
	}
	retry, limited, err := limiter.recordAuthFailureBudget(context.Background(), "192.0.2.2", "own_1234", true, now, 15*time.Minute)
	if err != nil {
		t.Fatalf("check prefix budget: %v", err)
	}
	if !limited || retry <= 0 {
		t.Fatalf("prefix budget result = (%s, %t), want a positive retry delay", retry, limited)
	}
}

func TestDatabaseAuthFailureBudgetsAtomicallyRejectConcurrentExcess(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: ":memory:"})
	if err != nil {
		t.Fatalf("open in-memory database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE rate_limits (
		key TEXT PRIMARY KEY,
		count INTEGER NOT NULL DEFAULT 1,
		prev_count INTEGER NOT NULL DEFAULT 0,
		window_start INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	)`)
	if err != nil {
		t.Fatalf("create rate limit table: %v", err)
	}
	store := NewDatabaseWindowStore(db, []byte("database-auth-budget-test-key"))
	now := time.Now().UTC()
	var allowed atomic.Int32
	var limited atomic.Int32
	var failures atomic.Int32
	var requests sync.WaitGroup
	for range 12 {
		requests.Add(1)
		go func() {
			defer requests.Done()
			_, wasLimited, err := store.RecordAuthFailureBudget(context.Background(), "192.0.2.10", "", false, now, 15*time.Minute, 12, 0, 1)
			if err != nil {
				failures.Add(1)
			} else if wasLimited {
				limited.Add(1)
			} else {
				allowed.Add(1)
			}
		}()
	}
	requests.Wait()
	if failures.Load() != 0 || allowed.Load() != 1 || limited.Load() != 11 {
		t.Fatalf("database budget results = allowed %d, limited %d, errors %d; want 1, 11, 0", allowed.Load(), limited.Load(), failures.Load())
	}
}

func TestWindowLimiterCacheFallbackPersistsAndCountsAuthFailures(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: ":memory:"})
	if err != nil {
		t.Fatalf("open in-memory database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE rate_limits (
		key TEXT PRIMARY KEY,
		count INTEGER NOT NULL DEFAULT 1,
		prev_count INTEGER NOT NULL DEFAULT 0,
		window_start INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	)`)
	if err != nil {
		t.Fatalf("create rate limit table: %v", err)
	}
	key := []byte("persistent-auth-budget-test-key")
	limiter := &WindowLimiter{
		rules:       newAuthBudgetTestLimiter().rules,
		db:          NewDatabaseWindowStore(db, key),
		memory:      NewMemoryWindowStore(key),
		cacheConfig: config.CacheConfig{Type: "redis"},
		persist:     true,
	}
	limiter.fallback.Store(true)
	first, limited, err := limiter.recordAuthFailureBudget(context.Background(), "192.0.2.20", "", false, time.Now().UTC(), 15*time.Minute)
	if err != nil || limited || first != 0 {
		t.Fatalf("first fallback failure = (retry %s, limited %t, err %v), want allowed", first, limited, err)
	}
	globalCount, err := limiter.memory.Count(context.Background(), "auth-failure-global", "auth_failure_global", time.Now().UTC(), 15*time.Minute)
	if err != nil || globalCount != 1 {
		t.Fatalf("fallback global counter = %d, err %v; want 1", globalCount, err)
	}
	globalCount, err = limiter.db.Count(context.Background(), "auth-failure-global", "auth_failure_global", time.Now().UTC(), 15*time.Minute)
	if err != nil || globalCount != 1 {
		t.Fatalf("persisted global counter = %d, err %v; want 1", globalCount, err)
	}
}

func TestWindowLimiterGlobalAuthFailureBudgetSerializesConcurrentFailures(t *testing.T) {
	limiter := newAuthBudgetTestLimiter()
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ready <- struct{}{}
		<-release
		w.WriteHeader(http.StatusUnauthorized)
	})
	handler := limiter.Middleware(next)
	responses := []*httptest.ResponseRecorder{httptest.NewRecorder(), httptest.NewRecorder()}
	var requests sync.WaitGroup
	for index := range responses {
		requests.Add(1)
		go func(response *httptest.ResponseRecorder) {
			defer requests.Done()
			request := httptest.NewRequest(http.MethodGet, "/api/v1/private", nil)
			request.Header.Set("Authorization", "Bearer invalid")
			handler.ServeHTTP(response, request)
		}(responses[index])
	}
	<-ready
	<-ready
	close(release)
	requests.Wait()
	statusCounts := map[int]int{}
	for _, response := range responses {
		statusCounts[response.Code]++
	}
	if statusCounts[http.StatusUnauthorized] != 1 || statusCounts[http.StatusTooManyRequests] != 1 {
		t.Fatalf("concurrent auth statuses = %v, want one 401 and one 429", statusCounts)
	}
}

func TestAuthFailureResponseWriterReadFromStaysReplaceable(t *testing.T) {
	recorder := httptest.NewRecorder()
	capture := newAuthFailureResponseWriter(recorder)
	capture.WriteHeader(http.StatusUnauthorized)
	body := bytes.Repeat([]byte("x"), 70<<10)
	written, err := capture.ReadFrom(bytes.NewReader(body))
	if err != io.ErrShortWrite || written != 64<<10 {
		t.Fatalf("ReadFrom = (%d, %v), want (%d, %v)", written, err, 64<<10, io.ErrShortWrite)
	}
	if recorder.Body.Len() != 0 {
		t.Fatalf("unauthorized response committed %d bytes before budget decision", recorder.Body.Len())
	}
	capture.discard()
	writeWindowLimitResponse(recorder, time.Second)
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("over-budget response status = %d, want 429", recorder.Code)
	}
	if bytes.Contains(recorder.Body.Bytes(), []byte("xxxxxxxx")) {
		t.Fatal("over-budget response retained the buffered unauthorized body")
	}
}
