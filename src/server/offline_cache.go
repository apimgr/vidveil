// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"strings"
)

// withPublicOfflineCache marks only anonymous, server-rendered informational
// pages as eligible for the service worker's per-context public page cache.
// The header is a signal only; normal response cache controls remain intact.
func withPublicOfflineCache(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && acceptsHTMLDocument(r) && !hasPrivatePageCredential(r) {
			header := w.Header()
			header.Set("X-Offline-Cache", "public")
			header.Set("Vary", "Cookie, Accept-Language")
			header.Set("Cache-Control", "no-store")
		}
		next(w, r)
	}
}

func acceptsHTMLDocument(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" {
		return true
	}
	for _, acceptedType := range strings.Split(r.Header.Get("Accept"), ",") {
		if strings.TrimSpace(strings.SplitN(acceptedType, ";", 2)[0]) == "text/html" {
			return true
		}
	}
	return false
}

func hasPrivatePageCredential(r *http.Request) bool {
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		return true
	}
	for _, cookie := range r.Cookies() {
		name := strings.ToLower(cookie.Name)
		if name == "owner_token" || strings.HasPrefix(name, "vidveil_owner_token_") ||
			name == "session" || strings.HasSuffix(name, "_session") || strings.HasSuffix(name, "_session_id") {
			return true
		}
	}
	return false
}
