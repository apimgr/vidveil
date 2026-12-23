// SPDX-License-Identifier: MIT
// AI.md PART 9: Retry Logic with Exponential Backoff
package retry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

const maxRetryDelay = 30 * time.Second

// HTTPStatusError carries the status and parsed Retry-After value from an HTTP call.
type HTTPStatusError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("http status %d", e.Status)
}

func (e *HTTPStatusError) IsRetryable() bool {
	switch e.Status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// RetryConfig holds retry configuration
type RetryConfig struct {
	// Maximum number of attempts (default: one attempt plus three retries)
	MaxAttempts int
	// Initial delay between retries (default: 1s)
	InitialDelay time.Duration
	// Maximum delay between retries (default: 30s)
	MaxDelay time.Duration
	// Backoff multiplier (default: 2.0)
	Multiplier float64
	// Jitter selects a uniform multiplier from 1-Jitter through 1.
	Jitter float64
}

// defaultRetryConfig returns default retry configuration.
// Only typed network errors and the exact transient HTTP statuses are retryable.
func defaultRetryConfig() *RetryConfig {
	return &RetryConfig{
		MaxAttempts:  4,
		InitialDelay: 1 * time.Second,
		MaxDelay:     30 * time.Second,
		Multiplier:   2.0,
		Jitter:       0.5,
	}
}

// Operation is a function that can be retried
type Operation func() error

// OperationWithResult is a function that returns a result and can be retried
type OperationWithResult[T any] func() (T, error)

// ExecuteWithRetry executes an operation with retry logic
func ExecuteWithRetry(ctx context.Context, cfg *RetryConfig, op Operation) error {
	_, err := executeWithRetry(ctx, cfg, func() (struct{}, error) {
		return struct{}{}, op()
	})
	return err
}

// ExecuteWithRetryResult executes an operation that returns a result with retry logic
func ExecuteWithRetryResult[T any](ctx context.Context, cfg *RetryConfig, op OperationWithResult[T]) (T, error) {
	return executeWithRetry(ctx, cfg, op)
}

func executeWithRetry[T any](ctx context.Context, cfg *RetryConfig, op OperationWithResult[T]) (T, error) {
	var zero T
	if cfg == nil {
		cfg = defaultRetryConfig()
	}

	var lastErr error
	delay := cfg.InitialDelay

	for attempt := 1; attempt <= cfg.MaxAttempts; attempt++ {
		result, err, canceled := executeRetryAttempt(ctx, op)
		if canceled {
			return zero, err
		}
		if err == nil {
			return result, nil
		}

		lastErr = err

		// Check if error is retryable
		if !isRetryable(err) {
			return zero, err
		}

		// Don't delay after last attempt
		if attempt == cfg.MaxAttempts {
			break
		}

		delay, err = waitForRetry(ctx, delay, cfg, lastErr)
		if err != nil {
			return zero, err
		}
	}

	return zero, lastErr
}

func executeRetryAttempt[T any](ctx context.Context, op OperationWithResult[T]) (T, error, bool) {
	var zero T
	select {
	case <-ctx.Done():
		return zero, ctx.Err(), true
	default:
	}
	result, err := op()
	return result, err, false
}

func waitForRetry(ctx context.Context, delay time.Duration, cfg *RetryConfig, lastErr error) (time.Duration, error) {
	wait := addJitter(delay, cfg.Jitter)
	if wait > maxRetryDelay {
		wait = maxRetryDelay
	}
	if retryAfter, ok := retryAfterDelay(lastErr); ok {
		wait = retryAfter
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
		return delay, lastErr
	}
	select {
	case <-ctx.Done():
		return delay, ctx.Err()
	case <-time.After(wait):
	}
	nextDelay := time.Duration(float64(delay) * cfg.Multiplier)
	if nextDelay > cfg.MaxDelay {
		nextDelay = cfg.MaxDelay
	}
	if nextDelay > maxRetryDelay {
		nextDelay = maxRetryDelay
	}
	return nextDelay, nil
}

func retryAfterDelay(err error) (time.Duration, bool) {
	var statusError *HTTPStatusError
	if errors.As(err, &statusError) {
		return statusError.RetryAfter, statusError.RetryAfter >= 0
	}
	return 0, false
}

// isRetryable checks whether an error matches the configured retryable errors.
func isRetryable(err error) bool {
	var statusError *HTTPStatusError
	if errors.As(err, &statusError) {
		return statusError.IsRetryable()
	}
	var requestError *url.Error
	if errors.As(err, &requestError) {
		err = requestError.Err
	}
	var operationError *net.OpError
	if errors.As(err, &operationError) {
		return true
	}
	var dnsError *net.DNSError
	if errors.As(err, &dnsError) {
		return true
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return true
	}
	var tlsRecordError tls.RecordHeaderError
	var tlsAlertError tls.AlertError
	if errors.As(err, &tlsRecordError) || errors.As(err, &tlsAlertError) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return false
}

// addJitter adds random jitter to a duration
func addJitter(d time.Duration, factor float64) time.Duration {
	if factor <= 0 {
		return d
	}

	if factor > 1 {
		factor = 1
	}
	return time.Duration(float64(d) * (1 - factor + rand.Float64()*factor))
}

// Backoff calculates the backoff duration for a given attempt
func Backoff(attempt int, cfg *RetryConfig) time.Duration {
	if cfg == nil {
		cfg = defaultRetryConfig()
	}
	maxDelay := min(cfg.MaxDelay, maxRetryDelay)

	if attempt <= 0 {
		return min(cfg.InitialDelay, maxDelay)
	}

	delay := float64(cfg.InitialDelay) * math.Pow(cfg.Multiplier, float64(attempt-1))
	if delay > float64(maxDelay) {
		delay = float64(maxDelay)
	}

	return addJitter(time.Duration(delay), cfg.Jitter)
}

// Common retryable errors
var (
	ErrTimeout      = errors.New("timeout")
	ErrNetworkError = errors.New("network error")
)

// IsTemporaryError checks if an error is temporary and should be retried
func IsTemporaryError(err error) bool {
	if err == nil {
		return false
	}

	// Check for common temporary error patterns
	type temporary interface {
		Temporary() bool
	}

	if te, ok := err.(temporary); ok {
		return te.Temporary()
	}

	// Check for timeout
	type timeout interface {
		Timeout() bool
	}

	if te, ok := err.(timeout); ok && te.Timeout() {
		return true
	}

	return false
}
