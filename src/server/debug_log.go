// SPDX-License-Identifier: MIT
package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/outsan"
	"github.com/apimgr/vidveil/src/mode"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

var (
	debugBodySecretPattern = regexp.MustCompile(`(?i)(^|[\s,&{"'])([a-z0-9_.-]*(?:password|secret|token|authorization|credential|api[_-]?key|session|auth)[a-z0-9_.-]*)(\s*[=:]\s*)("[^"]*"|'[^']*'|[^&\s,}]+)`)
	debugBearerPattern     = regexp.MustCompile(`(?i)\bBearer\s+[^\s,;"']+`)
	debugEmailPattern      = regexp.MustCompile(`(?i)\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b`)
)

// debugLog logs detailed request information (--debug/DEBUG=true only)
func (s *Server) debugLog(r *http.Request, status int, duration time.Duration, size int) {
	if !mode.IsDebugEnabled() {
		return
	}
	s.debugLogDetails(r, status, duration, size, nil, nil, nil, nil)
}

func (s *Server) debugLogDetails(r *http.Request, status int, duration time.Duration, size int, requestHeaders, responseHeaders map[string]interface{}, requestBody, responseBody []byte) {
	if !mode.IsDebugEnabled() {
		return
	}
	if s.appConfig != nil && !s.appConfig.Debug.LogBodies {
		requestBody, responseBody = nil, nil
	}

	// Per AI.md PART 31, Tor requests log the exported circuit ID (or the
	// "tor" sentinel) instead of the Tor daemon's loopback address.
	remoteAddr := urlvar.ResolveClientIP(r)
	if urlvar.IsTorRequest(r) {
		remoteAddr = urlvar.TorClientLabel(r)
	}
	query := ""
	if r.URL.RawQuery != "" {
		query = outsan.RedactURL("?" + r.URL.RawQuery)
	}

	attrs := []any{
		"method", r.Method,
		"path", r.URL.Path,
		"query", query,
		"status", status,
		"duration_ms", duration.Milliseconds(),
		"size", size,
		"remote_addr", logging.SanitizeLogFields(map[string]interface{}{"remote_addr": remoteAddr})["remote_addr"],
		"user_agent", sanitizeDebugText(r.UserAgent()),
		"referer", outsan.RedactURL(r.Referer()),
		"request_id", sanitizeDebugText(r.Header.Get("X-Request-ID")),
	}
	if requestHeaders != nil {
		attrs = append(attrs, "request_headers", logging.SanitizeLogFields(requestHeaders))
	}
	if responseHeaders != nil {
		attrs = append(attrs, "response_headers", logging.SanitizeLogFields(responseHeaders))
	}
	if len(requestBody) > 0 {
		attrs = append(attrs, "request_body", sanitizeDebugBody(requestBody))
	}
	if len(responseBody) > 0 {
		attrs = append(attrs, "response_body", sanitizeDebugBody(responseBody))
	}
	slog.Debug("request", attrs...)
}

// debugLogDB logs database queries (--debug/DEBUG=true only)
func (s *Server) debugLogDB(query string, _ []any, duration time.Duration, err error) {
	if !mode.IsDebugEnabled() || s.appConfig != nil && !s.appConfig.Debug.LogQueries {
		return
	}

	attrs := []any{
		"query", sanitizeDebugText(query),
		"duration_ms", duration.Milliseconds(),
	}
	if err != nil {
		attrs = append(attrs, "error", sanitizeDebugText(err.Error()))
		slog.Debug("db query failed", attrs...)
	} else {
		slog.Debug("db query", attrs...)
	}
}

// debugLogCache logs cache operations (--debug/DEBUG=true only)
func (s *Server) debugLogCache(op string, key string, hit bool, duration time.Duration) {
	if !mode.IsDebugEnabled() || s.appConfig != nil && !s.appConfig.Debug.LogCache {
		return
	}

	slog.Debug("cache",
		"operation", op,
		"key", logging.SanitizeLogFields(map[string]interface{}{"key": key})["key"],
		"hit", hit,
		"duration_us", duration.Microseconds(),
	)
}

func sanitizeDebugBody(body []byte) string {
	var value interface{}
	if err := json.Unmarshal(body, &value); err != nil {
		if parsed, parseErr := url.ParseQuery(string(body)); parseErr == nil && len(parsed) > 0 {
			values := make(map[string]interface{}, len(parsed))
			for key, entries := range parsed {
				items := make([]interface{}, len(entries))
				for index, entry := range entries {
					items[index] = entry
				}
				values[key] = items
			}
			value = values
		} else {
			value = string(body)
		}
	}
	if textValue, ok := value.(string); ok {
		var nested interface{}
		if err := json.Unmarshal([]byte(textValue), &nested); err == nil {
			value = nested
		}
	}
	sanitized := logging.SanitizeLogFields(map[string]interface{}{"body": value})["body"]
	encoded, err := json.Marshal(sanitized)
	if err != nil {
		return "[body redacted]"
	}
	return sanitizeDebugText(string(encoded))
}

func sanitizeDebugText(value string) string {
	sanitized := logging.SanitizeLogFields(map[string]interface{}{"value": value})["value"]
	text, ok := sanitized.(string)
	if !ok {
		return "[body redacted]"
	}
	text = debugBodySecretPattern.ReplaceAllString(text, "$1$2$3[REDACTED]")
	text = debugBearerPattern.ReplaceAllString(text, "Bearer [REDACTED]")
	text = debugEmailPattern.ReplaceAllStringFunc(text, logging.MaskEmail)
	return strings.ToValidUTF8(text, "�")
}
