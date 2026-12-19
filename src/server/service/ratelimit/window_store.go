// SPDX-License-Identifier: MIT
package ratelimit

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/server/service/database"
)

// WindowDecision describes the result of checking both an endpoint class and
// the client's absolute request ceiling.
type WindowDecision struct {
	Allowed   bool
	Remaining int
	ResetAt   time.Time
}

type ReportDecision struct {
	Allowed bool
	ResetAt time.Time
}

var errAuthFailureBudgetReached = errors.New("authentication failure budget reached")

// WindowStore atomically records requests and evaluates weighted fixed windows.
type WindowStore interface {
	Check(context.Context, string, string, time.Time, int, time.Duration, int, time.Duration) (WindowDecision, error)
	Count(context.Context, string, string, time.Time, time.Duration) (int, error)
	ResetAt(context.Context, string, string, time.Time, int, time.Duration) (time.Time, error)
	Record(context.Context, string, string, time.Time, time.Duration, time.Duration) error
}

// DatabaseWindowStore persists weighted-window counters in server.db.
type DatabaseWindowStore struct {
	db        *database.AppDatabase
	keySecret []byte
}

func NewDatabaseWindowStore(db *database.AppDatabase, keySecret []byte) *DatabaseWindowStore {
	return &DatabaseWindowStore{db: db, keySecret: append([]byte(nil), keySecret...)}
}

func (s *DatabaseWindowStore) Check(ctx context.Context, identity, class string, now time.Time, classLimit int, classWindow time.Duration, globalLimit int, globalWindow time.Duration) (WindowDecision, error) {
	if s == nil || s.db == nil {
		return WindowDecision{}, fmt.Errorf("rate-limit database is unavailable")
	}
	var classState, globalState CounterState
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var err error
		classState, err = incrementCounter(ctx, tx, rateLimitKey(s.keySecret, identity, class), now, classWindow)
		if err != nil {
			return fmt.Errorf("record endpoint rate-limit counter: %w", err)
		}
		globalState, err = incrementCounter(ctx, tx, rateLimitKey(s.keySecret, identity, "global"), now, globalWindow)
		if err != nil {
			return fmt.Errorf("record global rate-limit counter: %w", err)
		}
		return nil
	})
	if err != nil {
		return WindowDecision{}, err
	}
	return weightedDecision(classState, now, classLimit, classWindow, globalState, globalLimit, globalWindow), nil
}

func (s *DatabaseWindowStore) CheckReports(ctx context.Context, identity string, now time.Time, minuteLimit, burstLimit int) (ReportDecision, error) {
	if s == nil || s.db == nil {
		return ReportDecision{}, fmt.Errorf("rate-limit database is unavailable")
	}
	var minute, burst CounterState
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var err error
		minute, err = incrementCounter(ctx, tx, rateLimitKey(s.keySecret, identity, "reports_minute"), now, time.Minute)
		if err != nil {
			return err
		}
		burst, err = incrementCounter(ctx, tx, rateLimitKey(s.keySecret, identity, "reports_burst"), now, 10*time.Second)
		return err
	})
	if err != nil {
		return ReportDecision{}, err
	}
	minuteCount := weightedCount(minute, now, time.Minute)
	burstCount := weightedCount(burst, now, 10*time.Second)
	decision := ReportDecision{Allowed: minuteCount <= float64(minuteLimit) && burstCount <= float64(burstLimit)}
	if minuteCount > float64(minuteLimit) {
		decision.ResetAt = resetAt(minute, now, minuteLimit, time.Minute)
	}
	if burstCount > float64(burstLimit) {
		at := resetAt(burst, now, burstLimit, 10*time.Second)
		if at.After(decision.ResetAt) {
			decision.ResetAt = at
		}
	}
	return decision, nil
}

func (s *DatabaseWindowStore) Count(ctx context.Context, identity, class string, now time.Time, window time.Duration) (int, error) {
	state, err := s.loadCounter(ctx, rateLimitKey(s.keySecret, identity, class))
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return roundedWeightedCount(state, now, window), nil
}

func (s *DatabaseWindowStore) ResetAt(ctx context.Context, identity, class string, now time.Time, limit int, window time.Duration) (time.Time, error) {
	state, err := s.loadCounter(ctx, rateLimitKey(s.keySecret, identity, class))
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return resetAt(state, now, limit, window), nil
}

func (s *DatabaseWindowStore) Record(ctx context.Context, identity, class string, now time.Time, classWindow, globalWindow time.Duration) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("rate-limit database is unavailable")
	}
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := incrementCounter(ctx, tx, rateLimitKey(s.keySecret, identity, class), now, classWindow); err != nil {
			return fmt.Errorf("record endpoint rate-limit counter: %w", err)
		}
		if _, err := incrementCounter(ctx, tx, rateLimitKey(s.keySecret, identity, "global"), now, globalWindow); err != nil {
			return fmt.Errorf("record global rate-limit counter: %w", err)
		}
		return nil
	})
}

func (s *DatabaseWindowStore) RecordClass(ctx context.Context, identity, class string, now time.Time, window time.Duration) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("rate-limit database is unavailable")
	}
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := incrementCounter(ctx, tx, rateLimitKey(s.keySecret, identity, class), now, window)
		return err
	})
}

// RecordAuthFailureBudget atomically records a failed authentication only when
// every applicable weighted-window budget remains within its configured limit.
func (s *DatabaseWindowStore) RecordAuthFailureBudget(ctx context.Context, ip, prefix string, hasPrefix bool, now time.Time, window time.Duration, ipLimit, prefixLimit, globalLimit int) (time.Duration, bool, error) {
	if s == nil || s.db == nil {
		return 0, false, fmt.Errorf("rate-limit database is unavailable")
	}
	var retry time.Duration
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		checks := []struct {
			identity string
			class    string
			limit    int
		}{
			{ip, "auth_failure", ipLimit},
			{"auth-failure-global", "auth_failure_global", globalLimit},
		}
		if hasPrefix {
			checks = append(checks, struct {
				identity string
				class    string
				limit    int
			}{"auth-prefix:" + prefix, "auth_failure_prefix", prefixLimit})
		}
		for _, check := range checks {
			state, err := incrementCounter(ctx, tx, rateLimitKey(s.keySecret, check.identity, check.class), now, window)
			if err != nil {
				return err
			}
			if weightedCount(state, now, window) > float64(check.limit) {
				retry = resetAt(state, now, check.limit, window).Sub(now)
				return errAuthFailureBudgetReached
			}
		}
		return nil
	})
	if errors.Is(err, errAuthFailureBudgetReached) {
		return retry, true, nil
	}
	return 0, false, err
}

func (s *DatabaseWindowStore) loadCounter(ctx context.Context, key string) (CounterState, error) {
	if s == nil || s.db == nil {
		return CounterState{}, fmt.Errorf("rate-limit database is unavailable")
	}
	var state CounterState
	err := s.db.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(readCtx, `SELECT count, prev_count, window_start, updated_at FROM rate_limits WHERE key = ?`, key).
			Scan(&state.Count, &state.PrevCount, &state.WindowStart, &state.UpdatedAt)
	})
	return state, err
}

func incrementCounter(ctx context.Context, tx *sql.Tx, key string, now time.Time, window time.Duration) (CounterState, error) {
	windowSeconds := int64(window / time.Second)
	if windowSeconds < 1 {
		windowSeconds = 1
	}
	nowSeconds := now.Unix()
	windowStart := nowSeconds / windowSeconds * windowSeconds
	var state CounterState
	err := tx.QueryRowContext(ctx, `
		INSERT INTO rate_limits(key, count, prev_count, window_start, updated_at)
		VALUES(?, 1, 0, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			prev_count = CASE
				WHEN rate_limits.window_start < excluded.window_start THEN
					CASE WHEN excluded.window_start - rate_limits.window_start = ? THEN rate_limits.count ELSE 0 END
				ELSE rate_limits.prev_count
			END,
			count = CASE WHEN rate_limits.window_start < excluded.window_start THEN 1 ELSE rate_limits.count + 1 END,
			window_start = MAX(rate_limits.window_start, excluded.window_start),
			updated_at = excluded.updated_at
		RETURNING count, prev_count, window_start, updated_at`,
		key, windowStart, nowSeconds, windowSeconds).Scan(&state.Count, &state.PrevCount, &state.WindowStart, &state.UpdatedAt)
	if err != nil {
		return CounterState{}, err
	}
	return state, nil
}

func weightedDecision(classState CounterState, now time.Time, classLimit int, classWindow time.Duration, globalState CounterState, globalLimit int, globalWindow time.Duration) WindowDecision {
	classCount := weightedCount(classState, now, classWindow)
	globalCount := weightedCount(globalState, now, globalWindow)
	decision := WindowDecision{
		Allowed:   classCount <= float64(classLimit) && globalCount <= float64(globalLimit),
		Remaining: minInt(int(float64(classLimit)-classCount), int(float64(globalLimit)-globalCount)),
	}
	if classCount > float64(classLimit) {
		decision.ResetAt = resetAt(classState, now, classLimit, classWindow)
	}
	if globalCount > float64(globalLimit) {
		globalReset := resetAt(globalState, now, globalLimit, globalWindow)
		if globalReset.After(decision.ResetAt) {
			decision.ResetAt = globalReset
		}
	}
	return decision
}

func (s *DatabaseWindowStore) SeedMemory(ctx context.Context, memory *MemoryWindowStore, since time.Time) error {
	if s == nil || s.db == nil || memory == nil {
		return fmt.Errorf("rate-limit database seed is unavailable")
	}
	return s.db.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		rows, err := reader.QueryContext(readCtx, `SELECT key, count, prev_count, window_start, updated_at FROM rate_limits WHERE updated_at >= ?`, since.Unix())
		if err != nil {
			return fmt.Errorf("load persisted rate-limit counters: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var key string
			var state CounterState
			if err := rows.Scan(&key, &state.Count, &state.PrevCount, &state.WindowStart, &state.UpdatedAt); err != nil {
				return fmt.Errorf("scan persisted rate-limit counter: %w", err)
			}
			memory.SeedCounter(key, state)
		}
		return rows.Err()
	})
}

// FlushSnapshot persists the latest opaque counter snapshot and removes rows
// older than the two-window retention horizon.
func (s *DatabaseWindowStore) FlushSnapshot(ctx context.Context, snapshot map[string]CounterState, now time.Time) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("rate-limit database is unavailable")
	}
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		for key, state := range snapshot {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO rate_limits(key, count, prev_count, window_start, updated_at)
				VALUES(?, ?, ?, ?, ?)
				ON CONFLICT(key) DO UPDATE SET
					count = CASE WHEN excluded.window_start > rate_limits.window_start THEN excluded.count ELSE MAX(rate_limits.count, excluded.count) END,
					prev_count = CASE WHEN excluded.window_start > rate_limits.window_start THEN excluded.prev_count ELSE MAX(rate_limits.prev_count, excluded.prev_count) END,
					window_start = MAX(rate_limits.window_start, excluded.window_start),
					updated_at = MAX(rate_limits.updated_at, excluded.updated_at)
				WHERE excluded.window_start >= rate_limits.window_start`, key, state.Count, state.PrevCount, state.WindowStart, state.UpdatedAt); err != nil {
				return fmt.Errorf("flush rate-limit counter: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM rate_limits WHERE window_start < ?`, now.Add(-48*time.Hour).Unix()); err != nil {
			return fmt.Errorf("prune expired rate-limit counters: %w", err)
		}
		return nil
	})
}

// MemoryWindowStore is the in-process fallback and keeps the same compact
// weighted-window state as the persistent and external stores.
type MemoryWindowStore struct {
	mu        sync.Mutex
	states    map[string]CounterState
	keySecret []byte
}

func NewMemoryWindowStore(keySecret []byte) *MemoryWindowStore {
	return &MemoryWindowStore{states: make(map[string]CounterState), keySecret: append([]byte(nil), keySecret...)}
}

func (s *MemoryWindowStore) Check(_ context.Context, identity, class string, now time.Time, classLimit int, classWindow time.Duration, globalLimit int, globalWindow time.Duration) (WindowDecision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	classKey := rateLimitKey(s.keySecret, identity, class)
	globalKey := rateLimitKey(s.keySecret, identity, "global")
	classState := updateCounter(s.states[classKey], now, classWindow)
	globalState := updateCounter(s.states[globalKey], now, globalWindow)
	s.states[classKey] = classState
	s.states[globalKey] = globalState
	s.prune(now.Add(-48 * time.Hour))
	return weightedDecision(classState, now, classLimit, classWindow, globalState, globalLimit, globalWindow), nil
}

func (s *MemoryWindowStore) CheckReports(_ context.Context, identity string, now time.Time, minuteLimit, burstLimit int) (ReportDecision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	minuteKey := rateLimitKey(s.keySecret, identity, "reports_minute")
	burstKey := rateLimitKey(s.keySecret, identity, "reports_burst")
	minute := updateCounter(s.states[minuteKey], now, time.Minute)
	burst := updateCounter(s.states[burstKey], now, 10*time.Second)
	s.states[minuteKey], s.states[burstKey] = minute, burst
	s.prune(now.Add(-48 * time.Hour))
	minuteCount := weightedCount(minute, now, time.Minute)
	burstCount := weightedCount(burst, now, 10*time.Second)
	decision := ReportDecision{Allowed: minuteCount <= float64(minuteLimit) && burstCount <= float64(burstLimit)}
	if minuteCount > float64(minuteLimit) {
		decision.ResetAt = resetAt(minute, now, minuteLimit, time.Minute)
	}
	if burstCount > float64(burstLimit) {
		at := resetAt(burst, now, burstLimit, 10*time.Second)
		if at.After(decision.ResetAt) {
			decision.ResetAt = at
		}
	}
	return decision, nil
}

func (s *MemoryWindowStore) Count(_ context.Context, identity, class string, now time.Time, window time.Duration) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[rateLimitKey(s.keySecret, identity, class)]
	if !ok {
		return 0, nil
	}
	return roundedWeightedCount(state, now, window), nil
}

func (s *MemoryWindowStore) ResetAt(_ context.Context, identity, class string, now time.Time, limit int, window time.Duration) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.states[rateLimitKey(s.keySecret, identity, class)]
	if !ok {
		return time.Time{}, nil
	}
	return resetAt(state, now, limit, window), nil
}

func (s *MemoryWindowStore) Record(_ context.Context, identity, class string, now time.Time, classWindow, globalWindow time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	classKey := rateLimitKey(s.keySecret, identity, class)
	globalKey := rateLimitKey(s.keySecret, identity, "global")
	s.states[classKey] = updateCounter(s.states[classKey], now, classWindow)
	s.states[globalKey] = updateCounter(s.states[globalKey], now, globalWindow)
	s.prune(now.Add(-48 * time.Hour))
	return nil
}

func (s *MemoryWindowStore) RecordClass(_ context.Context, identity, class string, now time.Time, window time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := rateLimitKey(s.keySecret, identity, class)
	s.states[key] = updateCounter(s.states[key], now, window)
	s.prune(now.Add(-48 * time.Hour))
	return nil
}

func (s *MemoryWindowStore) RecordAuthFailureBudget(_ context.Context, ip, prefix string, hasPrefix bool, now time.Time, window time.Duration, ipLimit, prefixLimit, globalLimit int) (time.Duration, bool, error) {
	if s == nil {
		return 0, false, fmt.Errorf("rate-limit memory store is unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	checks := []struct {
		identity string
		class    string
		limit    int
	}{
		{ip, "auth_failure", ipLimit},
		{"auth-failure-global", "auth_failure_global", globalLimit},
	}
	if hasPrefix {
		checks = append(checks, struct {
			identity string
			class    string
			limit    int
		}{"auth-prefix:" + prefix, "auth_failure_prefix", prefixLimit})
	}
	states := make([]struct {
		key   string
		state CounterState
	}, 0, len(checks))
	for _, check := range checks {
		key := rateLimitKey(s.keySecret, check.identity, check.class)
		state := updateCounter(s.states[key], now, window)
		if weightedCount(state, now, window) > float64(check.limit) {
			return resetAt(state, now, check.limit, window).Sub(now), true, nil
		}
		states = append(states, struct {
			key   string
			state CounterState
		}{key, state})
	}
	for _, item := range states {
		s.states[item.key] = item.state
	}
	s.prune(now.Add(-48 * time.Hour))
	return 0, false, nil
}

func (s *MemoryWindowStore) SeedCounter(key string, state CounterState) {
	s.mu.Lock()
	s.states[key] = state
	s.mu.Unlock()
}

func (s *MemoryWindowStore) Snapshot() map[string]CounterState {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := make(map[string]CounterState, len(s.states))
	for key, state := range s.states {
		snapshot[key] = state
	}
	return snapshot
}

func (s *MemoryWindowStore) Reset() {
	s.mu.Lock()
	s.states = make(map[string]CounterState)
	s.mu.Unlock()
}

func (s *MemoryWindowStore) prune(before time.Time) {
	cutoff := before.Unix()
	for key, state := range s.states {
		if state.UpdatedAt < cutoff {
			delete(s.states, key)
		}
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
