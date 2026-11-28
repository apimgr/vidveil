// SPDX-License-Identifier: MIT
package ratelimit

import (
	"context"
	"database/sql"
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

// WindowStore atomically records a request and evaluates its class and global
// sliding windows for one opaque client identity.
type WindowStore interface {
	Check(context.Context, string, string, time.Time, int, time.Duration, int, time.Duration) (WindowDecision, error)
	Count(context.Context, string, string, time.Time, time.Duration) (int, error)
	Oldest(context.Context, string, string, time.Time, time.Duration) (time.Time, error)
	Record(context.Context, string, string, time.Time) error
}

// DatabaseWindowStore persists sliding-window events in server.db.
type DatabaseWindowStore struct {
	db         *database.AppDatabase
	retention  time.Duration
	cleanupMu  sync.Mutex
	cleanupAt  time.Time
}

func NewDatabaseWindowStore(db *database.AppDatabase) *DatabaseWindowStore {
	return &DatabaseWindowStore{db: db}
}

func (s *DatabaseWindowStore) SetRetention(retention time.Duration) {
	if s != nil && retention > 0 { s.retention = retention }
}

func (s *DatabaseWindowStore) Check(ctx context.Context, identity, class string, now time.Time, classLimit int, classWindow time.Duration, globalLimit int, globalWindow time.Duration) (WindowDecision, error) {
	if s == nil || s.db == nil {
		return WindowDecision{}, fmt.Errorf("rate-limit database is unavailable")
	}
	var result WindowDecision
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM rate_limit_counters WHERE identity = ? AND occurred_at < ?`, identity, now.Add(-maxDuration(classWindow, globalWindow)).UnixNano()); err != nil {
			return fmt.Errorf("prune rate-limit counters: %w", err)
		}
		s.cleanupMu.Lock()
		if now.After(s.cleanupAt) {
			retention := s.retention
			if retention <= 0 { retention = maxDuration(classWindow, globalWindow) }
			if _, err := tx.ExecContext(ctx, `DELETE FROM rate_limit_counters WHERE occurred_at < ?`, now.Add(-retention).UnixNano()); err != nil {
				s.cleanupMu.Unlock()
				return fmt.Errorf("clean expired rate-limit counters: %w", err)
			}
			s.cleanupAt = now.Add(time.Minute)
		}
		s.cleanupMu.Unlock()
		if _, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_counters(identity, class, occurred_at) VALUES(?,?,?)`, identity, class, now.UnixNano()); err != nil {
			return fmt.Errorf("record rate-limit request: %w", err)
		}
		var classCount, globalCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rate_limit_counters WHERE identity = ? AND class = ? AND occurred_at > ?`, identity, class, now.Add(-classWindow).UnixNano()).Scan(&classCount); err != nil {
			return fmt.Errorf("count class rate-limit requests: %w", err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM rate_limit_counters WHERE identity = ? AND occurred_at > ?`, identity, now.Add(-globalWindow).UnixNano()).Scan(&globalCount); err != nil {
			return fmt.Errorf("count global rate-limit requests: %w", err)
		}
		result = WindowDecision{Allowed: classCount <= classLimit && globalCount <= globalLimit, Remaining: minInt(classLimit-classCount, globalLimit-globalCount)}
		var classOldest, globalOldest sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT MIN(occurred_at) FROM rate_limit_counters WHERE identity = ? AND class = ? AND occurred_at > ?`, identity, class, now.Add(-classWindow).UnixNano()).Scan(&classOldest); err != nil {
			return fmt.Errorf("find class rate-limit reset: %w", err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT MIN(occurred_at) FROM rate_limit_counters WHERE identity = ? AND occurred_at > ?`, identity, now.Add(-globalWindow).UnixNano()).Scan(&globalOldest); err != nil {
			return fmt.Errorf("find global rate-limit reset: %w", err)
		}
		if classCount > classLimit && classOldest.Valid {
			result.ResetAt = time.Unix(0, classOldest.Int64).Add(classWindow)
		}
		if globalCount > globalLimit && globalOldest.Valid {
			reset := time.Unix(0, globalOldest.Int64).Add(globalWindow)
			if reset.After(result.ResetAt) {
				result.ResetAt = reset
			}
		}
		return nil
	})
	return result, err
}

func (s *DatabaseWindowStore) Count(ctx context.Context, identity, class string, now time.Time, window time.Duration) (count int, err error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("rate-limit database is unavailable")
	}
	err = s.db.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(readCtx, `SELECT COUNT(*) FROM rate_limit_counters WHERE identity = ? AND class = ? AND occurred_at > ?`, identity, class, now.Add(-window).UnixNano()).Scan(&count)
	})
	return count, err
}

func (s *DatabaseWindowStore) Oldest(ctx context.Context, identity, class string, now time.Time, window time.Duration) (time.Time, error) {
	if s == nil || s.db == nil {
		return time.Time{}, fmt.Errorf("rate-limit database is unavailable")
	}
	var oldest sql.NullInt64
	err := s.db.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(readCtx, `SELECT MIN(occurred_at) FROM rate_limit_counters WHERE identity = ? AND class = ? AND occurred_at > ?`, identity, class, now.Add(-window).UnixNano()).Scan(&oldest)
	})
	if err != nil || !oldest.Valid {
		return time.Time{}, err
	}
	return time.Unix(0, oldest.Int64), nil
}

func (s *DatabaseWindowStore) Record(ctx context.Context, identity, class string, now time.Time) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("rate-limit database is unavailable")
	}
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO rate_limit_counters(identity, class, occurred_at) VALUES(?,?,?)`, identity, class, now.UnixNano())
		return err
	})
}

func (s *DatabaseWindowStore) SeedMemory(ctx context.Context, memory *MemoryWindowStore, since time.Time) error {
	if s == nil || s.db == nil || memory == nil {
		return fmt.Errorf("rate-limit database seed is unavailable")
	}
	return s.db.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		rows, err := reader.QueryContext(readCtx, `SELECT identity, class, occurred_at FROM rate_limit_counters WHERE occurred_at > ? ORDER BY occurred_at`, since.UnixNano())
		if err != nil {
			return fmt.Errorf("load persisted rate-limit counters: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var identity, class string
			var stamp int64
			if err := rows.Scan(&identity, &class, &stamp); err != nil {
				return fmt.Errorf("scan persisted rate-limit counter: %w", err)
			}
			memory.Seed(identity, class, time.Unix(0, stamp))
		}
		return rows.Err()
	})
}

// MemoryWindowStore is the in-process fallback for a configured external
// counter store. The caller seeds it from the last database flush at startup.
type MemoryWindowStore struct {
	mu        sync.Mutex
	events    map[string][]windowEvent
	retention time.Duration
}

type windowEvent struct {
	class string
	at    time.Time
}

func NewMemoryWindowStore() *MemoryWindowStore {
	return &MemoryWindowStore{events: make(map[string][]windowEvent), retention: time.Hour}
}

func (s *MemoryWindowStore) SetRetention(retention time.Duration) {
	if s != nil && retention > 0 { s.retention = retention }
}

func (s *MemoryWindowStore) Check(_ context.Context, identity, class string, now time.Time, classLimit int, classWindow time.Duration, globalLimit int, globalWindow time.Duration) (WindowDecision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	events := s.prune(identity, now.Add(-maxDuration(classWindow, globalWindow)))
	events = append(events, windowEvent{class: class, at: now})
	s.events[identity] = events
	classCount, globalCount := 0, 0
	var classOldest, globalOldest time.Time
	for _, event := range events {
		if event.at.After(now.Add(-globalWindow)) {
			globalCount++
			if globalOldest.IsZero() || event.at.Before(globalOldest) {
				globalOldest = event.at
			}
		}
		if event.class == class && event.at.After(now.Add(-classWindow)) {
			classCount++
			if classOldest.IsZero() || event.at.Before(classOldest) {
				classOldest = event.at
			}
		}
	}
	decision := WindowDecision{Allowed: classCount <= classLimit && globalCount <= globalLimit, Remaining: minInt(classLimit-classCount, globalLimit-globalCount)}
	if classCount > classLimit {
		decision.ResetAt = classOldest.Add(classWindow)
	}
	if globalCount > globalLimit {
		reset := globalOldest.Add(globalWindow)
		if reset.After(decision.ResetAt) {
			decision.ResetAt = reset
		}
	}
	return decision, nil
}

func (s *MemoryWindowStore) Count(_ context.Context, identity, class string, now time.Time, window time.Duration) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	events := s.prune(identity, now.Add(-window))
	s.events[identity] = events
	count := 0
	for _, event := range events {
		if event.class == class && event.at.After(now.Add(-window)) {
			count++
		}
	}
	return count, nil
}

func (s *MemoryWindowStore) Oldest(_ context.Context, identity, class string, now time.Time, window time.Duration) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	events := s.prune(identity, now.Add(-window))
	s.events[identity] = events
	var oldest time.Time
	for _, event := range events {
		if event.class == class && event.at.After(now.Add(-window)) && (oldest.IsZero() || event.at.Before(oldest)) {
			oldest = event.at
		}
	}
	return oldest, nil
}

func (s *MemoryWindowStore) Record(_ context.Context, identity, class string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	retention := s.retention
	if retention <= 0 { retention = time.Hour }
	events := s.prune(identity, now.Add(-retention))
	s.events[identity] = append(events, windowEvent{class: class, at: now})
	return nil
}

func (s *MemoryWindowStore) Seed(identity, class string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events[identity] = append(s.events[identity], windowEvent{class: class, at: at})
}

func (s *MemoryWindowStore) Snapshot() map[string][]windowEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make(map[string][]windowEvent, len(s.events))
	for identity, events := range s.events {
		result[identity] = append([]windowEvent(nil), events...)
	}
	return result
}

func (s *MemoryWindowStore) SnapshotSince(since time.Time) map[string][]windowEvent {
	result := make(map[string][]windowEvent)
	for identity, events := range s.Snapshot() {
		for _, event := range events {
			if !event.at.Before(since) { result[identity] = append(result[identity], event) }
		}
	}
	return result
}

func (s *MemoryWindowStore) Reset() {
	s.mu.Lock()
	s.events = make(map[string][]windowEvent)
	s.mu.Unlock()
}

func (s *MemoryWindowStore) prune(identity string, cutoff time.Time) []windowEvent {
	events := s.events[identity]
	kept := events[:0]
	for _, event := range events {
		if event.at.After(cutoff) {
			kept = append(kept, event)
		}
	}
	return kept
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b { return a }
	return b
}

func minInt(a, b int) int {
	if a < b { return a }
	return b
}
