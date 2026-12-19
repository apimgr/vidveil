// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/go-chi/chi/v5"
)

type headResponseWriter struct {
	underlying http.ResponseWriter
	header     http.Header
	status     int
	committed  bool
	flushed    bool
	written    int64
	sniff      [512]byte
	sniffLen   int
}

func newHeadResponseWriter(underlying http.ResponseWriter) *headResponseWriter {
	header := make(http.Header)
	for key, values := range underlying.Header() {
		header[key] = append([]string(nil), values...)
	}
	return &headResponseWriter{underlying: underlying, header: header}
}

func (w *headResponseWriter) Header() http.Header {
	return w.header
}

func (w *headResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *headResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.written += int64(len(body))
	if w.header.Get("Content-Type") == "" && w.sniffLen < len(w.sniff) {
		w.sniffLen += copy(w.sniff[w.sniffLen:], body)
		if w.sniffLen > 0 && (w.sniffLen == len(w.sniff) || len(body) > 0) {
			w.header.Set("Content-Type", http.DetectContentType(w.sniff[:w.sniffLen]))
		}
	}
	return len(body), nil
}

func (w *headResponseWriter) Flush() {
	w.flushed = true
	w.commit()
	if flusher, ok := w.underlying.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *headResponseWriter) FlushError() error {
	w.Flush()
	return nil
}

func (w *headResponseWriter) finish() {
	w.commit()
}

func (w *headResponseWriter) commit() {
	if w.committed {
		return
	}
	w.committed = true
	for key := range w.underlying.Header() {
		delete(w.underlying.Header(), key)
	}
	for key, values := range w.header {
		if strings.EqualFold(key, "Set-Cookie") {
			continue
		}
		w.underlying.Header()[key] = append([]string(nil), values...)
	}
	if !w.flushed && w.underlying.Header().Get("Content-Length") == "" && w.written > 0 && w.header.Get("Transfer-Encoding") == "" {
		status := w.status
		if status == 0 {
			status = http.StatusOK
		}
		if status >= http.StatusOK && status != http.StatusNoContent && status != http.StatusResetContent && status != http.StatusNotModified {
			w.underlying.Header().Set("Content-Length", strconv.FormatInt(w.written, 10))
		}
	}
	if w.header.Get("Content-Type") == "" && w.sniffLen > 0 {
		w.underlying.Header().Set("Content-Type", http.DetectContentType(w.sniff[:w.sniffLen]))
	}
	status := w.status
	if status == 0 {
		status = http.StatusOK
	}
	w.underlying.WriteHeader(status)
}

func (s *Server) headRoutingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || !s.router.Match(chi.NewRouteContext(), http.MethodGet, r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		request := httputil.MarkHeadRequest(r.Clone(r.Context()))
		request.Method = http.MethodGet
		next.ServeHTTP(w, request)
	})
}

func headResponseMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		writer := newHeadResponseWriter(w)
		defer writer.finish()
		next.ServeHTTP(writer, r)
	})
}
