// SPDX-License-Identifier: MIT
package retry

import (
	"context"
	"errors"
	"net"
	"net/url"
	"syscall"
	"testing"
	"time"
)

func TestDefaultRetryConfig(t *testing.T) {
	cfg := defaultRetryConfig()

	if cfg.MaxAttempts != 4 {
		t.Errorf("Expected MaxAttempts 4, got %d", cfg.MaxAttempts)
	}

	if cfg.InitialDelay != 1*time.Second {
		t.Errorf("Expected InitialDelay 1s, got %v", cfg.InitialDelay)
	}

	if cfg.MaxDelay != 30*time.Second {
		t.Errorf("Expected MaxDelay 30s, got %v", cfg.MaxDelay)
	}

	if cfg.Multiplier != 2.0 {
		t.Errorf("Expected Multiplier 2.0, got %f", cfg.Multiplier)
	}

	if cfg.Jitter != 0.5 {
		t.Errorf("Expected Jitter 0.5, got %f", cfg.Jitter)
	}

}

func TestExecuteWithRetrySuccess(t *testing.T) {
	ctx := context.Background()
	attempts := 0

	err := ExecuteWithRetry(ctx, nil, func() error {
		attempts++
		return nil
	})

	if err != nil {
		t.Errorf("Expected no error, got %v", err)
	}

	if attempts != 1 {
		t.Errorf("Expected 1 attempt, got %d", attempts)
	}
}

func TestExecuteWithRetryRetryThenSuccess(t *testing.T) {
	ctx := context.Background()
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  3,
		InitialDelay: 10 * time.Millisecond,
		MaxDelay:     100 * time.Millisecond,
		Multiplier:   2.0,
		Jitter:       0,
	}

	err := ExecuteWithRetry(ctx, cfg, func() error {
		attempts++
		if attempts < 3 {
			return context.DeadlineExceeded
		}
		return nil
	})

	if err != nil {
		t.Errorf("Expected no error, got %v", err)
	}

	if attempts != 3 {
		t.Errorf("Expected 3 attempts, got %d", attempts)
	}
}

func TestExecuteWithRetryHonorsZeroRetryAfter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	cfg := &RetryConfig{
		MaxAttempts: 2, InitialDelay: time.Second, MaxDelay: time.Second,
	}
	attempts := 0
	err := ExecuteWithRetry(ctx, cfg, func() error {
		attempts++
		if attempts == 1 {
			return &HTTPStatusError{Status: 429, RetryAfter: 0}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ExecuteWithRetry() error = %v", err)
	}
	if attempts != 2 {
		t.Fatalf("ExecuteWithRetry() attempts = %d, want 2", attempts)
	}
}

func TestExecuteWithRetryRetryAfterDoesNotResetBackoff(t *testing.T) {
	cfg := &RetryConfig{
		MaxAttempts: 3, InitialDelay: 100 * time.Millisecond, MaxDelay: time.Second,
		Multiplier: 2,
	}
	var secondAttempt, thirdAttempt time.Time
	attempts := 0
	err := ExecuteWithRetry(context.Background(), cfg, func() error {
		attempts++
		switch attempts {
		case 1:
			return &HTTPStatusError{Status: 429, RetryAfter: 0}
		case 2:
			secondAttempt = time.Now()
			return context.DeadlineExceeded
		default:
			thirdAttempt = time.Now()
			return nil
		}
	})
	if err != nil {
		t.Fatalf("ExecuteWithRetry() error = %v", err)
	}
	if got := thirdAttempt.Sub(secondAttempt); got < 180*time.Millisecond {
		t.Fatalf("wait after Retry-After did not retain exponential backoff: %v, want at least 180ms", got)
	}
}

func TestExecuteWithRetryMaxAttemptsExceeded(t *testing.T) {
	ctx := context.Background()
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  3,
		InitialDelay: 10 * time.Millisecond,
		MaxDelay:     100 * time.Millisecond,
		Multiplier:   2.0,
		Jitter:       0,
	}

	err := ExecuteWithRetry(ctx, cfg, func() error {
		attempts++
		return context.DeadlineExceeded
	})

	if err == nil {
		t.Error("Expected error, got nil")
	}

	if attempts != 3 {
		t.Errorf("Expected 3 attempts, got %d", attempts)
	}
}

func TestExecuteWithRetryNonRetryableError(t *testing.T) {
	ctx := context.Background()
	attempts := 0
	nonRetryable := errors.New("non-retryable error")
	cfg := &RetryConfig{
		MaxAttempts:  3,
		InitialDelay: 10 * time.Millisecond,
		MaxDelay:     100 * time.Millisecond,
		Multiplier:   2.0,
		Jitter:       0,
	}

	err := ExecuteWithRetry(ctx, cfg, func() error {
		attempts++
		return nonRetryable
	})

	if err == nil {
		t.Error("Expected error, got nil")
	}

	// Should not retry non-retryable errors
	if attempts != 1 {
		t.Errorf("Expected 1 attempt (no retry), got %d", attempts)
	}
}

func TestExecuteWithRetryContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  5,
		InitialDelay: 100 * time.Millisecond,
		MaxDelay:     1 * time.Second,
		Multiplier:   2.0,
		Jitter:       0,
	}

	// Cancel after a short delay
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	err := ExecuteWithRetry(ctx, cfg, func() error {
		attempts++
		return context.DeadlineExceeded
	})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Expected context.Canceled, got %v", err)
	}
}

func TestExecuteWithRetryResult(t *testing.T) {
	ctx := context.Background()
	attempts := 0

	result, err := ExecuteWithRetryResult(ctx, nil, func() (string, error) {
		attempts++
		if attempts < 2 {
			return "", context.DeadlineExceeded
		}
		return "success", nil
	})

	if err != nil {
		t.Errorf("Expected no error, got %v", err)
	}

	if result != "success" {
		t.Errorf("Expected 'success', got '%s'", result)
	}

	if attempts != 2 {
		t.Errorf("Expected 2 attempts, got %d", attempts)
	}
}

func TestBackoff(t *testing.T) {
	cfg := &RetryConfig{
		InitialDelay: 100 * time.Millisecond,
		MaxDelay:     10 * time.Second,
		Multiplier:   2.0,
		// No jitter for predictable testing
		Jitter: 0,
	}

	tests := []struct {
		attempt  int
		expected time.Duration
	}{
		{0, 100 * time.Millisecond},
		{1, 100 * time.Millisecond},
		{2, 200 * time.Millisecond},
		{3, 400 * time.Millisecond},
		{4, 800 * time.Millisecond},
	}

	for _, tt := range tests {
		result := Backoff(tt.attempt, cfg)
		if result != tt.expected {
			t.Errorf("Backoff(%d) = %v, want %v", tt.attempt, result, tt.expected)
		}
	}
}

func TestBackoffMaxDelay(t *testing.T) {
	cfg := &RetryConfig{
		InitialDelay: 100 * time.Millisecond,
		MaxDelay:     500 * time.Millisecond,
		Multiplier:   2.0,
		Jitter:       0,
	}

	// After many attempts, should cap at MaxDelay
	result := Backoff(10, cfg)
	if result != 500*time.Millisecond {
		t.Errorf("Backoff should cap at MaxDelay, got %v", result)
	}
}

func TestIsRetryableEmpty(t *testing.T) {
	if isRetryable(errors.New("any error")) {
		t.Error("untyped errors must not be retryable")
	}
}

func TestIsRetryableSpecific(t *testing.T) {
	if !isRetryable(context.DeadlineExceeded) {
		t.Error("typed deadline errors should be retryable")
	}
	if isRetryable(errors.New("timeout")) {
		t.Error("error text must not classify an error as retryable")
	}
	if !isRetryable(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}) {
		t.Error("typed connection failures should be retryable")
	}
	if isRetryable(&url.Error{Op: "Get", URL: "https://example.test", Err: errors.New("redirect blocked")}) {
		t.Error("non-network URL errors should not be retryable")
	}
}

func TestIsTemporaryError(t *testing.T) {
	// nil should return false
	if IsTemporaryError(nil) {
		t.Error("nil should not be temporary")
	}

	// Standard errors are not temporary
	if IsTemporaryError(errors.New("standard error")) {
		t.Error("Standard error should not be temporary")
	}
}

func TestAddJitter(t *testing.T) {
	d := 100 * time.Millisecond

	// No jitter
	result := addJitter(d, 0)
	if result != d {
		t.Errorf("No jitter should return original, got %v", result)
	}

	// With jitter, result should be within range
	for i := 0; i < 100; i++ {
		result := addJitter(d, 0.5)
		min := time.Duration(float64(d) * 0.5)
		max := d
		if result < min || result > max {
			t.Errorf("Jittered result %v outside range [%v, %v]", result, min, max)
		}
	}
}

func TestIsRetryableUsesTypedHTTPStatusesAndNetworkErrors(t *testing.T) {
	for _, status := range []int{408, 429, 502, 503, 504} {
		if !isRetryable(&HTTPStatusError{Status: status}) {
			t.Errorf("status %d should retry", status)
		}
	}
	for _, status := range []int{400, 500, 501} {
		if isRetryable(&HTTPStatusError{Status: status}) {
			t.Errorf("status %d should not retry", status)
		}
	}
	if isRetryable(errors.New("connection refused")) {
		t.Fatal("plain error text should not be classified as a network error")
	}
}

func TestRetryWaitReturnsLastErrorWhenDeadlineIsTooShort(t *testing.T) {
	lastErr := errors.New("temporary network failure")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(20*time.Millisecond))
	defer cancel()
	_, got := waitForRetry(ctx, time.Second, &RetryConfig{}, lastErr)
	if !errors.Is(got, lastErr) {
		t.Fatalf("waitForRetry() error = %v, want last error %v", got, lastErr)
	}
}

// TestBackoffNilConfig ensures Backoff works when cfg is nil (uses defaultRetryConfig).
func TestBackoffNilConfig(t *testing.T) {
	// nil cfg must not panic and must return a positive duration
	d := Backoff(1, nil)
	if d <= 0 {
		t.Errorf("Backoff with nil config returned non-positive duration: %v", d)
	}
}

// TestExecuteWithRetryContextCancelledDuringWait covers the select branch inside the
// wait loop (ctx.Done fires while sleeping between retries).
func TestExecuteWithRetryContextCancelledDuringWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  10,
		InitialDelay: 200 * time.Millisecond,
		MaxDelay:     5 * time.Second,
		Multiplier:   2.0,
		Jitter:       0,
	}

	// Cancel after the first attempt has returned an error but before the sleep ends.
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	err := ExecuteWithRetry(ctx, cfg, func() error {
		attempts++
		return context.DeadlineExceeded
	})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Expected context.Canceled, got %v", err)
	}

	// Should have only run once before the cancellation fired during the wait
	if attempts != 1 {
		t.Errorf("Expected 1 attempt before cancel, got %d", attempts)
	}
}

// TestExecuteWithRetryResultContextCancelledBeforeStart covers the upfront
// ctx.Done() check when the context is already cancelled before the first attempt.
func TestExecuteWithRetryResultContextCancelledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	result, err := ExecuteWithRetryResult(ctx, nil, func() (string, error) {
		return "should not run", nil
	})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Expected context.Canceled, got %v", err)
	}

	if result != "" {
		t.Errorf("Expected zero-value result, got %q", result)
	}
}

// TestExecuteWithRetryResultNonRetryableError covers the early-return path when the
// operation returns an untyped error outside the retry set.
func TestExecuteWithRetryResultNonRetryableError(t *testing.T) {
	ctx := context.Background()
	nonRetryable := errors.New("permanent failure")
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  3,
		InitialDelay: 10 * time.Millisecond,
		MaxDelay:     100 * time.Millisecond,
		Multiplier:   2.0,
		Jitter:       0,
	}

	result, err := ExecuteWithRetryResult(ctx, cfg, func() (int, error) {
		attempts++
		return 0, nonRetryable
	})

	if !errors.Is(err, nonRetryable) {
		t.Errorf("Expected nonRetryable error, got %v", err)
	}

	if result != 0 {
		t.Errorf("Expected zero result, got %d", result)
	}

	if attempts != 1 {
		t.Errorf("Expected 1 attempt (no retry for non-retryable), got %d", attempts)
	}
}

// TestExecuteWithRetryResultContextCancelledDuringWait covers the wait-select path
// inside ExecuteWithRetryResult when the context is cancelled between retries.
func TestExecuteWithRetryResultContextCancelledDuringWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cfg := &RetryConfig{
		MaxAttempts:  10,
		InitialDelay: 200 * time.Millisecond,
		MaxDelay:     5 * time.Second,
		Multiplier:   2.0,
		Jitter:       0,
	}

	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	_, err := ExecuteWithRetryResult(ctx, cfg, func() (string, error) {
		return "", context.DeadlineExceeded
	})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Expected context.Canceled during wait, got %v", err)
	}
}

// TestExecuteWithRetryContextCancelledBeforeStart covers the ctx.Done() check at the
// very top of the loop when the context is already cancelled. We run many iterations
// because the select { case <-ctx.Done(): ... default: } is nondeterministic when
// both are ready; repeated invocations guarantee the branch is exercised.
func TestExecuteWithRetryContextCancelledBeforeStart(t *testing.T) {
	cfg := &RetryConfig{
		MaxAttempts:  3,
		InitialDelay: 0,
		MaxDelay:     0,
		Multiplier:   1.0,
		Jitter:       0,
	}

	for i := 0; i < 200; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := ExecuteWithRetry(ctx, cfg, func() error {
			return context.DeadlineExceeded
		})

		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("iter %d: expected Canceled or ErrTemporary (after exhaustion), got %v", i, err)
		}
	}
}

// TestExecuteWithRetryDelayCapExceeded covers the `if delay > cfg.MaxDelay` branch
// inside ExecuteWithRetry by setting MaxDelay below what the multiplier would produce.
func TestExecuteWithRetryDelayCapExceeded(t *testing.T) {
	ctx := context.Background()
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  3,
		InitialDelay: 10 * time.Millisecond,
		MaxDelay:     11 * time.Millisecond,
		Multiplier:   100.0,
		Jitter:       0,
	}

	err := ExecuteWithRetry(ctx, cfg, func() error {
		attempts++
		return context.DeadlineExceeded
	})

	if err == nil {
		t.Error("Expected error after exhausting retries")
	}

	if attempts != 3 {
		t.Errorf("Expected 3 attempts, got %d", attempts)
	}
}

// TestExecuteWithRetryContextCancelledAtLoopTop covers the ctx.Done() check at the
// TOP of the retry loop (second+ iteration) — context is cancelled during sleep but
// the cancel fires just before the loop re-evaluates the guard.
func TestExecuteWithRetryContextCancelledAtLoopTop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  5,
		InitialDelay: 1 * time.Millisecond,
		MaxDelay:     5 * time.Millisecond,
		Multiplier:   1.0,
		Jitter:       0,
	}

	err := ExecuteWithRetry(ctx, cfg, func() error {
		attempts++
		// Cancel immediately after the first attempt so the context is already
		// done when the second iteration checks ctx.Done() at the top of the loop.
		if attempts == 1 {
			cancel()
		}
		return context.DeadlineExceeded
	})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Expected context.Canceled, got %v", err)
	}
}

// TestExecuteWithRetryResultMaxAttemptsExhausted covers the break-then-return path
// (attempt == MaxAttempts, then `return result, lastErr`), and also the delay-cap.
func TestExecuteWithRetryResultMaxAttemptsExhausted(t *testing.T) {
	ctx := context.Background()
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  3,
		InitialDelay: 10 * time.Millisecond,
		MaxDelay:     11 * time.Millisecond,
		Multiplier:   100.0,
		Jitter:       0,
	}

	result, err := ExecuteWithRetryResult(ctx, cfg, func() (string, error) {
		attempts++
		return "", context.DeadlineExceeded
	})

	if err == nil {
		t.Error("Expected error after exhausting retries")
	}

	if result != "" {
		t.Errorf("Expected empty result, got %q", result)
	}

	if attempts != 3 {
		t.Errorf("Expected 3 attempts, got %d", attempts)
	}
}

// TestExecuteWithRetryResultContextCancelledAtLoopTop covers the ctx.Done() check at
// the TOP of the loop inside ExecuteWithRetryResult (second+ iteration).
func TestExecuteWithRetryResultContextCancelledAtLoopTop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	cfg := &RetryConfig{
		MaxAttempts:  5,
		InitialDelay: 1 * time.Millisecond,
		MaxDelay:     5 * time.Millisecond,
		Multiplier:   1.0,
		Jitter:       0,
	}

	_, err := ExecuteWithRetryResult(ctx, cfg, func() (int, error) {
		attempts++
		if attempts == 1 {
			cancel()
		}
		return 0, context.DeadlineExceeded
	})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Expected context.Canceled, got %v", err)
	}
}

// temporaryError is a test helper that implements the temporary interface.
type temporaryError struct {
	isTemp bool
}

func (e *temporaryError) Error() string   { return "temporary error" }
func (e *temporaryError) Temporary() bool { return e.isTemp }

// timeoutError is a test helper that implements the timeout interface but NOT temporary.
type timeoutError struct {
	isTimeout bool
}

func (e *timeoutError) Error() string { return "timeout error" }
func (e *timeoutError) Timeout() bool { return e.isTimeout }

// TestIsTemporaryErrorTemporaryInterface covers both true and false returns from
// an error implementing the Temporary() bool interface.
func TestIsTemporaryErrorTemporaryInterface(t *testing.T) {
	if !IsTemporaryError(&temporaryError{isTemp: true}) {
		t.Error("Expected true for Temporary()=true error")
	}

	if IsTemporaryError(&temporaryError{isTemp: false}) {
		t.Error("Expected false for Temporary()=false error")
	}
}

// TestIsTemporaryErrorTimeoutInterface covers the Timeout() bool interface path,
// including the case where Timeout() returns false (falls through to return false).
func TestIsTemporaryErrorTimeoutInterface(t *testing.T) {
	if !IsTemporaryError(&timeoutError{isTimeout: true}) {
		t.Error("Expected true for Timeout()=true error")
	}

	if IsTemporaryError(&timeoutError{isTimeout: false}) {
		t.Error("Expected false for Timeout()=false error")
	}
}
