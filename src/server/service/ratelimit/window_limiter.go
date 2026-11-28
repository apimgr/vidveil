// SPDX-License-Identifier: MIT
package ratelimit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/logging"
	svcmetrics "github.com/apimgr/vidveil/src/server/service/metric"
)

type RequestIdentityResolver func(*http.Request) (string, string)

type WindowRules struct {
	Read         config.RateLimitClassConfig
	Write        config.RateLimitClassConfig
	Health       config.RateLimitClassConfig
	Strict       config.RateLimitClassConfig
	AuthFailures config.RateLimitClassConfig
	GlobalBurst  int
}

type WindowLimiter struct {
	rules       WindowRules
	db          *DatabaseWindowStore
	memory      *MemoryWindowStore
	external    *RedisWindowStore
	cacheConfig config.CacheConfig
	logger      *logging.AppLogger
	identity    RequestIdentityResolver
	fallback    atomic.Bool
	warned      atomic.Bool
	mu          sync.Mutex
	fallbackAt  time.Time
	nextRetry   time.Time
	maxWindow   time.Duration
	persist     bool
}

func NewWindowLimiter(db *database.AppDatabase, rate config.RateLimitConfig, cacheConfig config.CacheConfig, identity RequestIdentityResolver) *WindowLimiter {
	rules := WindowRules{
		Read: rate.Read, Write: rate.Write, Health: rate.Health, Strict: rate.Strict,
		AuthFailures: rate.AuthFailures, GlobalBurst: rate.GlobalBurst,
	}
	if rules.Read.Requests <= 0 { rules.Read = config.RateLimitClassConfig{Requests: 120, Window: 60} }
	if rules.Write.Requests <= 0 { rules.Write = config.RateLimitClassConfig{Requests: 10, Window: 60} }
	if rules.Health.Requests <= 0 { rules.Health = config.RateLimitClassConfig{Requests: 120, Window: 60} }
	if rules.Strict.Requests <= 0 { rules.Strict = config.RateLimitClassConfig{Requests: 10, Window: 900} }
	if rules.AuthFailures.Requests <= 0 { rules.AuthFailures = config.RateLimitClassConfig{Requests: 5, Window: 900} }
	if rules.GlobalBurst <= 0 { rules.GlobalBurst = 240 }
	l := &WindowLimiter{rules: rules, db: NewDatabaseWindowStore(db), memory: NewMemoryWindowStore(), cacheConfig: cacheConfig, identity: identity, persist: db != nil}
	l.maxWindow = longestWindow(rules)
	l.db.SetRetention(l.maxWindow)
	l.memory.SetRetention(l.maxWindow)
	if cacheConfig.Type == "redis" || cacheConfig.Type == "valkey" {
		if external, err := NewRedisWindowStore(cacheConfig); err == nil {
			l.external = external
			external.SetRetention(l.maxWindow)
		} else {
			l.beginFallback(time.Now().UTC())
		}
	}
	return l
}

func (l *WindowLimiter) SetLogger(logger *logging.AppLogger) {
	l.logger = logger
	if l.fallback.Load() && l.warned.CompareAndSwap(false, true) && logger != nil {
		logger.Warn("external cache unavailable; rate-limit counters are using the in-process fallback", nil)
	}
}

func (l *WindowLimiter) Fallback() bool { return l != nil && l.fallback.Load() }

func (l *WindowLimiter) Stop() {
	if l != nil && l.external != nil { _ = l.external.Close() }
}

func (l *WindowLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identity, ip := l.requestIdentity(r)
		now := time.Now().UTC()
		class, limits := classifyRequest(r, l.rules)
		decision, err := l.check(r.Context(), identity, class, now, limits.Requests, time.Duration(limits.Window)*time.Second)
		if err != nil {
			if l.logger != nil { l.logger.Warn("rate-limit counter check failed", map[string]interface{}{"error": err.Error()}) }
			writeWindowLimitResponse(w, time.Second)
			return
		}
		status := "allowed"
		if !decision.Allowed { status = "limited" }
		svcmetrics.RateLimitRequestsTotal.WithLabelValues("per_endpoint", status).Inc()
		w.Header().Set("X-RateLimit-Remaining", itoa(maxInt(0, decision.Remaining)))
		reset := decision.ResetAt
		if reset.IsZero() { reset = now.Add(time.Duration(limits.Window) * time.Second) }
		w.Header().Set("X-RateLimit-Reset", itoa(int(reset.Unix())))
		if !decision.Allowed {
			svcmetrics.RateLimitBlockedTotal.WithLabelValues("per_endpoint").Inc()
			l.logRateLimited(ip, r)
			writeWindowLimitResponse(w, time.Until(decision.ResetAt))
			return
		}
		authCount, err := l.count(r.Context(), ip, "auth_failure", now, time.Duration(l.rules.AuthFailures.Window)*time.Second)
		if err != nil {
			if l.logger != nil { l.logger.Warn("authentication-failure counter check failed", map[string]interface{}{"error": err.Error()}) }
			writeWindowLimitResponse(w, time.Second)
			return
		}
		if authCount >= l.rules.AuthFailures.Requests {
			oldest, oldestErr := l.oldest(r.Context(), ip, "auth_failure", now, time.Duration(l.rules.AuthFailures.Window)*time.Second)
			if oldestErr != nil {
				if l.logger != nil { l.logger.Warn("authentication-failure reset lookup failed", map[string]interface{}{"error": oldestErr.Error()}) }
				writeWindowLimitResponse(w, time.Second)
				return
			}
			writeWindowLimitResponse(w, oldest.Add(time.Duration(l.rules.AuthFailures.Window)*time.Second).Sub(now))
			return
		}
		capture := &statusCapture{ResponseWriter: w}
		next.ServeHTTP(capture, r)
		if capture.status == http.StatusUnauthorized && hasBearerAttempt(r) {
			if err := l.record(r.Context(), ip, "auth_failure", now); err != nil && l.logger != nil {
				l.logger.Warn("authentication-failure counter persistence failed", map[string]interface{}{"error": err.Error()})
			}
		}
	})
}

func (l *WindowLimiter) AllowStrict(identity string) bool {
	key := digestIdentity("strict", identity)
	now := time.Now().UTC()
	decision, err := l.check(context.Background(), key, "strict", now, l.rules.Strict.Requests, time.Duration(l.rules.Strict.Window)*time.Second)
	return err == nil && decision.Allowed
}

func (l *WindowLimiter) StrictRetryAfter(identity string) int {
	if l == nil { return 1 }
	key := digestIdentity("strict", identity)
	now := time.Now().UTC()
	oldest, err := l.oldest(context.Background(), key, "strict", now, time.Duration(l.rules.Strict.Window)*time.Second)
	if err != nil || oldest.IsZero() { return 1 }
	seconds := int(math.Ceil(oldest.Add(time.Duration(l.rules.Strict.Window)*time.Second).Sub(now).Seconds()))
	if seconds < 1 { return 1 }
	return seconds
}

func (l *WindowLimiter) requestIdentity(r *http.Request) (string, string) {
	if l.identity != nil {
		if identity, ip := l.identity(r); identity != "" && ip != "" {
			return digestIdentity("client", identity), digestIdentity("ip", ip)
		}
	}
	ip := r.RemoteAddr
	if host, _, err := strings.Cut(r.RemoteAddr, ":"); err && host != "" { ip = host }
	return digestIdentity("ip", ip), digestIdentity("ip", ip)
}

func (l *WindowLimiter) check(ctx context.Context, identity, class string, now time.Time, limit int, window time.Duration) (WindowDecision, error) {
	if l.cacheConfig.Type != "redis" && l.cacheConfig.Type != "valkey" {
		if !l.persist { return l.memory.Check(ctx, identity, class, now, limit, window, l.rules.GlobalBurst, time.Minute) }
		return l.db.Check(ctx, identity, class, now, limit, window, l.rules.GlobalBurst, time.Minute)
	}
	l.tryExternal(now)
	if l.external == nil { return l.fallbackCheck(ctx, identity, class, now, limit, window) }
	if l.fallback.Load() {
		l.mu.Lock()
		if !l.nextRetry.IsZero() && now.Before(l.nextRetry) {
			l.mu.Unlock()
			return l.fallbackCheck(ctx, identity, class, now, limit, window)
		}
		l.nextRetry = now.Add(30 * time.Second)
		l.mu.Unlock()
	}
	if l.fallback.Load() {
		if err := l.backfill(ctx); err != nil {
			return l.fallbackCheck(ctx, identity, class, now, limit, window)
		}
	}
	decision, err := l.external.Check(ctx, identity, class, now, limit, window, l.rules.GlobalBurst, time.Minute)
	if err != nil {
		l.beginFallback(now)
		return l.fallbackCheck(ctx, identity, class, now, limit, window)
	}
	if recordErr := l.db.Record(ctx, identity, class, now); recordErr != nil && l.logger != nil {
		l.logger.Warn("rate-limit counter flush to server.db failed", map[string]interface{}{"error": recordErr.Error()})
	}
	return decision, nil
}

func (l *WindowLimiter) fallbackCheck(ctx context.Context, identity, class string, now time.Time, limit int, window time.Duration) (WindowDecision, error) {
	l.mu.Lock()
	if !l.fallback.Load() && l.external != nil {
		l.mu.Unlock()
		return l.check(ctx, identity, class, now, limit, window)
	}
	decision, err := l.memory.Check(ctx, identity, class, now, limit, window, l.rules.GlobalBurst, time.Minute)
	if l.persist { if recordErr := l.db.Record(ctx, identity, class, now); recordErr != nil && err == nil { err = recordErr } }
	l.mu.Unlock()
	return decision, err
}

func (l *WindowLimiter) beginFallback(now time.Time) {
	l.mu.Lock()
	if l.fallback.Load() { l.mu.Unlock(); return }
	l.fallbackAt = now
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := l.db.SeedMemory(ctx, l.memory, now.Add(-l.maxWindow))
	cancel()
	l.fallback.Store(true)
	l.nextRetry = now.Add(30 * time.Second)
	l.mu.Unlock()
	if err != nil && l.logger != nil {
		l.logger.Warn("rate-limit memory fallback could not load the last server.db flush", map[string]interface{}{"error": err.Error()})
	}
	if l.logger != nil && l.warned.CompareAndSwap(false, true) {
		l.logger.Warn("external cache unavailable; rate-limit counters are using the in-process fallback", nil)
	}
}

func (l *WindowLimiter) backfill(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for identity, events := range l.memory.SnapshotSince(l.fallbackAt) {
		for _, event := range events {
			if err := l.external.Record(ctx, identity, event.class, event.at); err != nil { return err }
		}
	}
	l.fallback.Store(false)
	l.memory.Reset()
	return nil
}

func (l *WindowLimiter) tryExternal(now time.Time) {
	if l.external != nil || !l.fallback.Load() { return }
	l.mu.Lock()
	if l.external != nil || now.Before(l.nextRetry) { l.mu.Unlock(); return }
	l.nextRetry = now.Add(30 * time.Second)
	l.mu.Unlock()
	external, err := NewRedisWindowStore(l.cacheConfig)
	if err != nil { return }
	external.SetRetention(l.maxWindow)
	l.mu.Lock()
	if l.external == nil { l.external = external } else { _ = external.Close() }
	l.mu.Unlock()
}

func (l *WindowLimiter) count(ctx context.Context, identity, class string, now time.Time, window time.Duration) (int, error) {
	if l.fallback.Load() || l.external == nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.memoryOrDBCount(ctx, identity, class, now, window)
	}
	count, err := l.external.Count(ctx, identity, class, now, window)
	if err == nil { return count, nil }
	l.beginFallback(now)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.memory.Count(ctx, identity, class, now, window)
}

func (l *WindowLimiter) memoryOrDBCount(ctx context.Context, identity, class string, now time.Time, window time.Duration) (int, error) {
	if l.fallback.Load() { return l.memory.Count(ctx, identity, class, now, window) }
	if !l.persist { return l.memory.Count(ctx, identity, class, now, window) }
	return l.db.Count(ctx, identity, class, now, window)
}

func (l *WindowLimiter) oldest(ctx context.Context, identity, class string, now time.Time, window time.Duration) (time.Time, error) {
	if l.fallback.Load() || l.external == nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.memoryOrDBOldest(ctx, identity, class, now, window)
	}
	oldest, err := l.external.Oldest(ctx, identity, class, now, window)
	if err == nil { return oldest, nil }
	l.beginFallback(now)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.memory.Oldest(ctx, identity, class, now, window)
}

func (l *WindowLimiter) memoryOrDBOldest(ctx context.Context, identity, class string, now time.Time, window time.Duration) (time.Time, error) {
	if l.fallback.Load() || !l.persist { return l.memory.Oldest(ctx, identity, class, now, window) }
	return l.db.Oldest(ctx, identity, class, now, window)
}

func (l *WindowLimiter) record(ctx context.Context, identity, class string, now time.Time) error {
	if l.fallback.Load() || l.external == nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.fallback.Load() { _ = l.memory.Record(ctx, identity, class, now) }
		if l.persist { return l.db.Record(ctx, identity, class, now) }
		return nil
	}
	if err := l.external.Record(ctx, identity, class, now); err != nil {
		l.beginFallback(now)
		l.mu.Lock()
		_ = l.memory.Record(ctx, identity, class, now)
		l.mu.Unlock()
	}
	if l.persist { return l.db.Record(ctx, identity, class, now) }
	return nil
}

func (l *WindowLimiter) StrictWindowSeconds() int { return l.rules.Strict.Window }

func (l *WindowLimiter) logRateLimited(ip string, r *http.Request) {
	if l.logger != nil { l.logger.Security("rate_limit_exceeded", ip, map[string]interface{}{"endpoint": r.URL.Path, "method": r.Method}) }
}

func classifyRequest(r *http.Request, rules WindowRules) (string, config.RateLimitClassConfig) {
	path := strings.TrimSuffix(r.URL.Path, ".txt")
	if strings.HasSuffix(path, "/server/healthz") || path == "/healthz" {
		return "health", rules.Health
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return "write", rules.Write
	default:
		return "read", rules.Read
	}
}

func digestIdentity(kind, value string) string {
	sum := sha256.Sum256([]byte(value))
	return kind + ":" + hex.EncodeToString(sum[:])
}

func hasBearerAttempt(r *http.Request) bool {
	parts := strings.Fields(r.Header.Get("Authorization"))
	return len(parts) >= 1 && strings.EqualFold(parts[0], "Bearer")
}

func writeWindowLimitResponse(w http.ResponseWriter, retry time.Duration) {
	seconds := int(math.Ceil(retry.Seconds()))
	if seconds < 1 { seconds = 1 }
	w.Header().Set("Retry-After", itoa(seconds))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"ok":false,"error":"RATE_LIMITED","message":"Too many requests"}` + "\n"))
}

type statusCapture struct {
	http.ResponseWriter
	status int
}

func (w *statusCapture) WriteHeader(status int) {
	if w.status != 0 { return }
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusCapture) Write(data []byte) (int, error) {
	if w.status == 0 { w.WriteHeader(http.StatusOK) }
	return w.ResponseWriter.Write(data)
}

func (w *statusCapture) Flush() {
	if w.status == 0 { w.WriteHeader(http.StatusOK) }
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok { flusher.Flush() }
}

func (w *statusCapture) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func longestWindow(rules WindowRules) time.Duration {
	max := rules.Read.Window
	for _, window := range []int{rules.Write.Window, rules.Health.Window, rules.Strict.Window, rules.AuthFailures.Window} {
		if window > max { max = window }
	}
	if max <= 0 { max = 900 }
	return time.Duration(max) * time.Second
}

func maxInt(a, b int) int { if a > b { return a }; return b }
