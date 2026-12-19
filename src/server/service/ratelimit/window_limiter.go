// SPDX-License-Identifier: MIT
package ratelimit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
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
	appDB             *database.AppDatabase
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
	authBudgetMu      sync.Mutex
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
	rules := normalizedWindowRules(rate)
	keySecret, keyErr := limiterInstallationSecret(db)
	l := &WindowLimiter{rules: rules, appDB: db, db: NewDatabaseWindowStore(db, keySecret), memory: NewMemoryWindowStore(keySecret), cacheConfig: cacheConfig, identity: identity, keyErr: keyErr, reportMinuteLimit: 60, reportBurstLimit: 10, persist: db != nil, flushStop: make(chan struct{}), flushDone: make(chan struct{})}
	l.maxWindow = longestWindow(rules)
	if keyErr != nil {
		l.beginFallback(time.Now().UTC())
	}
	l.configureExternalCache(cacheConfig, keySecret)
	l.startFlushLoop()
	return l
}

func normalizedWindowRules(rate config.RateLimitConfig) WindowRules {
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
		rules.AuthFailures = config.RateLimitClassConfig{Requests: 5, Window: 900, PrefixRequests: 20, GlobalRequests: 1000}
	}
	if rules.AuthFailures.PrefixRequests <= 0 {
		rules.AuthFailures.PrefixRequests = 20
	}
	if rules.AuthFailures.GlobalRequests <= 0 {
		rules.AuthFailures.GlobalRequests = 1000
	}
	if rules.GlobalBurst <= 0 {
		rules.GlobalBurst = 240
	}
	return rules
}

func limiterInstallationSecret(db *database.AppDatabase) ([]byte, error) {
	if db == nil {
		return nil, context.Canceled
	}
	return secret.NewManager(db).GetInstallationSecret(context.Background())
}

func (l *WindowLimiter) configureExternalCache(cacheConfig config.CacheConfig, keySecret []byte) {
	if cacheConfig.Type == "redis" || cacheConfig.Type == "valkey" {
		if external, err := NewRedisWindowStore(cacheConfig, keySecret); err == nil {
			l.external = external
		} else {
			l.beginFallback(time.Now().UTC())
		}
	}
}

func (l *WindowLimiter) startFlushLoop() {
	if l.persist {
		go l.flushLoop()
	} else {
		close(l.flushDone)
	}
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

type windowRequestLimit struct {
	ip         string
	now        time.Time
	authWindow time.Duration
}

func (l *WindowLimiter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l.handleReportEndpoint(w, r, next) {
			return
		}
		request, allowed := l.checkRequestLimit(w, r)
		if !allowed || !l.checkAuthFailureLimit(w, r, request) {
			return
		}
		l.serveAndRecordAuthFailure(w, r, next, request)
	})
}

func (l *WindowLimiter) handleReportEndpoint(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
	if !isReportEndpoint(r.URL.Path) {
		return false
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	wantType, recognized := reportContentType(r.URL.Path)
	if r.Method != http.MethodPost || !recognized || mediaType != wantType {
		// The report handler owns unsupported media, unknown names, and methods.
		next.ServeHTTP(w, r)
		return true
	}
	if l.keyErr != nil {
		writeEmptyWindowLimitResponse(w, time.Second)
		return true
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
		return true
	}
	if !decision.Allowed {
		writeEmptyWindowLimitResponse(w, time.Until(decision.ResetAt))
		return true
	}
	next.ServeHTTP(w, r)
	return true
}

func (l *WindowLimiter) checkRequestLimit(w http.ResponseWriter, r *http.Request) (windowRequestLimit, bool) {
	if l.keyErr != nil {
		writeWindowLimitResponse(w, time.Second)
		return windowRequestLimit{}, false
	}
	identity, ip := l.requestIdentity(r)
	now := time.Now().UTC()
	class, limits := classifyRequest(r, l.rules)
	window := time.Duration(limits.Window) * time.Second
	decision, err := l.check(r.Context(), identity, class, now, limits.Requests, window)
	if err != nil {
		if l.logger != nil {
			l.logger.Warn("rate-limit counter check failed", map[string]interface{}{"error": err.Error()})
		}
		writeWindowLimitResponse(w, time.Second)
		return windowRequestLimit{}, false
	}
	l.writeEndpointLimitHeaders(w, r, ip, now, limits, decision)
	if !decision.Allowed {
		writeWindowLimitResponse(w, time.Until(decision.ResetAt))
		return windowRequestLimit{}, false
	}
	return windowRequestLimit{ip: ip, now: now, authWindow: time.Duration(l.rules.AuthFailures.Window) * time.Second}, true
}

func (l *WindowLimiter) writeEndpointLimitHeaders(w http.ResponseWriter, r *http.Request, ip string, now time.Time, limits config.RateLimitClassConfig, decision WindowDecision) {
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
	}
}

func (l *WindowLimiter) checkAuthFailureLimit(w http.ResponseWriter, r *http.Request, request windowRequestLimit) bool {
	authCount, err := l.count(r.Context(), request.ip, "auth_failure", request.now, request.authWindow)
	if err != nil {
		writeWindowLimitResponse(w, time.Second)
		return false
	}
	if authCount >= l.rules.AuthFailures.Requests {
		reset, err := l.resetAt(r.Context(), request.ip, "auth_failure", request.now, l.rules.AuthFailures.Requests-1, request.authWindow)
		if err != nil {
			writeWindowLimitResponse(w, time.Second)
			return false
		}
		writeWindowLimitResponse(w, reset.Sub(request.now))
		return false
	}
	return true
}

func (l *WindowLimiter) serveAndRecordAuthFailure(w http.ResponseWriter, r *http.Request, next http.Handler, request windowRequestLimit) {
	capture := newAuthFailureResponseWriter(w)
	next.ServeHTTP(capture, r)
	if capture.status == http.StatusUnauthorized && hasBearerAttempt(r) {
		if !l.recordFailedAuthentication(w, r, capture, request) {
			return
		}
	}
	capture.flush()
}

func (l *WindowLimiter) recordFailedAuthentication(w http.ResponseWriter, r *http.Request, capture *authFailureResponseWriter, request windowRequestLimit) bool {
	l.authBudgetMu.Lock()
	defer l.authBudgetMu.Unlock()
	prefix, existingPrefix, err := l.existingBearerPrefix(r.Context(), bearerToken(r))
	if err != nil {
		if l.logger != nil {
			l.logger.Warn("authentication-failure prefix check failed", map[string]interface{}{"error": err.Error()})
		}
		capture.discard()
		writeWindowLimitResponse(w, time.Second)
		return false
	}
	retry, limited, err := l.recordAuthFailureBudget(r.Context(), request.ip, prefix, existingPrefix, request.now, request.authWindow)
	if err != nil {
		if l.logger != nil {
			l.logger.Warn("authentication-failure budget check failed", map[string]interface{}{"error": err.Error()})
		}
		capture.discard()
		writeWindowLimitResponse(w, time.Second)
		return false
	}
	if limited {
		capture.discard()
		writeWindowLimitResponse(w, retry)
		return false
	}
	return true
}

func bearerToken(r *http.Request) string {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}

func (l *WindowLimiter) existingBearerPrefix(ctx context.Context, token string) (string, bool, error) {
	if len(token) < 8 || !strings.HasPrefix(token, "own_") && !strings.HasPrefix(token, "tok_") || l.appDB == nil {
		return "", false, nil
	}
	prefix := token[:8]
	found := false
	query := l.appDB.TranslateQuery("SELECT token_prefix FROM api_tokens WHERE SUBSTRING(token_prefix, 1, 8) = ?")
	if err := l.appDB.Read(ctx, func(ctx context.Context, reader dbstore.Reader) (queryErr error) {
		rows, err := reader.QueryContext(ctx, query, prefix)
		if err != nil {
			return err
		}
		defer func() {
			if closeErr := rows.Close(); queryErr == nil {
				queryErr = closeErr
			}
		}()
		for rows.Next() {
			var stored string
			if err := rows.Scan(&stored); err != nil {
				return err
			}
			if len(stored) >= 8 && subtle.ConstantTimeCompare([]byte(stored[:8]), []byte(prefix)) == 1 {
				found = true
				break
			}
		}
		return rows.Err()
	}); err != nil {
		return "", false, err
	}
	return prefix, found, nil
}

func (l *WindowLimiter) recordAuthFailureBudget(ctx context.Context, ip, prefix string, hasPrefix bool, now time.Time, window time.Duration) (time.Duration, bool, error) {
	ipLimit := l.rules.AuthFailures.Requests
	prefixLimit := l.rules.AuthFailures.PrefixRequests
	globalLimit := l.rules.AuthFailures.GlobalRequests
	if l.cacheConfig.Type != "redis" && l.cacheConfig.Type != "valkey" {
		if l.persist {
			return l.db.RecordAuthFailureBudget(ctx, ip, prefix, hasPrefix, now, window, ipLimit, prefixLimit, globalLimit)
		}
		return l.memory.RecordAuthFailureBudget(ctx, ip, prefix, hasPrefix, now, window, ipLimit, prefixLimit, globalLimit)
	}
	l.tryExternal(now)
	if l.external != nil && !l.fallback.Load() {
		retry, limited, err := l.external.RecordAuthFailureBudget(ctx, ip, prefix, hasPrefix, now, window, ipLimit, prefixLimit, globalLimit)
		if err == nil {
			return retry, limited, nil
		}
		l.beginFallback(now)
	}
	retry, limited, err := l.memory.RecordAuthFailureBudget(ctx, ip, prefix, hasPrefix, now, window, ipLimit, prefixLimit, globalLimit)
	if err != nil || limited || !l.persist {
		return retry, limited, err
	}
	return l.db.RecordAuthFailureBudget(ctx, ip, prefix, hasPrefix, now, window, ipLimit, prefixLimit, globalLimit)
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

type authFailureResponseWriter struct {
	underlying http.ResponseWriter
	header     http.Header
	status     int
	body       bytes.Buffer
	committed  bool
	flushAfter bool
}

func newAuthFailureResponseWriter(underlying http.ResponseWriter) *authFailureResponseWriter {
	return &authFailureResponseWriter{underlying: underlying, header: underlying.Header().Clone()}
}

func (w *authFailureResponseWriter) Header() http.Header { return w.header }

func (w *authFailureResponseWriter) WriteHeader(status int) {
	if w.status != 0 || w.committed {
		return
	}
	w.status = status
	if status != http.StatusUnauthorized {
		w.commit()
	}
}

func (w *authFailureResponseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
		w.commit()
	}
	if !w.committed && w.status == http.StatusUnauthorized {
		const maxBufferedAuthError = 64 << 10
		available := maxBufferedAuthError - w.body.Len()
		if available > len(data) {
			available = len(data)
		}
		if available > 0 {
			_, _ = w.body.Write(data[:available])
		}
		if available < len(data) {
			return available, io.ErrShortWrite
		}
		return available, nil
	}
	return w.underlying.Write(data)
}

func (w *authFailureResponseWriter) Unwrap() http.ResponseWriter { return w.underlying }

func (w *authFailureResponseWriter) Flush() {
	if w.status == http.StatusUnauthorized && !w.committed {
		w.flushAfter = true
		return
	}
	if !w.committed {
		if w.status == 0 {
			w.status = http.StatusOK
		}
		w.commit()
	}
	if flusher, ok := w.underlying.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *authFailureResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if !w.committed && w.status == http.StatusUnauthorized {
		return nil, nil, http.ErrNotSupported
	}
	hijacker, ok := w.underlying.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return hijacker.Hijack()
}

func (w *authFailureResponseWriter) Push(target string, options *http.PushOptions) error {
	if pusher, ok := w.underlying.(http.Pusher); ok {
		return pusher.Push(target, options)
	}
	return http.ErrNotSupported
}

func (w *authFailureResponseWriter) ReadFrom(reader io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if !w.committed && w.status == http.StatusUnauthorized {
		return io.Copy(struct{ io.Writer }{w}, reader)
	}
	w.commit()
	return io.Copy(struct{ io.Writer }{w.underlying}, reader)
}

func (w *authFailureResponseWriter) flush() {
	if w.committed {
		return
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.commit()
	if w.body.Len() > 0 {
		_, _ = w.body.WriteTo(w.underlying)
	}
}

func (w *authFailureResponseWriter) discard() {
	w.body.Reset()
	w.status = 0
	w.header = make(http.Header)
	w.committed = true
}

func (w *authFailureResponseWriter) commit() {
	if w.committed {
		return
	}
	underlyingHeader := w.underlying.Header()
	for key := range underlyingHeader {
		delete(underlyingHeader, key)
	}
	for key, values := range w.header {
		for _, value := range values {
			underlyingHeader.Add(key, value)
		}
	}
	w.committed = true
	w.underlying.WriteHeader(w.status)
	if w.flushAfter {
		if flusher, ok := w.underlying.(http.Flusher); ok {
			flusher.Flush()
		}
	}
}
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
