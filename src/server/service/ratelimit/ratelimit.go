// SPDX-License-Identifier: MIT
// AI.md PART 12: Server Configuration - Rate Limiting
package ratelimit

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/server/service/logging"
	svcmetrics "github.com/apimgr/vidveil/src/server/service/metric"
	"github.com/apimgr/vidveil/src/server/service/urlvar"
)

// Endpoint types for rate limiting per AI.md PART 12
const (
	EndpointLogin         = "login"
	EndpointPasswordReset = "password_reset"
	EndpointAPIAuth       = "api_authenticated"
	EndpointAPIUnauth     = "api_unauthenticated"
	EndpointFileUpload    = "file_upload"
	EndpointDefault       = "default"
)

// Default rate limits per AI.md PART 12
// | Endpoint Type | Limit | Window |
// |---------------|-------|--------|
// | Login attempts | 5 | 15 min |
// | Password reset | 3 | 1 hour |
// | API (authenticated) | 1000 | 1 min |
// | API (unauthenticated) | 300 | 1 min |
// | File upload | 10 | 1 hour |
var defaultLimits = map[string]struct {
	Requests int
	Window   time.Duration
}{
	EndpointLogin:         {5, 15 * time.Minute},
	EndpointPasswordReset: {3, time.Hour},
	EndpointAPIAuth:       {1000, time.Minute},
	EndpointAPIUnauth:     {300, time.Minute},
	EndpointFileUpload:    {10, time.Hour},
	EndpointDefault:       {500, time.Minute},
}

// EndpointLimiters holds multiple rate limiters for different endpoint types per AI.md PART 12
type EndpointLimiters struct {
	limiters map[string]*RateLimiter
	logger   *logging.AppLogger
	mu       sync.RWMutex
}

// Stop shuts down cleanup goroutines owned by the endpoint limiters.
func (el *EndpointLimiters) Stop() {
	if el == nil {
		return
	}
	for _, limiter := range el.limiters {
		limiter.Stop()
	}
}

// newEndpointLimiters creates endpoint-specific rate limiters per AI.md PART 12
func newEndpointLimiters(enabled bool) *EndpointLimiters {
	el := &EndpointLimiters{
		limiters: make(map[string]*RateLimiter),
	}

	for endpoint, limits := range defaultLimits {
		el.limiters[endpoint] = NewRateLimiter(enabled, limits.Requests, int(limits.Window.Seconds()))
	}

	return el
}

// SetLogger sets the logger for all endpoint limiters
func (el *EndpointLimiters) SetLogger(logger *logging.AppLogger) {
	el.mu.Lock()
	defer el.mu.Unlock()
	el.logger = logger
	for _, l := range el.limiters {
		l.SetLogger(logger)
	}
}

// Get returns the rate limiter for a specific endpoint type
func (el *EndpointLimiters) Get(endpoint string) *RateLimiter {
	el.mu.RLock()
	defer el.mu.RUnlock()
	if l, ok := el.limiters[endpoint]; ok {
		return l
	}
	return el.limiters[EndpointDefault]
}

// AllowLogin checks rate limit for login attempts per AI.md PART 12 (5 per 15 min)
func (el *EndpointLimiters) AllowLogin(ip string) bool {
	return el.Get(EndpointLogin).Allow(ip)
}

// AllowPasswordReset checks rate limit for password reset per AI.md PART 12 (3 per hour)
func (el *EndpointLimiters) AllowPasswordReset(ip string) bool {
	return el.Get(EndpointPasswordReset).Allow(ip)
}

// AllowAPIAuth checks rate limit for authenticated API per AI.md PART 12 (1000 per min)
func (el *EndpointLimiters) AllowAPIAuth(ip string) bool {
	return el.Get(EndpointAPIAuth).Allow(ip)
}

// AllowAPIUnauth checks rate limit for unauthenticated API per AI.md PART 12 (300 per min)
func (el *EndpointLimiters) AllowAPIUnauth(ip string) bool {
	return el.Get(EndpointAPIUnauth).Allow(ip)
}

// AllowFileUpload checks rate limit for file uploads per AI.md PART 12 (10 per hour)
func (el *EndpointLimiters) AllowFileUpload(ip string) bool {
	return el.Get(EndpointFileUpload).Allow(ip)
}

// RateLimiter implements a sliding window rate limiter per PART 12
type RateLimiter struct {
	mu      sync.RWMutex
	enabled bool
	// Max requests per window
	requests int
	// Time window
	window  time.Duration
	clients map[string]*clientInfo
	stopCh  chan struct{}
	doneCh  chan struct{}
	stop    sync.Once
	// Logger for security events per AI.md PART 11
	logger    *logging.AppLogger
	allowFunc func(string) bool
}

type clientInfo struct {
	timestamps []time.Time
	mu         sync.Mutex
}

// NewRateLimiter creates a new rate limiter
// Default: 500 requests per 60 seconds per AI.md PART 12
func NewRateLimiter(enabled bool, requests int, windowSeconds int) *RateLimiter {
	// Default per AI.md PART 12 (API authenticated)
	if requests <= 0 {
		requests = 500
	}
	// Default per AI.md PART 12
	if windowSeconds <= 0 {
		windowSeconds = 60
	}

	l := &RateLimiter{
		enabled:  enabled,
		requests: requests,
		window:   time.Duration(windowSeconds) * time.Second,
		clients:  make(map[string]*clientInfo),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}

	// Start cleanup goroutine
	go l.cleanup()

	return l
}

// Stop terminates the stale-client cleanup goroutine and waits for it to exit.
func (l *RateLimiter) Stop() {
	if l == nil {
		return
	}
	l.stop.Do(func() { close(l.stopCh) })
	<-l.doneCh
}

// SetLogger sets the logger for security event logging per AI.md PART 11
func (l *RateLimiter) SetLogger(logger *logging.AppLogger) {
	l.logger = logger
}

// SetAllowFunc delegates checks to the durable project limiter while keeping
// the legacy Allow API used by token-management handlers and tests.
func (l *RateLimiter) SetAllowFunc(allow func(string) bool) {
	l.mu.Lock()
	l.allowFunc = allow
	l.mu.Unlock()
}

// Allow checks if a request from the given IP should be allowed
func (l *RateLimiter) Allow(ip string) bool {
	l.mu.RLock()
	allow := l.allowFunc
	l.mu.RUnlock()
	if allow != nil {
		return allow(ip)
	}
	if !l.enabled {
		return true
	}

	l.mu.Lock()
	client, ok := l.clients[ip]
	if !ok {
		client = &clientInfo{
			timestamps: make([]time.Time, 0, l.requests),
		}
		l.clients[ip] = client
	}
	l.mu.Unlock()

	client.mu.Lock()
	defer client.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-l.window)

	// Remove timestamps outside the window
	valid := make([]time.Time, 0, len(client.timestamps))
	for _, t := range client.timestamps {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}
	client.timestamps = valid

	// Check if under limit
	if len(client.timestamps) >= l.requests {
		return false
	}

	// Add new timestamp
	client.timestamps = append(client.timestamps, now)
	return true
}

// Remaining returns how many requests are remaining for an IP
func (l *RateLimiter) Remaining(ip string) int {
	if !l.enabled {
		return l.requests
	}

	l.mu.RLock()
	client, ok := l.clients[ip]
	l.mu.RUnlock()

	if !ok {
		return l.requests
	}

	client.mu.Lock()
	defer client.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-l.window)

	count := 0
	for _, t := range client.timestamps {
		if t.After(cutoff) {
			count++
		}
	}

	return l.requests - count
}

// Reset returns when the rate limit will reset for an IP
func (l *RateLimiter) Reset(ip string) time.Time {
	if !l.enabled {
		return time.Now()
	}

	l.mu.RLock()
	client, ok := l.clients[ip]
	l.mu.RUnlock()

	if !ok || len(client.timestamps) == 0 {
		return time.Now()
	}

	client.mu.Lock()
	defer client.mu.Unlock()

	// Find oldest timestamp in the window
	if len(client.timestamps) > 0 {
		return client.timestamps[0].Add(l.window)
	}

	return time.Now()
}

// cleanup periodically removes stale entries
func (l *RateLimiter) cleanup() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	defer close(l.doneCh)

	for {
		select {
		case <-l.stopCh:
			return
		case <-ticker.C:
			l.mu.Lock()
			now := time.Now()
			// Keep entries for 2x window
			cutoff := now.Add(-l.window * 2)

			for ip, client := range l.clients {
				client.mu.Lock()
				// Remove if no recent timestamps
				hasRecent := false
				for _, t := range client.timestamps {
					if t.After(cutoff) {
						hasRecent = true
						break
					}
				}
				if !hasRecent {
					delete(l.clients, ip)
				}
				client.mu.Unlock()
			}
			l.mu.Unlock()
		}
	}
}

// Middleware returns an HTTP middleware that enforces rate limiting
func (l *RateLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Get client IP per AI.md PART 12 "Client IP Detection" — proxy headers
		// only honored when the immediate peer passes the trusted_proxies gate.
		// Per AI.md PART 31, Tor requests key on the exported circuit ID (or
		// the "tor" sentinel when unavailable) instead of the Tor daemon's
		// loopback address.
		ip := urlvar.ResolveClientIP(r)
		if urlvar.IsTorRequest(r) {
			ip = urlvar.TorClientLabel(r)
		}

		// Per AI.md PART 12: Call Allow() FIRST, then set headers with accurate remaining count
		// This ensures X-RateLimit-Remaining reflects the count AFTER this request
		allowed := l.Allow(ip)

		// Set rate limit headers — omit X-RateLimit-Limit (threshold disclosure, PART 11)
		w.Header().Set("X-RateLimit-Remaining", itoa(l.Remaining(ip)))
		w.Header().Set("X-RateLimit-Reset", itoa(int(l.Reset(ip).Unix())))

		if !allowed {
			// Log security event per AI.md PART 11
			if l.logger != nil {
				l.logger.Security("rate_limit_exceeded", ip, map[string]interface{}{
					"endpoint": r.URL.Path,
					"method":   r.Method,
					"limit":    l.requests,
					"window":   int(l.window.Seconds()),
				})
			}
			// Prometheus rate-limit metrics per AI.md PART 20 (REQUIRED).
			// Labels use the limit type (global/per_ip/per_user/per_endpoint), never a raw IP.
			// Raw IP is logged to structured logs above; metrics track aggregates only.
			svcmetrics.RateLimitRequestsTotal.WithLabelValues("per_ip", "limited").Inc()
			svcmetrics.RateLimitBlockedTotal.WithLabelValues("per_ip").Inc()
			retryAfter := int(l.window.Seconds())
			w.Header().Set("Retry-After", itoa(retryAfter))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			body, _ := json.Marshal(map[string]interface{}{
				"ok":      false,
				"error":   "RATE_LIMITED",
				"message": "Too many requests, retry after " + itoa(retryAfter) + " seconds",
			})
			_, _ = w.Write(append(body, '\n'))
			return
		}
		svcmetrics.RateLimitRequestsTotal.WithLabelValues("per_ip", "allowed").Inc()

		next.ServeHTTP(w, r)
	})
}

// SetHeaders sets rate limit response headers.
// X-RateLimit-Limit is intentionally omitted — exposing the exact threshold
// lets attackers tune request pace to stay under it (PART 11).
func (l *RateLimiter) SetHeaders(w http.ResponseWriter, ip string) {
	w.Header().Set("X-RateLimit-Remaining", itoa(l.Remaining(ip)))
	w.Header().Set("X-RateLimit-Reset", itoa(int(l.Reset(ip).Unix())))
}

// itoa converts int to string without importing strconv
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf) - 1
	for n > 0 {
		buf[i] = byte('0' + n%10)
		n /= 10
		i--
	}
	if neg {
		buf[i] = '-'
		i--
	}
	return string(buf[i+1:])
}
