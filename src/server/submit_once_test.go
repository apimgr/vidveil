// SPDX-License-Identifier: MIT
package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/i18n"
)

type failedSubmitBody struct{}

func (failedSubmitBody) Read([]byte) (int, error) { return 0, errors.New("read failure") }

func (failedSubmitBody) Close() error { return nil }

func submitForm(store *SubmitOnceStore, path, body, identity string, next http.Handler) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if identity != "" {
		request.AddCookie(&http.Cookie{Name: "session_id", Value: identity})
	}
	response := httptest.NewRecorder()
	store.Middleware(next).ServeHTTP(response, request)
	return response
}

func TestSubmitOnceMiddlewareReplaysMatchingSubmissionForFiveSeconds(t *testing.T) {
	store := NewSubmitOnceStore("session_id")
	store.retention = 30 * time.Millisecond
	var calls atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/favorites")
		w.WriteHeader(http.StatusSeeOther)
		_, _ = w.Write([]byte("saved"))
	})
	body := url.Values{"name": {"favorite"}}.Encode()
	first := submitForm(store, "/favorites", body, "browser-session", next)
	second := submitForm(store, "/favorites", body, "browser-session", next)
	if calls.Load() != 1 {
		t.Fatalf("handler ran %d times, want exactly once", calls.Load())
	}
	if first.Code != http.StatusSeeOther || second.Code != first.Code || second.Header().Get("Location") != "/favorites" || second.Body.String() != first.Body.String() {
		t.Fatalf("first response=(%d,%v,%q), replay=(%d,%v,%q)", first.Code, first.Header(), first.Body.String(), second.Code, second.Header(), second.Body.String())
	}
	time.Sleep(50 * time.Millisecond)
	third := submitForm(store, "/favorites", body, "browser-session", next)
	if third.Code != http.StatusSeeOther || calls.Load() != 2 {
		t.Fatalf("request after key expiry returned %d after %d calls, want 303 after 2 calls", third.Code, calls.Load())
	}
}

func TestSubmitOnceMiddlewareWaitsAndReplaysInFlightResponse(t *testing.T) {
	store := NewSubmitOnceStore("session_id")
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		close(started)
		<-release
		w.Header().Set("Location", "/favorites")
		w.WriteHeader(http.StatusSeeOther)
		_, _ = w.Write([]byte("saved"))
	})
	body := url.Values{"name": {"favorite"}}.Encode()
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { firstDone <- submitForm(store, "/favorites", body, "browser-session", next) }()
	<-started
	secondDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { secondDone <- submitForm(store, "/favorites", body, "browser-session", next) }()
	select {
	case response := <-secondDone:
		t.Fatalf("duplicate returned before first request completed: %d", response.Code)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	first := <-firstDone
	second := <-secondDone
	if calls.Load() != 1 || first.Code != http.StatusSeeOther || second.Code != first.Code || second.Header().Get("Location") != first.Header().Get("Location") || second.Body.String() != first.Body.String() {
		t.Fatalf("calls=%d first=(%d,%q) duplicate=(%d,%q)", calls.Load(), first.Code, first.Body.String(), second.Code, second.Body.String())
	}
}

func TestSubmitOnceMiddlewareBoundsBufferedResponse(t *testing.T) {
	store := NewSubmitOnceStore("session_id")
	var calls atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(strings.Repeat("x", submitOnceMaxResponseBytes+1)))
	})
	body := url.Values{"name": {"favorite"}}.Encode()
	first := submitForm(store, "/favorites", body, "browser-session", next)
	second := submitForm(store, "/favorites", body, "browser-session", next)
	if first.Code != http.StatusInternalServerError || second.Code != first.Code || first.Body.String() != second.Body.String() {
		t.Fatalf("oversize response first=(%d,%q), replay=(%d,%q)", first.Code, first.Body.String(), second.Code, second.Body.String())
	}
	if first.Body.String() != submitOnceOversizeResponseText+"\n" || calls.Load() != 1 {
		t.Fatalf("oversize response=%q, calls=%d", first.Body.String(), calls.Load())
	}
}

func TestSubmitOnceMiddlewareKeysIdentityPathAndBody(t *testing.T) {
	store := NewSubmitOnceStore("session_id")
	var calls atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	body := url.Values{"name": {"favorite"}}.Encode()
	for _, request := range []struct {
		path     string
		body     string
		identity string
	}{
		{path: "/favorites", body: body, identity: "session-a"},
		{path: "/favorites", body: body, identity: "session-b"},
		{path: "/favorites", body: url.Values{"name": {"other"}}.Encode(), identity: "session-a"},
		{path: "/preferences", body: body, identity: "session-a"},
	} {
		response := submitForm(store, request.path, request.body, request.identity, next)
		if response.Code != http.StatusNoContent {
			t.Errorf("POST %s returned %d, want 204", request.path, response.Code)
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("different identity/path/body requests ran %d times, want 4", calls.Load())
	}
}

func TestSubmitOnceMiddlewareSkipsNonFormGETAndAPIRequests(t *testing.T) {
	store := NewSubmitOnceStore("session_id")
	var calls atomic.Int32
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/search", nil),
		httptest.NewRequest(http.MethodPost, "/api/v1/favorites", strings.NewReader(`{"name":"x"}`)),
		httptest.NewRequest(http.MethodPost, "/favorites", strings.NewReader("name=x")),
	} {
		response := httptest.NewRecorder()
		store.Middleware(next).ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Errorf("%s %s returned %d, want 204", request.Method, request.URL.Path, response.Code)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("skipped paths reached handler %d times, want 3", calls.Load())
	}
}

func TestSubmitOnceErrorsUseLocalizedMessages(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/favorites", nil)
	request.Header.Set("Accept-Language", "es")
	request.Body = failedSubmitBody{}
	response := httptest.NewRecorder()
	if _, ok := readSubmitOnceBody(response, request); ok {
		t.Fatal("readSubmitOnceBody accepted a failed body read")
	}
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), i18n.Translate(i18n.DetectLocale(request), "error.invalid_input")) {
		t.Fatalf("invalid body response = %d %q", response.Code, response.Body.String())
	}

	store := NewSubmitOnceStore("session_id")
	for range submitOnceMaxConcurrent {
		store.slots <- struct{}{}
	}
	request = httptest.NewRequest(http.MethodPost, "/favorites", nil)
	request.Header.Set("Accept-Language", "es")
	response = httptest.NewRecorder()
	if _, ok := store.acquireSubmissionSlot(response, request); ok {
		t.Fatal("acquireSubmissionSlot accepted a full submission queue")
	}
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" || !strings.Contains(response.Body.String(), i18n.Translate(i18n.DetectLocale(request), "error.rate_limited")) {
		t.Fatalf("full queue response = %d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}
}
