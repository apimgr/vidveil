// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

const (
	submitOnceRetention            = 5 * time.Second
	submitOnceMaxConcurrent        = 32
	submitOnceMaxResponseBytes     = 1 << 20
	submitOnceOversizeResponseText = "Form response exceeded the safe replay limit."
)

type submitOnceOutcome struct {
	status int
	header http.Header
	body   []byte
}

type submitOnceEntry struct {
	done    chan struct{}
	outcome submitOnceOutcome
	expires time.Time
}

type SubmitOnceStore struct {
	mu                sync.Mutex
	entries           map[string]*submitOnceEntry
	slots             chan struct{}
	sessionCookieName string
	retention         time.Duration
}

func NewSubmitOnceStore(sessionCookieName string) *SubmitOnceStore {
	if sessionCookieName == "" {
		sessionCookieName = "session_id"
	}
	return &SubmitOnceStore{
		entries:           make(map[string]*submitOnceEntry),
		slots:             make(chan struct{}, submitOnceMaxConcurrent),
		sessionCookieName: sessionCookieName,
		retention:         submitOnceRetention,
	}
}

func (s *SubmitOnceStore) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/x-www-form-urlencoded" && mediaType != "multipart/form-data" {
			next.ServeHTTP(w, r)
			return
		}
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Too many form submissions", http.StatusServiceUnavailable)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "Invalid form submission", http.StatusBadRequest)
			}
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))

		key := s.requestKey(r, body)
		entry, first := s.acquire(key)
		if !first {
			select {
			case <-entry.done:
				writeSubmitOnceResponse(w, entry.outcome)
			case <-r.Context().Done():
			}
			return
		}

		capture := newSubmitOnceResponseWriter(submitOnceMaxResponseBytes)
		finished := false
		finish := func() {
			if finished {
				return
			}
			finished = true
			if capture.status == 0 {
				capture.status = http.StatusOK
			}
			if capture.overflow {
				entry.outcome = submitOnceOutcome{
					status: http.StatusInternalServerError,
					header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}},
					body:   []byte(submitOnceOversizeResponseText + "\n"),
				}
			} else {
				entry.outcome = submitOnceOutcome{
					status: capture.status,
					header: capture.header.Clone(),
					body:   append([]byte(nil), capture.body.Bytes()...),
				}
			}
			s.complete(key, entry)
		}
		defer finish()
		next.ServeHTTP(capture, r)
		finish()
		writeSubmitOnceResponse(w, entry.outcome)
	})
}

func (s *SubmitOnceStore) requestKey(r *http.Request, body []byte) string {
	identity := ""
	for _, name := range []string{s.sessionCookieName, ownerTokenCookieName, csrfTokenCookieName} {
		if cookie, err := r.Cookie(name); err == nil && cookie.Value != "" {
			identity = name + ":" + cookie.Value
			break
		}
	}
	if identity == "" {
		identity = "ip:" + urlvar.ResolveClientIP(r)
	}
	identityHash := sha256.Sum256([]byte(identity))
	bodyHash := sha256.Sum256(body)
	keyInput := strings.Join([]string{
		hex.EncodeToString(identityHash[:]),
		r.Method,
		r.URL.Path,
		hex.EncodeToString(bodyHash[:]),
	}, "\x00")
	key := sha256.Sum256([]byte(keyInput))
	return hex.EncodeToString(key[:])
}

func (s *SubmitOnceStore) acquire(key string) (*submitOnceEntry, bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry, exists := s.entries[key]; exists {
		if entry.expires.IsZero() || entry.expires.After(now) {
			return entry, false
		}
		delete(s.entries, key)
	}
	entry := &submitOnceEntry{done: make(chan struct{})}
	s.entries[key] = entry
	return entry, true
}

func (s *SubmitOnceStore) complete(key string, entry *submitOnceEntry) {
	s.mu.Lock()
	entry.expires = time.Now().Add(s.retention)
	close(entry.done)
	s.mu.Unlock()
	time.AfterFunc(s.retention, func() {
		s.mu.Lock()
		if s.entries[key] == entry {
			delete(s.entries, key)
		}
		s.mu.Unlock()
	})
}

type submitOnceResponseWriter struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	limit    int
	overflow bool
}

func newSubmitOnceResponseWriter(limit int) *submitOnceResponseWriter {
	return &submitOnceResponseWriter{header: make(http.Header), limit: limit}
}

func (w *submitOnceResponseWriter) Header() http.Header { return w.header }

func (w *submitOnceResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *submitOnceResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if len(body) > w.limit-w.body.Len() {
		w.overflow = true
		return len(body), nil
	}
	return w.body.Write(body)
}

func writeSubmitOnceResponse(w http.ResponseWriter, outcome submitOnceOutcome) {
	for name, values := range outcome.header {
		w.Header()[name] = append([]string(nil), values...)
	}
	w.WriteHeader(outcome.status)
	_, _ = w.Write(outcome.body)
}
