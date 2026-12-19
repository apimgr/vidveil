// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/mode"
)

// debugMiddleware logs detailed request/response info (--debug/DEBUG=true only)
func (s *Server) debugMiddleware(next http.Handler) http.Handler {
	// No-op unless debug enabled
	if !mode.IsDebugEnabled() {
		return next
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		var requestBody []byte
		bodyLimit := 0
		if s.appConfig != nil && s.appConfig.Debug.LogBodies {
			if parsed, err := config.ParseSizeBytes(s.appConfig.Debug.MaxBodyLogSize); err == nil && parsed > 0 && parsed < uint64(^uint(0)>>1) {
				bodyLimit = int(parsed)
				requestBody = readDebugRequestBody(r, bodyLimit)
			}
		}

		// Wrap response writer to capture status and size
		rw := &responseWriter{ResponseWriter: w, status: http.StatusOK, captureLimit: bodyLimit}

		// Process request
		next.ServeHTTP(rw, r)

		// Log after request completes
		responseBody := rw.body
		if rw.bodyTruncated {
			responseBody = []byte("[body omitted: exceeds configured limit]")
		}
		s.debugLogDetails(r, rw.status, time.Since(start), rw.size,
			sanitizeDebugHeaders(r.Header), sanitizeDebugHeaders(rw.Header()), requestBody, responseBody)
	})
}

type debugRequestBody struct {
	io.Reader
	io.Closer
}

func readDebugRequestBody(r *http.Request, limit int) []byte {
	if r == nil || r.Body == nil || limit < 1 {
		return nil
	}
	original := r.Body
	preview, err := io.ReadAll(io.LimitReader(original, int64(limit)+1))
	if err != nil {
		r.Body = &debugRequestBody{Reader: io.MultiReader(bytes.NewReader(preview), original), Closer: original}
		return nil
	}
	readBytes := preview
	truncated := len(preview) > limit
	r.Body = &debugRequestBody{Reader: io.MultiReader(bytes.NewReader(readBytes), original), Closer: original}
	if truncated {
		return []byte("[body omitted: exceeds configured limit]")
	}
	return preview
}

func sanitizeDebugHeaders(headers http.Header) map[string]interface{} {
	values := make(map[string]interface{}, len(headers))
	for name, entries := range headers {
		if strings.EqualFold(name, "Cookie") || strings.EqualFold(name, "Set-Cookie") {
			values[name] = "[REDACTED]"
			continue
		}
		items := make([]interface{}, len(entries))
		for index, entry := range entries {
			items[index] = sanitizeDebugText(entry)
		}
		values[name] = items
	}
	return values
}

type responseWriter struct {
	http.ResponseWriter
	status        int
	size          int
	captureLimit  int
	body          []byte
	bodyTruncated bool
}

func (rw *responseWriter) WriteHeader(status int) {
	rw.status = status
	rw.ResponseWriter.WriteHeader(status)
}

func (rw *responseWriter) Write(b []byte) (int, error) {
	if rw.captureLimit > len(rw.body) {
		remaining := rw.captureLimit - len(rw.body)
		if remaining > len(b) {
			remaining = len(b)
		}
		rw.body = append(rw.body, b[:remaining]...)
		if len(b) > remaining {
			rw.bodyTruncated = true
		}
	} else if rw.captureLimit > 0 && len(b) > 0 {
		rw.bodyTruncated = true
	}
	n, err := rw.ResponseWriter.Write(b)
	rw.size += n
	return n, err
}
