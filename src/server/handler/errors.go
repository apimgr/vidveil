// SPDX-License-Identifier: MIT
// AI.md PART 9: Error Handling

package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/apimgr/vidveil/src/server/service/database"
)

// AppError represents a standardized API error per PART 9
// This is for internal use - external responses use Response struct
type AppError struct {
	Code       string
	Message    string
	HTTPStatus int
	RetryAfter string
	RequestID  string
	Internal   error
}

const maxErrorRetryDelay = 30 * time.Second

// Error implements error interface
func (e *AppError) Error() string {
	return e.Message
}

// NewAppError creates a new AppError for internal use
func NewAppError(code string, message string) *AppError {
	return &AppError{
		Code:       code,
		Message:    message,
		HTTPStatus: ErrorCodeToHTTP(code),
	}
}

// WithInternal wraps an internal error (for logging, never exposed)
func (e *AppError) WithInternal(err error) *AppError {
	e.Internal = err
	return e
}

// WithRequestID adds request ID for tracing
func (e *AppError) WithRequestID(id string) *AppError {
	e.RequestID = id
	return e
}

// WithRetryAfter records the peer's Retry-After header for retry handling.
func (e *AppError) WithRetryAfter(value string) *AppError {
	e.RetryAfter = strings.TrimSpace(value)
	return e
}

// logError logs an error with context per AI.md PART 9
func logError(ctx context.Context, err *AppError, logger *slog.Logger) {
	attrs := []any{
		slog.String("error_code", err.Code),
		slog.Int("http_status", err.HTTPStatus),
	}

	if err.RequestID != "" {
		attrs = append(attrs, slog.String("request_id", err.RequestID))
	}

	// Include internal error for debugging (never in response)
	if err.Internal != nil {
		attrs = append(attrs, slog.String("internal", err.Internal.Error()))
	}

	// Log level based on HTTP status per PART 9
	if err.HTTPStatus >= 500 {
		logger.Error(err.Message, attrs...)
	} else if err.HTTPStatus >= 400 {
		logger.Warn(err.Message, attrs...)
	}
}

// WithRetry implements exponential backoff per AI.md PART 9
// Backoff: 0s, 1s, 2s, 4s, 8s (max 30s)
func WithRetry(ctx context.Context, fn func() error) error {
	backoff := []time.Duration{0, 1 * time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	maxBackoff := maxErrorRetryDelay

	var lastErr error
	for attempt := 0; attempt < len(backoff); attempt++ {
		if attempt > 0 {
			wait := backoff[attempt]
			var appErr *AppError
			if errors.As(lastErr, &appErr) {
				if retryAfter, ok := retryAfterDelay(appErr.RetryAfter, time.Now()); ok {
					wait = retryAfter
				}
			}
			if wait > maxBackoff {
				wait = maxBackoff
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}

		if err := fn(); err != nil {
			if !IsRetryable(err) {
				return err
			}
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

func retryAfterDelay(value string, now time.Time) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		if seconds > int64(maxErrorRetryDelay/time.Second) {
			return maxErrorRetryDelay, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if retryAt, err := http.ParseTime(value); err == nil {
		wait := retryAt.Sub(now)
		if wait < 0 {
			wait = 0
		}
		if wait > maxErrorRetryDelay {
			wait = maxErrorRetryDelay
		}
		return wait, true
	}
	return 0, false
}

// IsRetryable checks if an error is retryable per AI.md PART 9 and PART 32.
func IsRetryable(err error) bool {
	// Context errors
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if errors.Is(err, context.Canceled) {
		// Don't retry if context was canceled
		return false
	}

	// Network errors
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	if errors.Is(err, syscall.ETIMEDOUT) {
		return true
	}

	// Retryable HTTP statuses for idempotent operations.
	var appErr *AppError
	if errors.As(err, &appErr) {
		switch appErr.HTTPStatus {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
	}

	return false
}

// Common pre-defined errors for convenience
var (
	ErrBadRequest   = NewAppError(CodeBadRequest, MsgBadRequest)
	ErrUnauthorized = NewAppError(CodeUnauthorized, MsgUnauthorized)
	ErrForbidden    = NewAppError(CodeForbidden, MsgForbidden)
	ErrNotFound     = NewAppError(CodeNotFound, MsgNotFound)
	ErrConflict     = NewAppError(CodeConflict, MsgConflict)
	ErrRateLimited  = NewAppError(CodeRateLimited, MsgRateLimited)
	ErrServerError  = NewAppError(CodeServerError, MsgServerError)
	ErrMaintenance  = NewAppError(CodeMaintenance, MsgMaintenance)
)

func sendDatabaseWriteError(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, database.ErrDatabaseSyncInProgress) {
		return false
	}
	w.Header().Set("Retry-After", "5")
	if strings.HasPrefix(r.URL.Path, "/api/") && getAPIResponseFormat(r) == "text" {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprintln(w, "error: MAINTENANCE")
		_, _ = fmt.Fprintln(w, "message: Database synchronization is in progress")
		_, _ = fmt.Fprintln(w, "details.reason: database_sync")
		return true
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || detectResponseFormat(r) == "application/json" {
		sendErrorWithDetails(w, CodeMaintenance, MsgMaintenance, map[string]string{"reason": "database_sync"})
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, MsgMaintenance, http.StatusServiceUnavailable)
	return true
}

// SendDatabaseWriteError writes the maintenance response when a full mirror sync pauses writes.
func SendDatabaseWriteError(w http.ResponseWriter, r *http.Request, err error) bool {
	return sendDatabaseWriteError(w, r, err)
}
