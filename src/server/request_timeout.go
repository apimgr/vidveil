// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/server/handler"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

const (
	requestHeaderTimeout            = 10 * time.Second
	requestTransferStallTimeout     = 60 * time.Second
	maxConcurrentTransfersPerClient = 8
)

func (s *Server) requestTimeoutMiddleware(class string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if class == "upload" || class == "download" || class == "stream" {
				if !isAllowlisted(r) {
					key := s.transferClientKey(r)
					if !s.acquireTransferSlot(key) {
						w.Header().Set("Retry-After", "1")
						s.sendNegotiatedLocalizedError(w, r, handler.CodeRateLimited, "error.rate_limited")
						return
					}
					defer s.releaseTransferSlot(key)
				}
			}
			controller := http.NewResponseController(w)
			readTimeout := parseDuration(s.appConfig.Server.Limits.ReadTimeout, 30*time.Second)
			writeTimeout := parseDuration(s.appConfig.Server.Limits.WriteTimeout, 30*time.Second)
			stallTimeout := requestTransferStallTimeout
			now := time.Now()
			switch class {
			case "upload":
				_ = controller.SetReadDeadline(time.Time{})
				_ = controller.SetWriteDeadline(time.Time{})
				var stalled atomic.Bool
				r.Body = &stallReadCloser{ReadCloser: r.Body, setDeadline: func() {
					_ = controller.SetReadDeadline(time.Now().Add(stallTimeout))
				}, onTimeout: func() { stalled.Store(true) }}
				w = &stallResponseWriter{ResponseWriter: w, controller: controller, timeout: stallTimeout}
				buffered := &bufferedResponseWriter{header: make(http.Header)}
				next.ServeHTTP(buffered, r)
				if stalled.Load() {
					s.sendNegotiatedLocalizedError(w, r, handler.CodeRequestTimeout, "error.request_timeout")
					return
				}
				buffered.copyTo(w)
				return
			case "download", "stream":
				_ = controller.SetReadDeadline(time.Time{})
				_ = controller.SetWriteDeadline(time.Time{})
				w = &stallResponseWriter{ResponseWriter: w, controller: controller, timeout: stallTimeout}
			default:
				_ = controller.SetReadDeadline(now.Add(readTimeout))
				_ = controller.SetWriteDeadline(now.Add(writeTimeout))
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (s *Server) requestClassTimeoutMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		class := "standard"
		method := r.Method
		if method == http.MethodHead {
			method = http.MethodGet
		}
		if method == http.MethodGet && r.URL.Path == "/favorites/export" {
			class = "download"
		} else if method == http.MethodPost && r.URL.Path == "/favorites/import" {
			class = "upload"
		} else {
			for _, route := range s.requestClassRoutes {
				if route.Method != method {
					continue
				}
				pattern := strings.Replace(route.Path, "/api/{api_version}", s.appConfig.APIBasePath(), 1)
				if requestPathMatches(pattern, r.URL.Path) {
					class = route.Class
					break
				}
				for _, alias := range route.Aliases {
					aliasMethod := alias.Method
					aliasPath := strings.Replace(alias.Path, "/api/{api_version}", s.appConfig.APIBasePath(), 1)
					if method == http.MethodHead && aliasMethod == http.MethodGet {
						aliasMethod = method
					}
					if aliasMethod == method && requestPathMatches(aliasPath, r.URL.Path) {
						class = route.Class
						break
					}
				}
				if class != "standard" {
					break
				}
			}
		}
		s.requestTimeoutMiddleware(class)(next).ServeHTTP(w, r)
	})
}

func requestPathMatches(pattern, requestPath string) bool {
	patternParts := strings.Split(strings.Trim(pattern, "/"), "/")
	pathParts := strings.Split(strings.Trim(requestPath, "/"), "/")
	if len(patternParts) != len(pathParts) {
		return false
	}
	for index, patternPart := range patternParts {
		if strings.HasPrefix(patternPart, "{") && strings.HasSuffix(patternPart, "}") {
			if pathParts[index] == "" {
				return false
			}
			continue
		}
		if patternPart != pathParts[index] {
			return false
		}
	}
	return true
}

func (s *Server) transferClientKey(r *http.Request) string {
	var token string
	if authorization := strings.TrimSpace(r.Header.Get("Authorization")); len(authorization) > 7 && strings.EqualFold(authorization[:7], "Bearer ") {
		token = strings.TrimSpace(authorization[7:])
	}
	if token == "" {
		if cookie, err := r.Cookie(apitoken.OwnerCookieName); err == nil {
			token = cookie.Value
		}
	}
	if token != "" && s.tokenManager != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if principal, err := s.tokenManager.ValidateReadOnly(ctx, token); err == nil && principal.OwnerID != "" {
			return "owner:" + principal.OwnerID
		}
	}
	return "ip:" + urlvar.ResolveClientIP(r)
}

func (s *Server) acquireTransferSlot(key string) bool {
	s.transferMu.Lock()
	defer s.transferMu.Unlock()
	if s.transferCounts == nil {
		s.transferCounts = make(map[string]int)
	}
	if s.transferCounts[key] >= maxConcurrentTransfersPerClient {
		return false
	}
	s.transferCounts[key]++
	return true
}

func (s *Server) releaseTransferSlot(key string) {
	s.transferMu.Lock()
	defer s.transferMu.Unlock()
	if s.transferCounts[key] <= 1 {
		delete(s.transferCounts, key)
		return
	}
	s.transferCounts[key]--
}

type stallReadCloser struct {
	io.ReadCloser
	setDeadline func()
	onTimeout   func()
}

func (reader *stallReadCloser) Read(buffer []byte) (int, error) {
	reader.setDeadline()
	n, err := reader.ReadCloser.Read(buffer)
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		reader.onTimeout()
	}
	return n, err
}

type bufferedResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (writer *bufferedResponseWriter) Header() http.Header { return writer.header }

func (writer *bufferedResponseWriter) WriteHeader(status int) {
	if writer.status == 0 {
		writer.status = status
	}
}

func (writer *bufferedResponseWriter) Write(body []byte) (int, error) {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	return writer.body.Write(body)
}

func (writer *bufferedResponseWriter) copyTo(destination http.ResponseWriter) {
	for name, values := range writer.header {
		for _, value := range values {
			destination.Header().Add(name, value)
		}
	}
	if writer.status != 0 {
		destination.WriteHeader(writer.status)
	}
	_, _ = destination.Write(writer.body.Bytes())
}

type stallResponseWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
	timeout    time.Duration
}

func (writer *stallResponseWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}

func (writer *stallResponseWriter) WriteHeader(status int) {
	writer.setDeadline()
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *stallResponseWriter) Write(body []byte) (int, error) {
	writer.setDeadline()
	return writer.ResponseWriter.Write(body)
}

func (writer *stallResponseWriter) Flush() {
	writer.setDeadline()
	_ = writer.controller.Flush()
}

func (writer *stallResponseWriter) setDeadline() {
	_ = writer.controller.SetWriteDeadline(time.Now().Add(writer.timeout))
}
