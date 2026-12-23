// SPDX-License-Identifier: MIT
package server

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/apimgr/vidveil/src/common/i18n"
	"github.com/apimgr/vidveil/src/server/service/logging"
)

func requestIDMiddleware(logger *logging.AppLogger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestID := firstRequestIDHeader(r)
			invalidSource := ""
			if requestID != "" {
				parsed, err := uuid.Parse(requestID)
				if err != nil || parsed.Version() != 4 || !strings.EqualFold(parsed.String(), requestID) {
					invalidSource = requestIDHeaderSource(r)
					requestID = ""
				} else {
					requestID = parsed.String()
				}
			}
			if requestID == "" {
				generated, err := uuid.NewRandom()
				if err != nil {
					http.Error(w, i18n.Translate(i18n.DetectLocale(r), "error.server"), http.StatusInternalServerError)
					return
				}
				requestID = generated.String()
			}
			if invalidSource != "" && logger != nil {
				logger.Warn("Invalid request ID; generated a new UUID", map[string]interface{}{"request_id": requestID, "source": invalidSource})
			}

			w.Header().Set("X-Request-ID", requestID)
			middleware.WithValue(middleware.RequestIDKey, requestID)(next).ServeHTTP(w, r)
		})
	}
}

func firstRequestIDHeader(r *http.Request) string {
	for _, name := range []string{"X-Request-ID", "X-Correlation-ID", "X-Trace-ID"} {
		if value := r.Header.Get(name); value != "" {
			return value
		}
	}
	return ""
}

func requestIDHeaderSource(r *http.Request) string {
	for _, name := range []string{"X-Request-ID", "X-Correlation-ID", "X-Trace-ID"} {
		if r.Header.Get(name) != "" {
			return name
		}
	}
	return "unknown"
}
