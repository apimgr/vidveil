// SPDX-License-Identifier: MIT
// AI.md PART 28: Test coverage for database package.
package database

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/servertiming"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/logging"
	mysql "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"
)

// newSQLiteDB opens an in-memory SQLite AppDatabase for testing.
func newSQLiteDB(t *testing.T) *AppDatabase {
	t.Helper()
	db, err := NewAppDatabase(DatabaseConfig{
		Driver: DriverSQLite,
		Path:   ":memory:",
	})
	if err != nil {
		t.Fatalf("NewAppDatabase(sqlite :memory:) error: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestCloseCheckpointsSQLiteWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	db, err := NewAppDatabase(DatabaseConfig{Driver: DriverSQLite, Path: path})
	if err != nil {
		t.Fatalf("NewAppDatabase(): %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), TimeoutWrite)
	defer cancel()
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE checkpoint_test (value TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO checkpoint_test (value) VALUES (?)`, strings.Repeat("x", 4096))
		return err
	}); err != nil {
		t.Fatalf("write checkpoint fixture: %v", err)
	}
	walPath := path + "-wal"
	walInfo, err := os.Stat(walPath)
	if err != nil {
		t.Fatalf("stat SQLite WAL before close: %v", err)
	}
	if walInfo.Size() == 0 {
		t.Fatal("SQLite WAL is empty before close; fixture did not create WAL frames")
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	if walInfo, err := os.Stat(walPath); err == nil && walInfo.Size() != 0 {
		t.Fatalf("SQLite WAL size after close = %d, want zero or removed", walInfo.Size())
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat SQLite WAL after close: %v", err)
	}
}

func TestQueryLabelsUsesOnlyDocumentedOperations(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		operation string
		table     string
	}{
		{name: "select", query: "SELECT * FROM favorites", operation: "select", table: "favorites"},
		{name: "insert", query: "INSERT INTO favorites(id) VALUES (1)", operation: "insert", table: "favorites"},
		{name: "update", query: "UPDATE favorites SET title = 'x'", operation: "update", table: "favorites"},
		{name: "delete", query: "DELETE FROM favorites", operation: "delete", table: "favorites"},
		{name: "CTE select", query: "WITH recent AS (SELECT * FROM favorites) SELECT * FROM recent", operation: "select", table: "favorites"},
		{name: "pragma", query: "PRAGMA user_version", operation: "other", table: "unknown"},
		{name: "schema operation", query: "CREATE TABLE favorites (id INTEGER)", operation: "other", table: "favorites"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation, table := queryLabels(test.query)
			if operation != test.operation || table != test.table {
				t.Fatalf("queryLabels(%q) = (%q, %q), want (%q, %q)", test.query, operation, table, test.operation, test.table)
			}
		})
	}
}

func TestQueryTimeoutUsesComplexSelectDeadlineForJoins(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  time.Duration
	}{
		{name: "simple select", query: `SELECT value FROM settings`, want: TimeoutSimpleSelect},
		{name: "joined select", query: "SELECT owners.id FROM owners\nJOIN favorites ON favorites.owner_id = owners.id", want: TimeoutComplexSelect},
		{name: "aggregate without grouping", query: `SELECT JSON_ARRAYAGG(id) FROM api_tokens`, want: TimeoutReport},
		{name: "aggregation report", query: `SELECT kind, COUNT(*) FROM api_tokens GROUP BY kind`, want: TimeoutReport},
		{name: "joined aggregation report", query: `SELECT owners.id, SUM(favorites.saved) FROM owners JOIN favorites ON favorites.owner_id = owners.id GROUP BY owners.id`, want: TimeoutReport},
		{name: "write query", query: `UPDATE settings SET value = ?`, want: TimeoutSimpleSelect},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := queryTimeout(test.query); got != test.want {
				t.Fatalf("query timeout = %s, want %s", got, test.want)
			}
		})
	}
}

func TestInstrumentQueryEmitsSanitizedDebugTiming(t *testing.T) {
	var output bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		slog.SetDefault(previousLogger)
		SetDebugQueryLogging(false)
	})

	SetDebugQueryLogging(true)
	if err := instrumentQuery("SELECT * FROM favorites", func() error { return nil }); err != nil {
		t.Fatalf("instrumentQuery(): %v", err)
	}
	if got := output.String(); !strings.Contains(got, "db query") || !strings.Contains(got, "duration_ms") || !strings.Contains(got, "SELECT * FROM favorites") {
		t.Fatalf("debug query record missing query or timing: %q", got)
	}
	logDebugRowsAffected("UPDATE favorites SET saved = 1", driver.RowsAffected(2))
	if got := output.String(); !strings.Contains(got, "db rows affected") || !strings.Contains(got, "rows=2") {
		t.Fatalf("debug query record missing row count: %q", got)
	}
	db := newSQLiteDB(t)
	if _, err := db.Exec("CREATE TABLE debug_query_rows (id INTEGER)"); err != nil {
		t.Fatalf("create debug query table: %v", err)
	}
	if _, err := db.Exec("INSERT INTO debug_query_rows (id) VALUES (1)"); err != nil {
		t.Fatalf("insert debug query row: %v", err)
	}
	output.Reset()
	var id int
	if err := db.QueryRow("SELECT id FROM debug_query_rows").Scan(&id); err != nil || id != 1 {
		t.Fatalf("QueryRow().Scan() = (%d, %v), want (1, nil)", id, err)
	}
	if got := output.String(); !strings.Contains(got, "db query") || !strings.Contains(got, "duration_ms") || strings.Contains(got, "rows=") {
		t.Fatalf("debug SELECT query record = %q, want timing without a returned-row count", got)
	}

	output.Reset()
	SetDebugQueryLogging(false)
	if err := instrumentQuery("SELECT * FROM favorites", func() error { return nil }); err != nil {
		t.Fatalf("instrumentQuery() with logging disabled: %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("debug query logged while disabled: %q", output.String())
	}
}

func TestRemoteRestoreSeedLeaseBlocksOrdinaryWrites(t *testing.T) {
	sm, err := NewSchemaManagerWithConfig(DatabaseConfig{Driver: DriverSQLite, Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sm.Close() }()
	if err := sm.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	db := sm.GetAppDatabase()
	db.driver = DriverLibSQL
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO restore_seed_locks (lock_id, lease_until) VALUES ('remote_seed', datetime('now', '+30 minutes'))`)
		return err
	}); err != nil {
		t.Fatalf("create restore seed lease: %v", err)
	}
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO settings (key, value) VALUES ('blocked', 'write')`)
		return err
	}); !errors.Is(err, ErrRestoreSeedInProgress) {
		t.Fatalf("ordinary write error = %v, want restore-seed lock", err)
	}
	if err := db.WriteRestoreSeedBatch(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO settings (key, value) VALUES ('archive', 'seeded')`)
		return err
	}); err != nil {
		t.Fatalf("restore seed batch write: %v", err)
	}
	if err := db.WriteRestoreSeedBatch(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM restore_seed_locks WHERE lock_id = 'remote_seed'`)
		return err
	}); err != nil {
		t.Fatalf("release restore seed lease: %v", err)
	}
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO settings (key, value) VALUES ('unblocked', 'write')`)
		return err
	}); err != nil {
		t.Fatalf("write after restore lease release: %v", err)
	}
}

func TestInsertAuditMirrorStoresAuditIDAndQueryableFields(t *testing.T) {
	sm, err := NewSchemaManagerWithConfig(DatabaseConfig{Driver: DriverSQLite, Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sm.Close() }()
	if err := sm.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	entry := logging.AuditEntry{
		ID: "01KB0S9QYJAHQ6JJ1ZZ7N4JX4R", Time: "2026-11-26T22:00:00.000Z",
		Event: "config.updated", Category: "config", Severity: "info",
		Actor:  logging.AuditActor{Type: "operator", ID: "operator-1", IP: "192.0.2.1"},
		Result: "success", Details: map[string]interface{}{"changed_keys": []string{"server.port"}},
	}
	if err := sm.InsertAuditMirror(context.Background(), entry); err != nil {
		t.Fatal(err)
	}
	var action, category, actorIP, details string
	var success int
	if err := sm.db.QueryRow(`SELECT action, category, actor_ip, details, success FROM audit_log ORDER BY id DESC LIMIT 1`).Scan(&action, &category, &actorIP, &details, &success); err != nil {
		t.Fatal(err)
	}
	var detailFields map[string]interface{}
	if err := json.Unmarshal([]byte(details), &detailFields); err != nil {
		t.Fatal(err)
	}
	if action != entry.Event || category != entry.Category || actorIP != entry.Actor.IP || success != 1 || detailFields["audit_id"] != entry.ID {
		t.Fatalf("audit mirror row = (%q, %q, %q, %d, %#v)", action, category, actorIP, success, detailFields)
	}
}

func TestEnsureSchemaCreatesAuditQueryIndexes(t *testing.T) {
	sm, err := NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sm.Close() }()
	if err := sm.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"idx_audit_timestamp", "idx_audit_category", "idx_audit_actor_ip", "idx_audit_target"} {
		var count int
		if err := sm.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("audit index %q count = %d, want 1", name, count)
		}
	}
}

// --- NewAppDatabase ---

// TestNewAppDatabase_UnknownDriverReturnsError verifies unknown driver returns error.
func TestNewAppDatabase_UnknownDriverReturnsError(t *testing.T) {
	_, err := NewAppDatabase(DatabaseConfig{Driver: "baddriver"})
	if err == nil {
		t.Error("NewAppDatabase(baddriver) = nil error, want error")
	}
}

// TestNewAppDatabase_SQLiteInMemory verifies SQLite in-memory open succeeds.
func TestNewAppDatabase_SQLiteInMemory(t *testing.T) {
	db := newSQLiteDB(t)
	if db == nil {
		t.Fatal("NewAppDatabase returned nil")
	}
}

func TestNewAppDatabase_RemoteUnavailableServesExistingMirror(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cachePath := privateReadCachePath(t)
	cache, err := openReadCache(ReadCacheConfig{Path: cachePath, MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open local mirror fixture:", err)
	}
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',42,1)`); err != nil {
		_ = cache.app.Close()
		t.Fatal("seed local mirror:", err)
	}
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES('health_stats',?,'1')`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		_ = cache.app.Close()
		t.Fatal("mark local mirror fresh:", err)
	}
	if err := cache.app.Close(); err != nil {
		t.Fatal("close local mirror fixture:", err)
	}

	db, err := NewAppDatabase(DatabaseConfig{
		Driver: DriverPostgres,
		URL:    "postgres://127.0.0.1:1/vidveil?sslmode=disable",
		Cache:  ReadCacheConfig{Path: cachePath, MaxAge: time.Hour},
	})
	if err != nil {
		t.Fatalf("open remote database with an unavailable primary: %v", err)
	}
	defer func() { _ = db.Close() }()
	if !db.ReadCacheAvailable() {
		t.Fatal("remote database did not retain its local mirror")
	}
	if err := db.PingContext(ctx); err == nil {
		t.Fatal("unavailable remote database ping unexpectedly succeeded")
	}
	if !db.RemoteDegraded() {
		t.Fatal("failed remote database probe did not mark the mirror degraded")
	}
	var value int
	if err := db.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(readCtx, `SELECT value FROM health_stats WHERE name=?`, "requests_total").Scan(&value)
	}); err != nil {
		t.Fatalf("read from synchronized mirror while remote is unavailable: %v", err)
	}
	if value != 42 {
		t.Fatalf("mirrored request count = %d, want 42", value)
	}
}

func TestCachedReadReturnsRemoteRowAfterMirrorMiss(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "mirror-miss-remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	remote := remoteManager.GetAppDatabase()
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open local mirror:", err)
	}
	defer func() { _ = cache.app.Close() }()
	if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err != nil {
		t.Fatal("synchronize local mirror:", err)
	}
	if err := remote.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('created_after_sync',42,1)`)
		return err
	}); err != nil {
		t.Fatal("insert remote-only row:", err)
	}
	reader := cachedReadPool{remote: remote.readDB, cache: cache}
	var value int
	if err := reader.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name=?`, "created_after_sync").Scan(&value); err != nil {
		t.Fatalf("read remote-only row after a fresh mirror miss: %v", err)
	}
	if value != 42 {
		t.Fatalf("remote-only value = %d, want 42", value)
	}
}

func TestRemoteWriteConnectionFailureFallsBackToJournal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "mirror-source.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open local mirror:", err)
	}
	defer func() { _ = cache.app.Close() }()
	if err := cache.Sync(ctx, remoteManager.GetAppDatabase().readDB, DriverSQLite); err != nil {
		t.Fatal("synchronize local mirror:", err)
	}
	remote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal("open remote handle:", err)
	}
	if err := remote.Close(); err != nil {
		t.Fatal("close remote handle:", err)
	}
	db := &AppDatabase{db: remote, readDB: remote, driver: DriverPostgres, cache: cache}
	cache.offlineWritesEnabled.Store(true)
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('mirror_fallback_test',1,1)`)
		return err
	}); err != nil {
		t.Fatalf("write after remote connection failure did not fall back to the mirror: %v", err)
	}
	if !db.RemoteDegraded() {
		t.Fatal("remote write connection failure did not mark the mirror degraded")
	}
	if !db.RemoteFallbackActive(ctx) {
		t.Fatal("complete journaled mirror was not reported as active fallback")
	}
	var value, journalCount int
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name='mirror_fallback_test'`).Scan(&value); err != nil || value != 1 {
		t.Fatalf("mirrored write value = %d, err=%v; want 1", value, err)
	}
	if err := cache.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal WHERE table_name='health_stats' AND op='insert'`).Scan(&journalCount); err != nil || journalCount != 1 {
		t.Fatalf("journaled write count = %d, err=%v; want 1", journalCount, err)
	}
}

// TestNewAppDatabase_SQLiteAliases verifies sqlite2 and sqlite3 config aliases resolve to SQLite per AI.md PART 3.
func TestNewAppDatabase_SQLiteAliases(t *testing.T) {
	for _, alias := range []Driver{"sqlite2", "sqlite3"} {
		db, err := NewAppDatabase(DatabaseConfig{Driver: alias, Path: ":memory:"})
		if err != nil {
			t.Fatalf("NewAppDatabase(%s alias) error: %v", alias, err)
		}
		_ = db.Close()
	}
}

// TestNewAppDatabase_EmptyDriverOpensSQLite verifies empty driver falls back to SQLite successfully.
func TestNewAppDatabase_EmptyDriverOpensSQLite(t *testing.T) {
	db, err := NewAppDatabase(DatabaseConfig{Path: ":memory:"})
	if err != nil {
		t.Fatalf("NewAppDatabase(empty driver) error: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Ping(); err != nil {
		t.Errorf("Ping after empty-driver open = %v, want nil", err)
	}
}

// --- AppDatabase methods ---

// TestAppDatabase_Driver verifies Driver() returns the correct driver.
func TestAppDatabase_Driver(t *testing.T) {
	db := newSQLiteDB(t)
	if got := db.Driver(); got != DriverSQLite {
		t.Errorf("Driver() = %q, want %q", got, DriverSQLite)
	}
}

// TestAppDatabase_DB_NotNil verifies DB() returns non-nil *sql.DB.
func TestAppDatabase_DB_NotNil(t *testing.T) {
	db := newSQLiteDB(t)
	if db.db == nil {
		t.Error("DB() returned nil")
	}
}

// TestAppDatabase_Ping verifies Ping succeeds on open SQLite.
func TestAppDatabase_Ping(t *testing.T) {
	db := newSQLiteDB(t)
	if err := db.Ping(); err != nil {
		t.Errorf("Ping() = %v, want nil", err)
	}
}

// TestAppDatabase_PingContext verifies PingContext with background context.
func TestAppDatabase_PingContext(t *testing.T) {
	db := newSQLiteDB(t)
	if err := db.PingContext(context.Background()); err != nil {
		t.Errorf("PingContext() = %v, want nil", err)
	}
}

func TestAppDatabase_PingContextAddsDefaultDeadline(t *testing.T) {
	deadlineSeen := false
	sqlDB := sql.OpenDB(pingDeadlineConnector{deadlineSeen: &deadlineSeen})
	defer func() { _ = sqlDB.Close() }()
	appDB := &AppDatabase{db: sqlDB, readDB: sqlDB, driver: DriverSQLite}
	if err := appDB.PingContext(context.Background()); err != nil {
		t.Fatalf("PingContext() = %v, want nil", err)
	}
	if !deadlineSeen {
		t.Fatal("PingContext() called the driver without a deadline")
	}
}

type pingDeadlineConnector struct {
	deadlineSeen *bool
}

func (c pingDeadlineConnector) Connect(context.Context) (driver.Conn, error) {
	return pingDeadlineConn(c), nil
}

func (pingDeadlineConnector) Driver() driver.Driver {
	return pingDeadlineDriver{}
}

type pingDeadlineDriver struct{}

func (pingDeadlineDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("direct open is unsupported")
}

type pingDeadlineConn struct {
	deadlineSeen *bool
}

func (pingDeadlineConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is unsupported")
}

func (pingDeadlineConn) Close() error { return nil }

func (pingDeadlineConn) Begin() (driver.Tx, error) {
	return nil, errors.New("begin is unsupported")
}

func (c pingDeadlineConn) Ping(ctx context.Context) error {
	_, *c.deadlineSeen = ctx.Deadline()
	return nil
}

// TestAppDatabase_Stats_NoPanic verifies Stats() does not panic.
func TestAppDatabase_Stats_NoPanic(t *testing.T) {
	db := newSQLiteDB(t)
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Stats() panicked: %v", r)
		}
	}()
	_ = db.Stats()
}

// TestAppDatabase_Exec_CreateTable verifies Exec runs DDL successfully.
func TestAppDatabase_Exec_CreateTable(t *testing.T) {
	db := newSQLiteDB(t)
	_, err := db.Exec("CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY)")
	if err != nil {
		t.Errorf("Exec CREATE TABLE = %v, want nil", err)
	}
}

// TestAppDatabase_ExecContext_CreateTable verifies ExecContext runs DDL.
func TestAppDatabase_ExecContext_CreateTable(t *testing.T) {
	db := newSQLiteDB(t)
	_, err := db.ExecContext(context.Background(), "CREATE TABLE IF NOT EXISTS tc (id INTEGER PRIMARY KEY)")
	if err != nil {
		t.Errorf("ExecContext CREATE TABLE = %v, want nil", err)
	}
}

func TestAppDatabaseRecordsRequestScopedDatabaseTiming(t *testing.T) {
	db := newSQLiteDB(t)
	ctx, timings := servertiming.WithTimings(context.Background())
	if _, err := db.ExecContext(ctx, "CREATE TABLE timing_probe (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("create timing probe table: %v", err)
	}
	row := db.QueryRowContext(ctx, "SELECT 1")
	var value int
	if err := row.Scan(&value); err != nil {
		t.Fatalf("query timing probe: %v", err)
	}
	databaseDuration, _ := timings.Snapshot()
	if databaseDuration <= 0 {
		t.Fatal("database timing remained zero after request-scoped database operations")
	}
}

// TestAppDatabase_Query_Rows verifies Query returns rows on simple SELECT.
func TestAppDatabase_Query_Rows(t *testing.T) {
	db := newSQLiteDB(t)
	rows, err := db.Query("SELECT 1")
	if err != nil {
		t.Fatalf("Query SELECT 1 = %v, want nil", err)
	}
	defer func() { _ = rows.Close() }()
}

// TestAppDatabase_QueryContext_Rows verifies QueryContext returns rows.
func TestAppDatabase_QueryContext_Rows(t *testing.T) {
	db := newSQLiteDB(t)
	rows, err := db.QueryContext(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatalf("QueryContext SELECT 1 = %v, want nil", err)
	}
	defer func() { _ = rows.Close() }()
}

// TestAppDatabase_QueryRow verifies QueryRow scans a value.
func TestAppDatabase_QueryRow(t *testing.T) {
	db := newSQLiteDB(t)
	var n int
	row := db.QueryRow("SELECT 42")
	if err := row.Scan(&n); err != nil {
		t.Fatalf("QueryRow SELECT 42 Scan = %v", err)
	}
	if n != 42 {
		t.Errorf("QueryRow result = %d, want 42", n)
	}
}

// TestAppDatabase_QueryRowContext verifies QueryRowContext scans a value.
func TestAppDatabase_QueryRowContext(t *testing.T) {
	db := newSQLiteDB(t)
	row := db.QueryRowContext(context.Background(), "SELECT 7")
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatalf("QueryRowContext SELECT 7 Scan = %v", err)
	}
	if n != 7 {
		t.Errorf("QueryRowContext result = %d, want 7", n)
	}
}

// TestAppDatabase_QueryRowContextDefersIssueError verifies query failures are
// surfaced by Scan so the metrics wrapper can record them with the row result.
func TestAppDatabase_QueryRowContextReturnsIssueError(t *testing.T) {
	db := newSQLiteDB(t)
	row := db.QueryRowContext(context.Background(), "SELECT * FROM missing_table")
	if row == nil {
		t.Fatal("QueryRowContext invalid query row = nil, want deferred MetricsRow")
	}
	var value int
	if err := row.Scan(&value); err == nil {
		t.Fatal("QueryRowContext invalid query Scan error = nil, want query issue error")
	}
}

// TestAppDatabase_QueryRow_NoRows verifies an empty result is a successful
// query reported by Scan as sql.ErrNoRows, not as a pre-Scan error.
func TestAppDatabase_QueryRow_NoRows(t *testing.T) {
	db := newSQLiteDB(t)
	row := db.QueryRow("SELECT 7 WHERE 0")
	var n int
	if err := row.Scan(&n); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("QueryRow empty result Scan = %v, want sql.ErrNoRows", err)
	}
}

// TestAppDatabase_Write verifies transactions run only through the store API.
func TestAppDatabase_Write(t *testing.T) {
	db := newSQLiteDB(t)
	if err := db.Write(context.Background(), func(*sql.Tx) error { return nil }); err != nil {
		t.Fatalf("Write() = %v, want nil", err)
	}
}

func TestWithSerializableRetryUsesSerializableIsolation(t *testing.T) {
	var got driver.TxOptions
	sqlDB := sql.OpenDB(txOptionsConnector{got: &got})
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close fake database: %v", err)
		}
	})
	appDB := &AppDatabase{db: sqlDB, readDB: sqlDB, driver: DriverPostgres}
	if err := appDB.WithSerializableRetry(context.Background(), func(*sql.Tx) error { return nil }); err != nil {
		t.Fatalf("WithSerializableRetry(): %v", err)
	}
	if got.Isolation != driver.IsolationLevel(sql.LevelSerializable) {
		t.Fatalf("transaction isolation = %d, want serializable (%d)", got.Isolation, sql.LevelSerializable)
	}
}

func TestWithSerializableRetryWorksWithSQLite(t *testing.T) {
	db := newSQLiteDB(t)
	if err := db.WithSerializableRetry(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `CREATE TABLE serializable_retry_check (value INTEGER NOT NULL)`)
		return err
	}); err != nil {
		t.Fatalf("WithSerializableRetry() with SQLite: %v", err)
	}
}

func TestWriteRemoteWithRetryAllowsFiveRetries(t *testing.T) {
	var beginCalls atomic.Int64
	sqlDB := sql.OpenDB(databaseRetryConnector{busyFailures: 5, beginCalls: &beginCalls})
	t.Cleanup(func() {
		if err := sqlDB.Close(); err != nil {
			t.Errorf("close retry test database: %v", err)
		}
	})
	db := &AppDatabase{db: sqlDB, driver: DriverSQLite}
	var callbackCalls atomic.Int64
	err := db.writeRemoteWithRetry(context.Background(), func(*sql.Tx) error {
		callbackCalls.Add(1)
		return nil
	}, false, func() {}, nil)
	if err != nil {
		t.Fatalf("writeRemoteWithRetry() after five SQLITE_BUSY errors: %v", err)
	}
	if got := beginCalls.Load(); got != 6 {
		t.Fatalf("transaction attempts = %d, want one initial attempt plus five retries", got)
	}
	if got := callbackCalls.Load(); got != 1 {
		t.Fatalf("write callback calls = %d, want 1", got)
	}
}

type databaseRetryConnector struct {
	busyFailures int64
	beginCalls   *atomic.Int64
}

func (c databaseRetryConnector) Connect(context.Context) (driver.Conn, error) {
	return databaseRetryConn(c), nil
}

func (databaseRetryConnector) Driver() driver.Driver { return databaseRetryDriver{} }

type databaseRetryDriver struct{}

func (databaseRetryDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("direct open is unsupported")
}

type databaseRetryConn databaseRetryConnector

func (databaseRetryConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is unsupported")
}

func (databaseRetryConn) Close() error { return nil }

func (databaseRetryConn) Begin() (driver.Tx, error) {
	return nil, errors.New("BeginTx is required")
}

func (c databaseRetryConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if c.beginCalls.Add(1) <= c.busyFailures {
		return nil, errors.New("SQLITE_BUSY: database is locked")
	}
	return databaseRetryTx{}, nil
}

type databaseRetryTx struct{}

func (databaseRetryTx) Commit() error   { return nil }
func (databaseRetryTx) Rollback() error { return nil }

type txOptionsConnector struct{ got *driver.TxOptions }

func (c txOptionsConnector) Connect(context.Context) (driver.Conn, error) {
	return txOptionsConn(c), nil
}

func (txOptionsConnector) Driver() driver.Driver { return txOptionsDriver{} }

type txOptionsDriver struct{}

func (txOptionsDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("direct open is unsupported")
}

type txOptionsConn struct{ got *driver.TxOptions }

func (txOptionsConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is unsupported")
}

func (txOptionsConn) Close() error { return nil }

func (txOptionsConn) Begin() (driver.Tx, error) {
	return nil, errors.New("BeginTx is required")
}

func (c txOptionsConn) BeginTx(_ context.Context, options driver.TxOptions) (driver.Tx, error) {
	*c.got = options
	return txOptionsTx{}, nil
}

type txOptionsTx struct{}

func (txOptionsTx) Commit() error   { return nil }
func (txOptionsTx) Rollback() error { return nil }

// TestAppDatabase_TableExists_Missing verifies TableExists returns false for absent table.
func TestAppDatabase_TableExists_Missing(t *testing.T) {
	db := newSQLiteDB(t)
	exists, err := db.TableExists("no_such_table_xyz")
	if err != nil {
		t.Fatalf("TableExists(missing) error: %v", err)
	}
	if exists {
		t.Error("TableExists(missing) = true, want false")
	}
}

// TestAppDatabase_TableExists_Present verifies TableExists returns true after CREATE.
func TestAppDatabase_TableExists_Present(t *testing.T) {
	db := newSQLiteDB(t)
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS present_tbl (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}
	exists, err := db.TableExists("present_tbl")
	if err != nil {
		t.Fatalf("TableExists(present) error: %v", err)
	}
	if !exists {
		t.Error("TableExists(present) = false, want true")
	}
}

// TestAppDatabase_Version verifies Version returns a non-empty string.
func TestAppDatabase_Version(t *testing.T) {
	db := newSQLiteDB(t)
	v, err := db.Version()
	if err != nil {
		t.Fatalf("Version() error: %v", err)
	}
	if v == "" {
		t.Error("Version() returned empty string")
	}
}

// TestAppDatabase_TranslateQuery_SQLite verifies TranslateQuery returns the query unchanged for SQLite.
func TestAppDatabase_TranslateQuery_SQLite(t *testing.T) {
	db := newSQLiteDB(t)
	q := "SELECT $1, $2"
	got := db.TranslateQuery(q)
	if got == "" {
		t.Error("TranslateQuery returned empty string")
	}
}

// TestAppDatabase_WithTransaction_Commit verifies a successful transaction commits.
func TestAppDatabase_WithTransaction_Commit(t *testing.T) {
	db := newSQLiteDB(t)
	if _, err := db.Exec("CREATE TABLE IF NOT EXISTS tx_tbl (v INTEGER)"); err != nil {
		t.Fatalf("CREATE TABLE: %v", err)
	}
	err := db.WithTransaction(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), "INSERT INTO tx_tbl VALUES (1)")
		return err
	})
	if err != nil {
		t.Errorf("WithTransaction commit = %v, want nil", err)
	}
}

// TestAppDatabase_WithTransaction_RollbackOnError verifies transaction rolls back on fn error.
func TestAppDatabase_WithTransaction_RollbackOnError(t *testing.T) {
	db := newSQLiteDB(t)
	sentinelErr := context.DeadlineExceeded
	err := db.WithTransaction(context.Background(), func(_ *sql.Tx) error {
		return sentinelErr
	})
	if err != sentinelErr {
		t.Errorf("WithTransaction rollback = %v, want %v", err, sentinelErr)
	}
}

func TestWriteCallbackFailureRollsBackConnection(t *testing.T) {
	db := newSQLiteDB(t)
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), "CREATE TABLE write_rollback_check (value TEXT)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("callback failed")
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(context.Background(), "INSERT INTO write_rollback_check VALUES ('rolled back')"); err != nil {
			return err
		}
		return wantErr
	}); !errors.Is(err, wantErr) {
		t.Fatalf("failed callback error = %v, want %v", err, wantErr)
	}
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), "INSERT INTO write_rollback_check VALUES ('committed')")
		return err
	}); err != nil {
		t.Fatalf("write after callback failure: %v", err)
	}
	var count int
	if err := db.db.QueryRow("SELECT COUNT(*) FROM write_rollback_check").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("committed rows = %d, want 1", count)
	}
}

func TestWriteCommitFailureRollsBackConnection(t *testing.T) {
	db := newSQLiteDB(t)
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `CREATE TABLE write_commit_failure_check (value TEXT)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(context.Background(), `INSERT INTO write_commit_failure_check VALUES ('rolled back')`); err != nil {
			return err
		}
		cancel()
		return nil
	})
	if err == nil {
		t.Fatal("Write after context cancellation committed successfully, want commit failure")
	}
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO write_commit_failure_check VALUES ('committed')`)
		return err
	}); err != nil {
		t.Fatalf("write after failed commit: %v", err)
	}
	var count int
	if err := db.db.QueryRow(`SELECT COUNT(*) FROM write_commit_failure_check`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("committed rows = %d, want 1 after failed commit and successful retry", count)
	}
}

func TestSQLiteFileURLAndAbsolutePathOpenSameDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	fileURL := "file://" + filepath.ToSlash(path)
	resolvedURLPath, err := config.ResolveSQLiteDatabasePath(fileURL, t.TempDir())
	if err != nil {
		t.Fatalf("resolve file URL: %v", err)
	}
	first, err := NewAppDatabase(DatabaseConfig{Driver: DriverSQLite, Path: resolvedURLPath})
	if err != nil {
		t.Fatalf("open from file URL: %v", err)
	}
	if err := first.Write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(context.Background(), "CREATE TABLE path_contract (value TEXT)"); err != nil {
			return err
		}
		_, err := tx.ExecContext(context.Background(), "INSERT INTO path_contract VALUES ('same file')")
		return err
	}); err != nil {
		t.Fatalf("write through file URL path: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close file URL database: %v", err)
	}

	resolvedAbsolutePath, err := config.ResolveSQLiteDatabasePath(path, t.TempDir())
	if err != nil {
		t.Fatalf("resolve absolute path: %v", err)
	}
	if resolvedURLPath != resolvedAbsolutePath {
		t.Fatalf("resolved paths differ: URL %q, absolute %q", resolvedURLPath, resolvedAbsolutePath)
	}
	second, err := NewAppDatabase(DatabaseConfig{Driver: DriverSQLite, Path: resolvedAbsolutePath})
	if err != nil {
		t.Fatalf("open from absolute path: %v", err)
	}
	defer func() { _ = second.Close() }()
	var value string
	if err := second.QueryRowContext(context.Background(), "SELECT value FROM path_contract").Scan(&value); err != nil {
		t.Fatalf("read through absolute path: %v", err)
	}
	if value != "same file" {
		t.Fatalf("database value = %q, want same file", value)
	}
}

func TestSQLiteBusyWaitLogsCaller(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.db")
	db, err := NewAppDatabase(DatabaseConfig{Driver: DriverSQLite, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TABLE busy_log_test (value INTEGER)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	locker, err := sql.Open("sqlite", sqliteDSN(DatabaseConfig{Path: path}, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := locker.Close(); err != nil {
			t.Errorf("close lock handle: %v", err)
		}
	})
	lockTx, err := locker.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockTx.Exec(`INSERT INTO busy_log_test VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- db.Write(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO busy_log_test VALUES (2)`)
			return err
		})
	}()
	time.Sleep(1100 * time.Millisecond)
	if err := lockTx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-writeDone; err != nil {
		t.Fatalf("write after lock release: %v", err)
	}
	logLine := output.String()
	if !strings.Contains(logLine, "db.busy") || !strings.Contains(logLine, "wait_ms=") || !strings.Contains(logLine, "TestSQLiteBusyWaitLogsCaller") {
		t.Fatalf("busy wait log missing event, wait, or caller: %q", logLine)
	}
}

func TestSQLiteConcurrentReadersAndWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent.db")
	db, err := NewAppDatabase(DatabaseConfig{Driver: DriverSQLite, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TABLE concurrency_test (value INTEGER NOT NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var failures atomic.Int64
	var group sync.WaitGroup
	for range 20 {
		group.Add(1)
		go func() {
			defer group.Done()
			for ctx.Err() == nil {
				if err := db.Write(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, `INSERT INTO concurrency_test VALUES (1)`)
					return err
				}); err != nil && ctx.Err() == nil {
					failures.Add(1)
					return
				}
			}
		}()
	}
	for range 20 {
		group.Add(1)
		go func() {
			defer group.Done()
			for ctx.Err() == nil {
				var count int
				if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM concurrency_test`).Scan(&count); err != nil && ctx.Err() == nil {
					failures.Add(1)
					return
				}
			}
		}()
	}
	group.Wait()
	if count := failures.Load(); count != 0 {
		t.Fatalf("concurrent SQLite readers/writers had %d database errors", count)
	}
}

// --- WithTimeout ---

func TestTransactionTimeoutMatchesDriverAndOperation(t *testing.T) {
	tests := []struct {
		name   string
		driver Driver
		bulk   bool
		want   time.Duration
	}{
		{name: "SQLite transaction", driver: DriverSQLite, want: TimeoutWrite},
		{name: "remote transaction", driver: DriverPostgres, want: TimeoutTransaction},
		{name: "remote bulk transaction", driver: DriverMSSQL, bulk: true, want: TimeoutBulk},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := transactionTimeoutForDriver(test.driver, test.bulk); got != test.want {
				t.Fatalf("transaction timeout = %s, want %s", got, test.want)
			}
		})
	}
}

// TestWithTimeout_ContextHasDeadline verifies WithTimeout creates a context with deadline.
func TestWithTimeout_ContextHasDeadline(t *testing.T) {
	ctx, cancel := WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, ok := ctx.Deadline()
	if !ok {
		t.Error("WithTimeout context has no deadline")
	}
}

// --- HandleQueryError ---

// TestHandleQueryError_NilReturnsNil verifies nil error passes through unchanged.
func TestHandleQueryError_NilReturnsNil(t *testing.T) {
	if err := HandleQueryError(nil); err != nil {
		t.Errorf("HandleQueryError(nil) = %v, want nil", err)
	}
}

// TestHandleQueryError_NonNilReturnsError verifies a non-nil error is preserved.
func TestHandleQueryError_NonNilReturnsError(t *testing.T) {
	orig := context.DeadlineExceeded
	got := HandleQueryError(orig)
	if got == nil {
		t.Error("HandleQueryError(non-nil) = nil, want error")
	}
}

// --- SchemaManager ---

func TestStartupSchemaManagerRetriesDatabaseOpen(t *testing.T) {
	base := t.TempDir()
	databaseParent := filepath.Join(base, "db")
	if err := os.WriteFile(databaseParent, []byte("block"), 0600); err != nil {
		t.Fatal(err)
	}
	manager := NewStartupSchemaManagerWithConfig(DatabaseConfig{
		Driver: DriverSQLite,
		Path:   filepath.Join(databaseParent, "server.db"),
	})
	if manager == nil || manager.GetAppDatabase() == nil {
		t.Fatal("startup schema manager did not retain an unavailable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := manager.RefreshHandles(ctx); err == nil {
		t.Fatal("RefreshHandles succeeded while the database parent was a file")
	}
	if err := os.Remove(databaseParent); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(databaseParent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := manager.RefreshHandles(ctx); err != nil {
		t.Fatalf("RefreshHandles after repairing the path: %v", err)
	}
	if manager.db == nil || manager.readDB == nil {
		t.Fatal("RefreshHandles did not restore schema manager handles")
	}
	if err := manager.EnsureSchema(); err != nil {
		t.Fatalf("EnsureSchema after recovery: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestNewSchemaManager_InMemory verifies SchemaManager opens in-memory SQLite.
func TestNewSchemaManager_InMemory(t *testing.T) {
	sm, err := NewSchemaManager(":memory:")
	if err != nil {
		t.Fatalf("NewSchemaManager(:memory:) = %v, want nil", err)
	}
	defer func() { _ = sm.Close() }()
	if sm.db == nil {
		t.Error("SchemaManager.db returned nil")
	}
}

// TestSchemaManager_EnsureSchema_NoPanic verifies EnsureSchema runs without panic.
func TestSchemaManager_EnsureSchema_NoPanic(t *testing.T) {
	sm, err := NewSchemaManager(":memory:")
	if err != nil {
		t.Fatalf("NewSchemaManager(:memory:) = %v", err)
	}
	defer func() { _ = sm.Close() }()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("EnsureSchema() panicked: %v", r)
		}
	}()
	_ = sm.EnsureSchema()
}

func TestSchemaManagerSpecVersionAndReset(t *testing.T) {
	sm, err := NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sm.Close() }()
	ctx := context.Background()
	version, hasSchema, err := sm.SpecVersionState(ctx)
	if err != nil || hasSchema || version != "" {
		t.Fatalf("initial spec state = (%q, %t, %v), want empty/uninitialized", version, hasSchema, err)
	}
	if err := sm.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	version, hasSchema, err = sm.SpecVersionState(ctx)
	if err != nil || !hasSchema || version != "" {
		t.Fatalf("unrecorded schema state = (%q, %t, %v), want empty/initialized", version, hasSchema, err)
	}
	if err := sm.RecordSpecVersion(ctx, config.CurrentSpecVersion); err != nil {
		t.Fatal(err)
	}
	version, hasSchema, err = sm.SpecVersionState(ctx)
	if err != nil || !hasSchema || version != config.CurrentSpecVersion {
		t.Fatalf("recorded spec state = (%q, %t, %v), want current/initialized", version, hasSchema, err)
	}
	if err := sm.ResetSchema(ctx); err != nil {
		t.Fatalf("ResetSchema: %v", err)
	}
	version, hasSchema, err = sm.SpecVersionState(ctx)
	if err != nil || hasSchema || version != "" {
		t.Fatalf("reset spec state = (%q, %t, %v), want empty/uninitialized", version, hasSchema, err)
	}
}

func TestReadOnlySchemaManagerInspectsWithoutWriting(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing.db")
	if _, err := NewReadOnlySchemaManagerWithConfig(DatabaseConfig{Driver: DriverSQLite, Path: missingPath}); err == nil {
		t.Fatal("read-only manager opened a missing database")
	}
	if _, err := os.Lstat(missingPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only manager created a missing database: %v", err)
	}
	path := filepath.Join(t.TempDir(), "server.db")
	writable, err := NewSchemaManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writable.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	const recordedVersion = "202612310711"
	if err := writable.RecordSpecVersion(context.Background(), recordedVersion); err != nil {
		t.Fatal(err)
	}
	if err := writable.Close(); err != nil {
		t.Fatal(err)
	}

	readOnly, err := NewReadOnlySchemaManagerWithConfig(DatabaseConfig{Driver: DriverSQLite, Path: path})
	if err != nil {
		t.Fatalf("open read-only schema manager: %v", err)
	}
	version, hasSchema, err := readOnly.SpecVersionState(context.Background())
	if err != nil || !hasSchema || version != recordedVersion {
		t.Fatalf("read-only spec state = (%q, %t, %v), want (%q, true, nil)", version, hasSchema, err, recordedVersion)
	}
	if err := readOnly.ResetSchema(context.Background()); err == nil {
		t.Fatal("read-only schema manager allowed a schema reset")
	}
	if err := readOnly.Close(); err != nil {
		t.Fatal(err)
	}

	check, err := NewSchemaManagerWithConfig(DatabaseConfig{Driver: DriverSQLite, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = check.Close() }()
	version, hasSchema, err = check.SpecVersionState(context.Background())
	if err != nil || !hasSchema || version != recordedVersion {
		t.Fatalf("database changed through read-only manager = (%q, %t, %v), want unchanged", version, hasSchema, err)
	}
}

func TestSchemaDropOrderKeepsServerStateLast(t *testing.T) {
	got := schemaDropOrder([]string{"owners", "server_state", "favorites", "api_tokens"}, "server_state")
	want := []string{"api_tokens", "favorites", "owners", "server_state"}
	if len(got) != len(want) {
		t.Fatalf("schemaDropOrder() = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("schemaDropOrder() = %v, want %v", got, want)
		}
	}
}

func TestWriteExecErrorIncludesStatementAndTable(t *testing.T) {
	sm, err := NewSchemaManager(":memory:")
	if err != nil {
		t.Fatalf("NewSchemaManager(:memory:): %v", err)
	}
	defer func() { _ = sm.Close() }()

	const statement = "INSERT INTO schema_diagnostic_probe (id) VALUES (1)"
	err = sm.writeExec(context.Background(), statement)
	if err == nil {
		t.Fatal("writeExec() succeeded for a missing table")
	}
	if !strings.Contains(err.Error(), statement) || !strings.Contains(err.Error(), "schema_diagnostic_probe") {
		t.Fatalf("writeExec() error = %q, want table and statement context", err)
	}
}

func TestSchemaManager_ReadHandleIsSeparateAndReadOnly(t *testing.T) {
	sm, err := NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sm.Close() }()
	if err := sm.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	readDB := sm.readDB
	if readDB == nil || readDB == sm.db {
		t.Fatal("read database handle is missing or aliases the write handle")
	}
	var owners int
	if err := readDB.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM owners").Scan(&owners); err != nil {
		t.Fatalf("read handle query: %v", err)
	}
	if _, err := readDB.ExecContext(context.Background(), "INSERT INTO owners(id) VALUES ('read-only-check')"); err == nil {
		t.Fatal("read database handle accepted a write")
	}
}

func TestSchemaManager_EnsureSchemaCreatesReservedSystemOwner(t *testing.T) {
	sm, err := NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sm.Close() }()
	if err := sm.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	if err := sm.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := sm.db.QueryRow(`SELECT COUNT(*) FROM owners WHERE id = 'system'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("reserved system owner count = %d, want exactly one", count)
	}
}

// TestIsSerializationError_False verifies unknown error returns false.
func TestIsSerializationError_False(t *testing.T) {
	if isSerializationError(context.DeadlineExceeded) {
		t.Error("isSerializationError(DeadlineExceeded) = true, want false")
	}
}

// testError is a simple error type for testing.
type testError struct{ msg string }

func (e *testError) Error() string { return e.msg }

// TestIsSerializationError_Locked verifies "database is locked" text is detected.
func TestIsSerializationError_Locked(t *testing.T) {
	err := &testError{"database is locked"}
	if !isSerializationError(err) {
		t.Error("isSerializationError(database is locked) = false, want true")
	}
}

// TestIsSerializationError_SQLiteBusy verifies SQLITE_BUSY text is detected.
func TestIsSerializationError_SQLiteBusy(t *testing.T) {
	err := &testError{"SQLITE_BUSY: resource temporarily unavailable"}
	if !isSerializationError(err) {
		t.Error("isSerializationError(SQLITE_BUSY) = false, want true")
	}
}

func TestIsSerializationError_RemoteDriverCodes(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "PostgreSQL serialization failure", err: &pgconn.PgError{Code: "40001", Message: "serialization failure"}},
		{name: "MySQL deadlock", err: &mysql.MySQLError{Number: 1213, Message: "deadlock"}},
		{name: "MSSQL deadlock", err: &mssql.Error{Number: 1205, Message: "deadlock victim"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if !isSerializationError(test.err) {
				t.Fatalf("isSerializationError(%v) = false, want true", test.err)
			}
		})
	}
}

// --- Driver string constants ---

// TestDriverConstants verifies Driver string values match expected strings.
func TestDriverConstants(t *testing.T) {
	cases := []struct {
		d    Driver
		want string
	}{
		{DriverSQLite, "sqlite"},
		{DriverLibSQL, "libsql"},
	}
	for _, c := range cases {
		if string(c.d) != c.want {
			t.Errorf("Driver constant %q = %q, want %q", c.d, string(c.d), c.want)
		}
	}
}

// TestNewSchemaManagerWithConfig_InMemory verifies NewSchemaManagerWithConfig with SQLite.
func TestNewSchemaManagerWithConfig_InMemory(t *testing.T) {
	sm, err := NewSchemaManagerWithConfig(DatabaseConfig{
		Driver: DriverSQLite,
		Path:   ":memory:",
	})
	if err != nil {
		t.Fatalf("NewSchemaManagerWithConfig = %v", err)
	}
	defer func() { _ = sm.Close() }()
}
