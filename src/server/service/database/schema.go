// SPDX-License-Identifier: MIT
// AI.md PART 10: Database - Schema Management
// Per PART 10: "ALL apps use CREATE TABLE IF NOT EXISTS for self-creating schema"
// Per PART 10: "No migrations table | Keep it simple"
package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/server/service/logging"
	mysql "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"
)

// SchemaManager handles database schema creation per AI.md PART 10
// Uses CREATE TABLE IF NOT EXISTS - no migrations tracking table
// Supports SQLite (local) and libsql/Turso (remote) backends per AI.md PART 3
type SchemaManager struct {
	db     *sql.DB
	readDB *sql.DB
	appDB  *AppDatabase
	dbPath string
	driver Driver
}

// NewStartupSchemaManagerWithConfig retains the configured database target
// when it is unavailable so the server can start in maintenance and retry it.
func NewStartupSchemaManagerWithConfig(cfg DatabaseConfig) *SchemaManager {
	manager, err := NewSchemaManagerWithConfig(cfg)
	if err == nil {
		return manager
	}
	return &SchemaManager{
		appDB:  &AppDatabase{connectMu: &sync.Mutex{}, driver: normalizeDriver(cfg.Driver), config: cfg},
		dbPath: cfg.Path,
		driver: normalizeDriver(cfg.Driver),
	}
}

// RefreshHandles reconnects an unavailable startup database and updates the
// schema manager's raw handles before schema creation is retried.
func (sm *SchemaManager) RefreshHandles(ctx context.Context) error {
	if sm == nil || sm.appDB == nil {
		return errors.New("database manager is unavailable")
	}
	if err := sm.appDB.PingContext(ctx); err != nil {
		return err
	}
	sm.db = sm.appDB.db
	sm.readDB = sm.appDB.readDB
	return nil
}

func (sm *SchemaManager) writeExec(ctx context.Context, query string, args ...any) error {
	return sm.appDB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("execute database statement %q: %w", query, err)
		}
		return nil
	})
}

// NewSchemaManager creates a new schema manager for SQLite (backward compatibility)
func NewSchemaManager(dbPath string) (*SchemaManager, error) {
	// Ensure directory exists
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create database directory: %w", err)
	}

	appDB, err := NewAppDatabase(DatabaseConfig{Driver: DriverSQLite, Path: dbPath})
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	return &SchemaManager{db: appDB.db, readDB: appDB.readDB, appDB: appDB, dbPath: dbPath, driver: DriverSQLite}, nil
}

// NewSchemaManagerWithConfig creates a schema manager using DatabaseConfig
// Supports SQLite and libsql/Turso per AI.md PART 10
func NewSchemaManagerWithConfig(cfg DatabaseConfig) (*SchemaManager, error) {
	appDB, err := NewAppDatabase(cfg)
	if err != nil {
		return nil, err
	}

	readDB := appDB.readDB
	if readDB == nil {
		_ = appDB.Close()
		return nil, fmt.Errorf("database read handle is unavailable")
	}
	return &SchemaManager{db: appDB.db, readDB: readDB, appDB: appDB, dbPath: cfg.Path, driver: appDB.Driver()}, nil
}

// NewReadOnlySchemaManagerWithConfig opens only handles used to inspect the
// existing schema and version without creating local database or mirror files.
func NewReadOnlySchemaManagerWithConfig(cfg DatabaseConfig) (*SchemaManager, error) {
	driver := normalizeDriver(cfg.Driver)
	if driver == DriverSQLite && cfg.Path != ":memory:" {
		appDB, err := OpenReadOnlySQLite(cfg.Path)
		if err != nil {
			return nil, err
		}
		return &SchemaManager{db: appDB.db, readDB: appDB.db, appDB: appDB, dbPath: cfg.Path, driver: driver}, nil
	}
	db, readDB, err := openDatabaseHandles(cfg, driver)
	if err != nil {
		return nil, err
	}
	configureDatabasePools(db, readDB, driver, cfg.Pool)
	ctx, cancel := context.WithCancel(context.Background())
	appDB := &AppDatabase{
		connectMu: &sync.Mutex{},
		db:        db,
		readDB:    readDB,
		driver:    driver,
		config:    cfg,
		ctx:       ctx,
		cancel:    cancel,
	}
	return &SchemaManager{db: db, readDB: readDB, appDB: appDB, dbPath: cfg.Path, driver: driver}, nil
}

// EnsureSchema creates all required tables if they don't exist
// Per AI.md PART 10: Idempotent, safe to run multiple times
func (sm *SchemaManager) EnsureSchema() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	indexes, err := sm.ensureTables(ctx)
	if err != nil {
		return err
	}
	if err := sm.writeExec(ctx, `INSERT OR IGNORE INTO owners(id) VALUES ('system')`); err != nil {
		return fmt.Errorf("create reserved system owner: %w", err)
	}
	if err := sm.ensureSchemaIndexes(ctx, indexes); err != nil {
		return err
	}
	sm.initializeSchemaReadCache(ctx)
	return nil
}

func (sm *SchemaManager) SpecVersionState(ctx context.Context) (string, bool, error) {
	if sm == nil || sm.db == nil {
		return "", false, fmt.Errorf("database manager is unavailable")
	}
	table := mapDatabaseName("server_state", sm.driver)
	hasStateTable, err := sm.tableExists(ctx, table)
	if err != nil {
		return "", false, err
	}
	hasSchema := hasStateTable
	if !hasSchema {
		for _, tableName := range sm.schemaTableNames() {
			exists, checkErr := sm.tableExists(ctx, tableName)
			if checkErr != nil {
				return "", false, checkErr
			}
			if exists {
				hasSchema = true
				break
			}
		}
	}
	if !hasStateTable {
		return "", hasSchema, nil
	}
	var version string
	err = sm.db.QueryRowContext(ctx, "SELECT value FROM "+table+" WHERE key = ?", "spec_version").Scan(&version)
	if err == sql.ErrNoRows {
		return "", true, nil
	}
	if err != nil {
		return "", true, fmt.Errorf("read database spec version: %w", err)
	}
	return strings.TrimSpace(version), true, nil
}

func (sm *SchemaManager) RecordSpecVersion(ctx context.Context, version string) error {
	if strings.TrimSpace(version) == "" {
		return fmt.Errorf("spec version is empty")
	}
	table := mapDatabaseName("server_state", sm.driver)
	return sm.appDB.Write(ctx, func(tx *sql.Tx) error {
		var recorded string
		err := tx.QueryRowContext(ctx, "SELECT value FROM "+table+" WHERE key = ?", "spec_version").Scan(&recorded)
		if err == sql.ErrNoRows {
			_, insertErr := tx.ExecContext(ctx, "INSERT INTO "+table+" (key, value, updated_at) VALUES (?, ?, CURRENT_TIMESTAMP)", "spec_version", version)
			return insertErr
		}
		if err != nil {
			return fmt.Errorf("read recorded spec version: %w", err)
		}
		if recorded == version {
			return nil
		}
		_, err = tx.ExecContext(ctx, "UPDATE "+table+" SET value = ?, updated_at = CURRENT_TIMESTAMP WHERE key = ?", version, "spec_version")
		return err
	})
}

func (sm *SchemaManager) ResetSchema(ctx context.Context) error {
	if sm == nil || sm.appDB == nil {
		return fmt.Errorf("database manager is unavailable")
	}
	tables := schemaDropOrder(sm.schemaTableNames(), mapDatabaseName("server_state", sm.driver))
	return sm.appDB.Write(ctx, func(tx *sql.Tx) error {
		for _, table := range tables {
			if _, err := tx.ExecContext(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
				return fmt.Errorf("reset database table %s: %w", table, err)
			}
		}
		return nil
	})
}

func schemaDropOrder(tables []string, finalTable string) []string {
	ordered := make([]string, 0, len(tables))
	hasFinalTable := false
	for index := len(tables) - 1; index >= 0; index-- {
		if tables[index] == finalTable {
			hasFinalTable = true
			continue
		}
		ordered = append(ordered, tables[index])
	}
	if hasFinalTable {
		ordered = append(ordered, finalTable)
	}
	return ordered
}

func (sm *SchemaManager) schemaTableNames() []string {
	var tables []string
	for _, statement := range sm.getTablesDDL() {
		fields := strings.Fields(statement)
		if len(fields) < 6 || !strings.EqualFold(fields[0], "CREATE") || !strings.EqualFold(fields[1], "TABLE") {
			continue
		}
		for index := 2; index < len(fields); index++ {
			if strings.EqualFold(fields[index], "EXISTS") && index+1 < len(fields) {
				name := strings.Trim(fields[index+1], "\"'`[]")
				tables = append(tables, name)
				break
			}
		}
	}
	return tables
}

func (sm *SchemaManager) tableExists(ctx context.Context, table string) (bool, error) {
	var query string
	switch sm.driver {
	case DriverPostgres:
		query = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = ?"
	case DriverMySQL:
		query = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?"
	case DriverMSSQL:
		query = "SELECT COUNT(*) FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = SCHEMA_NAME() AND TABLE_NAME = ?"
	default:
		query = "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?"
	}
	var count int
	if err := sm.db.QueryRowContext(ctx, query, table).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func (sm *SchemaManager) ensureTables(ctx context.Context) ([]string, error) {
	// Get tables DDL for the current driver
	tables := sm.getTablesDDL()
	var deferredIndexes []string

	// Execute all table creation statements
	for _, ddl := range tables {
		if isCreateIndexStatement(ddl) {
			deferredIndexes = append(deferredIndexes, ddl)
			continue
		}
		if err := sm.writeExec(ctx, ddl); err != nil {
			return nil, fmt.Errorf("failed to create schema object %q: %w", ddl, err)
		}
	}
	return deferredIndexes, nil
}

func (sm *SchemaManager) ensureSchemaIndexes(ctx context.Context, indexes []string) error {
	for _, ddl := range indexes {
		if err := sm.writeExec(ctx, ddl); err != nil {
			if isIndexExistsError(err) {
				continue
			}
			return fmt.Errorf("create schema index %q: %w", ddl, err)
		}
	}
	return nil
}

func isCreateIndexStatement(statement string) bool {
	statement = strings.Join(strings.Fields(strings.ToUpper(strings.TrimSpace(statement))), " ")
	return strings.HasPrefix(statement, "CREATE INDEX") || strings.HasPrefix(statement, "CREATE UNIQUE INDEX") || strings.HasPrefix(statement, "IF NOT EXISTS (SELECT 1 FROM SYS.INDEXES")
}

func (sm *SchemaManager) initializeSchemaReadCache(ctx context.Context) {
	if sm.appDB.cache != nil {
		cacheCtx, cacheCancel := context.WithTimeout(ctx, TimeoutBulk)
		if err := sm.appDB.SyncReadCache(cacheCtx); err != nil {
			if clearErr := sm.appDB.InvalidateReadCache(cacheCtx); clearErr != nil {
				log.Printf("[WARN] initial SQLite read-cache sync failed and cache invalidation also failed")
			} else {
				log.Printf("[WARN] initial SQLite read-cache sync failed; cache was cleared")
			}
		}
		cacheCancel()
		sm.appDB.EnableReadCacheWrites()
	}
}

func (sm *SchemaManager) auditTableName() string {
	return mapDatabaseName("audit_log", sm.driver)
}

func (sm *SchemaManager) InsertAuditMirror(ctx context.Context, entry logging.AuditEntry) error {
	if ctx == nil {
		ctx = context.Background()
	}
	writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	details := make(map[string]interface{}, len(entry.Details)+1)
	for key, value := range entry.Details {
		details[key] = value
	}
	details["audit_id"] = entry.ID
	encodedDetails, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode audit mirror details: %w", err)
	}
	timestamp, err := time.Parse("2006-01-02T15:04:05.000Z", entry.Time)
	if err != nil {
		return fmt.Errorf("parse audit mirror timestamp: %w", err)
	}
	success := 0
	if entry.Result == "success" {
		success = 1
	}
	var targetType, targetID, actorIP any
	if entry.Target != nil {
		targetType, targetID = entry.Target.Type, entry.Target.ID
	}
	if entry.Actor.IP != "" {
		actorIP = entry.Actor.IP
	}
	query := "INSERT INTO " + sm.auditTableName() + " (timestamp, level, category, action, actor_ip, target_type, target_id, details, success) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)"
	if err := sm.writeExec(writeCtx, query, timestamp.Unix(), entry.Severity, entry.Category, entry.Event, actorIP, targetType, targetID, string(encodedDetails), success); err != nil {
		return fmt.Errorf("insert audit mirror: %w", err)
	}
	return nil
}

func (sm *SchemaManager) getTablesDDL() []string {
	statements := sm.getSQLiteDDL()
	ownerTable := -1
	for index, statement := range statements {
		if strings.Contains(strings.ToLower(statement), "create table if not exists owners (") {
			ownerTable = index
			break
		}
	}
	if ownerTable > 0 {
		owners := statements[ownerTable]
		copy(statements[1:ownerTable+1], statements[:ownerTable])
		statements[0] = owners
	}
	for index := range statements {
		statements[index] = translateDatabaseQuery(statements[index], sm.driver)
	}
	return statements
}

// sqliteSchemaDDL defines the SQLite/libsql schema without deleting existing data.
var sqliteSchemaDDL = []string{
	`CREATE TABLE IF NOT EXISTS owners (
			id TEXT PRIMARY KEY,
			created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			last_seen_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now'))
		)`,

	`CREATE TABLE IF NOT EXISTS rate_limits (
			key TEXT PRIMARY KEY,
			count INTEGER NOT NULL DEFAULT 1,
			prev_count INTEGER NOT NULL DEFAULT 0,
			window_start INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			updated_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now'))
		)`,
	`CREATE INDEX IF NOT EXISTS idx_rate_limits_window ON rate_limits(window_start)`,
	`CREATE TABLE IF NOT EXISTS ip_blocks (
			ip TEXT PRIMARY KEY,
			reason TEXT NOT NULL,
			blocked_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL,
			offense_count INTEGER NOT NULL DEFAULT 1,
			auto_blocked INTEGER NOT NULL DEFAULT 1
		)`,
	`CREATE INDEX IF NOT EXISTS idx_ip_blocks_expires_at ON ip_blocks(expires_at)`,
	// Audit log table for tracking actions
	`CREATE TABLE IF NOT EXISTS audit_log (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
			level TEXT NOT NULL DEFAULT 'info',
			category TEXT NOT NULL DEFAULT 'system',
			action TEXT NOT NULL,
			actor_ip TEXT,
			target_type TEXT,
			target_id TEXT,
			details TEXT,
			success INTEGER NOT NULL DEFAULT 1
		)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_timestamp ON audit_log(timestamp)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_category ON audit_log(category)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_actor_ip ON audit_log(actor_ip)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_target ON audit_log(target_type, target_id)`,
	`CREATE TABLE IF NOT EXISTS server_state (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,

	// Settings table for runtime config
	`CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value TEXT,
			type TEXT DEFAULT 'string',
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_by TEXT
		)`,

	// Scheduler task state per AI.md PART 10 / PART 18.
	`CREATE TABLE IF NOT EXISTS scheduler_tasks (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			schedule TEXT NOT NULL,
			last_run INTEGER,
			last_status TEXT,
			last_error TEXT,
			next_run INTEGER,
			run_count INTEGER NOT NULL DEFAULT 0,
			fail_count INTEGER NOT NULL DEFAULT 0,
			locked_by TEXT,
			locked_at INTEGER
		)`,

	// Scheduler execution history per AI.md PART 10 / PART 18.
	`CREATE TABLE IF NOT EXISTS scheduler_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id TEXT NOT NULL REFERENCES scheduler_tasks(id),
			started_at INTEGER NOT NULL,
			finished_at INTEGER,
			status TEXT NOT NULL,
			error TEXT,
			duration_ms INTEGER
		)`,
	`CREATE INDEX IF NOT EXISTS idx_scheduler_history_task ON scheduler_history(task_id)`,
	`CREATE INDEX IF NOT EXISTS idx_scheduler_history_started ON scheduler_history(started_at)`,
	`CREATE TABLE IF NOT EXISTS update_check_state (
			id TEXT PRIMARY KEY,
			channel TEXT NOT NULL,
			current_version TEXT NOT NULL,
			latest_version TEXT NOT NULL,
			available INTEGER NOT NULL,
			checked_at INTEGER NOT NULL
		)`,

	// App secrets table per AI.md PART 11
	// Stores installation_secret, cookie_signing_key, csrf_token_secret
	`CREATE TABLE IF NOT EXISTS app_secrets (
			name TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_app_secrets_name ON app_secrets(name)`,
	`CREATE TABLE IF NOT EXISTS token_view_nonces (
			nonce TEXT PRIMARY KEY,
			expires_at INTEGER NOT NULL
		)`,
	// Remote snapshot restore uses this lease to pause ordinary writes while
	// it copies the archive in bounded transactions.
	`CREATE TABLE IF NOT EXISTS restore_seed_locks (
			lock_id TEXT PRIMARY KEY,
			lease_until DATETIME NOT NULL
		)`,
	`CREATE TABLE IF NOT EXISTS captcha_challenges (
			id VARCHAR(32) PRIMARY KEY,
			answer_hash VARCHAR(64) NOT NULL,
			expires_at TIMESTAMP NOT NULL
		)`,
	`CREATE INDEX IF NOT EXISTS idx_captcha_challenges_expires ON captcha_challenges(expires_at)`,

	// Notifications table per AI.md PART 17
	// Stores notification center history (toast/banner are real-time only)
	`CREATE TABLE IF NOT EXISTS notifications (
			id TEXT PRIMARY KEY,
			type TEXT NOT NULL,
			title TEXT NOT NULL,
			message TEXT,
			targets INTEGER NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			read_at DATETIME,
			details TEXT
		)`,

	// PGP keypair metadata per AI.md PART 12 "GPG Keypair Management".
	// The keys themselves live on disk under {config_dir}/security/; this
	// table stores only metadata. Single logical row (id=1).
	`CREATE TABLE IF NOT EXISTS pgp_keypair (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			fingerprint TEXT NOT NULL,
			created_at DATETIME NOT NULL,
			expires_at DATETIME NOT NULL,
			last_rotated_at DATETIME,
			keyservers_published TEXT DEFAULT '[]',
			revoked INTEGER DEFAULT 0
		)`,
	`CREATE TABLE IF NOT EXISTS security_pgp_key_metadata (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			fingerprint VARCHAR(40) NOT NULL,
			created_at TIMESTAMP NOT NULL,
			expires_at TIMESTAMP,
			last_rotated_at TIMESTAMP,
			keyservers_published TEXT NOT NULL DEFAULT '[]',
			revoked BOOLEAN NOT NULL DEFAULT FALSE
		)`,

	// Security reports table per AI.md PART 11 "Security Reports —
	// Coordinated Disclosure Pipeline". Tracking metadata only; the
	// report body is encrypted at rest (PGP if a keypair exists, else
	// AES-256-GCM under security.encryption_key) and plaintext is
	// NEVER persisted. No admin web UI/API exists for this table per
	// PART 11 "Security Administration" — status/comments are set by
	// out-of-band maintainer tooling.
	`CREATE TABLE IF NOT EXISTS security_reports (
			tracking_id VARCHAR(32) PRIMARY KEY,
			id_window BIGINT NOT NULL,
			severity VARCHAR(16) NOT NULL,
			component VARCHAR(255) NOT NULL,
			status VARCHAR(16) NOT NULL DEFAULT 'received',
			body_enc BLOB NOT NULL,
			body_alg VARCHAR(16) NOT NULL,
			contact_enc BLOB NOT NULL,
			researcher_language VARCHAR(255) NOT NULL DEFAULT 'en',
			credit_pref VARCHAR(8) NOT NULL DEFAULT 'no',
			credit_name VARCHAR(100),
			researcher_comment TEXT NOT NULL DEFAULT '',
			disclosure_date DATE,
			cve_requested BOOLEAN NOT NULL DEFAULT FALSE,
			cve_id VARCHAR(32),
			token_hash VARCHAR(64) NOT NULL,
			token_last_used DATE,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			closed_at TIMESTAMP
		)`,
	`CREATE INDEX IF NOT EXISTS idx_security_reports_status ON security_reports(status, created_at)`,
	`CREATE TABLE IF NOT EXISTS security_thanks (
			tracking_id VARCHAR(32) PRIMARY KEY,
			credit VARCHAR(120) NOT NULL,
			visible BOOLEAN NOT NULL DEFAULT TRUE,
			severity VARCHAR(16) NOT NULL,
			disclosed_on DATE NOT NULL
		)`,

	// Favorites table per AI.md PART 16 progressive-enhancement rule
	// ("core functionality MUST work without JS") and PART 32's
	// cookie-vs-localStorage split (cookies are server-read/authoritative;
	// localStorage is JS-only, never load-bearing). owner_id binds each
	// favorite to its anonymous primary-token owner.
	`CREATE TABLE IF NOT EXISTS favorites (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			owner_id TEXT NOT NULL REFERENCES owners(id),
			visitor_id TEXT NOT NULL,
			url TEXT NOT NULL,
			title TEXT NOT NULL,
			description TEXT,
			thumbnail TEXT,
			preview_url TEXT,
			source TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(visitor_id, url)
		)`,

	`CREATE INDEX IF NOT EXISTS idx_favorites_visitor_id ON favorites(visitor_id)`,

	// API tokens per AI.md PART 11: token_hash stores the SHA-256 digest;
	// token_enc stores the AES-256-GCM encrypted raw owner token for reveal.
	// The operator server.operator_token is never stored in this table.
	ownerTokenTableDDL("api_tokens"),

	`CREATE TABLE IF NOT EXISTS health_stats (
			name TEXT PRIMARY KEY,
			value INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0
		)`,
	`CREATE TABLE IF NOT EXISTS health_request_buckets (
			bucket_hour INTEGER PRIMARY KEY,
			request_count INTEGER NOT NULL DEFAULT 0
		)`,
}

// getSQLiteDDL returns a copy so driver translation cannot mutate the shared schema.
func (sm *SchemaManager) getSQLiteDDL() []string {
	return append([]string(nil), sqliteSchemaDDL...)
}

// GetAppDatabase returns the transaction-aware database store for service
// layers that need the standard read/write pools.
func (sm *SchemaManager) GetAppDatabase() *AppDatabase { return sm.appDB }

// Close closes the database connection
func (sm *SchemaManager) Close() error {
	var readErr error
	if sm.appDB == nil && sm.readDB != nil && sm.readDB != sm.db {
		readErr = sm.readDB.Close()
	}
	writeErr := error(nil)
	if sm.appDB != nil {
		writeErr = sm.appDB.Close()
	} else if sm.db != nil {
		writeErr = sm.db.Close()
	}
	return errors.Join(readErr, writeErr)
}

func ownerTokenTableDDL(table string) string {
	return `CREATE TABLE IF NOT EXISTS ` + table + ` (
		id TEXT PRIMARY KEY,
		owner_id TEXT NOT NULL REFERENCES owners(id) ON DELETE CASCADE,
		kind TEXT NOT NULL CHECK (kind IN ('primary', 'linked')),
		name TEXT,
		scope TEXT NOT NULL DEFAULT 'read-write' CHECK (scope IN ('read', 'read-write', 'global')),
		token_hash TEXT NOT NULL UNIQUE,
		token_prefix TEXT NOT NULL,
		token_last4 TEXT NOT NULL,
		token_enc TEXT NOT NULL,
		created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')),
		rotated_at INTEGER,
		expires_at INTEGER,
		last_used_at INTEGER,
		revoked_at INTEGER,
		revoked_reason TEXT
	)`
}

func isIndexExistsError(err error) bool {
	if err == nil {
		return false
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) && postgresError.Code == "42P07" {
		return true
	}
	var mysqlError *mysql.MySQLError
	if errors.As(err, &mysqlError) && mysqlError.Number == 1061 {
		return true
	}
	var sqlServerError *mssql.Error
	if errors.As(err, &sqlServerError) && sqlServerError.Number == 1913 {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already exists") || strings.Contains(msg, "duplicate index")
}

// isSerializationError checks whether an error is a database serialization / lock conflict.
// Per AI.md PART 10: Used with WithSerializableRetry to retry on transient lock failures.
// Covers lock and serialization error codes from every supported driver.
func isSerializationError(err error) bool {
	if err == nil {
		return false
	}
	var postgresError *pgconn.PgError
	if errors.As(err, &postgresError) && postgresError.Code == "40001" {
		return true
	}
	var mysqlError *mysql.MySQLError
	if errors.As(err, &mysqlError) && mysqlError.Number == 1213 {
		return true
	}
	var sqlServerError *mssql.Error
	if errors.As(err, &sqlServerError) && sqlServerError.Number == 1205 {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "SQLITE_LOCKED") ||
		strings.Contains(msg, "database is locked")
}
