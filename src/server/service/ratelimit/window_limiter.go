// SPDX-License-Identifier: MIT
package ratelimit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/metric"
	"github.com/apimgr/vidveil/src/server/service/secret"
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
	rules             WindowRules
	db                *DatabaseWindowStore
	memory            *MemoryWindowStore
	external          *RedisWindowStore
	cacheConfig       config.CacheConfig
	logger            *logging.AppLogger
	identity          RequestIdentityResolver
	keyErr            error
	fallback          atomic.Bool
	warned            atomic.Bool
	mu                sync.Mutex
	fallbackAt        time.Time
	nextRetry         time.Time
	maxWindow         time.Duration
	reportMinuteLimit int
	reportBurstLimit  int
	persist           bool
	flushStop         chan struct{}
	flushDone         chan struct{}
	reportNow         func() time.Time
}

func NewWindowLimiter(db *database.AppDatabase, rate config.RateLimitConfig, cacheConfig config.CacheConfig, identity RequestIdentityResolver) *WindowLimiter {
	rules := WindowRules{Read: rate.Read, Write: rate.Write, Health: rate.Health, Strict: rate.Strict, AuthFailures: rate.AuthFailures, GlobalBurst: rate.GlobalBurst}
	if rules.Read.Requests <= 0 {
		rules.Read = config.RateLimitClassConfig{Requests: 120, Window: 60}
	}
	if rules.Write.Requests <= 0 {
		rules.Write = config.RateLimitClassConfig{Requests: 10, Window: 60}
	}
	if rules.Health.Requests <= 0 {
		rules.Health = config.RateLimitClassConfig{Requests: 120, Window: 60}
	}
	if rules.Strict.Requests <= 0 {
		rules.Strict = config.RateLimitClassConfig{Requests: 10, Window: 900}
	}
	if rules.AuthFailures.Requests <= 0 {
		rules.AuthFailures = config.RateLimitClassConfig{Requests: 5, Window: 900}
	}
	if rules.GlobalBurst <= 0 {
		rules.GlobalBurst = 240
	}
	var keySecret []byte
	var keyErr error
	if db == nil {
		keyErr = context.Canceled
	} else {
		keySecret, keyErr = secret.NewManager(db).GetInstallationSecret(context.Background())
	}
	l := &WindowLimiter{rules: rules, db: NewDatabaseWindowStore(db, keySecret), memory: NewMemoryWindowStore(keySecret), cacheConfig: cacheConfig, identity: identity, keyErr: keyErr, reportMinuteLimit: 60, reportBurstLimit: 10, persist: db != nil, flushStop: make(chan struct{}), flushDone: make(chan struct{})}
	l.maxWindow = longestWindow(rules)
	if keyErr != nil {
		l.beginFallback(time.Now().UTC())
	}
	if cacheConfig.Type == "redis" || cacheConfig.Type == "valkey" {
		if external, err := NewRedisWindowStore(cacheConfig, keySecret); err == nil {
			l.external = external
		} else {
			l.beginFallback(time.Now().UTC())
		}
	}
	if l.persist {
		go l.flushLoop()
	} else {
		close(l.flushDone)
	}
	return l
}

// SetReportLimits applies the configured public browser-report ceilings.
func (l *WindowLimiter) SetReportLimits(perMinute, burst int) {
	if l == nil {
		return
	}
	if perMinute > 0 {
		l.reportMinuteLimit = perMinute
	}
	if burst > 0 {
		l.reportBurstLimit = burst
	}
}

func (l *WindowLimiter) SetLogger(logger *logging.AppLogger) {
	l.logger = logger
	if l.fallback.Load() && l.warned.CompareAndSwap(false, true) && logger != nil {
		logger.Warn("external cache unavailable; rate-limit counters are using the in-process fallback", nil)
	}
}
func (l *WindowLimiter) Fallback() bool { return l != nil && l.fallback.Load() }

func (l *WindowLimiter) Stop() {
	if l == nil {
		return
	}
	select {
	case <-l.flushDone:
	default:
		close(l.flushStop)
		<-l.flushDone
	}
	if l.external != nil {
		_ = l.external.Close()
	}
}

func (l *WindowLimiter) flushLoop() {
	defer close(l.flushDone)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			l.flush(context.Background())
		case <-l.flushStop:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			l.flush(ctx)
			cancel()
			return
		}
	}
}
func (l *WindowLimiter) flush(ctx context.Context) {
	if !l.persist {
		return
	}
	var snapshot map[string]CounterState
	if l.fallback.Load() || l.external == nil {
		snapshot = l.memory.Snapshot()
	} else {
		var err error
		snapshot, err = l.external.Snapshot(ctx, time.Now().Add(-48*time.Hour))
		if err != nil {
			l.beginFallback(time.Now().UTC())
			snapshot = l.memory.Snapshot()
		}
	}
	if err := l.db.FlushSnapshot(ctx, snapshot, time.Now().UTC()); err != nil && l.logger != nil {
		l.logger.Warn("rate-limit counter flush to server.db failed", map[string]interface{}{"error": err.Error()})
	}
}

func (l *WindowLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isReportEndpoint(r.URL.Path) {
			mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			wantType, recognized := reportContentType(r.URL.Path)
			if r.Method == http.MethodPost && recognized && mediaType == wantType {
				if l.keyErr != nil {
					writeEmptyWindowLimitResponse(w, time.Second)
					return
				}
				_, clientIP := l.requestIdentity(r)
				now := time.Now().UTC()
				if l.reportNow != nil {
					now = l.reportNow().UTC()
				}
				decision, err := l.checkReports(r.Context(), clientIP, now)
				if err != nil {
					if l.logger != nil {
						l.logger.Warn("report rate-limit counter check failed", map[string]interface{}{"error": err.Error()})
					}
					writeEmptyWindowLimitResponse(w, time.Second)
					return
				}
				if !decision.Allowed {
					writeEmptyWindowLimitResponse(w, time.Until(decision.ResetAt))
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			// The report handler owns unsupported media, unknown names, and methods.
			next.ServeHTTP(w, r)
			return
		}
		if l.keyErr != nil {
			writeWindowLimitResponse(w, time.Second)
			return
		}
		identity, ip := l.requestIdentity(r)
		now := time.Now().UTC()
		class, limits := classifyRequest(r, l.rules)
		decision, err := l.check(r.Context(), identity, class, now, limits.Requests, time.Duration(limits.Window)*time.Second)
		if err != nil {
			if l.logger != nil {
				l.logger.Warn("rate-limit counter check failed", map[string]interface{}{"error": err.Error()})
			}
			writeWindowLimitResponse(w, time.Second)
			return
		}
		status := "allowed"
		if !decision.Allowed {
			status = "limited"
		}
		metric.RateLimitRequestsTotal.WithLabelValues("per_endpoint", status).Inc()
		w.Header().Set("X-RateLimit-Remaining", itoa(maxInt(0, decision.Remaining)))
		reset := decision.ResetAt
		if reset.IsZero() {
			reset = now.Add(time.Duration(limits.Window) * time.Second)
		}
		w.Header().Set("X-RateLimit-Reset", itoa(int(reset.Unix())))
		if !decision.Allowed {
			metric.RateLimitBlockedTotal.WithLabelValues("per_endpoint").Inc()
			l.logRateLimited(l.logIdentity(ip), r)
			writeWindowLimitResponse(w, time.Until(decision.ResetAt))
			return
		}
		authWindow := time.Duration(l.rules.AuthFailures.Window) * time.Second
		authCount, err := l.count(r.Context(), ip, "auth_failure", now, authWindow)
		if err != nil {
			writeWindowLimitResponse(w, time.Second)
			return
		}
		if authCount >= l.rules.AuthFailures.Requests {
			reset, err := l.resetAt(r.Context(), ip, "auth_failure", now, l.rules.AuthFailures.Requests, authWindow)
			if err != nil {
				writeWindowLimitResponse(w, time.Second)
				return
			}
			writeWindowLimitResponse(w, reset.Sub(now))
			return
		}
		capture := &statusCapture{ResponseWriter: w}
		next.ServeHTTP(capture, r)
		if capture.status == http.StatusUnauthorized && hasBearerAttempt(r) {
			if err := l.record(r.Context(), ip, "auth_failure", now, authWindow, time.Minute); err != nil && l.logger != nil {
				l.logger.Warn("authentication-failure counter persistence failed", map[string]interface{}{"error": err.Error()})
			}
		}
	})
}

func (l *WindowLimiter) AllowStrict(identity string) bool {
	if l == nil || l.keyErr != nil {
		return false
	}
	now := time.Now().UTC()
	decision, err := l.check(context.Background(), identity, "strict", now, l.rules.Strict.Requests, time.Duration(l.rules.Strict.Window)*time.Second)
	return err == nil && decision.Allowed
}
func (l *WindowLimiter) StrictRetryAfter(identity string) int {
	if l == nil || l.keyErr != nil {
		return 1
	}
	now := time.Now().UTC()
	reset, err := l.resetAt(context.Background(), identity, "strict", now, l.rules.Strict.Requests, time.Duration(l.rules.Strict.Window)*time.Second)
	if err != nil || reset.IsZero() {
		return 1
	}
	seconds := int(math.Ceil(reset.Sub(now).Seconds()))
	if seconds < 1 {
		return 1
	}
	return seconds
}
func (l *WindowLimiter) requestIdentity(r *http.Request) (string, string) {
	if l.identity != nil {
		if identity, ip := l.identity(r); identity != "" && ip != "" {
			return identity, ip
		}
	}
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		ip = host
	}
	return ip, ip
}
func (l *WindowLimiter) logIdentity(value string) string {
	mac := hmac.New(sha256.New, l.memory.keySecret)
	_, _ = mac.Write([]byte("rate-limit-log-v1\x00"))
	_, _ = mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}

func (l *WindowLimiter) check(ctx context.Context, identity, class string, now time.Time, limit int, window time.Duration) (WindowDecision, error) {
	if l.keyErr != nil {
		return WindowDecision{}, l.keyErr
	}
	if l.cacheConfig.Type != "redis" && l.cacheConfig.Type != "valkey" {
		if !l.persist {
			return l.memory.Check(ctx, identity, class, now, limit, window, l.rules.GlobalBurst, time.Minute)
		}
		return l.db.Check(ctx, identity, class, now, limit, window, l.rules.GlobalBurst, time.Minute)
	}
	l.tryExternal(now)
	if l.external == nil {
		return l.fallbackCheck(ctx, identity, class, now, limit, window)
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
	return decision, nil
}
func (l *WindowLimiter) checkReports(ctx context.Context, identity string, now time.Time) (ReportDecision, error) {
	minuteLimit, burstLimit := l.reportMinuteLimit, l.reportBurstLimit
	if minuteLimit <= 0 {
		minuteLimit = 60
	}
	if burstLimit <= 0 {
		burstLimit = 10
	}
	if l.cacheConfig.Type != "redis" && l.cacheConfig.Type != "valkey" {
		if l.persist {
			return l.db.CheckReports(ctx, identity, now, minuteLimit, burstLimit)
		}
		return l.memory.CheckReports(ctx, identity, now, minuteLimit, burstLimit)
	}
	l.tryExternal(now)
	if l.external == nil {
		return l.memory.CheckReports(ctx, identity, now, minuteLimit, burstLimit)
	}
	if l.fallback.Load() {
		if err := l.backfill(ctx); err != nil {
			return l.memory.CheckReports(ctx, identity, now, minuteLimit, burstLimit)
		}
	}
	decision, err := l.external.CheckReports(ctx, identity, now, minuteLimit, burstLimit)
	if err != nil {
		l.beginFallback(now)
		return l.memory.CheckReports(ctx, identity, now, minuteLimit, burstLimit)
	}
	return decision, nil
}
func (l *WindowLimiter) fallbackCheck(ctx context.Context, identity, class string, now time.Time, limit int, window time.Duration) (WindowDecision, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.fallback.Load() && l.external != nil {
		return l.external.Check(ctx, identity, class, now, limit, window, l.rules.GlobalBurst, time.Minute)
	}
	return l.memory.Check(ctx, identity, class, now, limit, window, l.rules.GlobalBurst, time.Minute)
}
func (l *WindowLimiter) beginFallback(now time.Time) {
	l.mu.Lock()
	if l.fallback.Load() {
		l.mu.Unlock()
		return
	}
	l.fallbackAt = now
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := l.db.SeedMemory(ctx, l.memory, now.Add(-48*time.Hour))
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
	for key, state := range l.memory.Snapshot() {
		if err := l.external.SeedCounter(ctx, key, state); err != nil {
			return err
		}
	}
	l.fallback.Store(false)
	return nil
}
func (l *WindowLimiter) tryExternal(now time.Time) {
	if l.external != nil || !l.fallback.Load() {
		return
	}
	l.mu.Lock()
	if l.external != nil || now.Before(l.nextRetry) {
		l.mu.Unlock()
		return
	}
	l.nextRetry = now.Add(30 * time.Second)
	l.mu.Unlock()
	external, err := NewRedisWindowStore(l.cacheConfig, l.memory.keySecret)
	if err != nil {
		return
	}
	l.mu.Lock()
	if l.external == nil {
		l.external = external
	} else {
		_ = external.Close()
	}
	l.mu.Unlock()
}
func (l *WindowLimiter) count(ctx context.Context, identity, class string, now time.Time, window time.Duration) (int, error) {
	if l.keyErr != nil {
		return 0, l.keyErr
	}
	if l.cacheConfig.Type != "redis" && l.cacheConfig.Type != "valkey" {
		return l.db.Count(ctx, identity, class, now, window)
	}
	if l.fallback.Load() || l.external == nil {
		return l.memory.Count(ctx, identity, class, now, window)
	}
	count, err := l.external.Count(ctx, identity, class, now, window)
	if err == nil {
		return count, nil
	}
	l.beginFallback(now)
	return l.memory.Count(ctx, identity, class, now, window)
}
func (l *WindowLimiter) resetAt(ctx context.Context, identity, class string, now time.Time, limit int, window time.Duration) (time.Time, error) {
	if l.keyErr != nil {
		return time.Time{}, l.keyErr
	}
	if l.cacheConfig.Type != "redis" && l.cacheConfig.Type != "valkey" {
		return l.db.ResetAt(ctx, identity, class, now, limit, window)
	}
	if l.fallback.Load() || l.external == nil {
		return l.memory.ResetAt(ctx, identity, class, now, limit, window)
	}
	at, err := l.external.ResetAt(ctx, identity, class, now, limit, window)
	if err == nil {
		return at, nil
	}
	l.beginFallback(now)
	return l.memory.ResetAt(ctx, identity, class, now, limit, window)
}
func (l *WindowLimiter) record(ctx context.Context, identity, class string, now time.Time, classWindow, globalWindow time.Duration) error {
	if l.keyErr != nil {
		return l.keyErr
	}
	if l.cacheConfig.Type != "redis" && l.cacheConfig.Type != "valkey" {
		return l.db.RecordClass(ctx, identity, class, now, classWindow)
	}
	if l.fallback.Load() || l.external == nil {
		if l.persist {
			return l.db.RecordClass(ctx, identity, class, now, classWindow)
		}
		return l.memory.RecordClass(ctx, identity, class, now, classWindow)
	}
	if err := l.external.RecordClass(ctx, identity, class, now, classWindow); err != nil {
		l.beginFallback(now)
		return l.memory.RecordClass(ctx, identity, class, now, classWindow)
	}
	return nil
}
func (l *WindowLimiter) StrictWindowSeconds() int { return l.rules.Strict.Window }
func (l *WindowLimiter) logRateLimited(ip string, r *http.Request) {
	if l.logger != nil {
		l.logger.Security("rate_limit_exceeded", ip, map[string]interface{}{"endpoint": r.URL.Path, "method": r.Method})
	}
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
func isReportEndpoint(path string) bool { return strings.Contains(path, "/server/reports/") }
func reportContentType(path string) (string, bool) {
	name := path[strings.LastIndex(path, "/")+1:]
	switch name {
	case "csp":
		return "application/csp-report", true
	case "nel", "default":
		return "application/reports+json", true
	default:
		return "", false
	}
}
func writeEmptyWindowLimitResponse(w http.ResponseWriter, retry time.Duration) {
	seconds := int(math.Ceil(retry.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", itoa(seconds))
	w.WriteHeader(http.StatusTooManyRequests)
}
func hasBearerAttempt(r *http.Request) bool {
	parts := strings.Fields(r.Header.Get("Authorization"))
	return len(parts) >= 1 && strings.EqualFold(parts[0], "Bearer")
}
func writeWindowLimitResponse(w http.ResponseWriter, retry time.Duration) {
	seconds := int(math.Ceil(retry.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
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
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}
func (w *statusCapture) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}
func (w *statusCapture) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}
func (w *statusCapture) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func longestWindow(rules WindowRules) time.Duration {
	max := rules.Read.Window
	for _, window := range []int{rules.Write.Window, rules.Health.Window, rules.Strict.Window, rules.AuthFailures.Window} {
		if window > max {
			max = window
		}
	}
	if max <= 0 {
		max = 900
	}
	return time.Duration(max) * time.Second
}
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
