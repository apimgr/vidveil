// SPDX-License-Identifier: MIT
// AI.md PART 9: Retry Logic with Exponential Backoff
package retry

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const maxRetryAfterDelay = 30 * time.Second

// RetryAfterError carries a peer's Retry-After value while preserving errors.Is.
type RetryAfterError struct {
	Err   error
	Value string
}

func (e *RetryAfterError) Error() string {
	return e.Err.Error()
}

func (e *RetryAfterError) Unwrap() error {
	return e.Err
}

func (e *RetryAfterError) RetryAfter() string {
	return e.Value
}

// WithRetryAfter wraps an error with the peer's Retry-After value.
func WithRetryAfter(err error, value string) error {
	return &RetryAfterError{Err: err, Value: strings.TrimSpace(value)}
}

// RetryConfig holds retry configuration
type RetryConfig struct {
	// Maximum number of attempts (default: 5)
	MaxAttempts int
	// Initial delay between retries (default: 1s)
	InitialDelay time.Duration
	// Maximum delay between retries (default: 30s)
	MaxDelay time.Duration
	// Backoff multiplier (default: 2.0)
	Multiplier float64
	// Random jitter factor 0-1 (default: 0.1)
	Jitter float64
	// Errors that should trigger retry
	RetryableErrors []error
}

// defaultRetryConfig returns default retry configuration.
// Only network errors, timeouts, 429 responses and server errors are retryable.
func defaultRetryConfig() *RetryConfig {
	return &RetryConfig{
		MaxAttempts:  5,
		InitialDelay: 1 * time.Second,
		MaxDelay:     30 * time.Second,
		Multiplier:   2.0,
		Jitter:       0.1,
		RetryableErrors: []error{
			ErrTemporary,
			ErrTimeout,
			ErrRateLimit,
			ErrNetworkError,
			ErrServerError,
		},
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
		if !isRetryable(err, cfg.RetryableErrors) {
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
	if retryAfter, ok := retryAfterDelay(lastErr, time.Now()); ok {
		wait = retryAfter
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
	return nextDelay, nil
}

func retryAfterDelay(err error, now time.Time) (time.Duration, bool) {
	var provider interface{ RetryAfter() string }
	if !errors.As(err, &provider) || strings.TrimSpace(provider.RetryAfter()) == "" {
		return 0, false
	}
	value := strings.TrimSpace(provider.RetryAfter())
	if seconds, parseErr := strconv.ParseInt(value, 10, 64); parseErr == nil {
		if seconds < 0 {
			return 0, false
		}
		if seconds > int64(maxRetryAfterDelay/time.Second) {
			return maxRetryAfterDelay, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if retryAt, parseErr := http.ParseTime(value); parseErr == nil {
		wait := retryAt.Sub(now)
		if wait < 0 {
			wait = 0
		}
		if wait > maxRetryAfterDelay {
			wait = maxRetryAfterDelay
		}
		return wait, true
	}
	return 0, false
}

// isRetryable checks whether an error matches the configured retryable errors.
func isRetryable(err error, retryableErrors []error) bool {
	if len(retryableErrors) == 0 {
		return false
	}

	for _, retryable := range retryableErrors {
		if errors.Is(err, retryable) {
			return true
		}
	}

	return false
}

// addJitter adds random jitter to a duration
func addJitter(d time.Duration, factor float64) time.Duration {
	if factor <= 0 {
		return d
	}

	// -factor to +factor
	jitter := float64(d) * factor * (rand.Float64()*2 - 1)
	return time.Duration(float64(d) + jitter)
}

// Backoff calculates the backoff duration for a given attempt
func Backoff(attempt int, cfg *RetryConfig) time.Duration {
	if cfg == nil {
		cfg = defaultRetryConfig()
	}

	if attempt <= 0 {
		return cfg.InitialDelay
	}

	delay := float64(cfg.InitialDelay) * math.Pow(cfg.Multiplier, float64(attempt-1))
	if delay > float64(cfg.MaxDelay) {
		delay = float64(cfg.MaxDelay)
	}

	return addJitter(time.Duration(delay), cfg.Jitter)
}

// Common retryable errors
var (
	ErrTemporary    = errors.New("temporary error")
	ErrTimeout      = errors.New("timeout")
	ErrRateLimit    = errors.New("rate limited")
	ErrServerError  = errors.New("server error")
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
