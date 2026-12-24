// SPDX-License-Identifier: MIT
// AI.md PART 18: Scheduler with Database Persistence
package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/metric"
)

// defaultSchedulerTimezone is applied when the TZ environment variable is not
// set, per AI.md PART 18 (default timezone: America/New_York).
const defaultSchedulerTimezone = "America/New_York"

// resolveSchedulerLocation returns the location used to evaluate cron
// schedules. When TZ is set, Go already reflects it in time.Local; otherwise
// the AI.md PART 18 default (America/New_York) is used, falling back to UTC if
// the zone database is unavailable.
func resolveSchedulerLocation() *time.Location {
	if os.Getenv("TZ") != "" {
		return time.Local
	}
	loc, err := time.LoadLocation(defaultSchedulerTimezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// TaskFunc is a function that executes a scheduled task
type TaskFunc func(ctx context.Context) error

// TaskCompletionNotifier reports completed runs so the application can manage
// failure notification cadence without coupling the scheduler to a channel.
type TaskCompletionNotifier func(task ScheduledTask, history TaskHistory)

// ScheduledTask represents a scheduled task
type ScheduledTask struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Schedule format: hourly, daily, weekly, monthly, or cron expression (e.g., "0 2 * * *")
	Schedule string    `json:"schedule"`
	Enabled  bool      `json:"enabled"`
	LastRun  time.Time `json:"last_run"`
	// LastResult stores the canonical scheduler status.
	LastResult string    `json:"last_status"`
	LastError  string    `json:"last_error,omitempty"`
	lockedBy   string    `json:"-"`
	lockedAt   time.Time `json:"-"`
	NextRun    time.Time `json:"next_run"`
	RunCount   int64     `json:"run_count"`
	FailCount  int64     `json:"fail_count"`
	// Interval is for simple duration-based schedules
	Interval time.Duration `json:"-"`
	// cronSched is for cron-expression schedules per AI.md PART 18
	cronSched cronSchedule `json:"-"`
	fn        TaskFunc
	// retryCount tracks consecutive failed attempts for exponential backoff per AI.md PART 18
	retryCount  int
	retryOnFail bool
	retryDelay  time.Duration
	timeout     time.Duration
	timeoutText string
	timeoutSet  bool
	// running marks a task whose execution is currently in flight, used to
	// enforce the PART 18 overlap policy (a still-running task is skipped, not
	// run concurrently). In-memory only, guarded by Scheduler.mu.
	running               bool `json:"-"`
	interruptionRequested bool `json:"-"`
}

// Retry policy per AI.md PART 18: max 3 retries, 5m base delay, exponential backoff (5m, 10m, 20m)
const (
	schedulerMaxRetries = 3
	schedulerRetryDelay = 5 * time.Minute
)

// TaskHistory represents a historical run of a task
type TaskHistory struct {
	TaskID    string        `json:"task_id"`
	StartTime time.Time     `json:"started_at"`
	EndTime   time.Time     `json:"finished_at"`
	Duration  time.Duration `json:"duration"`
	Result    string        `json:"status"`
	Error     string        `json:"error,omitempty"`
}

// Scheduler manages scheduled tasks per AI.md PART 18
// Supports optional database persistence for task state survival across restarts
type Scheduler struct {
	tasks      map[string]*ScheduledTask
	history    []TaskHistory
	mu         sync.RWMutex
	ctx        context.Context
	cancel     context.CancelFunc
	taskCtx    context.Context
	taskCancel context.CancelFunc
	taskWG     sync.WaitGroup
	running    bool
	stopping   bool
	maxHist    int
	heartbeat  time.Time
	// Optional database for persistence per AI.md PART 18
	db                 *database.AppDatabase
	logger             *logging.AppLogger
	completionNotifier TaskCompletionNotifier
	// Catch-up window per AI.md PART 18: run missed tasks if within this duration
	catchUpWindow time.Duration
	// loc is the timezone used to evaluate cron schedules per AI.md PART 18
	loc    *time.Location
	nodeID string
}

// SetLogger routes scheduler activity to the configured log files. Scheduler
// tasks never write operational messages to the process console.
func (s *Scheduler) SetLogger(logger *logging.AppLogger) {
	s.mu.Lock()
	s.logger = logger
	s.mu.Unlock()
}

// SetCompletionNotifier wires the application's operator notification policy
// for completed task runs.
func (s *Scheduler) SetCompletionNotifier(notifier TaskCompletionNotifier) {
	s.mu.Lock()
	s.completionNotifier = notifier
	s.mu.Unlock()
}

func (s *Scheduler) logTaskAudit(task *ScheduledTask, history TaskHistory) {
	s.mu.RLock()
	logger := s.logger
	s.mu.RUnlock()
	if logger == nil {
		return
	}
	result := "success"
	if history.Result != "success" {
		result = "failure"
	}
	details := map[string]interface{}{
		"task_id":     task.ID,
		"task_name":   task.Name,
		"started_at":  history.StartTime.UTC().Format(time.RFC3339Nano),
		"duration_ms": history.Duration.Milliseconds(),
		"status":      history.Result,
	}
	if history.Error != "" {
		details["error"] = history.Error
	}
	logger.Audit("scheduler.task", task.ID, "system", "", result, details)
}

func unixTimeOrNil(value time.Time) interface{} {
	if value.IsZero() {
		return nil
	}
	return value.Unix()
}

func (s *Scheduler) logSchedulerError(message string, fields map[string]interface{}) {
	s.mu.RLock()
	logger := s.logger
	s.mu.RUnlock()
	if logger != nil {
		logger.Error(message, fields)
	}
}

func (s *Scheduler) logSchedulerWarn(message string, fields map[string]interface{}) {
	s.mu.RLock()
	logger := s.logger
	s.mu.RUnlock()
	if logger != nil {
		logger.Warn(message, fields)
	}
}

func (s *Scheduler) logSchedulerDebug(message string, fields map[string]interface{}) {
	s.mu.RLock()
	logger := s.logger
	s.mu.RUnlock()
	if logger != nil {
		logger.Debug(message, fields)
	}
}

func (s *Scheduler) logSchedulerInfo(message string, fields map[string]interface{}) {
	s.mu.RLock()
	logger := s.logger
	s.mu.RUnlock()
	if logger != nil {
		logger.Info(message, fields)
	}
}

// now returns the current time in the scheduler's configured timezone so cron
// expressions evaluate against the AI.md PART 18 timezone.
func (s *Scheduler) now() time.Time {
	if s.loc == nil {
		return time.Now()
	}
	return time.Now().In(s.loc)
}

func nextTaskRun(task *ScheduledTask, from time.Time) time.Time {
	if task.cronSched == nil {
		return from.Add(task.Interval)
	}
	if task.ID == "log_rotation" {
		return task.cronSched.Next(from.UTC())
	}
	return task.cronSched.Next(from)
}

// NewScheduler creates a new scheduler without database persistence
func NewScheduler() *Scheduler {
	return &Scheduler{
		tasks:   make(map[string]*ScheduledTask),
		history: make([]TaskHistory, 0),
		// Keep last 100 history entries in memory
		maxHist: 100,
		loc:     resolveSchedulerLocation(),
		nodeID:  schedulerNodeID(),
	}
}

// NewSchedulerWithDB creates a new scheduler with database persistence per AI.md PART 18
// Task state survives restarts when db is provided
func NewSchedulerWithDB(db *database.AppDatabase) *Scheduler {
	return &Scheduler{
		tasks:   make(map[string]*ScheduledTask),
		history: make([]TaskHistory, 0),
		maxHist: 100,
		db:      db,
		loc:     resolveSchedulerLocation(),
		nodeID:  schedulerNodeID(),
	}
}

func schedulerNodeID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	return fmt.Sprintf("node:%s:%d", host, os.Getpid())
}

func (s *Scheduler) taskLockOwner(cli bool) string {
	if cli {
		return fmt.Sprintf("cli:%d", os.Getpid())
	}
	if s.nodeID != "" {
		return s.nodeID
	}
	return schedulerNodeID()
}

func (s *Scheduler) acquireTaskLock(task *ScheduledTask, owner string, now time.Time) (bool, error) {
	if s.db == nil {
		return true, nil
	}
	timeout := task.timeout
	if timeout <= 0 {
		timeout = time.Hour
	}
	lease := 2 * timeout
	if lease < 10*time.Minute {
		lease = 10 * time.Minute
	}
	result, err := s.execCtx(`UPDATE scheduler_tasks SET locked_by = ?, locked_at = ?, last_status = CASE WHEN last_status = 'running' AND locked_by IS NOT NULL THEN 'interrupted' ELSE last_status END WHERE id = ? AND (locked_by IS NULL OR locked_at < ?)`,
		owner, now.UTC().Unix(), task.ID, now.UTC().Add(-lease).Unix())
	if err != nil {
		return false, fmt.Errorf("acquire scheduler task lock %q: %w", task.ID, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read scheduler task lock result %q: %w", task.ID, err)
	}
	return affected == 1, nil
}

// SetDB sets the database connection for persistence
// Can be called after NewScheduler() to enable persistence
func (s *Scheduler) SetDB(db *database.AppDatabase) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.db = db
}

// SetCatchUpWindow sets the catch-up window per AI.md PART 18
// Missed tasks within this window will run on startup
func (s *Scheduler) SetCatchUpWindow(window time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.catchUpWindow = window
}

// SetTimezone configures the IANA timezone used by cron schedules.
func (s *Scheduler) SetTimezone(name string) error {
	location, err := time.LoadLocation(name)
	if err != nil {
		return fmt.Errorf("load scheduler timezone %q: %w", name, err)
	}
	s.mu.Lock()
	s.loc = location
	for _, task := range s.tasks {
		if task.cronSched != nil {
			task.NextRun = nextTaskRun(task, s.now())
			copy := *task
			if err := s.saveTaskStateToDB(&copy); err != nil {
				s.mu.Unlock()
				return fmt.Errorf("persist next run for task %q after timezone update: %w", task.ID, err)
			}
		}
	}
	s.mu.Unlock()
	return nil
}

// SetRetryPolicy configures a task's YAML-backed failure retry behavior.
func (s *Scheduler) SetRetryPolicy(taskID string, enabled bool, delay string) error {
	baseDelay := schedulerRetryDelay
	if delay != "" {
		parsed, err := time.ParseDuration(delay)
		if err != nil || parsed <= 0 {
			if err == nil {
				err = fmt.Errorf("duration must be positive")
			}
			return fmt.Errorf("invalid retry_delay %q: %w", delay, err)
		}
		baseDelay = parsed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[taskID]
	if !ok {
		return fmt.Errorf("task not found: %s", taskID)
	}
	task.retryOnFail = enabled
	task.retryDelay = baseDelay
	return nil
}

// SetTaskTimeout configures the task execution limit and lock lease basis.
func (s *Scheduler) SetTaskTimeout(taskID, timeout string) error {
	var duration time.Duration
	if timeout != "" {
		parsed, err := time.ParseDuration(timeout)
		if err != nil || parsed <= 0 {
			return fmt.Errorf("invalid timeout %q for task %q", timeout, taskID)
		}
		duration = parsed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task, ok := s.tasks[taskID]
	if !ok {
		return fmt.Errorf("task not found: %s", taskID)
	}
	task.timeoutSet = timeout != ""
	if task.timeoutSet {
		task.timeout = duration
		task.timeoutText = timeout
	} else {
		task.timeout = defaultTaskTimeout(task, s.now())
		task.timeoutText = task.timeout.String()
	}
	return nil
}

func defaultTaskTimeout(task *ScheduledTask, from time.Time) time.Duration {
	var gap time.Duration
	if task.cronSched != nil {
		first := nextTaskRun(task, from)
		second := nextTaskRun(task, first)
		gap = second.Sub(first)
	} else {
		gap = task.Interval
	}
	if gap <= 0 {
		return 10 * time.Second
	}
	timeout := gap / 2
	if timeout > time.Hour {
		timeout = time.Hour
	}
	if timeout < 10*time.Second {
		timeout = 10 * time.Second
	}
	return timeout
}

type permanentScheduledTaskFailure interface {
	PermanentTaskFailure() bool
}

func isPermanentScheduledTaskFailure(err error) bool {
	var failure permanentScheduledTaskFailure
	return errors.As(err, &failure) && failure.PermanentTaskFailure()
}

// Query timeout helpers per AI.md PART 10: All queries MUST have timeouts
// execCtx runs a statement whose execution completes before this helper
// returns, so scoping the timeout context to the helper is safe. Query
// helpers that return lazily-scanned *sql.Rows / *sql.Row are intentionally
// omitted: their context must outlive the caller's Scan, so callers create
// the context inline and defer cancel() in the scanning function.
func (s *Scheduler) execCtx(query string, args ...interface{}) (sql.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var result sql.Result
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = tx.ExecContext(ctx, query, args...)
		return err
	})
	return result, err
}

// loadTaskStateFromDB loads persisted task state from database
// Called during RegisterTask to restore run_count, fail_count, last_run, etc.
func (s *Scheduler) loadTaskStateFromDB(taskID string) (*ScheduledTask, error) {
	if s.db == nil {
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var task ScheduledTask
	var lastRun, nextRun sql.NullInt64
	var lockedAt sql.NullInt64
	var lastResult, lastError sql.NullString
	var lockedBy sql.NullString

	err := s.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		return db.QueryRowContext(readCtx, `
			SELECT id, name, schedule, enabled, last_run, next_run,
			       last_status, last_error, run_count, fail_count, locked_by, locked_at
			FROM scheduler_tasks WHERE id = ?`, taskID).Scan(
			&task.ID, &task.Name, &task.Schedule, &task.Enabled,
			&lastRun, &nextRun, &lastResult, &lastError,
			&task.RunCount, &task.FailCount, &lockedBy, &lockedAt,
		)
	})
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load task state: %w", err)
	}
	applyLoadedTaskState(&task, lastRun, nextRun, lastResult, lastError, lockedBy, lockedAt)
	return &task, nil
}

func applyLoadedTaskState(task *ScheduledTask, lastRun, nextRun sql.NullInt64, lastResult, lastError, lockedBy sql.NullString, lockedAt sql.NullInt64) {
	if lastRun.Valid {
		task.LastRun = time.Unix(lastRun.Int64, 0)
	}
	if nextRun.Valid {
		task.NextRun = time.Unix(nextRun.Int64, 0)
	}
	if lastResult.Valid {
		task.LastResult = lastResult.String
	}
	if lastError.Valid {
		task.LastError = lastError.String
	}
	if lockedBy.Valid {
		task.lockedBy = lockedBy.String
	}
	if lockedAt.Valid {
		task.lockedAt = time.Unix(lockedAt.Int64, 0)
	}
}

// RecoverInterruptedTasks marks abandoned runs interrupted while preserving
// locks held by another live node. Call after configured task timeouts apply.
func (s *Scheduler) RecoverInterruptedTasks() error {
	if s.db == nil {
		return nil
	}
	now := s.now()
	rows, err := s.readRecoveryRows()
	if err != nil {
		return err
	}
	for _, row := range rows {
		if !schedulerStatusNeedsRecovery(row.status) {
			continue
		}
		lease := s.recoveryLease(row.id)
		if !schedulerRecoveryLockIsStale(row, now, lease, s.taskLockOwner(false)) {
			s.preserveLiveRecoveryLock(row)
			continue
		}
		if err := s.markSchedulerTaskInterrupted(row, now); err != nil {
			return err
		}
	}
	return nil
}

type schedulerRecoveryRow struct {
	id       string
	status   sql.NullString
	lockedBy sql.NullString
	lockedAt sql.NullInt64
}

func (s *Scheduler) readRecoveryRows() ([]schedulerRecoveryRow, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var recoveryRows []schedulerRecoveryRow
	err := s.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		rows, err := db.QueryContext(readCtx, `SELECT id, last_status, locked_by, locked_at FROM scheduler_tasks`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var row schedulerRecoveryRow
			if err := rows.Scan(&row.id, &row.status, &row.lockedBy, &row.lockedAt); err != nil {
				return err
			}
			recoveryRows = append(recoveryRows, row)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read scheduler recovery rows: %w", err)
	}
	return recoveryRows, nil
}

func schedulerStatusNeedsRecovery(status sql.NullString) bool {
	if !status.Valid {
		return false
	}
	switch status.String {
	case "success", "failed", "running", "skipped", "interrupted":
		return status.String == "running"
	default:
		return true
	}
}

func (s *Scheduler) recoveryLease(taskID string) time.Duration {
	s.mu.RLock()
	task := s.tasks[taskID]
	var timeout time.Duration
	if task != nil {
		timeout = task.timeout
	}
	s.mu.RUnlock()
	if timeout <= 0 {
		timeout = time.Hour
	}
	lease := 2 * timeout
	if lease < 10*time.Minute {
		return 10 * time.Minute
	}
	return lease
}

func schedulerRecoveryLockIsStale(row schedulerRecoveryRow, now time.Time, lease time.Duration, ownNode string) bool {
	owner := ""
	if row.lockedBy.Valid {
		owner = row.lockedBy.String
	}
	lockedAt := time.Time{}
	if row.lockedAt.Valid {
		lockedAt = time.Unix(row.lockedAt.Int64, 0)
	}
	stale := owner == "" || lockedAt.IsZero() || now.Sub(lockedAt) > lease || owner == ownNode
	if pid, ok := schedulerCLIPID(owner); ok && !schedulerProcessAlive(pid) {
		stale = true
	}
	if pid, ok := schedulerNodePID(owner); ok && !schedulerProcessAlive(pid) {
		stale = true
	}
	return stale
}

func (s *Scheduler) preserveLiveRecoveryLock(row schedulerRecoveryRow) {
	if !row.status.Valid || row.status.String != "running" {
		return
	}
	s.mu.Lock()
	if current := s.tasks[row.id]; current != nil {
		current.LastResult = "running"
		current.lockedBy = row.lockedBy.String
		if row.lockedAt.Valid {
			current.lockedAt = time.Unix(row.lockedAt.Int64, 0)
		}
	}
	s.mu.Unlock()
}

func (s *Scheduler) markSchedulerTaskInterrupted(row schedulerRecoveryRow, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var result sql.Result
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = tx.ExecContext(ctx, `UPDATE scheduler_tasks
			SET last_status = 'interrupted', next_run = ?, locked_by = NULL, locked_at = NULL
			WHERE id = ? AND last_status IS ? AND locked_by IS ? AND locked_at IS ?`,
			now.UTC().Unix(), row.id, nullableStringValue(row.status), nullableStringValue(row.lockedBy), nullableInt64Value(row.lockedAt))
		return err
	})
	if err != nil {
		return fmt.Errorf("recover scheduler task %q: %w", row.id, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read scheduler recovery result for %q: %w", row.id, err)
	}
	if affected == 1 {
		s.mu.Lock()
		if current := s.tasks[row.id]; current != nil {
			current.LastResult = "interrupted"
			current.NextRun = now
			current.lockedBy = ""
			current.lockedAt = time.Time{}
		}
		s.mu.Unlock()
	}
	return nil
}

func nullableStringValue(value sql.NullString) interface{} {
	if !value.Valid {
		return nil
	}
	return value.String
}

func nullableInt64Value(value sql.NullInt64) interface{} {
	if !value.Valid {
		return nil
	}
	return value.Int64
}

func schedulerCLIPID(owner string) (int, bool) {
	if !strings.HasPrefix(owner, "cli:") {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimPrefix(owner, "cli:"))
	return pid, err == nil && pid > 0
}

func schedulerNodePID(owner string) (int, bool) {
	if !strings.HasPrefix(owner, "node:") {
		return 0, false
	}
	separator := strings.LastIndex(owner, ":")
	if separator < len("node:") {
		return 0, false
	}
	host, err := os.Hostname()
	if err != nil || owner[len("node:"):separator] != host {
		return 0, false
	}
	pid, err := strconv.Atoi(owner[separator+1:])
	return pid, err == nil && pid > 0
}

// saveTaskStateToDB persists task state to database
func (s *Scheduler) saveTaskStateToDB(task *ScheduledTask) error {
	if s.db == nil {
		return nil
	}

	_, err := s.execCtx(`
		INSERT INTO scheduler_tasks (id, name, schedule, enabled, last_run, next_run,
		                             last_status, last_error, run_count, fail_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			schedule = excluded.schedule,
			enabled = excluded.enabled,
			last_run = excluded.last_run,
			next_run = excluded.next_run,
			last_status = excluded.last_status,
			last_error = excluded.last_error,
			run_count = excluded.run_count,
			fail_count = excluded.fail_count`,
		task.ID, task.Name, task.Schedule, task.Enabled,
		unixTimeOrNil(task.LastRun), unixTimeOrNil(task.NextRun), task.LastResult, task.LastError,
		task.RunCount, task.FailCount,
	)
	return err
}

func (s *Scheduler) saveTaskStateAndRelease(task *ScheduledTask, owner string) error {
	if s.db == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO scheduler_tasks (id, name, schedule, enabled, last_run, next_run,
			                             last_status, last_error, run_count, fail_count)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				schedule = excluded.schedule,
				enabled = excluded.enabled,
				last_run = excluded.last_run,
				next_run = excluded.next_run,
				last_status = excluded.last_status,
				last_error = excluded.last_error,
				run_count = excluded.run_count,
				fail_count = excluded.fail_count`,
			task.ID, task.Name, task.Schedule, task.Enabled,
			unixTimeOrNil(task.LastRun), unixTimeOrNil(task.NextRun), task.LastResult, task.LastError,
			task.RunCount, task.FailCount,
		)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE scheduler_tasks SET locked_by = NULL, locked_at = NULL WHERE id = ? AND locked_by = ?`, task.ID, owner)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 1 {
			return fmt.Errorf("scheduler task lock ownership lost for %q", task.ID)
		}
		return nil
	})
}

// saveHistoryToDB persists task history entry to database
func (s *Scheduler) saveHistoryToDB(hist TaskHistory) error {
	if s.db == nil {
		return nil
	}

	_, err := s.execCtx(`
		INSERT INTO scheduler_history (task_id, started_at, finished_at, duration_ms, status, error)
		VALUES (?, ?, ?, ?, ?, ?)`,
		hist.TaskID, unixTimeOrNil(hist.StartTime), unixTimeOrNil(hist.EndTime),
		hist.Duration.Milliseconds(), hist.Result, hist.Error,
	)
	return err
}

// LoadHistoryFromDB loads recent task history from database
func (s *Scheduler) LoadHistoryFromDB(limit int) error {
	if s.db == nil {
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Context must remain live through the row iteration below, so it is
	// created here and cancelled on function return (not inside a helper
	// that returns before Scan runs) per AI.md PART 10.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	history, err := s.readHistoryRows(ctx, limit)
	if err != nil {
		return fmt.Errorf("failed to load history: %w", err)
	}
	reverseTaskHistory(history)
	s.history = history
	return nil
}

func (s *Scheduler) readHistoryRows(ctx context.Context, limit int) ([]TaskHistory, error) {
	var history []TaskHistory
	err := s.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		rows, err := db.QueryContext(readCtx, `
			SELECT task_id, started_at, finished_at, duration_ms, status, error
			FROM scheduler_history
			ORDER BY started_at DESC
			LIMIT ?`, limit)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			entry, err := scanTaskHistoryRow(rows)
			if err != nil {
				return err
			}
			history = append(history, entry)
		}
		return rows.Err()
	})
	return history, err
}

func scanTaskHistoryRow(rows *sql.Rows) (TaskHistory, error) {
	var history TaskHistory
	var durationMs int64
	var startedAt, finishedAt sql.NullInt64
	var errText sql.NullString
	if err := rows.Scan(&history.TaskID, &startedAt, &finishedAt, &durationMs, &history.Result, &errText); err != nil {
		return TaskHistory{}, fmt.Errorf("failed to scan history row: %w", err)
	}
	if startedAt.Valid {
		history.StartTime = time.Unix(startedAt.Int64, 0)
	}
	if finishedAt.Valid {
		history.EndTime = time.Unix(finishedAt.Int64, 0)
	}
	history.Duration = time.Duration(durationMs) * time.Millisecond
	if errText.Valid {
		history.Error = errText.String
	}
	return history, nil
}

func reverseTaskHistory(history []TaskHistory) {
	for i, j := 0, len(history)-1; i < j; i, j = i+1, j-1 {
		history[i], history[j] = history[j], history[i]
	}
}

// RegisterTask registers a new scheduled task
// Per AI.md PART 18/22: Supports cron expressions or simple intervals
// Persisted state (run_count, fail_count, last_run) is restored from database
func (s *Scheduler) RegisterTask(id, name, description, schedule string, fn TaskFunc) error {
	// Load existing state from DB before acquiring lock (db operations are thread-safe)
	existingState, err := s.loadTaskStateFromDB(id)
	if err != nil {
		return fmt.Errorf("load persisted state for task %q: %w", id, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	task, err := s.newScheduledTask(id, name, description, schedule, fn)
	if err != nil {
		return err
	}
	s.restoreScheduledTaskState(task, existingState)
	if err := s.saveTaskStateToDB(task); err != nil {
		return fmt.Errorf("persist initial state for task %q: %w", id, err)
	}
	s.tasks[id] = task
	return nil
}

func (s *Scheduler) newScheduledTask(id, name, description, schedule string, fn TaskFunc) (*ScheduledTask, error) {
	task := &ScheduledTask{
		ID:          id,
		Name:        name,
		Description: description,
		Schedule:    schedule,
		Enabled:     true,
		LastResult:  "pending",
		fn:          fn,
	}

	// Try parsing as cron expression first (per AI.md PART 18)
	if cronSched, err := parseCronSchedule(schedule); err == nil {
		task.cronSched = cronSched
		task.NextRun = nextTaskRun(task, s.now())
	} else {
		// Fall back to simple interval
		interval, err := parseInterval(schedule)
		if err != nil {
			return nil, fmt.Errorf("invalid schedule '%s': %w", schedule, err)
		}
		task.Interval = interval
		task.NextRun = s.now().Add(interval)
	}
	task.timeout = defaultTaskTimeout(task, s.now())
	task.timeoutText = task.timeout.String()
	return task, nil
}

func (s *Scheduler) restoreScheduledTaskState(task, existingState *ScheduledTask) {
	// Merge persisted state from database per AI.md PART 18
	// This ensures run_count, fail_count, last_run survive restarts
	if existingState != nil {
		task.RunCount = existingState.RunCount
		task.FailCount = existingState.FailCount
		task.LastRun = existingState.LastRun
		task.LastResult = existingState.LastResult
		task.LastError = existingState.LastError
		task.lockedBy = existingState.lockedBy
		task.lockedAt = existingState.lockedAt
		// Use persisted enabled state only if task has been run before
		if existingState.RunCount > 0 {
			task.Enabled = existingState.Enabled
		}
		// Calculate proper next run based on last run if available
		if !existingState.NextRun.IsZero() {
			// Preserve overdue state so Start can apply the configured catch-up
			// window instead of silently advancing missed work.
			task.NextRun = existingState.NextRun
		} else if !existingState.LastRun.IsZero() {
			if task.cronSched != nil {
				nextFromLast := nextTaskRun(task, existingState.LastRun)
				task.NextRun = nextFromLast
			} else {
				nextFromLast := existingState.LastRun.Add(task.Interval)
				task.NextRun = nextFromLast
			}
		}
		if existingState.LastResult == "interrupted" {
			task.LastResult = "interrupted"
			task.NextRun = s.now()
		}
	}
}

// cronSchedule is the interface for cron-expression schedules (replaces robfig/cron dependency)
type cronSchedule interface {
	Next(t time.Time) time.Time
}

// cronExpr is a parsed 5-field cron expression (minute hour dom month dow)
type cronExpr struct {
	minutes []int
	hours   []int
	doms    []int
	months  []int
	dows    []int
}

// Next returns the next activation time after t per AI.md PART 18
func (c *cronExpr) Next(t time.Time) time.Time {
	// Advance by one second so we never return t itself
	t = t.Add(time.Second).Truncate(time.Second)
	if t.Second() != 0 {
		t = t.Add(time.Minute - time.Duration(t.Second())*time.Second)
	}
	// Search up to 4 years to avoid infinite loop on impossible expressions
	limit := t.Add(4 * 365 * 24 * time.Hour)
	for t.Before(limit) {
		if t.Second() == 0 && skippedCronMinute(c, t) {
			return t
		}
		if !inList(c.months, int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !inList(c.doms, t.Day()) || !inList(c.dows, int(t.Weekday())) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !inList(c.hours, t.Hour()) {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if !inList(c.minutes, t.Minute()) {
			t = t.Add(time.Minute).Truncate(time.Minute)
			continue
		}
		candidate := t.Truncate(time.Minute)
		if repeatedCronMinute(candidate) {
			t = candidate.Add(time.Minute)
			continue
		}
		return candidate
	}
	return time.Time{}
}

func repeatedCronMinute(candidate time.Time) bool {
	year, month, day := candidate.Date()
	hour, minute, _ := candidate.Clock()
	for offset := time.Minute; offset <= 3*time.Hour; offset += time.Minute {
		previous := candidate.Add(-offset)
		previousYear, previousMonth, previousDay := previous.Date()
		previousHour, previousMinute, _ := previous.Clock()
		if previousYear == year && previousMonth == month && previousDay == day && previousHour == hour && previousMinute == minute {
			return true
		}
		if previousYear != year || previousMonth != month || previousDay != day {
			break
		}
	}
	return false
}

func skippedCronMinute(schedule *cronExpr, current time.Time) bool {
	previous := current.Add(-time.Second)
	_, currentOffset := current.Zone()
	_, previousOffset := previous.Zone()
	if currentOffset <= previousOffset {
		return false
	}
	previousWall := time.Date(previous.Year(), previous.Month(), previous.Day(), previous.Hour(), previous.Minute(), 0, 0, time.UTC)
	currentWall := time.Date(current.Year(), current.Month(), current.Day(), current.Hour(), current.Minute(), 0, 0, time.UTC)
	for wall := previousWall.Add(time.Minute); wall.Before(currentWall); wall = wall.Add(time.Minute) {
		if inList(schedule.months, int(wall.Month())) && inList(schedule.doms, wall.Day()) && inList(schedule.dows, int(wall.Weekday())) && inList(schedule.hours, wall.Hour()) && inList(schedule.minutes, wall.Minute()) {
			return true
		}
	}
	return false
}

// inList reports whether v is in the sorted list
func inList(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// parseCronSchedule parses a cron expression per AI.md PART 18
// Supports standard 5-field cron format: minute hour day-of-month month day-of-week
// No external dependencies — built-in parser only.
func parseCronSchedule(schedule string) (cronSchedule, error) {
	// Must be exactly 5 space-separated fields
	fields := strings.Fields(schedule)
	if len(fields) != 5 {
		return nil, fmt.Errorf("not a cron expression")
	}

	// field order: minute, hour, day-of-month, month, day-of-week
	ranges := [5][2]int{
		{0, 59},
		{0, 23},
		{1, 31},
		{1, 12},
		{0, 6},
	}

	parsed := make([][]int, 5)
	for i, field := range fields {
		vals, err := parseCronField(field, ranges[i][0], ranges[i][1])
		if err != nil {
			return nil, fmt.Errorf("field %d (%s): %w", i, field, err)
		}
		parsed[i] = vals
	}

	return &cronExpr{
		minutes: parsed[0],
		hours:   parsed[1],
		doms:    parsed[2],
		months:  parsed[3],
		dows:    parsed[4],
	}, nil
}

// parseCronField expands one cron field (supports *, */n, n, n-m, n,m,...)
func parseCronField(field string, min, max int) ([]int, error) {
	set := make(map[int]struct{})
	for _, part := range strings.Split(field, ",") {
		lo, hi, step, err := parseCronPart(part, min, max)
		if err != nil {
			return nil, err
		}
		for v := lo; v <= hi; v += step {
			set[v] = struct{}{}
		}
	}

	result := make([]int, 0, len(set))
	for v := range set {
		result = append(result, v)
	}
	sort.Ints(result)
	return result, nil
}

func parseCronPart(part string, min, max int) (int, int, int, error) {
	step := 1
	if idx := strings.Index(part, "/"); idx >= 0 {
		parsedStep, err := strconv.Atoi(part[idx+1:])
		if err != nil || parsedStep < 1 {
			return 0, 0, 0, fmt.Errorf("invalid step in %q", part)
		}
		step = parsedStep
		part = part[:idx]
	}
	lo, hi, err := parseCronRange(part, min, max)
	if err != nil {
		return 0, 0, 0, err
	}
	if lo < min || hi > max || lo > hi {
		return 0, 0, 0, fmt.Errorf("value out of range [%d-%d] in %q", min, max, part)
	}
	return lo, hi, step, nil
}

func parseCronRange(part string, min, max int) (int, int, error) {
	if part == "*" {
		return min, max, nil
	}
	if idx := strings.Index(part, "-"); idx >= 0 {
		lo, err := strconv.Atoi(part[:idx])
		if err != nil {
			return 0, 0, fmt.Errorf("invalid range start in %q", part)
		}
		hi, err := strconv.Atoi(part[idx+1:])
		if err != nil {
			return 0, 0, fmt.Errorf("invalid range end in %q", part)
		}
		return lo, hi, nil
	}
	value, err := strconv.Atoi(part)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid value %q", part)
	}
	return value, value, nil
}

// parseInterval converts schedule string to duration per AI.md PART 18.
// Supports: @every Xm / @every Xh / @hourly / @daily / @weekly / @monthly
// and bare Go duration strings (e.g. "15m") for backward compatibility.
func parseInterval(schedule string) (time.Duration, error) {
	// @every <duration> per AI.md PART 18 ("@every 15m", "@every 5m", "@every 1h", …)
	if strings.HasPrefix(schedule, "@every ") {
		d, err := time.ParseDuration(strings.TrimPrefix(schedule, "@every "))
		if err != nil || d < 10*time.Second {
			if err == nil {
				err = fmt.Errorf("duration must be at least 10 seconds")
			}
			return 0, fmt.Errorf("invalid @every duration %q: %w", schedule, err)
		}
		return d, nil
	}
	switch schedule {
	case "hourly", "@hourly":
		return time.Hour, nil
	case "daily", "@daily":
		return 24 * time.Hour, nil
	case "weekly", "@weekly":
		return 7 * 24 * time.Hour, nil
	case "monthly", "@monthly":
		return 30 * 24 * time.Hour, nil
	case "minutely":
		return time.Minute, nil
	default:
		// Try parsing as duration
		d, err := time.ParseDuration(schedule)
		if err != nil {
			return 0, fmt.Errorf("unknown schedule: %s", schedule)
		}
		return d, nil
	}
}

// Start starts the scheduler
// Per AI.md PART 18: Checks for missed tasks within catch-up window and runs them
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.taskCtx, s.taskCancel = context.WithCancel(context.Background())
	s.stopping = false
	s.running = true
	s.heartbeat = s.now()
	catchUpWindow := s.catchUpWindow
	s.mu.Unlock()

	// Check for missed tasks within catch-up window per AI.md PART 18
	s.runInterruptedTasks()
	if catchUpWindow > 0 {
		s.runMissedTasks(catchUpWindow)
	}
	s.mu.Lock()
	s.heartbeat = s.now()
	s.mu.Unlock()

	go s.run()
}

func (s *Scheduler) runInterruptedTasks() {
	s.mu.RLock()
	tasks := make([]*ScheduledTask, 0)
	for _, task := range s.tasks {
		if task.Enabled && task.LastResult == "interrupted" {
			tasks = append(tasks, task)
		}
	}
	s.mu.RUnlock()
	for _, task := range tasks {
		go s.runTask(task)
	}
}

// runMissedTasks runs tasks that were missed while the server was down
// Per AI.md PART 18: Only runs if missed within catch_up_window
func (s *Scheduler) runMissedTasks(window time.Duration) {
	now := s.now()
	cutoff := now.Add(-window)

	// Snapshot the due tasks' schedule fields under the read lock so we never
	// read Enabled/NextRun concurrently with the writers that mutate them.
	type missedTask struct {
		task    *ScheduledTask
		nextRun time.Time
	}
	s.mu.RLock()
	candidates := make([]missedTask, 0, len(s.tasks))
	for _, task := range s.tasks {
		if task.Enabled && task.NextRun.Before(now) && task.NextRun.After(cutoff) {
			candidates = append(candidates, missedTask{task: task, nextRun: task.NextRun})
		}
	}
	s.mu.RUnlock()

	// Sort candidates by NextRun (oldest first) for proper ordering
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].nextRun.Before(candidates[j].nextRun)
	})

	for _, c := range candidates {
		s.logSchedulerInfo("running missed scheduled task", map[string]interface{}{
			"task_id":      c.task.ID,
			"task_name":    c.task.Name,
			"scheduled_at": c.nextRun.Format(time.RFC3339),
		})
		go s.runTask(c.task)
	}
}

// Stop stops the scheduler
func (s *Scheduler) Stop() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.running = false
	s.stopping = true
	taskCancel := s.taskCancel
	s.taskCtx = nil
	s.taskCancel = nil
	s.mu.Unlock()

	completed := make(chan struct{})
	go func() {
		s.taskWG.Wait()
		close(completed)
	}()
	select {
	case <-completed:
	case <-time.After(30 * time.Second):
		s.logSchedulerError("scheduler shutdown timed out waiting for tasks", map[string]interface{}{"timeout": "30s"})
		s.mu.Lock()
		interrupted := make([]ScheduledTask, 0)
		for _, task := range s.tasks {
			if task.running {
				task.interruptionRequested = true
				task.LastResult = "interrupted"
				interrupted = append(interrupted, *task)
			}
		}
		s.mu.Unlock()
		for i := range interrupted {
			if err := s.saveTaskStateToDB(&interrupted[i]); err != nil {
				s.logSchedulerError("failed to persist interrupted scheduled task", map[string]interface{}{"task_id": interrupted[i].ID, "error": err.Error()})
			}
		}
	}
	if taskCancel != nil {
		taskCancel()
	}
}

// run is the main scheduler loop
func (s *Scheduler) run() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			s.heartbeat = s.now()
			s.mu.Unlock()
			s.checkAndRunTasks()
		}
	}
}

// HeartbeatFresh reports whether the scheduler loop has checked in within
// twice the shortest enabled task interval, as required by AI.md PART 13.
func (s *Scheduler) HeartbeatFresh() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.running || s.heartbeat.IsZero() {
		return false
	}

	shortest := time.Duration(0)
	for _, task := range s.tasks {
		if !task.Enabled {
			continue
		}
		interval := task.Interval
		if interval <= 0 && task.cronSched != nil {
			first := task.cronSched.Next(s.heartbeat)
			second := task.cronSched.Next(first)
			if !first.IsZero() && !second.IsZero() {
				interval = second.Sub(first)
			}
		}
		if interval > 0 && (shortest == 0 || interval < shortest) {
			shortest = interval
		}
	}
	if shortest == 0 {
		shortest = time.Minute
	}
	return s.now().Sub(s.heartbeat) <= 2*shortest
}

// checkAndRunTasks checks all tasks and runs any that are due
func (s *Scheduler) checkAndRunTasks() {
	now := s.now()
	s.mu.RLock()
	due := make([]*ScheduledTask, 0, len(s.tasks))
	for _, task := range s.tasks {
		if task.Enabled && !now.Before(task.NextRun) {
			due = append(due, task)
		}
	}
	s.mu.RUnlock()

	for _, task := range due {
		go s.runTask(task)
	}
}

// runTask executes a single task
// Per AI.md PART 18: Task state is persisted to database after each run
func (s *Scheduler) runTask(task *ScheduledTask) {
	s.runTaskWithOwner(task, s.taskLockOwner(false))
}

func (s *Scheduler) runTaskWithOwner(task *ScheduledTask, owner string) {
	startTime, previousResult, previousError, started := s.reserveTaskRun(task)
	if !started {
		return
	}
	if !s.acquireTaskExecution(task, owner, startTime, previousResult, previousError) {
		return
	}
	defer s.finishTaskReservation(task)
	metric.SchedulerTasksRunning.WithLabelValues(task.ID).Inc()
	metric.SchedulerLastRunTimestamp.WithLabelValues(task.ID).Set(float64(startTime.Unix()))
	defer metric.SchedulerTasksRunning.WithLabelValues(task.ID).Dec()

	ctx, cancel := s.taskExecutionContext(task)
	defer cancel()
	runErr := invokeTask(ctx, task.fn)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		runErr = fmt.Errorf("task exceeded its %s deadline", task.timeoutText)
	}
	if s.finishInterruptedTaskRun(task, owner) {
		return
	}
	s.finishTaskExecution(task, owner, startTime, runErr)
}

func (s *Scheduler) reserveTaskRun(task *ScheduledTask) (time.Time, string, string, bool) {
	s.mu.Lock()
	// Overlap guard per AI.md PART 18: if a prior execution of this task is
	// still in flight, do not run it again — record a skipped result and move
	// its next run forward so the trigger does not tight-loop.
	if task.running {
		s.mu.Unlock()
		s.recordSkip(task)
		return time.Time{}, "", "", false
	}
	if s.stopping {
		s.mu.Unlock()
		return time.Time{}, "", "", false
	}
	task.running = true
	s.taskWG.Add(1)
	previousResult := task.LastResult
	previousError := task.LastError
	task.interruptionRequested = false
	startTime := s.now()
	s.mu.Unlock()
	return startTime, previousResult, previousError, true
}

func (s *Scheduler) acquireTaskExecution(task *ScheduledTask, owner string, startTime time.Time, previousResult, previousError string) bool {
	locked, lockErr := s.acquireTaskLock(task, owner, startTime)
	if lockErr != nil || !locked {
		s.mu.Lock()
		task.running = false
		task.LastResult = previousResult
		task.LastError = previousError
		s.mu.Unlock()
		s.taskWG.Done()
		if lockErr != nil {
			s.logSchedulerError("failed to acquire scheduled task lock", map[string]interface{}{"task_id": task.ID, "error": lockErr.Error()})
		} else {
			s.logSchedulerInfo("scheduled task is locked by another process", map[string]interface{}{"task_id": task.ID})
		}
		return false
	}
	s.mu.Lock()
	task.lockedBy = owner
	task.lockedAt = startTime
	task.LastResult = "running"
	startingState := *task
	s.mu.Unlock()
	if err := s.saveTaskStateToDB(&startingState); err != nil {
		s.logSchedulerError("failed to persist running scheduled task", map[string]interface{}{"task_id": task.ID, "error": err.Error()})
	}
	return true
}

func (s *Scheduler) finishTaskReservation(task *ScheduledTask) {
	// Always clear the in-flight flag, even on panic, so a crashed task never
	// permanently blocks its own future triggers.
	s.mu.Lock()
	task.running = false
	s.mu.Unlock()
	s.taskWG.Done()
}

func (s *Scheduler) taskExecutionContext(task *ScheduledTask) (context.Context, context.CancelFunc) {
	parentCtx := s.taskCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	timeout := task.timeout
	if timeout <= 0 {
		timeout = time.Hour
	}
	return context.WithTimeout(parentCtx, timeout)
}

func (s *Scheduler) finishInterruptedTaskRun(task *ScheduledTask, owner string) bool {
	s.mu.Lock()
	if !task.interruptionRequested {
		s.mu.Unlock()
		return false
	}
	task.LastResult = "interrupted"
	task.running = false
	taskCopy := *task
	s.mu.Unlock()
	if err := s.saveTaskStateAndRelease(&taskCopy, owner); err != nil {
		s.logSchedulerError("failed to persist interrupted scheduled task", map[string]interface{}{"task_id": task.ID, "error": err.Error()})
	}
	s.mu.Lock()
	task.lockedBy = ""
	task.lockedAt = time.Time{}
	s.mu.Unlock()
	return true
}

type taskRunCompletion struct {
	task             ScheduledTask
	history          TaskHistory
	status           string
	retryLog         map[string]interface{}
	retriesExhausted bool
}

func (s *Scheduler) finishTaskExecution(task *ScheduledTask, owner string, startTime time.Time, runErr error) {
	completion := s.captureTaskCompletion(task, startTime, runErr)
	s.logTaskRunCompletion(completion)
	s.persistTaskCompletion(completion, owner)
}

func (s *Scheduler) captureTaskCompletion(task *ScheduledTask, startTime time.Time, runErr error) taskRunCompletion {
	s.mu.Lock()
	defer s.mu.Unlock()
	endTime := time.Now()
	duration := endTime.Sub(startTime)
	task.LastRun = startTime
	completion := taskRunCompletion{
		history: TaskHistory{TaskID: task.ID, StartTime: startTime, EndTime: endTime, Duration: duration},
		status:  "success",
	}
	s.scheduleNextTaskRun(task, startTime)
	if runErr != nil {
		s.applyTaskRunFailure(task, runErr, startTime, &completion)
	} else {
		s.applyTaskRunSuccess(task, &completion)
	}
	metric.SchedulerTasksTotal.WithLabelValues(task.ID, completion.status).Inc()
	metric.SchedulerTaskDuration.WithLabelValues(task.ID).Observe(duration.Seconds())
	s.appendTaskHistory(completion.history)
	completion.task = *task
	return completion
}

func (s *Scheduler) scheduleNextTaskRun(task *ScheduledTask, startTime time.Time) {
	if task.cronSched != nil {
		task.NextRun = nextTaskRun(task, startTime)
		return
	}
	task.NextRun = startTime.Add(task.Interval)
}

func (s *Scheduler) applyTaskRunFailure(task *ScheduledTask, runErr error, startTime time.Time, completion *taskRunCompletion) {
	completion.status = "failed"
	completion.history.Result = "failed"
	completion.history.Error = runErr.Error()
	task.LastResult = "failed"
	task.LastError = runErr.Error()
	task.FailCount++
	if isPermanentScheduledTaskFailure(runErr) {
		task.retryCount = 0
		return
	}
	if !task.retryOnFail || task.retryCount >= schedulerMaxRetries {
		completion.retriesExhausted = task.retryOnFail
		task.retryCount = 0
		return
	}
	task.retryCount++
	baseDelay := task.retryDelay
	if baseDelay <= 0 {
		baseDelay = schedulerRetryDelay
	}
	backoff := baseDelay * time.Duration(1<<(task.retryCount-1))
	task.NextRun = startTime.Add(backoff)
	completion.retryLog = map[string]interface{}{
		"task_id": task.ID, "retry": task.retryCount, "max_retries": schedulerMaxRetries,
		"retry_delay": backoff.String(), "error": runErr.Error(),
	}
}

func (s *Scheduler) applyTaskRunSuccess(task *ScheduledTask, completion *taskRunCompletion) {
	task.LastResult = "success"
	task.LastError = ""
	task.RunCount++
	task.retryCount = 0
	completion.history.Result = "success"
}

func (s *Scheduler) appendTaskHistory(history TaskHistory) {
	s.history = append(s.history, history)
	if len(s.history) > s.maxHist {
		s.history = s.history[len(s.history)-s.maxHist:]
	}
}

func (s *Scheduler) logTaskRunCompletion(completion taskRunCompletion) {
	if completion.history.Result == "success" {
		s.logSchedulerDebug("scheduled task completed", map[string]interface{}{
			"task_id": completion.task.ID, "task_name": completion.task.Name,
			"duration_ms": completion.history.Duration.Milliseconds(),
		})
		return
	}
	if completion.retryLog != nil {
		s.logSchedulerWarn("scheduled task failed; retry scheduled", completion.retryLog)
	} else if completion.retriesExhausted {
		s.logSchedulerError("scheduled task failed; retries exhausted", map[string]interface{}{
			"task_id": completion.task.ID, "task_name": completion.task.Name,
			"error": completion.history.Error,
		})
	} else {
		s.logSchedulerWarn("scheduled task failed", map[string]interface{}{
			"task_id": completion.task.ID, "task_name": completion.task.Name,
			"error": completion.history.Error,
		})
	}
}

func (s *Scheduler) persistTaskCompletion(completion taskRunCompletion, owner string) {
	if err := s.saveTaskStateAndRelease(&completion.task, owner); err != nil {
		s.logSchedulerError("failed to persist scheduled task state", map[string]interface{}{"task_id": completion.task.ID, "error": err.Error()})
	}
	s.mu.Lock()
	if task := s.tasks[completion.task.ID]; task != nil {
		task.lockedBy = ""
		task.lockedAt = time.Time{}
	}
	s.mu.Unlock()
	if err := s.saveHistoryToDB(completion.history); err != nil {
		s.logSchedulerError("failed to persist scheduled task history", map[string]interface{}{"task_id": completion.task.ID, "error": err.Error()})
	}
	s.logTaskAudit(&completion.task, completion.history)
	s.mu.RLock()
	notifyCompletion := s.completionNotifier
	s.mu.RUnlock()
	if notifyCompletion != nil {
		notifyCompletion(completion.task, completion.history)
	}
}

func invokeTask(ctx context.Context, fn TaskFunc) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = errors.New("scheduled task panicked")
		}
	}()
	return fn(ctx)
}

// recordSkip records a skipped run for a task whose prior execution is still in
// flight, per the AI.md PART 18 overlap policy. It advances NextRun (without
// touching run/fail/retry counters) and appends a "skipped" history entry.
func (s *Scheduler) recordSkip(task *ScheduledTask) {
	s.mu.Lock()
	skipTime := s.now()
	task.LastResult = "skipped"
	if task.cronSched != nil {
		task.NextRun = nextTaskRun(task, skipTime)
	} else {
		task.NextRun = skipTime.Add(task.Interval)
	}

	hist := TaskHistory{
		TaskID:    task.ID,
		StartTime: skipTime,
		EndTime:   skipTime,
		Duration:  0,
		Result:    "skipped",
	}
	s.history = append(s.history, hist)
	if len(s.history) > s.maxHist {
		s.history = s.history[len(s.history)-s.maxHist:]
	}

	taskCopy := *task
	s.mu.Unlock()

	s.logSchedulerInfo("scheduled task skipped because its previous run is still active", map[string]interface{}{"task_id": task.ID})
	if err := s.saveTaskStateToDB(&taskCopy); err != nil {
		s.logSchedulerError("failed to persist skipped task state", map[string]interface{}{"task_id": task.ID, "error": err.Error()})
	}
	if err := s.saveHistoryToDB(hist); err != nil {
		s.logSchedulerError("failed to persist skipped task history", map[string]interface{}{"task_id": task.ID, "error": err.Error()})
	}
}

// RunTaskNow manually triggers a task
func (s *Scheduler) RunTaskNow(taskID string) error {
	s.mu.RLock()
	task, ok := s.tasks[taskID]
	s.mu.RUnlock()

	if !ok {
		return fmt.Errorf("task not found: %s", taskID)
	}

	go s.runTask(task)
	return nil
}

// RunTaskNowAndWait runs a registered task synchronously and returns after its
// normal execution, persistence, audit logging, and failure notification path.
func (s *Scheduler) RunTaskNowAndWait(taskID string) error {
	s.mu.RLock()
	task, ok := s.tasks[taskID]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("task not found: %s", taskID)
	}
	s.runTaskWithOwner(task, s.taskLockOwner(true))
	s.mu.RLock()
	result := task.LastResult
	lastErr := task.LastError
	s.mu.RUnlock()
	if result == "failed" {
		return fmt.Errorf("task %s failed: %s", taskID, lastErr)
	}
	if result == "interrupted" {
		return fmt.Errorf("task %s was interrupted", taskID)
	}
	return nil
}

// EnableTask enables a task
// Per AI.md PART 18: Enabled state is persisted to database
func (s *Scheduler) EnableTask(taskID string) error {
	s.mu.Lock()
	task, ok := s.tasks[taskID]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("task not found: %s", taskID)
	}

	previousEnabled := task.Enabled
	previousNextRun := task.NextRun
	task.Enabled = true
	if task.NextRun.Before(s.now()) {
		// Calculate next run: use cron schedule if available, else use interval
		if task.cronSched != nil {
			task.NextRun = nextTaskRun(task, s.now())
		} else {
			task.NextRun = s.now().Add(task.Interval)
		}
	}
	taskCopy := *task
	if err := s.saveTaskStateToDB(&taskCopy); err != nil {
		task.Enabled = previousEnabled
		task.NextRun = previousNextRun
		s.mu.Unlock()
		return fmt.Errorf("persist enabled state for task %q: %w", taskID, err)
	}
	s.mu.Unlock()
	return nil
}

// DisableTask disables a task
// Per AI.md PART 18: Enabled state is persisted to database
func (s *Scheduler) DisableTask(taskID string) error {
	if criticalSchedulerTask(taskID) {
		return fmt.Errorf("task %q is required and cannot be disabled", taskID)
	}
	s.mu.Lock()
	task, ok := s.tasks[taskID]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("task not found: %s", taskID)
	}

	previousEnabled := task.Enabled
	task.Enabled = false
	taskCopy := *task
	if err := s.saveTaskStateToDB(&taskCopy); err != nil {
		task.Enabled = previousEnabled
		s.mu.Unlock()
		return fmt.Errorf("persist disabled state for task %q: %w", taskID, err)
	}
	s.mu.Unlock()
	return nil
}

func criticalSchedulerTask(taskID string) bool {
	switch taskID {
	case "ssl_renewal", "security_cleanup", "keyserver_retry", "token_cleanup", "ip_block_cleanup",
		"cookie_key_rotation", "log_rotation", "healthcheck_self", "health_probe", "tor_health", "i2p_health":
		return true
	default:
		return false
	}
}

// IsRequiredTask reports whether a built-in task must remain enabled per
// AI.md PART 18.
func IsRequiredTask(taskID string) bool {
	return criticalSchedulerTask(taskID)
}

// SetSchedule updates a task's schedule
// Per AI.md PART 18/22: Schedule changes are persisted to database
func (s *Scheduler) SetSchedule(taskID, schedule string) error {
	s.mu.Lock()
	task, ok := s.tasks[taskID]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("task not found: %s", taskID)
	}
	previousSchedule := task.Schedule
	previousInterval := task.Interval
	previousCron := task.cronSched
	previousNextRun := task.NextRun
	previousTimeout := task.timeout
	previousTimeoutText := task.timeoutText

	// Try parsing as cron expression first
	if cronSched, err := parseCronSchedule(schedule); err == nil {
		task.cronSched = cronSched
		task.Interval = 0
		task.NextRun = nextTaskRun(task, s.now())
	} else {
		// Fall back to simple interval
		interval, err := parseInterval(schedule)
		if err != nil {
			s.mu.Unlock()
			return fmt.Errorf("invalid schedule '%s': %w", schedule, err)
		}
		task.cronSched = nil
		task.Interval = interval
		task.NextRun = s.now().Add(interval)
	}

	task.Schedule = schedule
	if !task.timeoutSet {
		task.timeout = defaultTaskTimeout(task, s.now())
		task.timeoutText = task.timeout.String()
	}
	taskCopy := *task
	if err := s.saveTaskStateToDB(&taskCopy); err != nil {
		task.Schedule = previousSchedule
		task.Interval = previousInterval
		task.cronSched = previousCron
		task.NextRun = previousNextRun
		task.timeout = previousTimeout
		task.timeoutText = previousTimeoutText
		s.mu.Unlock()
		return fmt.Errorf("persist schedule for task %q: %w", taskID, err)
	}
	s.mu.Unlock()
	return nil
}

// GetTask returns a task by ID
func (s *Scheduler) GetTask(taskID string) (*ScheduledTask, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	task, ok := s.tasks[taskID]
	if !ok {
		return nil, fmt.Errorf("task not found: %s", taskID)
	}

	// Return a copy
	taskCopy := *task
	return &taskCopy, nil
}

// ListTasks returns all registered tasks
func (s *Scheduler) ListTasks() []*ScheduledTask {
	s.mu.RLock()
	defer s.mu.RUnlock()

	tasks := make([]*ScheduledTask, 0, len(s.tasks))
	for _, task := range s.tasks {
		taskCopy := *task
		tasks = append(tasks, &taskCopy)
	}

	// Sort by next run time
	sort.Slice(tasks, func(i, j int) bool {
		return tasks[i].NextRun.Before(tasks[j].NextRun)
	})

	return tasks
}

// GetHistory returns task run history
func (s *Scheduler) GetHistory(taskID string, limit int) []TaskHistory {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var filtered []TaskHistory
	for i := len(s.history) - 1; i >= 0; i-- {
		h := s.history[i]
		if taskID == "" || h.TaskID == taskID {
			filtered = append(filtered, h)
			if limit > 0 && len(filtered) >= limit {
				break
			}
		}
	}

	return filtered
}

// IsRunning returns whether the scheduler is running
func (s *Scheduler) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// Stats returns scheduler statistics
func (s *Scheduler) Stats() map[string]interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()

	totalTasks := len(s.tasks)
	enabledTasks := 0
	totalRuns := int64(0)
	totalFails := int64(0)

	for _, task := range s.tasks {
		if task.Enabled {
			enabledTasks++
		}
		totalRuns += task.RunCount
		totalFails += task.FailCount
	}

	return map[string]interface{}{
		"running":       s.running,
		"total_tasks":   totalTasks,
		"enabled_tasks": enabledTasks,
		"total_runs":    totalRuns,
		"total_fails":   totalFails,
		"history_count": len(s.history),
	}
}

// BuiltinTaskFuncs holds all built-in task functions per AI.md PART 26
type BuiltinTaskFuncs struct {
	// ssl_renewal - Daily, renew certs when 30 days or fewer remain.
	SSLRenewal TaskFunc
	// geoip.update - Weekly, update GeoIP databases
	GeoIPUpdate TaskFunc
	// blocklist.update - Daily, update IP/domain blocklists
	BlocklistUpdate TaskFunc
	// cve.update - Daily, update CVE/security databases
	CVEUpdate TaskFunc
	// token.cleanup - Every 15 minutes, remove expired tokens
	TokenCleanup TaskFunc
	// cookie_key_rotation - Daily, rotate the cookie signing key after 90 days.
	CookieKeyRotation TaskFunc
	// IP block cleanup - Every minute, release expired temporary blocks.
	IPBlockCleanup TaskFunc
	// log.rotation - Daily, rotate and compress logs
	LogRotation TaskFunc
	// backup_daily - Daily at 02:00, full backup + daily incremental (enabled by default)
	BackupDaily TaskFunc
	// backup_hourly - Hourly incremental (disabled by default)
	BackupHourly TaskFunc
	// healthcheck.self - Every 5 minutes, self-health check
	HealthcheckSelf TaskFunc
	// HealthProbe - Every 30 seconds, refresh cached health checks.
	HealthProbe TaskFunc
	// tor.health - Every 10 minutes, check Tor connectivity
	TorHealth TaskFunc
	// i2p_health - Every 10 minutes per AI.md PART 18: registered whenever I2P
	// is opted in so the task can retry provider discovery; nil otherwise.
	I2PHealth TaskFunc
	// update_check - Daily at 06:00 per AI.md PART 18/22: notify-only unless auto_install is true
	UpdateCheck TaskFunc
	// keyserver_retry - Every 15 minutes, resume due durable PGP keyserver submissions.
	KeyserverRetry TaskFunc
	// public_ip_refresh - Refresh interface-derived public addresses every 12 hours.
	PublicIPRefresh TaskFunc
}

// RegisterBuiltinTasks registers all built-in scheduled tasks per AI.md
// PART 18. Task IDs use the spec-canonical underscore form (e.g.
// "ssl_renewal"). Existing rows in scheduler_tasks / scheduler_history that
// were persisted under the legacy dot form ("ssl.renewal") are
// renamed in-place by migrateLegacyTaskIDs() before registration so
// run history and per-task config survive the rename.
func (s *Scheduler) RegisterBuiltinTasks(funcs BuiltinTaskFuncs) error {
	if err := s.migrateLegacyTaskIDs(); err != nil {
		return err
	}
	if err := s.registerBuiltinTaskGroup(builtinTaskGroup{
		{"ssl_renewal", "SSL Certificate Renewal", "Check and renew SSL certificates when 30 days or fewer remain", "0 3 * * *", funcs.SSLRenewal},
		{"geoip_update", "GeoIP Database Update", "Download and update GeoIP databases from sapics/ip-location-db", "0 3 * * 0", funcs.GeoIPUpdate},
		{"blocklist_update", "Blocklist Update", "Download and update IP/domain blocklists", "0 4 * * *", funcs.BlocklistUpdate},
		{"cve_update", "CVE Database Update", "Download and update CVE/security vulnerability databases", "0 5 * * *", funcs.CVEUpdate},
		{"token_cleanup", "Token Cleanup", "Remove expired API tokens and reset tokens", "@every 15m", funcs.TokenCleanup},
		{"cookie_key_rotation", "Cookie Signing Key Rotation", "Rotate the cookie signing key once it is 90 days old", "20 3 * * *", funcs.CookieKeyRotation},
		{"ip_block_cleanup", "IP Block Cleanup", "Lift temporary IP blocks whose duration has expired", "@every 1m", funcs.IPBlockCleanup},
		{"log_rotation", "Log Rotation", "Rotate and compress old log files", "0 0 * * *", funcs.LogRotation},
		{"backup_daily", "Daily Backup", "Create daily full backup of configuration and databases", "0 2 * * *", funcs.BackupDaily},
	}); err != nil {
		return err
	}
	if err := s.registerHourlyBackup(funcs.BackupHourly); err != nil {
		return err
	}
	return s.registerBuiltinTaskGroup(builtinTaskGroup{
		{"healthcheck_self", "Self Health Check", "Perform internal health verification", "@every 5m", funcs.HealthcheckSelf},
		{"health_probe", "Health Probe", "Refresh cached core and dataset health checks", "@every 30s", funcs.HealthProbe},
		{"tor_health", "Tor Health Check", "Check Tor connectivity and restart if needed", "@every 10m", funcs.TorHealth},
		{"i2p_health", "I2P Health Check", "Check I2P connectivity and restart if needed", "@every 10m", funcs.I2PHealth},
		{"update_check", "Update Check", "Check release channel for a newer version; notify or auto-install per config", "0 6 * * *", funcs.UpdateCheck},
		{"keyserver_retry", "PGP Keyserver Retry", "Retry due public key submissions to configured keyservers", "@every 15m", funcs.KeyserverRetry},
		{"public_ip_refresh", "Public IP Refresh", "Refresh externally detected IPv4 and IPv6 addresses", "@every 12h", funcs.PublicIPRefresh},
	})
}

type builtinTask struct {
	id, name, description, schedule string
	fn                              TaskFunc
}

type builtinTaskGroup []builtinTask

func (s *Scheduler) registerBuiltinTaskGroup(tasks builtinTaskGroup) error {
	for _, task := range tasks {
		if task.fn == nil {
			continue
		}
		if err := s.RegisterTask(task.id, task.name, task.description, task.schedule, task.fn); err != nil {
			return fmt.Errorf("register scheduled task %s: %w", task.id, err)
		}
	}
	return nil
}

func (s *Scheduler) registerHourlyBackup(fn TaskFunc) error {
	if fn == nil {
		return nil
	}
	if err := s.registerBuiltinTaskGroup(builtinTaskGroup{{"backup_hourly", "Hourly Backup", "Create hourly incremental backup (disabled by default)", "@hourly", fn}}); err != nil {
		return err
	}
	return s.DisableTask("backup_hourly")
}

// migrateLegacyTaskIDs renames built-in task IDs from the old "xxx.yyy"
// form to the spec-canonical "xxx_yyy" form (PART 18) in the persisted
// scheduler_tasks and scheduler_history tables, so historical state and
// admin-tweaked schedules survive the upgrade. Idempotent — re-running
// it after migration is a no-op.
func (s *Scheduler) migrateLegacyTaskIDs() error {
	if s.db == nil {
		return nil
	}
	var migrationErr error
	rename := map[string]string{
		"ssl.renewal":      "ssl_renewal",
		"geoip.update":     "geoip_update",
		"blocklist.update": "blocklist_update",
		"cve.update":       "cve_update",
		"token.cleanup":    "token_cleanup",
		"log.rotation":     "log_rotation",
		"backup.auto":      "backup_daily",
		"backup_auto":      "backup_daily",
		"healthcheck.self": "healthcheck_self",
		"tor.health":       "tor_health",
	}
	for old, newID := range rename {
		// Update scheduler_tasks (state). UPDATE OR IGNORE conflict if
		// the new ID already has a row from a prior migration / a fresh
		// install — keep the new row in that case.
		if _, err := s.execCtx(
			`UPDATE scheduler_tasks SET id = ? WHERE id = ? `+
				`AND NOT EXISTS (SELECT 1 FROM scheduler_tasks WHERE id = ?)`,
			newID, old, newID,
		); err != nil {
			s.logSchedulerError("failed to migrate legacy scheduler task ID", map[string]interface{}{"old_id": old, "new_id": newID, "error": err.Error()})
			migrationErr = errors.Join(migrationErr, fmt.Errorf("migrate task ID %q to %q: %w", old, newID, err))
			continue
		}
		if _, err := s.execCtx(`DELETE FROM scheduler_tasks WHERE id = ?`, old); err != nil {
			s.logSchedulerError("failed to delete legacy scheduler task ID", map[string]interface{}{"task_id": old, "error": err.Error()})
			migrationErr = errors.Join(migrationErr, fmt.Errorf("delete legacy task ID %q: %w", old, err))
		}

		// Update scheduler_history (run records).
		if _, err := s.execCtx(`UPDATE scheduler_history SET task_id = ? WHERE task_id = ?`, newID, old); err != nil {
			s.logSchedulerError("failed to migrate legacy scheduler task history", map[string]interface{}{"old_id": old, "new_id": newID, "error": err.Error()})
			migrationErr = errors.Join(migrationErr, fmt.Errorf("migrate task history ID %q to %q: %w", old, newID, err))
		}
	}
	return migrationErr
}

// RegisterDefaultTasks is deprecated, use RegisterBuiltinTasks instead
// Kept for backwards compatibility
func (s *Scheduler) RegisterDefaultTasks(
	certRenewal TaskFunc,
	notificationCheck TaskFunc,
	cleanup TaskFunc,
	healthCheck TaskFunc,
) {
	funcs := BuiltinTaskFuncs{
		SSLRenewal:      certRenewal,
		TokenCleanup:    cleanup,
		HealthcheckSelf: healthCheck,
	}
	if err := s.RegisterBuiltinTasks(funcs); err != nil {
		s.logSchedulerError("failed to register default scheduled tasks", map[string]interface{}{"error": err.Error()})
	}
}
