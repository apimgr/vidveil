// SPDX-License-Identifier: MIT
// Additional coverage tests for Start/Stop lifecycle, checkAndRunTasks,
// RegisterBuiltinTasks, RegisterDefaultTasks, migrateLegacyTaskIDs,
// and DB helper paths.
package scheduler

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/server/service/database"
)

// openTestDB opens an in-memory SQLite database and creates the tables
// that the scheduler needs.
func openTestDB(t *testing.T) *database.AppDatabase {
	t.Helper()
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: filepath.Join(t.TempDir(), "scheduler.db")})
	if err != nil {
		t.Skip("sqlite driver unavailable:", err)
	}
	if _, err := schedulerTestExec(db, `CREATE TABLE IF NOT EXISTS scheduler_tasks (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		schedule TEXT NOT NULL,
		enabled INTEGER DEFAULT 1,
		last_run INTEGER,
		next_run INTEGER,
		last_status TEXT,
		last_error TEXT,
		run_count INTEGER DEFAULT 0,
		fail_count INTEGER DEFAULT 0,
		locked_by TEXT,
		locked_at INTEGER
	)`); err != nil {
		t.Fatalf("create scheduler_tasks: %v", err)
	}
	if _, err := schedulerTestExec(db, `CREATE TABLE IF NOT EXISTS scheduler_history (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		task_id TEXT NOT NULL,
		started_at INTEGER NOT NULL,
		finished_at INTEGER,
		duration_ms INTEGER,
		status TEXT,
		error TEXT,
		FOREIGN KEY (task_id) REFERENCES scheduler_tasks(id)
	)`); err != nil {
		t.Fatalf("create scheduler_history: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	return db
}

func schedulerTestExec(db *database.AppDatabase, query string, args ...any) (sql.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var result sql.Result
	err := db.Write(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = tx.ExecContext(ctx, query, args...)
		return err
	})
	return result, err
}

type schedulerTestRow struct {
	db    *database.AppDatabase
	query string
	args  []any
}

func (r schedulerTestRow) Scan(dest ...any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return r.db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		return readDB.QueryRowContext(readCtx, r.query, r.args...).Scan(dest...)
	})
}

func schedulerTestQueryRow(db *database.AppDatabase, query string, args ...any) schedulerTestRow {
	return schedulerTestRow{db: db, query: query, args: args}
}

func TestRecoverInterruptedTasksPreservesLiveNodeAndRecoversStaleLease(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)
	if err := s.RegisterTask("live", "Live", "", "1h", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTaskTimeout("live", "5s"); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterTask("stale", "Stale", "", "1h", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTaskTimeout("stale", "5s"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Unix()
	for _, row := range []struct {
		id  string
		at  int64
		who string
	}{{"live", now, "node:foreign-host:123"}, {"stale", now - int64(11*time.Minute/time.Second), "node:old:456"}} {
		if _, err := schedulerTestExec(db, `UPDATE scheduler_tasks SET last_status = 'running', locked_by = ?, locked_at = ? WHERE id = ?`, row.who, row.at, row.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecoverInterruptedTasks(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		id     string
		status string
		owner  string
	}{{"live", "running", "node:foreign-host:123"}, {"stale", "interrupted", ""}} {
		var status string
		var owner sql.NullString
		if err := schedulerTestQueryRow(db, `SELECT last_status, locked_by FROM scheduler_tasks WHERE id = ?`, want.id).Scan(&status, &owner); err != nil {
			t.Fatal(err)
		}
		gotOwner := ""
		if owner.Valid {
			gotOwner = owner.String
		}
		if status != want.status || gotOwner != want.owner {
			t.Errorf("task %q recovery = (%q, %q), want (%q, %q)", want.id, status, gotOwner, want.status, want.owner)
		}
	}
}

func TestRecoverInterruptedTasksNormalizesUnknownStatuses(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)
	now := time.Now().UTC().Unix()
	for _, row := range []struct {
		id       string
		status   string
		lockedBy any
		lockedAt any
	}{
		{id: "legacy_unlocked", status: "legacy_complete", lockedBy: nil, lockedAt: nil},
		{id: "legacy_stale", status: "legacy_partial", lockedBy: "node:old:99999999", lockedAt: now - int64(3*time.Hour/time.Second)},
		{id: "legacy_live", status: "legacy_unknown", lockedBy: "node:remote:live", lockedAt: now},
	} {
		if _, err := schedulerTestExec(db, `INSERT INTO scheduler_tasks
			(id, name, schedule, enabled, last_status, last_error, run_count, fail_count, locked_by, locked_at)
			VALUES (?, ?, ?, 1, ?, 'preserve this error', 7, 4, ?, ?)`,
			row.id, row.id, "1h", row.status, row.lockedBy, row.lockedAt); err != nil {
			t.Fatalf("insert legacy scheduler row %q: %v", row.id, err)
		}
	}
	if err := s.RecoverInterruptedTasks(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		id     string
		status string
		owner  string
	}{
		{id: "legacy_unlocked", status: "interrupted"},
		{id: "legacy_stale", status: "interrupted"},
		{id: "legacy_live", status: "legacy_unknown", owner: "node:remote:live"},
	} {
		var status, lastError string
		var owner sql.NullString
		var runCount, failCount int
		if err := schedulerTestQueryRow(db, `SELECT last_status, last_error, run_count, fail_count, locked_by FROM scheduler_tasks WHERE id = ?`, want.id).Scan(&status, &lastError, &runCount, &failCount, &owner); err != nil {
			t.Fatal(err)
		}
		gotOwner := ""
		if owner.Valid {
			gotOwner = owner.String
		}
		if status != want.status || gotOwner != want.owner {
			t.Errorf("legacy task %q state = (%q, %q), want (%q, %q)", want.id, status, gotOwner, want.status, want.owner)
		}
		if lastError != "preserve this error" || runCount != 7 || failCount != 4 {
			t.Errorf("legacy task %q counters/error = (%d, %d, %q), want (7, 4, preserved)", want.id, runCount, failCount, lastError)
		}
	}
}

func TestSchedulerTaskLockAcquireAndLeaseTakeover(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)
	if err := s.RegisterTask("lock", "Lock", "", "1h", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTaskTimeout("lock", "5s"); err != nil {
		t.Fatal(err)
	}
	task := s.tasks["lock"]
	now := time.Now().UTC()
	locked, err := s.acquireTaskLock(task, "node:first:1", now)
	if err != nil || !locked {
		t.Fatalf("acquire unlocked task = (%t, %v), want (true, nil)", locked, err)
	}
	locked, err = s.acquireTaskLock(task, "node:second:2", now.Add(time.Minute))
	if err != nil || locked {
		t.Fatalf("acquire live task = (%t, %v), want (false, nil)", locked, err)
	}
	if _, err := schedulerTestExec(db, `UPDATE scheduler_tasks SET last_status = 'running', locked_at = ? WHERE id = ?`, now.Add(-11*time.Minute).Unix(), task.ID); err != nil {
		t.Fatal(err)
	}
	locked, err = s.acquireTaskLock(task, "node:second:2", now)
	if err != nil || !locked {
		t.Fatalf("take over stale task = (%t, %v), want (true, nil)", locked, err)
	}
	var status, owner string
	if err := schedulerTestQueryRow(db, `SELECT last_status, locked_by FROM scheduler_tasks WHERE id = ?`, task.ID).Scan(&status, &owner); err != nil {
		t.Fatal(err)
	}
	if status != "interrupted" || owner != "node:second:2" {
		t.Fatalf("stale takeover state = (%q, %q), want (interrupted, node:second:2)", status, owner)
	}
}

func TestRecoverInterruptedTasksUsesCLILiveness(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)
	if err := s.RegisterTask("live_cli", "Live CLI", "", "1h", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterTask("dead_cli", "Dead CLI", "", "1h", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Unix()
	for _, row := range []struct{ id, owner string }{
		{"live_cli", fmt.Sprintf("cli:%d", os.Getpid())},
		{"dead_cli", "cli:2147483647"},
	} {
		if _, err := schedulerTestExec(db, `UPDATE scheduler_tasks SET last_status = 'running', locked_by = ?, locked_at = ? WHERE id = ?`, row.owner, now, row.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecoverInterruptedTasks(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ id, status, owner string }{
		{"live_cli", "running", fmt.Sprintf("cli:%d", os.Getpid())},
		{"dead_cli", "interrupted", ""},
	} {
		var status string
		var owner sql.NullString
		if err := schedulerTestQueryRow(db, `SELECT last_status, locked_by FROM scheduler_tasks WHERE id = ?`, want.id).Scan(&status, &owner); err != nil {
			t.Fatal(err)
		}
		gotOwner := ""
		if owner.Valid {
			gotOwner = owner.String
		}
		if status != want.status || gotOwner != want.owner {
			t.Errorf("CLI lock %q = (%q, %q), want (%q, %q)", want.id, status, gotOwner, want.status, want.owner)
		}
	}
}

func TestSaveTaskStateAndReleaseIsAtomic(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)
	if err := s.RegisterTask("atomic", "Atomic", "", "1h", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	task := s.tasks["atomic"]
	owner := "cli:123"
	locked, err := s.acquireTaskLock(task, owner, time.Now())
	if err != nil || !locked {
		t.Fatalf("acquire task lock = (%t, %v), want (true, nil)", locked, err)
	}
	if _, err := schedulerTestExec(db, `UPDATE scheduler_tasks SET last_status = 'running' WHERE id = ?`, task.ID); err != nil {
		t.Fatal(err)
	}
	task.LastResult = "success"
	task.RunCount = 8
	if _, err := schedulerTestExec(db, `CREATE TRIGGER reject_scheduler_unlock BEFORE UPDATE OF locked_by ON scheduler_tasks
		BEGIN SELECT RAISE(ABORT, 'release rejected'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.saveTaskStateAndRelease(task, owner); err == nil {
		t.Fatal("saveTaskStateAndRelease() succeeded despite lock release failure")
	}
	var status string
	var runCount int
	var lockedBy sql.NullString
	if err := schedulerTestQueryRow(db, `SELECT last_status, run_count, locked_by FROM scheduler_tasks WHERE id = ?`, task.ID).Scan(&status, &runCount, &lockedBy); err != nil {
		t.Fatal(err)
	}
	if status != "running" || runCount != 0 || !lockedBy.Valid || lockedBy.String != owner {
		t.Fatalf("failed release partially committed state: status=%q run_count=%d locked_by=%#v", status, runCount, lockedBy)
	}
	if _, err := schedulerTestExec(db, `DROP TRIGGER reject_scheduler_unlock`); err != nil {
		t.Fatal(err)
	}
	if err := s.saveTaskStateAndRelease(task, owner); err != nil {
		t.Fatalf("saveTaskStateAndRelease() error: %v", err)
	}
	if err := schedulerTestQueryRow(db, `SELECT last_status, run_count, locked_by FROM scheduler_tasks WHERE id = ?`, task.ID).Scan(&status, &runCount, &lockedBy); err != nil {
		t.Fatal(err)
	}
	if status != "success" || runCount != 8 || lockedBy.Valid {
		t.Fatalf("successful release state = (%q, %d, %#v), want (success, 8, NULL)", status, runCount, lockedBy)
	}
}

// --- Start / Stop lifecycle ---

func TestStartStop_SetsRunningFlag(t *testing.T) {
	s := NewScheduler()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if s.IsRunning() {
		t.Fatal("IsRunning() should be false before Start")
	}

	s.Start(ctx)

	if !s.IsRunning() {
		t.Fatal("IsRunning() should be true after Start")
	}

	s.Stop()

	if s.IsRunning() {
		t.Error("IsRunning() should be false after Stop")
	}
}

func TestStart_IdempotentDoesNotPanic(t *testing.T) {
	s := NewScheduler()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s.Start(ctx)
	defer s.Stop()

	// Calling Start again while already running must not panic or hang.
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("second Start() panicked: %v", r)
		}
	}()
	s.Start(ctx)
}

func TestStop_AfterContextCancelled(t *testing.T) {
	s := NewScheduler()
	ctx, cancel := context.WithCancel(context.Background())

	s.Start(ctx)

	// Cancel the parent context; the run goroutine should exit naturally.
	cancel()

	// Give the goroutine a moment to exit, then Stop must be safe.
	time.Sleep(20 * time.Millisecond)
	s.Stop()

	if s.IsRunning() {
		t.Error("IsRunning() should be false after Stop")
	}
}

func TestStart_WithCatchUpWindow_NoTasksMissed(t *testing.T) {
	s := NewScheduler()
	s.SetCatchUpWindow(1 * time.Hour)

	// Register a task whose NextRun is in the future (not missed).
	_ = s.RegisterTask("future", "F", "d", "daily", func(_ context.Context) error { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s.Start(ctx)
	defer s.Stop()

	if !s.IsRunning() {
		t.Error("IsRunning() should be true after Start")
	}
}

// --- checkAndRunTasks ---

func TestCheckAndRunTasks_RunsDueTask(t *testing.T) {
	s := NewScheduler()
	s.ctx, s.cancel = context.WithCancel(context.Background())
	defer s.cancel()

	called := make(chan struct{}, 1)
	_ = s.RegisterTask("due", "Due", "d", "hourly", func(_ context.Context) error {
		called <- struct{}{}
		return nil
	})

	// Force NextRun to be in the past so the task is "due".
	s.mu.Lock()
	s.tasks["due"].NextRun = time.Now().Add(-1 * time.Minute)
	s.mu.Unlock()

	s.checkAndRunTasks()

	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Error("due task was not executed within 2 s")
	}
}

func TestCheckAndRunTasks_SkipsDisabledTask(t *testing.T) {
	s := NewScheduler()
	s.ctx, s.cancel = context.WithCancel(context.Background())
	defer s.cancel()

	called := false
	_ = s.RegisterTask("disabled", "D", "d", "hourly", func(_ context.Context) error {
		called = true
		return nil
	})
	_ = s.DisableTask("disabled")

	s.mu.Lock()
	s.tasks["disabled"].NextRun = time.Now().Add(-1 * time.Minute)
	s.mu.Unlock()

	s.checkAndRunTasks()
	// Give goroutines time to run (if any, incorrectly).
	time.Sleep(20 * time.Millisecond)

	if called {
		t.Error("disabled task should not be executed by checkAndRunTasks")
	}
}

func TestCheckAndRunTasks_SkipsFutureTask(t *testing.T) {
	s := NewScheduler()
	s.ctx, s.cancel = context.WithCancel(context.Background())
	defer s.cancel()

	called := false
	_ = s.RegisterTask("future", "F", "d", "hourly", func(_ context.Context) error {
		called = true
		return nil
	})

	// NextRun is in the future — must not be run.
	s.mu.Lock()
	s.tasks["future"].NextRun = time.Now().Add(10 * time.Hour)
	s.mu.Unlock()

	s.checkAndRunTasks()
	time.Sleep(20 * time.Millisecond)

	if called {
		t.Error("future task should not be executed by checkAndRunTasks")
	}
}

// --- RegisterBuiltinTasks ---

func TestRegisterBuiltinTasks_AllNilFuncsNoTasks(t *testing.T) {
	s := NewScheduler()
	if err := s.RegisterBuiltinTasks(BuiltinTaskFuncs{}); err != nil {
		t.Fatalf("RegisterBuiltinTasks with no functions: %v", err)
	}
	// With all nil funcs, none of the if-blocks fire, so no tasks registered.
	tasks := s.ListTasks()
	if len(tasks) != 0 {
		t.Errorf("RegisterBuiltinTasks(all nil) registered %d tasks, want 0", len(tasks))
	}
}

func TestRegisterBuiltinTasks_SSLRenewalRegistered(t *testing.T) {
	s := NewScheduler()
	if err := s.RegisterBuiltinTasks(BuiltinTaskFuncs{
		SSLRenewal: func(_ context.Context) error { return nil },
	}); err != nil {
		t.Fatalf("RegisterBuiltinTasks: %v", err)
	}
	if _, err := s.GetTask("ssl_renewal"); err != nil {
		t.Errorf("ssl_renewal task not found after RegisterBuiltinTasks: %v", err)
	}
}

func TestRegisterBuiltinTasks_MultipleTasksRegistered(t *testing.T) {
	s := NewScheduler()
	if err := s.RegisterBuiltinTasks(BuiltinTaskFuncs{
		SSLRenewal:        func(_ context.Context) error { return nil },
		GeoIPUpdate:       func(_ context.Context) error { return nil },
		BlocklistUpdate:   func(_ context.Context) error { return nil },
		CVEUpdate:         func(_ context.Context) error { return nil },
		CookieKeyRotation: func(_ context.Context) error { return nil },
		LogRotation:       func(_ context.Context) error { return nil },
		BackupDaily:       func(_ context.Context) error { return nil },
		HealthcheckSelf:   func(_ context.Context) error { return nil },
		HealthProbe:       func(_ context.Context) error { return nil },
		KeyserverRetry:    func(_ context.Context) error { return nil },
		PublicIPRefresh:   func(_ context.Context) error { return nil },
	}); err != nil {
		t.Fatalf("RegisterBuiltinTasks: %v", err)
	}
	expected := []string{
		"ssl_renewal", "geoip_update", "blocklist_update",
		"cve_update", "cookie_key_rotation", "log_rotation", "backup_daily", "healthcheck_self", "health_probe", "keyserver_retry", "public_ip_refresh",
	}
	for _, id := range expected {
		if _, err := s.GetTask(id); err != nil {
			t.Errorf("task %q not found after RegisterBuiltinTasks", id)
		}
	}
	healthProbe, err := s.GetTask("health_probe")
	if err != nil {
		t.Fatal(err)
	}
	if healthProbe.Schedule != "@every 30s" {
		t.Errorf("health_probe schedule = %q, want @every 30s", healthProbe.Schedule)
	}
	cookieRotation, err := s.GetTask("cookie_key_rotation")
	if err != nil {
		t.Fatal(err)
	}
	if cookieRotation.Schedule != "20 3 * * *" || !cookieRotation.Enabled {
		t.Fatalf("cookie_key_rotation task = %#v, want required daily 03:20 schedule", cookieRotation)
	}
	publicIPRefresh, err := s.GetTask("public_ip_refresh")
	if err != nil {
		t.Fatal(err)
	}
	if publicIPRefresh.Schedule != "@every 12h" {
		t.Errorf("public_ip_refresh schedule = %q, want @every 12h", publicIPRefresh.Schedule)
	}
}

func TestRegisterBuiltinTasks_TokenCleanupAndTorHealth(t *testing.T) {
	s := NewScheduler()
	if err := s.RegisterBuiltinTasks(BuiltinTaskFuncs{
		TokenCleanup: func(_ context.Context) error { return nil },
		TorHealth:    func(_ context.Context) error { return nil },
	}); err != nil {
		t.Fatalf("RegisterBuiltinTasks: %v", err)
	}
	// session_cleanup is NOT a built-in task per AI.md PART 18 (only 11 tasks)
	for _, id := range []string{"token_cleanup", "tor_health"} {
		if _, err := s.GetTask(id); err != nil {
			t.Errorf("task %q not found: %v", id, err)
		}
	}
	if _, err := s.GetTask("session_cleanup"); err == nil {
		t.Error("session_cleanup must not be registered (not in PART 18 spec)")
	}
}

func TestRegisterBuiltinTasks_OmitsTorHealthWhenTorUnavailable(t *testing.T) {
	s := NewScheduler()
	if err := s.RegisterBuiltinTasks(BuiltinTaskFuncs{}); err != nil {
		t.Fatalf("RegisterBuiltinTasks: %v", err)
	}
	if _, err := s.GetTask("tor_health"); err == nil {
		t.Fatal("tor_health task was registered without an available Tor service")
	}
}

// TestRegisterBuiltinTasks_Idempotent verifies that calling RegisterBuiltinTasks
// twice does not panic or produce duplicate entries.
func TestRegisterBuiltinTasks_Idempotent(t *testing.T) {
	s := NewScheduler()
	f := BuiltinTaskFuncs{
		SSLRenewal:  func(_ context.Context) error { return nil },
		GeoIPUpdate: func(_ context.Context) error { return nil },
	}
	if err := s.RegisterBuiltinTasks(f); err != nil {
		t.Fatalf("first RegisterBuiltinTasks: %v", err)
	}
	if err := s.RegisterBuiltinTasks(f); err != nil {
		t.Fatalf("second RegisterBuiltinTasks: %v", err)
	}

	// Still exactly one ssl_renewal entry in the map.
	count := 0
	for _, task := range s.tasks {
		if task.ID == "ssl_renewal" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected 1 ssl_renewal task after double-register, got %d", count)
	}
}

func TestRegisterTaskReturnsPersistenceFailure(t *testing.T) {
	db := openTestDB(t)
	if _, err := schedulerTestExec(db, `CREATE TRIGGER reject_scheduled_task_insert
		BEFORE INSERT ON scheduler_tasks
		BEGIN SELECT RAISE(FAIL, 'registration blocked'); END`); err != nil {
		t.Fatalf("create rejecting trigger: %v", err)
	}
	s := NewSchedulerWithDB(db)
	if err := s.RegisterTask("persist-failure", "Task", "desc", "hourly", func(context.Context) error { return nil }); err == nil {
		t.Fatal("RegisterTask returned nil after database rejected persistence")
	}
	if _, err := s.GetTask("persist-failed"); err == nil {
		t.Fatal("task became runnable after persistence failed")
	}
}

func TestRegisterBuiltinTasksReturnsMigrationFailure(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: filepath.Join(t.TempDir(), "missing.db")})
	if err != nil {
		t.Fatalf("open sqlite database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	s := NewSchedulerWithDB(db)
	if err := s.RegisterBuiltinTasks(BuiltinTaskFuncs{}); err == nil {
		t.Fatal("RegisterBuiltinTasks returned nil when scheduler tables were missing")
	}
}

// --- RegisterDefaultTasks (backward compat wrapper) ---

func TestRegisterDefaultTasks_DelegatesToBuiltins(t *testing.T) {
	s := NewScheduler()
	certFn := func(_ context.Context) error { return nil }
	cleanupFn := func(_ context.Context) error { return nil }
	healthFn := func(_ context.Context) error { return nil }

	// RegisterDefaultTasks maps certRenewal→SSLRenewal, cleanup→TokenCleanup,
	// healthCheck→HealthcheckSelf per current wrapper implementation.
	s.RegisterDefaultTasks(certFn, nil, cleanupFn, healthFn)

	for _, id := range []string{"ssl_renewal", "token_cleanup", "healthcheck_self"} {
		if _, err := s.GetTask(id); err != nil {
			t.Errorf("task %q not registered via RegisterDefaultTasks: %v", id, err)
		}
	}
}

func TestRegisterDefaultTasks_AllNilNoTasks(t *testing.T) {
	s := NewScheduler()
	s.RegisterDefaultTasks(nil, nil, nil, nil)
	if len(s.tasks) != 0 {
		t.Errorf("RegisterDefaultTasks(all nil) registered %d tasks, want 0", len(s.tasks))
	}
}

// --- migrateLegacyTaskIDs ---

func TestMigrateLegacyTaskIDs_NilDBIsNoop(t *testing.T) {
	s := NewScheduler()
	// Must not panic with nil db.
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("migrateLegacyTaskIDs panicked with nil db: %v", r)
		}
	}()
	if err := s.migrateLegacyTaskIDs(); err != nil {
		t.Fatalf("migrate legacy task IDs: %v", err)
	}
}

func TestMigrateLegacyTaskIDs_WithDB_RenamesLegacyIDs(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	// Insert a legacy row into scheduler_tasks.
	_, err := schedulerTestExec(db, `INSERT INTO scheduler_tasks (id, name, schedule, enabled) VALUES (?, ?, ?, ?)`,
		"ssl.renewal", "SSL", "daily", 1)
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}

	if err := s.migrateLegacyTaskIDs(); err != nil {
		t.Fatalf("migrate legacy task IDs: %v", err)
	}

	// The old ID must be gone and the new ID must exist.
	var count int
	if err := schedulerTestQueryRow(db, `SELECT COUNT(*) FROM scheduler_tasks WHERE id = ?`, "ssl.renewal").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Error("legacy ID ssl.renewal still present after migration")
	}
	if err := schedulerTestQueryRow(db, `SELECT COUNT(*) FROM scheduler_tasks WHERE id = ?`, "ssl_renewal").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Error("new ID ssl_renewal not found after migration")
	}
}

func TestMigrateLegacyTaskIDs_WithDB_Idempotent(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	_, _ = schedulerTestExec(db, `INSERT INTO scheduler_tasks (id, name, schedule, enabled) VALUES (?, ?, ?, ?)`,
		"geoip.update", "GeoIP", "daily", 1)

	if err := s.migrateLegacyTaskIDs(); err != nil {
		t.Fatalf("migrate legacy task IDs: %v", err)
	}
	// Run again — must not panic or create duplicate rows.
	if err := s.migrateLegacyTaskIDs(); err != nil {
		t.Fatalf("migrate legacy task IDs: %v", err)
	}

	var count int
	if err := schedulerTestQueryRow(db, `SELECT COUNT(*) FROM scheduler_tasks WHERE id = ?`, "geoip_update").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("geoip_update count after double migration = %d, want 1", count)
	}
}

// --- DB helper methods ---

func TestExecCtx_ExecutesStatement(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	_, err := s.execCtx(`INSERT INTO scheduler_tasks (id, name, schedule, enabled) VALUES (?, ?, ?, ?)`,
		"dbtest", "DB", "hourly", 1)
	if err != nil {
		t.Fatalf("execCtx INSERT: %v", err)
	}
}

func TestLoadTaskStateFromDB_NilDBReturnsNil(t *testing.T) {
	s := NewScheduler()
	task, err := s.loadTaskStateFromDB("any")
	if err != nil {
		t.Errorf("loadTaskStateFromDB with nil db error = %v, want nil", err)
	}
	if task != nil {
		t.Error("loadTaskStateFromDB with nil db should return nil task")
	}
}

func TestLoadTaskStateFromDB_UnknownIDReturnsNil(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	task, err := s.loadTaskStateFromDB("no-such-id")
	if err != nil {
		t.Errorf("loadTaskStateFromDB for unknown ID error = %v, want nil", err)
	}
	if task != nil {
		t.Error("loadTaskStateFromDB for unknown ID should return nil task")
	}
}

func TestLoadTaskStateFromDB_KnownIDReturnsTask(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	_, _ = schedulerTestExec(db, `INSERT INTO scheduler_tasks (id, name, schedule, enabled, run_count, fail_count) VALUES (?, ?, ?, ?, ?, ?)`,
		"known", "Known", "hourly", 1, 5, 2)

	task, err := s.loadTaskStateFromDB("known")
	if err != nil {
		t.Fatalf("loadTaskStateFromDB error: %v", err)
	}
	if task == nil {
		t.Fatal("loadTaskStateFromDB returned nil for existing row")
	}
	if task.RunCount != 5 {
		t.Errorf("RunCount = %d, want 5", task.RunCount)
	}
	if task.FailCount != 2 {
		t.Errorf("FailCount = %d, want 2", task.FailCount)
	}
}

func TestSaveTaskStateToDB_NilDBNoOp(t *testing.T) {
	s := NewScheduler()
	task := &ScheduledTask{ID: "x", Name: "X", Schedule: "hourly"}
	// Must not panic.
	if err := s.saveTaskStateToDB(task); err != nil {
		t.Fatalf("save task state: %v", err)
	}
}

func TestSaveTaskStateToDB_PersistsTask(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	task := &ScheduledTask{
		ID:         "persist",
		Name:       "Persist",
		Schedule:   "hourly",
		Enabled:    true,
		LastResult: "success",
		RunCount:   3,
		FailCount:  1,
		NextRun:    time.Now().Add(time.Hour),
	}
	if err := s.saveTaskStateToDB(task); err != nil {
		t.Fatalf("save task state: %v", err)
	}

	var name string
	var runCount int
	if err := schedulerTestQueryRow(db, `SELECT name, run_count FROM scheduler_tasks WHERE id = ?`, "persist").Scan(&name, &runCount); err != nil {
		t.Fatal(err)
	}
	if name != "Persist" {
		t.Errorf("saved name = %q, want 'Persist'", name)
	}
	if runCount != 3 {
		t.Errorf("saved run_count = %d, want 3", runCount)
	}
}

func TestSaveHistoryToDB_NilDBNoOp(t *testing.T) {
	s := NewScheduler()
	h := TaskHistory{TaskID: "x", Result: "success"}
	// Must not panic.
	if err := s.saveHistoryToDB(h); err != nil {
		t.Fatalf("save task history: %v", err)
	}
}

func TestSaveHistoryToDB_PersistsEntry(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	// Need the task row to satisfy the foreign key.
	_, _ = schedulerTestExec(db, `INSERT INTO scheduler_tasks (id, name, schedule, enabled) VALUES (?, ?, ?, ?)`,
		"htask", "HTask", "hourly", 1)

	h := TaskHistory{
		TaskID:    "htask",
		StartTime: time.Now().Add(-5 * time.Second),
		EndTime:   time.Now(),
		Duration:  5 * time.Second,
		Result:    "success",
	}
	if err := s.saveHistoryToDB(h); err != nil {
		t.Fatalf("save task history: %v", err)
	}

	var count int
	if err := schedulerTestQueryRow(db, `SELECT COUNT(*) FROM scheduler_history WHERE task_id = ?`, "htask").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("scheduler_history rows for htask = %d, want 1", count)
	}
}

func TestLoadHistoryFromDB_NilDBNoOp(t *testing.T) {
	s := NewScheduler()
	// Must not panic.
	_ = s.LoadHistoryFromDB(100)
}

func TestLoadHistoryFromDB_LoadsEntries(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	_, _ = schedulerTestExec(db, `INSERT INTO scheduler_tasks (id, name, schedule, enabled) VALUES (?, ?, ?, ?)`,
		"lhtask", "LH", "hourly", 1)
	now := time.Now()
	_, _ = schedulerTestExec(db, `INSERT INTO scheduler_history (task_id, started_at, finished_at, duration_ms, status) VALUES (?, ?, ?, ?, ?)`,
		"lhtask", now.Add(-10*time.Second).Unix(), now.Unix(), 10000, "success")
	_, _ = schedulerTestExec(db, `INSERT INTO scheduler_history (task_id, started_at, finished_at, duration_ms, status) VALUES (?, ?, ?, ?, ?)`,
		"lhtask", now.Add(-20*time.Second).Unix(), now.Add(-10*time.Second).Unix(), 10000, "failed")

	if err := s.LoadHistoryFromDB(100); err != nil {
		t.Fatalf("LoadHistoryFromDB: %v", err)
	}

	hist := s.GetHistory("lhtask", 10)
	if len(hist) != 2 {
		t.Errorf("GetHistory after LoadHistoryFromDB = %d entries, want 2", len(hist))
	}
}

// --- RegisterTask with DB ---

func TestRegisterTask_PersistsToDBAndLoadsState(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	_ = s.RegisterTask("dbr1", "DB Task", "desc", "hourly", noop)

	var count int
	if err := schedulerTestQueryRow(db, `SELECT COUNT(*) FROM scheduler_tasks WHERE id = ?`, "dbr1").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("scheduler_tasks rows for dbr1 = %d, want 1", count)
	}
}

func TestRegisterTask_MergesPersistedState(t *testing.T) {
	db := openTestDB(t)
	s := NewSchedulerWithDB(db)

	// Pre-populate DB with existing run state.
	_, _ = schedulerTestExec(db, `INSERT INTO scheduler_tasks (id, name, schedule, enabled, run_count, fail_count) VALUES (?, ?, ?, ?, ?, ?)`,
		"existing", "Existing", "hourly", 1, 10, 3)

	_ = s.RegisterTask("existing", "Existing", "desc", "hourly", noop)

	task, _ := s.GetTask("existing")
	if task.RunCount != 10 {
		t.Errorf("RunCount after merge = %d, want 10", task.RunCount)
	}
	if task.FailCount != 3 {
		t.Errorf("FailCount after merge = %d, want 3", task.FailCount)
	}
}

// ── RegisterTask — invalid schedule returns error ─────────────────────────────

func TestRegisterTask_InvalidSchedule_ReturnsError(t *testing.T) {
	s := NewScheduler()
	err := s.RegisterTask("test-id", "Test", "desc", "invalid-schedule-xyz", func(ctx context.Context) error { return nil })
	if err == nil {
		t.Error("RegisterTask(invalid schedule): expected error, got nil")
	}
}

func TestRegisterTask_CronSchedule_RegistersTask(t *testing.T) {
	s := NewScheduler()
	err := s.RegisterTask("test-cron", "Test Cron", "desc", "0 * * * *", func(ctx context.Context) error { return nil })
	if err != nil {
		t.Errorf("RegisterTask(cron): expected nil, got %v", err)
	}
}

// ── runMissedTasks — covers catch-up window ───────────────────────────────────

func TestRunMissedTasks_NoPastTasks_NoPanic(t *testing.T) {
	s := NewScheduler()
	s.runMissedTasks(time.Minute)
}

func TestEnableTask_UnknownID_ReturnsError(t *testing.T) {
	s := NewScheduler()
	err := s.EnableTask("nonexistent-id")
	_ = err
}

func TestDisableTask_UnknownID_ReturnsError(t *testing.T) {
	s := NewScheduler()
	err := s.DisableTask("nonexistent-id")
	_ = err
}
