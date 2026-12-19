// SPDX-License-Identifier: MIT
// AI.md PART 11: Reporting API (Modern + Legacy) — browser-emitted report
// ingestion endpoints. CSP violations, Network Error Logging (NEL), and the
// generic Reporting-API batch all POST here. These back the Reporting-Endpoints,
// Report-To, and NEL response headers set in the security-headers middleware.
package handler

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/vidveil/src/common/httputil"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
	"github.com/go-chi/chi/v5"
)

// maxReportBodyBytes bounds each report POST so a hostile client cannot flood
// memory with an oversized body. Browser reports are small (a few KB); 64 KiB
// leaves generous headroom while capping abuse.
const maxReportBodyBytes = 64 * 1024

// Reports accepts the documented machine-only report intake route and limits
// report names to the browser groups emitted by the server.
func (h *ServerHandler) Reports(w http.ResponseWriter, r *http.Request) {
	name := httputil.PathTextValue(chi.URLParam(r, "name"))
	if name != "csp" && name != "nel" && name != "default" && name != "deprecation" && name != "intervention" && name != "crash" && name != "error" {
		SendLocalizedError(w, r, CodeNotFound, "error.not_found")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	wantMediaType := "application/reports+json"
	switch name {
	case "csp":
		if mediaType == "application/csp-report" || mediaType == "application/reports+json" {
			wantMediaType = mediaType
		} else {
			wantMediaType = ""
		}
	case "error":
		wantMediaType = "application/json"
	}
	if err != nil || mediaType != wantMediaType {
		SendLocalizedError(w, r, CodeUnsupportedMediaType, "error.invalid_input")
		return
	}
	switch name {
	case "csp":
		h.ingestReport(w, r, name, mediaType, "security.csp_violation")
	default:
		h.ingestReport(w, r, name, mediaType, "security.browser_report")
	}
}

// ingestReport reads a bounded browser report body, records a sanitized summary
// to security.log, and always answers 204 No Content. Per AI.md PART 11 the
// response body NEVER echoes user-controlled fields (Tier 2 visibility), the
// report is rate-limited per-IP by the global rate-limit middleware, and URL
// fields pass through the Output Sanitization Pipeline (query strings stripped)
// before they are logged.
func (h *ServerHandler) ingestReport(w http.ResponseWriter, r *http.Request, name, mediaType, event string) {
	// Bound the body regardless of the declared Content-Length so a lying or
	// chunked request cannot exhaust memory.
	body, _ := io.ReadAll(io.LimitReader(http.MaxBytesReader(w, r.Body, maxReportBodyBytes), maxReportBodyBytes))
	_ = r.Body.Close()

	if h.logger != nil {
		fields := map[string]interface{}{
			"route":        name,
			"content_type": mediaType,
			"report_count": reportCount(mediaType, body),
		}
		h.logger.Security(event, urlvar.ClientLogLabel(r), fields)
	}

	// Keep the browser happy and echo nothing back.
	w.WriteHeader(http.StatusNoContent)
}

func reportCount(mediaType string, body []byte) int {
	var payload interface{}
	if json.Unmarshal(body, &payload) != nil {
		return 0
	}
	if err := httputil.NormalizeTextFields(&payload); err != nil {
		return 0
	}
	if mediaType == "application/csp-report" {
		if _, ok := payload.(map[string]interface{}); ok {
			return 1
		}
		return 0
	}
	if reports, ok := payload.([]interface{}); ok {
		return len(reports)
	}
	if _, ok := payload.(map[string]interface{}); ok {
		return 1
	}
	return 0
}

// normalizeReportContentType trims parameters (charset, boundary) so the logged
// content type is a stable, low-cardinality tag.
func normalizeReportContentType(ct string) string {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	return strings.TrimSpace(strings.ToLower(ct))
}

// summarizeReport parses a browser report body best-effort and returns a small,
// sanitized field map suitable for security.log. Parsing never fails the
// request: an unparseable body yields a "malformed" marker plus the byte size.
func summarizeReport(contentType string, body []byte) map[string]interface{} {
	fields := map[string]interface{}{
		"bytes": len(body),
	}
	if len(body) == 0 {
		fields["report"] = "empty"
		return fields
	}

	var parsed interface{}
	if err := json.Unmarshal(body, &parsed); err != nil {
		// Do not log raw untrusted bytes back; only note that it was malformed.
		fields["report"] = "malformed"
		return fields
	}
	if err := httputil.NormalizeTextFields(&parsed); err != nil {
		fields["report"] = "malformed"
		return fields
	}

	sanitizeReportURLs(parsed)

	// Legacy CSP reports arrive as {"csp-report": {...}} — surface the object so
	// the violated directive and (sanitized) document URI show up in the log.
	if obj, ok := parsed.(map[string]interface{}); ok {
		if csp, ok := obj["csp-report"]; ok {
			fields["csp_report"] = csp
			return fields
		}
	}

	fields["report"] = parsed
	return fields
}

// sanitizeReportURLs walks a decoded JSON report in place and strips the query
// string from any string value stored under a key that names a URL. Report
// bodies can carry request URLs that leak session tokens or search terms in
// their query params (AI.md PART 11 → Output Sanitization Pipeline); dropping
// the query keeps the useful path/host while discarding the sensitive tail.
func sanitizeReportURLs(v interface{}) {
	switch node := v.(type) {
	case map[string]interface{}:
		for k, child := range node {
			if s, ok := child.(string); ok && isURLKey(k) {
				node[k] = stripURLQuery(s)
				continue
			}
			sanitizeReportURLs(child)
		}
	case []interface{}:
		for _, child := range node {
			sanitizeReportURLs(child)
		}
	}
}

// isURLKey reports whether a JSON key names a URL-bearing field. Covers the
// hyphen/camel variants used across the CSP-report and Reporting-API shapes
// (document-uri, blocked-uri, documentURL, blockedURL, referrer, source_file…).
func isURLKey(key string) bool {
	k := strings.ToLower(key)
	return strings.Contains(k, "uri") ||
		strings.Contains(k, "url") ||
		k == "referrer" ||
		k == "source_file" ||
		k == "sourcefile"
}

// stripURLQuery removes the query and userinfo from a URL string, preserving
// scheme/host/path. Non-URL strings are returned unchanged.
func stripURLQuery(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" && parsed.Host == "" && !strings.Contains(raw, "/") {
		return raw
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	parsed.User = nil
	return parsed.String()
}
