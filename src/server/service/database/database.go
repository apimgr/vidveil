// SPDX-License-Identifier: MIT
// AI.md PART 10: Database
package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/rand"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	// Database drivers - imported for side effects per AI.md PART 10.
	// Every supported driver must remain pure Go with CGO disabled.

	// libsql / Turso (remote SQLite)
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/microsoft/go-mssqldb"

	// SQLite (pure Go)
	_ "modernc.org/sqlite"

	"github.com/tursodatabase/libsql-client-go/libsql"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/servertiming"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/metric"
)

// Driver represents a database driver type
type Driver string

const (
	DriverSQLite   Driver = "sqlite"
	DriverLibSQL   Driver = "libsql"
	DriverPostgres Driver = "postgres"
	DriverMySQL    Driver = "mysql"
	DriverMSSQL    Driver = "mssql"
)

// ErrRestoreSeedInProgress is returned when a remote restore pauses writes.
var ErrRestoreSeedInProgress = errors.New("remote database restore seed is in progress")

// ErrDatabaseSyncInProgress identifies writes paused during a reconnect full sync.
var ErrDatabaseSyncInProgress = errors.New("database full synchronization is in progress")

const maxDatabaseWriteRetries = 5

// DatabaseConfig holds database connection configuration per AI.md PART 10.
type DatabaseConfig struct {
	Driver Driver `yaml:"driver"`
	// URL is the connection URL for a remote database.
	URL string `yaml:"url"`
	// Token is the libSQL auth token.
	Token    string `yaml:"token"`
	Host     string `yaml:"host"`
	Port     string `yaml:"port"`
	Name     string `yaml:"name"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	SSLMode  string `yaml:"sslmode"`
	SSLCA    string `yaml:"ssl_ca"`
	SSLCert  string `yaml:"ssl_cert"`
	SSLKey   string `yaml:"ssl_key"`
	// SQLite-specific
	Path        string `yaml:"path"`
	JournalMode string `yaml:"journal_mode"`
	BusyTimeout int    `yaml:"busy_timeout"`
	// Pool holds connection pool settings per AI.md PART 10 (libsql/remote;
	// SQLite uses a single writer). Zero values fall back to defaults.
	Pool  PoolConfig      `yaml:"pool"`
	Cache ReadCacheConfig `yaml:"cache"`
}

// ReadCacheConfig describes the required local SQLite mirror for remote databases.
type ReadCacheConfig struct {
	Path          string
	SyncInterval  time.Duration
	MaxAge        time.Duration
	EncryptionKey string
}

// PoolConfig holds connection pool settings per AI.md PART 10 Pool Configuration.
// MaxLifetime/MaxIdleTime accept Go duration strings (e.g. "5m", "1m").
type PoolConfig struct {
	MaxOpen     int    `yaml:"max_open"`
	MaxIdle     int    `yaml:"max_idle"`
	MaxLifetime string `yaml:"max_lifetime"`
	MaxIdleTime string `yaml:"max_idle_time"`
}

// queryTableRe extracts the target table from a SQL statement's FROM/INTO/
// UPDATE/TABLE clause for AI.md PART 20 db metric labels. Best-effort only —
// bounded cardinality (finite table names), never used for query execution.
var queryTableRe = regexp.MustCompile(`(?i)\b(?:from|into|update|table)\s+["'` + "`" + `]?([a-zA-Z_][a-zA-Z0-9_]*)`)
var queryJoinRe = regexp.MustCompile(`(?i)\bjoin\b`)
var queryAggregationRe = regexp.MustCompile(`(?i)\b(?:group\s+by|having)\b|\b(?:count|sum|avg|min|max|group_concat|string_agg|array_agg|json_arrayagg|json_objectagg|bool_and|bool_or|every|bit_and|bit_or|bit_xor|stddev(?:_pop|_samp)?|stdevp?|variance|var_(?:pop|samp)|varp|checksum_agg)\s*\(`)

var debugQueryLogging atomic.Bool

// SetDebugQueryLogging controls operator-only SQL diagnostics. Bound values
// are never logged, and SQL text passes through the shared sanitizer.
func SetDebugQueryLogging(enabled bool) {
	debugQueryLogging.Store(enabled)
}

func logDebugRowsAffected(query string, result sql.Result) {
	if !debugQueryLogging.Load() || result == nil {
		return
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return
	}
	slog.Debug("db rows affected",
		"query", logging.SanitizeLogFields(map[string]interface{}{"query": query})["query"],
		"rows", rows,
	)
}

func logDebugQueryRow(query string, started time.Time, err error) {
	if !debugQueryLogging.Load() {
		return
	}
	fields := []any{
		"query", logging.SanitizeLogFields(map[string]interface{}{"query": query})["query"],
		"duration_ms", time.Since(started).Milliseconds(),
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fields = append(fields, "error", logging.SanitizeLogFields(map[string]interface{}{"error": err.Error()})["error"])
		slog.Debug("db query failed", fields...)
		return
	}
	slog.Debug("db query", fields...)
}

// queryLabels derives the low-cardinality "operation"/"table" labels used by
// AI.md PART 20 database metrics from a raw SQL query string.
func queryLabels(query string) (operation, table string) {
	trimmed := strings.TrimSpace(query)
	fields := strings.Fields(trimmed)
	operation = "OTHER"
	if len(fields) > 0 {
		operation = strings.ToLower(fields[0])
		if operation == "with" {
			for _, field := range fields[1:] {
				candidate := strings.ToLower(strings.Trim(field, "(,;"))
				if candidate == "select" || candidate == "insert" || candidate == "update" || candidate == "delete" {
					operation = candidate
					break
				}
			}
		}
	}
	switch operation {
	case "select", "insert", "update", "delete":
	default:
		operation = "other"
	}
	table = "unknown"
	if m := queryTableRe.FindStringSubmatch(trimmed); len(m) == 2 {
		table = strings.ToLower(m[1])
	}
	return operation, table
}

func queryTimeout(query string) time.Duration {
	operation, _ := queryLabels(query)
	if operation == "select" {
		if queryAggregationRe.MatchString(query) {
			return TimeoutReport
		}
		if queryJoinRe.MatchString(query) {
			return TimeoutComplexSelect
		}
	}
	return TimeoutSimpleSelect
}

func withQueryTimeout(ctx context.Context, query string) (context.Context, context.CancelFunc, time.Duration) {
	timeout := queryTimeout(query)
	queryCtx, cancel := withDefaultTimeout(ctx, timeout)
	return queryCtx, cancel, timeout
}

// instrumentQuery records AI.md PART 20 database metrics (queries total,
// duration, errors) around a single query execution.
func instrumentQuery(query string, fn func() error) error {
	operation, table := queryLabels(query)
	start := time.Now()
	err := fn()
	if debugQueryLogging.Load() {
		fields := []any{
			"query", logging.SanitizeLogFields(map[string]interface{}{"query": query})["query"],
			"duration_ms", time.Since(start).Milliseconds(),
		}
		if err != nil {
			fields = append(fields, "error", logging.SanitizeLogFields(map[string]interface{}{"error": err.Error()})["error"])
			slog.Debug("db query failed", fields...)
		} else {
			slog.Debug("db query", fields...)
		}
	}
	metric.DBQueriesTotal.WithLabelValues(operation, table).Inc()
	metric.DBQueryDuration.WithLabelValues(operation, table).Observe(time.Since(start).Seconds())
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		metric.DBErrorsTotal.WithLabelValues(operation, classifyDBError(err)).Inc()
	}
	return err
}

type MetricsRow struct {
	row       dbstore.RowScanner
	ctx       context.Context
	query     string
	operation string
	table     string
	start     time.Time
}

type unavailableRow struct{ err error }

func (row unavailableRow) Scan(...any) error { return row.err }

type readPool struct{ db *sql.DB }

func (r readPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	queryCtx, cancel, timeout := withQueryTimeout(ctx, query)
	var rows *sql.Rows
	err := instrumentQuery(query, func() error {
		var queryErr error
		rows, queryErr = r.db.QueryContext(queryCtx, query, args...)
		return queryErr
	})
	if err != nil {
		cancel()
	} else {
		time.AfterFunc(timeout, cancel)
	}
	return rows, err
}

func (r readPool) QueryRowContext(ctx context.Context, query string, args ...any) dbstore.RowScanner {
	queryCtx, cancel, timeout := withQueryTimeout(ctx, query)
	time.AfterFunc(timeout, cancel)
	operation, table := queryLabels(query)
	return &MetricsRow{row: r.db.QueryRowContext(queryCtx, query, args...), ctx: ctx, query: query, operation: operation, table: table, start: time.Now()}
}

func (r readPool) PingContext(ctx context.Context) error {
	pingCtx, cancel := withDefaultTimeout(ctx, TimeoutSimpleSelect)
	defer cancel()
	return r.db.PingContext(pingCtx)
}

type cachedReadPool struct {
	remote *sql.DB
	cache  *readCache
}

func queryTables(query string) []string {
	matches := regexp.MustCompile(`(?i)\b(?:from|join)\s+["'`+"`"+`]?([a-zA-Z_][a-zA-Z0-9_]*)`).FindAllStringSubmatch(query, -1)
	if len(matches) == 0 {
		return nil
	}
	tables := make([]string, 0, len(matches))
	for _, match := range matches {
		tables = append(tables, strings.ToLower(match[1]))
	}
	return tables
}

func isDatabaseConnectionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) {
		return true
	}
	if err.Error() == "sql: database is closed" {
		return true
	}
	var networkError net.Error
	return errors.As(err, &networkError)
}

func (r cachedReadPool) cacheEligible(ctx context.Context, query string) bool {
	tables := queryTables(query)
	if len(tables) == 0 {
		return false
	}
	for _, table := range tables {
		if !r.cache.isUsable(ctx, table) {
			return false
		}
	}
	return true
}

func (r cachedReadPool) offlineCacheEligible(ctx context.Context, query string) bool {
	tables := queryTables(query)
	if len(tables) == 0 {
		return false
	}
	for _, table := range tables {
		if !r.cache.isSynchronized(ctx, table) {
			return false
		}
	}
	return true
}

func (r cachedReadPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	queryCtx, cancel, timeout := withQueryTimeout(ctx, query)
	var rows *sql.Rows
	err := instrumentQuery(query, func() error {
		var queryErr error
		freshCache := r.cacheEligible(queryCtx, query)
		offlineCache := r.cache.degraded.Load() && r.offlineCacheEligible(queryCtx, query)
		if freshCache || offlineCache {
			rows, queryErr = r.cache.readDB.QueryContext(queryCtx, query, args...)
			if queryErr == nil {
				metric.CacheHitsTotal.WithLabelValues("database").Inc()
				return nil
			}
			if offlineCache {
				dbstore.MarkCacheUnavailable(queryCtx)
				return queryErr
			}
		}
		metric.CacheMissesTotal.WithLabelValues("database").Inc()
		rows, queryErr = r.remote.QueryContext(queryCtx, query, args...)
		if queryErr == nil || errors.Is(queryErr, sql.ErrNoRows) {
			r.cache.remoteUp.Store(true)
			return queryErr
		}
		if isDatabaseConnectionError(queryErr) {
			r.cache.markRemoteUnavailable(queryErr)
		}
		offlineCache = r.cache.degraded.Load() && r.offlineCacheEligible(queryCtx, query)
		if !freshCache && !offlineCache {
			if queryErr != nil {
				dbstore.MarkCacheUnavailable(queryCtx)
			}
			return queryErr
		}
		rows, queryErr = r.cache.readDB.QueryContext(queryCtx, query, args...)
		if queryErr != nil {
			dbstore.MarkCacheUnavailable(queryCtx)
		}
		return queryErr
	})
	if err != nil {
		cancel()
	} else {
		time.AfterFunc(timeout, cancel)
	}
	return rows, err
}

type cacheFallbackRow struct {
	remote  *sql.DB
	cache   *sql.DB
	owner   *readCache
	ctx     context.Context
	query   string
	args    []any
	first   bool
	offline bool
}

func (r cacheFallbackRow) scan(dest ...any) (bool, error) {
	if r.offline {
		return r.scanOffline(dest...)
	}
	if r.first {
		return r.scanFirst(dest...)
	}
	return r.scanRemote(dest...)
}

func (r cacheFallbackRow) scanOffline(dest ...any) (bool, error) {
	err := r.cache.QueryRowContext(r.ctx, r.query, r.args...).Scan(dest...)
	if err == nil {
		err = r.owner.decryptSecretValues(r.query, dest)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		dbstore.MarkCacheUnavailable(r.ctx)
	}
	return true, err
}

func (r cacheFallbackRow) scanFirst(dest ...any) (bool, error) {
	cacheErr := r.cache.QueryRowContext(r.ctx, r.query, r.args...).Scan(dest...)
	if cacheErr == nil {
		return true, r.owner.decryptSecretValues(r.query, dest)
	}
	err := r.remote.QueryRowContext(r.ctx, r.query, r.args...).Scan(dest...)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		r.owner.remoteUp.Store(true)
		if cacheErr != nil && !errors.Is(cacheErr, sql.ErrNoRows) {
			dbstore.MarkCacheUnavailable(r.ctx)
		}
		return false, err
	}
	if isDatabaseConnectionError(err) && r.owner != nil {
		r.owner.markRemoteUnavailable(err)
		reader := cachedReadPool{remote: r.remote, cache: r.owner}
		if reader.offlineCacheEligible(r.ctx, r.query) {
			if !errors.Is(cacheErr, sql.ErrNoRows) {
				dbstore.MarkCacheUnavailable(r.ctx)
			}
			if cacheErr == nil {
				cacheErr = r.owner.decryptSecretValues(r.query, dest)
			}
			return true, cacheErr
		}
	}
	if !errors.Is(cacheErr, sql.ErrNoRows) {
		dbstore.MarkCacheUnavailable(r.ctx)
	}
	return false, err
}

func (r cacheFallbackRow) scanRemote(dest ...any) (bool, error) {
	err := r.remote.QueryRowContext(r.ctx, r.query, r.args...).Scan(dest...)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		if r.owner != nil {
			r.owner.remoteUp.Store(true)
		}
		return false, err
	}
	if isDatabaseConnectionError(err) && r.owner != nil {
		r.owner.markRemoteUnavailable(err)
		reader := cachedReadPool{remote: r.remote, cache: r.owner}
		if reader.offlineCacheEligible(r.ctx, r.query) {
			cacheErr := r.cache.QueryRowContext(r.ctx, r.query, r.args...).Scan(dest...)
			if cacheErr == nil {
				cacheErr = r.owner.decryptSecretValues(r.query, dest)
			}
			if cacheErr != nil && !errors.Is(cacheErr, sql.ErrNoRows) {
				dbstore.MarkCacheUnavailable(r.ctx)
			}
			return true, cacheErr
		}
	}
	dbstore.MarkCacheUnavailable(r.ctx)
	return false, err
}

func (r cacheFallbackRow) Scan(dest ...any) error {
	_, err := r.scan(dest...)
	return err
}

func (r cachedReadPool) PingContext(ctx context.Context) error {
	pingCtx, cancel := withDefaultTimeout(ctx, TimeoutSimpleSelect)
	defer cancel()
	err := r.remote.PingContext(pingCtx)
	if err != nil {
		r.cache.markRemoteUnavailable(err)
	} else {
		r.cache.remoteUp.Store(true)
	}
	return err
}

func (r cachedReadPool) QueryRowContext(ctx context.Context, query string, args ...any) dbstore.RowScanner {
	queryCtx, cancel, timeout := withQueryTimeout(ctx, query)
	time.AfterFunc(timeout, cancel)
	eligible := r.cacheEligible(queryCtx, query)
	offline := r.cache.degraded.Load() && r.offlineCacheEligible(queryCtx, query)
	operation, table := queryLabels(query)
	return &MetricsRow{
		row:       cacheFallbackRow{remote: r.remote, cache: r.cache.readDB, owner: r.cache, ctx: queryCtx, query: query, args: args, first: eligible, offline: offline},
		ctx:       queryCtx,
		query:     query,
		operation: operation, table: table, start: time.Now(),
	}
}

func (r *MetricsRow) Scan(dest ...any) error {
	started := time.Now()
	defer func() { servertiming.AddDB(r.ctx, time.Since(started)) }()
	var err error
	if cacheRow, ok := r.row.(cacheFallbackRow); ok {
		var hit bool
		hit, err = cacheRow.scan(dest...)
		if hit {
			metric.CacheHitsTotal.WithLabelValues("database").Inc()
		} else {
			metric.CacheMissesTotal.WithLabelValues("database").Inc()
		}
	} else {
		err = r.row.Scan(dest...)
	}
	operation, table := r.operation, r.table
	metric.DBQueriesTotal.WithLabelValues(operation, table).Inc()
	metric.DBQueryDuration.WithLabelValues(operation, table).Observe(time.Since(r.start).Seconds())
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		metric.DBErrorsTotal.WithLabelValues(operation, classifyDBError(err)).Inc()
	}
	logDebugQueryRow(r.query, r.start, err)
	return err
}

// classifyDBError maps a database error to a low-cardinality error_type label.
func classifyDBError(err error) string {
	message := strings.ToLower(err.Error())
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case strings.Contains(message, "connection") || strings.Contains(message, "closed database"):
		return "connection"
	case strings.Contains(message, "unique constraint") || strings.Contains(message, "duplicate key") || strings.Contains(message, "already exists"):
		return "duplicate"
	case strings.Contains(message, "constraint"):
		return "constraint"
	default:
		return "other"
	}
}

// maxOpen returns the configured max open connections or the default (25).
func (p PoolConfig) maxOpen() int {
	if p.MaxOpen > 0 {
		return p.MaxOpen
	}
	return 25
}

// maxIdle returns the configured max idle connections or the default (5).
func (p PoolConfig) maxIdle() int {
	if p.MaxIdle > 0 {
		return p.MaxIdle
	}
	return 5
}

// maxLifetime returns the configured connection max lifetime or the default (5m).
func (p PoolConfig) maxLifetime() time.Duration {
	if d, err := time.ParseDuration(p.MaxLifetime); err == nil && d > 0 {
		return d
	}
	return 5 * time.Minute
}

// maxIdleTime returns the configured connection max idle time or the default (1m).
func (p PoolConfig) maxIdleTime() time.Duration {
	if d, err := time.ParseDuration(p.MaxIdleTime); err == nil && d > 0 {
		return d
	}
	return 1 * time.Minute
}

// normalizeDriver maps config driver aliases to canonical drivers per AI.md PART 3
func normalizeDriver(driver Driver) Driver {
	switch driver {
	case DriverSQLite, "sqlite2", "sqlite3", "":
		return DriverSQLite
	case DriverLibSQL, "turso":
		return DriverLibSQL
	case DriverPostgres, "pgsql", "postgresql":
		return DriverPostgres
	case DriverMySQL, "mariadb":
		return DriverMySQL
	case DriverMSSQL:
		return DriverMSSQL
	default:
		return driver
	}
}

// AppDatabase provides a unified interface for multiple database backends
type AppDatabase struct {
	connectMu   *sync.Mutex
	closeOnce   sync.Once
	closeErr    error
	db          *sql.DB
	readDB      *sql.DB
	cache       *readCache
	audit       func(string, map[string]interface{})
	auditMu     sync.RWMutex
	lifecycle   func(string, map[string]interface{})
	lifecycleMu sync.RWMutex
	driver      Driver
	config      DatabaseConfig
	ctx         context.Context
	cancel      context.CancelFunc
}

var connectMutexInit sync.Mutex

// NewAppDatabase creates a new database connection based on the driver
func NewAppDatabase(cfg DatabaseConfig) (*AppDatabase, error) {
	driver := normalizeDriver(cfg.Driver)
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
	if err := appDB.openRequiredReadCache(); err != nil {
		cancel()
		closeDatabaseHandles(db, readDB)
		return nil, err
	}
	appDB.refreshRemoteAvailability()

	// Poll pool stats into AI.md PART 20 db_connections_open/in_use gauges
	// until Close() cancels ctx.
	go appDB.pollConnectionMetrics()
	return appDB, nil
}

func openDatabaseHandles(cfg DatabaseConfig, driver Driver) (*sql.DB, *sql.DB, error) {
	var db, readDB *sql.DB
	var err error
	switch driver {
	case DriverSQLite:
		db, err = openSQLite(cfg)
		if err == nil {
			if cfg.Path == ":memory:" {
				readDB = db
			} else {
				readDB, err = openSQLiteRead(cfg)
			}
		}
	case DriverLibSQL:
		db, err = openLibSQL(cfg)
		if err == nil {
			readDB, err = openLibSQL(cfg)
		}
	case DriverPostgres, DriverMySQL, DriverMSSQL:
		db, err = openSQL(cfg, driver)
		readDB = db
	default:
		return nil, nil, fmt.Errorf("unsupported database driver: %s", cfg.Driver)
	}

	if err != nil {
		closeDatabaseHandles(db, readDB)
		return nil, nil, fmt.Errorf("failed to open database: %w", err)
	}
	return db, readDB, nil
}

func closeDatabaseHandles(db, readDB *sql.DB) {
	if db != nil {
		_ = db.Close()
	}
	if readDB != nil && readDB != db {
		_ = readDB.Close()
	}
}

func configureDatabasePools(db, readDB *sql.DB, driver Driver, pool PoolConfig) {
	if driver == DriverSQLite {
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		db.SetConnMaxLifetime(0)
	} else {
		configureReadPool(db, pool)
	}
	if readDB != db {
		configureReadPool(readDB, pool)
	}
}

// SQLite's writer is configured separately; every reader and every remote
// handle uses the configured shared pool limits.
func configureReadPool(db *sql.DB, pool PoolConfig) {
	db.SetMaxOpenConns(pool.maxOpen())
	db.SetMaxIdleConns(pool.maxIdle())
	db.SetConnMaxLifetime(pool.maxLifetime())
	db.SetConnMaxIdleTime(pool.maxIdleTime())
}

func (d *AppDatabase) openRequiredReadCache() error {
	if !isRemoteDriver(d.driver) {
		return nil
	}
	cache, err := openReadCache(d.config.Cache)
	if err != nil {
		metric.DBErrorsTotal.WithLabelValues("cache_open", "connection").Inc()
		return fmt.Errorf("open required local SQLite database mirror: %w", err)
	}
	d.cache = cache
	cache.owner = d
	return nil
}

func (d *AppDatabase) refreshRemoteAvailability() {
	if d.cache == nil {
		return
	}
	// A remote outage keeps the local mirror available so startup can serve
	// synchronized reads while the database health monitor retries the primary.
	pingCtx, pingCancel := context.WithTimeout(context.Background(), TimeoutSimpleSelect)
	defer pingCancel()
	remotePingErr := d.db.PingContext(pingCtx)
	var remoteReadPingErr error
	if remotePingErr == nil && d.readDB != d.db {
		remoteReadPingErr = d.readDB.PingContext(pingCtx)
	}
	if remotePingErr == nil && remoteReadPingErr == nil {
		d.cache.remoteUp.Store(true)
		return
	}
	if remotePingErr != nil {
		d.cache.markRemoteUnavailable(remotePingErr)
		return
	}
	d.cache.markRemoteUnavailable(remoteReadPingErr)
}

// NewStartupAppDatabase returns a database handle even when the configured
// database cannot currently be opened. PingContext retries the open so startup
// can enter maintenance and self-heal without losing the configured target.
func NewStartupAppDatabase(cfg DatabaseConfig) *AppDatabase {
	appDB, err := NewAppDatabase(cfg)
	if err == nil {
		return appDB
	}
	return &AppDatabase{connectMu: &sync.Mutex{}, driver: normalizeDriver(cfg.Driver), config: cfg}
}

func (d *AppDatabase) ensureConnected() error {
	if d == nil {
		return errors.New("database handle is unavailable")
	}
	if d.db != nil && d.readDB != nil {
		return nil
	}
	if d.connectMu == nil {
		connectMutexInit.Lock()
		if d.connectMu == nil {
			d.connectMu = &sync.Mutex{}
		}
		connectMutexInit.Unlock()
	}
	d.connectMu.Lock()
	defer d.connectMu.Unlock()
	if d.db != nil && d.readDB != nil {
		return nil
	}
	opened, err := NewAppDatabase(d.config)
	if err != nil {
		return err
	}
	d.db = opened.db
	d.readDB = opened.readDB
	d.cache = opened.cache
	d.ctx = opened.ctx
	d.cancel = opened.cancel
	return nil
}

// pollConnectionMetrics periodically publishes sql.DBStats to the AI.md
// PART 20 db_connections_open/db_connections_in_use gauges until Close().
func (d *AppDatabase) pollConnectionMetrics() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		stats := d.db.Stats()
		if d.readDB != d.db {
			readStats := d.readDB.Stats()
			stats.OpenConnections += readStats.OpenConnections
			stats.InUse += readStats.InUse
		}
		if d.cache != nil && d.cache.app != nil {
			cacheStats := d.cache.app.Stats()
			stats.OpenConnections += cacheStats.OpenConnections
			stats.InUse += cacheStats.InUse
		}
		metric.DBConnectionsOpen.Set(float64(stats.OpenConnections))
		metric.DBConnectionsInUse.Set(float64(stats.InUse))
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// openSQLite opens a SQLite database connection
func sqliteDSN(cfg DatabaseConfig, readOnly bool) string {
	dsn := cfg.Path
	if dsn == "" {
		dsn = "vidveil.db"
	}

	journalMode := cfg.JournalMode
	if journalMode == "" {
		journalMode = "WAL"
	}

	if dsn == ":memory:" {
		return dsn
	}
	dsn = "file:" + dsn + "?"
	dsn += "_pragma=busy_timeout(10000)&_pragma=journal_mode(" + strings.ToLower(journalMode) + ")&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	if readOnly {
		dsn += "&_pragma=query_only(1)"
	} else {
		dsn += "&_txlock=immediate"
	}
	return dsn
}

func openSQLite(cfg DatabaseConfig) (*sql.DB, error) {
	if cfg.Path != ":memory:" {
		if strings.HasPrefix(cfg.Path, "file:") || strings.Contains(cfg.Path, "?") {
			return nil, fmt.Errorf("SQLite path must be resolved without a URL scheme or query")
		}
		if err := os.MkdirAll(filepath.Dir(cfg.Path), 0755); err != nil {
			return nil, fmt.Errorf("create SQLite database directory: %w", err)
		}
	}
	db, err := sql.Open("sqlite", sqliteDSN(cfg, false))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	ctx, cancel := context.WithTimeout(context.Background(), TimeoutSimpleSelect)
	defer cancel()
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("read SQLite journal mode for %q: %w", cfg.Path, err)
	}
	if !strings.EqualFold(mode, "wal") && (cfg.Path != ":memory:" || !strings.EqualFold(mode, "memory")) {
		_ = db.Close()
		return nil, fmt.Errorf("SQLite database %q requires WAL mode; got %q", cfg.Path, mode)
	}
	return db, nil
}

func openSQLiteRead(cfg DatabaseConfig) (*sql.DB, error) {
	return sql.Open("sqlite", sqliteDSN(cfg, true))
}

// OpenReadOnlySQLite opens a SQLite artifact for verification without a writer pool.
func OpenReadOnlySQLite(path string) (*AppDatabase, error) {
	dsn := path
	if strings.HasPrefix(dsn, "file:") {
		dsn += "&"
	} else {
		dsn = "file:" + dsn + "?"
	}
	dsn += "_pragma=busy_timeout(10000)&_pragma=query_only(1)&mode=ro"
	readDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	readDB.SetMaxOpenConns(1)
	readDB.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), TimeoutSimpleSelect)
	defer cancel()
	if err := readDB.PingContext(ctx); err != nil {
		_ = readDB.Close()
		return nil, err
	}
	return &AppDatabase{db: readDB, readDB: readDB, driver: DriverSQLite}, nil
}

// openLibSQL opens a libsql/Turso remote database connection per AI.md PART 3.
// libsql is remote-only: a URL is required; the auth token is appended if not already present.
func openLibSQL(cfg DatabaseConfig) (*sql.DB, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("libsql driver requires a database URL (libsql is remote-only)")
	}
	databaseURL, token, err := normalizeLibSQLURL(cfg.URL, cfg.Token)
	if err != nil {
		return nil, err
	}
	if err := registerLibSQLTLS(databaseURL, cfg); err != nil {
		return nil, fmt.Errorf("configure libSQL TLS: %w", err)
	}
	options := make([]libsql.Option, 0, 1)
	if token != "" {
		options = append(options, libsql.WithAuthToken(token))
	}
	connector, err := libsql.NewConnector(databaseURL, options...)
	if err != nil {
		return nil, fmt.Errorf("configure libSQL database connection")
	}
	return sql.OpenDB(mappedLibSQLConnector{connector: connector}), nil
}

func normalizeLibSQLURL(databaseURL, token string) (string, string, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "", "", fmt.Errorf("invalid libSQL database URL")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	query := parsed.Query()
	var unsupported []string
	for key, values := range query {
		switch strings.ToLower(key) {
		case "authtoken", "auth_token", "jwt":
			if len(values) > 0 && values[len(values)-1] != "" {
				token = values[len(values)-1]
			}
			query.Del(key)
		default:
			unsupported = append(unsupported, key)
			query.Del(key)
		}
	}
	if len(unsupported) > 0 {
		sort.Strings(unsupported)
		log.Printf("Warning: db.url: removed unsupported libSQL URL options: %s", strings.Join(unsupported, ", "))
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), token, nil
}

// Driver returns the database driver type
func (d *AppDatabase) Driver() Driver {
	return d.driver
}

// SetMirrorAuditLogger installs the audit sink used for mirror recovery events.
func (d *AppDatabase) SetMirrorAuditLogger(audit func(string, map[string]interface{})) {
	if d != nil {
		d.auditMu.Lock()
		d.audit = audit
		d.auditMu.Unlock()
	}
}

// SetMirrorLifecycleHandler installs the notification and operator-log sink for mirror state changes.
func (d *AppDatabase) SetMirrorLifecycleHandler(handler func(string, map[string]interface{})) {
	if d == nil {
		return
	}
	d.lifecycleMu.Lock()
	d.lifecycle = handler
	d.lifecycleMu.Unlock()
	if handler != nil && d.cache != nil && d.cache.degraded.Load() && d.cache.hasCompleteSnapshot(context.Background()) {
		since := d.cache.degradedSince.Load()
		if since == 0 {
			since = time.Now().UTC().Unix()
			d.cache.degradedSince.CompareAndSwap(0, since)
		}
		handler("db.degraded", map[string]interface{}{
			"since": time.Unix(since, 0).UTC().Format(time.RFC3339),
			"error": "remote database connection failed",
		})
	}
}

func (d *AppDatabase) emitMirrorAudit(event string, details map[string]interface{}) {
	if d == nil {
		return
	}
	d.auditMu.RLock()
	audit := d.audit
	d.auditMu.RUnlock()
	if audit != nil {
		audit(event, details)
	}
}

func (d *AppDatabase) emitMirrorLifecycle(event string, details map[string]interface{}) {
	if d == nil {
		return
	}
	d.lifecycleMu.RLock()
	handler := d.lifecycle
	d.lifecycleMu.RUnlock()
	if handler != nil {
		handler(event, details)
	}
}

// Type returns the public-safe database engine family used by health output.
func (d *AppDatabase) Type() string {
	if d == nil {
		return "sqlite"
	}
	switch d.driver {
	case DriverLibSQL:
		return "libsql"
	case DriverPostgres:
		return "postgres"
	case DriverMySQL:
		return "mysql"
	case DriverMSSQL:
		return "mssql"
	default:
		return "sqlite"
	}
}

// Locality returns only whether the configured database is local or remote.
func (d *AppDatabase) Locality() string {
	if d != nil && isRemoteDriver(d.driver) {
		return "remote"
	}
	return "local"
}

// Exec executes a query without returning rows
// Per AI.md PART 10: All queries MUST have timeouts (10s for writes)
func (d *AppDatabase) Exec(query string, args ...interface{}) (sql.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var result sql.Result
	err := instrumentQuery(query, func() error {
		return d.Write(ctx, func(tx *sql.Tx) error {
			var execErr error
			result, execErr = tx.ExecContext(ctx, query, args...)
			return execErr
		})
	})
	logDebugRowsAffected(query, result)
	return result, err
}

// ExecContext executes a query without returning rows with context
func (d *AppDatabase) ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	ctx, cancel := withDefaultTimeout(ctx, TimeoutWrite)
	defer cancel()
	var result sql.Result
	err := instrumentQuery(query, func() error {
		return d.Write(ctx, func(tx *sql.Tx) error {
			var execErr error
			result, execErr = tx.ExecContext(ctx, query, args...)
			return execErr
		})
	})
	logDebugRowsAffected(query, result)
	return result, err
}

// Query executes a query that returns rows with an operation-specific timeout.
// The returned *sql.Rows is consumed by the caller after this function
// returns, so cancel is fired by the timeout timer rather than deferred
// (a deferred cancel would cancel the context before the caller iterates).
func (d *AppDatabase) Query(query string, args ...interface{}) (*sql.Rows, error) {
	return d.QueryContext(context.Background(), query, args...)
}

// QueryContext executes a query with its simple or complex SELECT deadline.
func (d *AppDatabase) QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	started := time.Now()
	defer func() { servertiming.AddDB(ctx, time.Since(started)) }()
	if err := d.ensureConnected(); err != nil {
		return nil, err
	}
	var reader dbstore.Reader = readPool{db: d.readDB}
	if d.cache != nil {
		reader = cachedReadPool{remote: d.readDB, cache: d.cache}
	}
	return reader.QueryContext(ctx, query, args...)
}

// QueryRow executes a query with its simple or complex SELECT deadline.
func (d *AppDatabase) QueryRow(query string, args ...interface{}) *MetricsRow {
	return d.QueryRowContext(context.Background(), query, args...)
}

// QueryRowContext applies the query deadline and defers metrics and errors until Scan.
func (d *AppDatabase) QueryRowContext(ctx context.Context, query string, args ...interface{}) *MetricsRow {
	if err := d.ensureConnected(); err != nil {
		return &MetricsRow{row: unavailableRow{err: err}, ctx: ctx, query: query, start: time.Now()}
	}
	var reader dbstore.Reader = readPool{db: d.readDB}
	if d.cache != nil {
		reader = cachedReadPool{remote: d.readDB, cache: d.cache}
	}
	row := reader.QueryRowContext(ctx, query, args...)
	if metricsRow, ok := row.(*MetricsRow); ok {
		metricsRow.ctx = ctx
		return metricsRow
	}
	operation, table := queryLabels(query)
	return &MetricsRow{row: row, ctx: ctx, query: query, operation: operation, table: table, start: time.Now()}
}

// Ping verifies the database connection
func (d *AppDatabase) Ping() error {
	return d.PingContext(context.Background())
}

// PingContext verifies the database connection with context
func (d *AppDatabase) PingContext(ctx context.Context) error {
	if d == nil {
		return errors.New("database handle is unavailable")
	}
	ctx, cancel := withDefaultTimeout(ctx, TimeoutSimpleSelect)
	defer cancel()
	if err := d.ensureConnected(); err != nil {
		if d.cache != nil {
			d.cache.markRemoteUnavailable(err)
		}
		return err
	}
	if d.db != nil {
		if err := d.db.PingContext(ctx); err != nil {
			if d.cache != nil {
				d.cache.markRemoteUnavailable(err)
			}
			return err
		}
	}
	if d.readDB != nil && d.readDB != d.db {
		if err := d.readDB.PingContext(ctx); err != nil {
			if d.cache != nil {
				d.cache.markRemoteUnavailable(err)
			}
			return err
		}
	}
	if d.db == nil {
		return errors.New("database handle is unavailable")
	}
	if d.cache != nil {
		d.cache.remoteUp.Store(true)
	}
	return nil
}

// Close closes the database connection
func (d *AppDatabase) Close() error {
	d.closeOnce.Do(func() {
		if d.cancel != nil {
			d.cancel()
		}
		var closeErrors []error
		if checkpointErr := d.checkpointSQLiteWAL(); checkpointErr != nil {
			closeErrors = append(closeErrors, checkpointErr)
		}
		if d.readDB != nil && d.readDB != d.db {
			if err := d.readDB.Close(); err != nil {
				closeErrors = append(closeErrors, err)
			}
		}
		if d.db != nil {
			if err := d.db.Close(); err != nil {
				closeErrors = append(closeErrors, err)
			}
		}
		if d.cache != nil && d.cache.app != nil {
			if err := d.cache.app.Close(); err != nil {
				closeErrors = append(closeErrors, err)
			}
		}
		d.closeErr = errors.Join(closeErrors...)
	})
	return d.closeErr
}

func (d *AppDatabase) checkpointSQLiteWAL() error {
	if d.driver != DriverSQLite || d.db == nil || d.db == d.readDB || d.config.Path == ":memory:" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), TimeoutWrite)
	defer cancel()
	var busy, logFrames, checkpointed int
	if err := d.db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("checkpoint SQLite WAL: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("checkpoint SQLite WAL remained busy: %d frames, %d checkpointed", logFrames, checkpointed)
	}
	return nil
}

func withDefaultTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= timeout {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

// Stats returns database connection statistics
func (d *AppDatabase) Stats() sql.DBStats {
	if d == nil || d.db == nil {
		return sql.DBStats{}
	}
	stats := d.db.Stats()
	if d.readDB != d.db {
		readStats := d.readDB.Stats()
		stats.OpenConnections += readStats.OpenConnections
		stats.InUse += readStats.InUse
		stats.Idle += readStats.Idle
		stats.WaitCount += readStats.WaitCount
		stats.WaitDuration += readStats.WaitDuration
		stats.MaxIdleClosed += readStats.MaxIdleClosed
		stats.MaxIdleTimeClosed += readStats.MaxIdleTimeClosed
		stats.MaxLifetimeClosed += readStats.MaxLifetimeClosed
	}
	return stats
}

// TranslateQuery translates logical table and index names for the selected driver.
// SQLite keeps the logical names; libsql applies the srv_ prefix.
func (d *AppDatabase) TranslateQuery(query string) string {
	if d == nil {
		return query
	}
	return translateDatabaseQuery(query, d.driver)
}

// TableExists checks if a table exists in the database.
// SQLite and libsql share the sqlite_master catalog.
func (d *AppDatabase) TableExists(tableName string) (bool, error) {
	query := "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?"

	var exists int
	row := d.QueryRow(query, mapDatabaseName(tableName, d.driver))
	err := row.Scan(&exists)
	return exists > 0, err
}

// Version returns the database server version
func (d *AppDatabase) Version() (string, error) {
	var version string
	row := d.QueryRow("SELECT sqlite_version()")
	err := row.Scan(&version)
	return version, err
}

// Query timeout constants per AI.md PART 10
const (
	// TimeoutSimpleSelect for simple SELECT queries
	TimeoutSimpleSelect = 5 * time.Second
	// TimeoutComplexSelect for complex SELECT with JOINs
	TimeoutComplexSelect = 15 * time.Second
	// TimeoutWrite for INSERT/UPDATE/DELETE
	TimeoutWrite = 10 * time.Second
	// TimeoutBulk for bulk operations
	TimeoutBulk = 60 * time.Second
	// TimeoutMigration for schema changes
	TimeoutMigration = 5 * time.Minute
	// TimeoutReport for aggregation reports
	TimeoutReport = 2 * time.Minute
	// TimeoutTransaction is default transaction timeout
	TimeoutTransaction = 30 * time.Second
)

// WithTimeout creates a context with the specified timeout
// Per AI.md PART 10: All database queries MUST have timeouts
func WithTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, timeout)
}

// WithTransaction executes a function within a transaction
// Per AI.md PART 10 transaction patterns
func (d *AppDatabase) WithTransaction(ctx context.Context, fn func(*sql.Tx) error) error {
	return d.Write(ctx, fn)
}

// Read runs read-only work; each reader operation receives its query-specific deadline.
func (d *AppDatabase) Read(ctx context.Context, fn func(context.Context, dbstore.Reader) error) error {
	if err := d.ensureConnected(); err != nil {
		return fmt.Errorf("database read handle is unavailable: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.cache != nil {
		return fn(ctx, cachedReadPool{remote: d.readDB, cache: d.cache})
	}
	return fn(ctx, readPool{db: d.readDB})
}

// SyncReadCache refreshes the optional local cache from the remote source.
func (d *AppDatabase) SyncReadCache(ctx context.Context) error {
	if d == nil || d.cache == nil {
		return nil
	}
	return d.cache.Sync(ctx, d.db, d.driver)
}

// InvalidateReadCache removes cached rows and freshness markers after a
// successful restore whose final synchronization could not complete.
func (d *AppDatabase) InvalidateReadCache(ctx context.Context) error {
	if d == nil || d.cache == nil {
		return nil
	}
	return d.cache.clearAfterSyncFailure(ctx)
}

// RebuildReadCache clears all cached rows and then performs a full initial sync.
func (d *AppDatabase) RebuildReadCache(ctx context.Context) error {
	if d == nil || d.cache == nil {
		return nil
	}
	if err := d.cache.clearAfterSyncFailure(ctx); err != nil {
		return err
	}
	return d.cache.Sync(ctx, d.db, d.driver)
}

// EnableReadCacheWrites activates write-through only after remote schema setup
// and the initial reconciliation have completed.
func (d *AppDatabase) EnableReadCacheWrites() {
	if d != nil && d.cache != nil && d.cache.writesEnabled.CompareAndSwap(false, true) {
		d.startCacheSync()
	}
}

// ReadCacheAvailable reports whether the remote database has a local mirror.
func (d *AppDatabase) ReadCacheAvailable() bool {
	return d != nil && d.cache != nil
}

// RemoteDegraded reports that the local mirror must remain authoritative until
// a complete reconciliation finishes.
func (d *AppDatabase) RemoteDegraded() bool {
	return d != nil && d.cache != nil && d.cache.degraded.Load()
}

// SyncInProgress reports whether reconnect reconciliation currently pauses writes.
func (d *AppDatabase) SyncInProgress() bool {
	return d != nil && d.cache != nil && d.cache.syncing.Load()
}

// RemoteFallbackActive reports whether a complete local mirror is serving while
// the remote database is degraded.
func (d *AppDatabase) RemoteFallbackActive(ctx context.Context) bool {
	return d != nil && d.cache != nil && d.cache.degraded.Load() && d.cache.offlineWritesEnabled.Load() && d.cache.hasCompleteSnapshot(ctx)
}

func (d *AppDatabase) refreshCacheAfterWrite() {
	if d == nil || d.cache == nil {
		return
	}
	cacheCtx, cacheCancel := context.WithTimeout(context.Background(), TimeoutBulk)
	defer cacheCancel()
	// Serialize write-through with scheduled syncs and mark every table dirty
	// before reconciling the committed remote state locally.
	if cacheErr := d.cache.syncAfterWrite(cacheCtx, d.db, d.driver); cacheErr != nil {
		log.Printf("[WARN] remote database write committed; SQLite read-cache refresh failed")
	}
}

func (d *AppDatabase) startCacheSync() {
	interval := d.config.Cache.SyncInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		initialCtx, initialCancel := context.WithTimeout(d.ctx, TimeoutBulk)
		if err := d.SyncReadCache(initialCtx); err != nil {
			log.Printf("[WARN] remote SQLite read-cache synchronization failed")
			metric.DBErrorsTotal.WithLabelValues("cache_sync", "connection").Inc()
		}
		initialCancel()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-d.ctx.Done():
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(d.ctx, TimeoutBulk)
				if err := d.SyncReadCache(ctx); err != nil {
					log.Printf("[WARN] remote SQLite read-cache synchronization failed")
					metric.DBErrorsTotal.WithLabelValues("cache_sync", "connection").Inc()
				}
				cancel()
			}
		}
	}()
}

// Write runs one bounded transaction on the writer handle and retries only
// transient lock or serialization errors while the context deadline remains active.
func (d *AppDatabase) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	return d.write(ctx, fn, false, nil)
}

// WriteRestoreSeedBatch renews the remote restore lease and writes one bounded
// archive batch while ordinary remote writes are paused.
func (d *AppDatabase) WriteRestoreSeedBatch(ctx context.Context, fn func(*sql.Tx) error) error {
	return d.write(ctx, fn, true, nil)
}

func (d *AppDatabase) write(ctx context.Context, fn func(*sql.Tx) error, restoreSeedBatch bool, options *sql.TxOptions) error {
	started := time.Now()
	defer func() { servertiming.AddDB(ctx, time.Since(started)) }()
	writeCtx, cancel := withDefaultTimeout(ctx, transactionTimeoutForDriver(d.driver, restoreSeedBatch))
	defer cancel()
	if handled, err := d.prepareWrite(writeCtx, fn, restoreSeedBatch); handled {
		return err
	}
	releaseCacheGate, err := d.acquireWriteSyncGate()
	if err != nil {
		return err
	}
	defer releaseCacheGate()
	return d.writeRemoteWithRetry(writeCtx, fn, restoreSeedBatch, releaseCacheGate, options)
}

func (d *AppDatabase) prepareWrite(ctx context.Context, fn func(*sql.Tx) error, restoreSeedBatch bool) (bool, error) {
	if d.cache != nil && d.cache.syncing.Load() {
		return true, ErrDatabaseSyncInProgress
	}
	if d.cache != nil && d.cache.degraded.Load() {
		return true, d.writeToDegradedMirror(ctx, fn, restoreSeedBatch)
	}
	if err := d.ensureConnected(); err != nil {
		if d.cache != nil && isDatabaseConnectionError(err) {
			d.cache.markRemoteUnavailable(err)
			if d.cache.offlineWritesEnabled.Load() {
				return true, d.writeToDegradedMirror(ctx, fn, restoreSeedBatch)
			}
		}
		return true, fmt.Errorf("database write handle is unavailable: %w", err)
	}
	return false, nil
}

func (d *AppDatabase) acquireWriteSyncGate() (func(), error) {
	if d.cache == nil {
		return func() {}, nil
	}
	if !d.cache.syncGate.TryRLock() {
		return nil, ErrDatabaseSyncInProgress
	}
	if d.cache.syncing.Load() {
		d.cache.syncGate.RUnlock()
		return nil, ErrDatabaseSyncInProgress
	}
	var releaseOnce sync.Once
	return func() { releaseOnce.Do(d.cache.syncGate.RUnlock) }, nil
}

func (d *AppDatabase) writeRemoteWithRetry(ctx context.Context, fn func(*sql.Tx) error, restoreSeedBatch bool, releaseCacheGate func(), options *sql.TxOptions) error {
	var lastErr error
	for attempt := range maxDatabaseWriteRetries + 1 {
		err := d.writeRemoteTransaction(ctx, fn, restoreSeedBatch, options)
		if err == nil {
			releaseCacheGate()
			if d.cache != nil && d.cache.writesEnabled.Load() && !restoreSeedBatch {
				d.refreshCacheAfterWrite()
			}
			return nil
		}
		if !isSerializationError(err) || attempt == maxDatabaseWriteRetries {
			if d.cache != nil && isDatabaseConnectionError(err) {
				d.cache.markRemoteUnavailable(err)
				if d.cache.offlineWritesEnabled.Load() {
					releaseCacheGate()
					return d.writeToDegradedMirror(ctx, fn, restoreSeedBatch)
				}
			}
			return err
		}
		if d.driver == DriverSQLite && attempt < maxDatabaseWriteRetries {
			metric.DBBusyTotal.Inc()
		}
		lastErr = err
		base := 25 * time.Millisecond * time.Duration(1<<attempt)
		jitter := time.Duration(rand.Intn(26)) * time.Millisecond
		select {
		case <-ctx.Done():
			return errors.Join(lastErr, ctx.Err())
		case <-time.After(base + jitter):
		}
	}
	return lastErr
}

func (d *AppDatabase) writeRemoteTransaction(ctx context.Context, fn func(*sql.Tx) error, restoreSeedBatch bool, options *sql.TxOptions) error {
	attemptStart := time.Now()
	tx, err := d.db.BeginTx(ctx, options)
	wait := time.Since(attemptStart)
	if d.driver == DriverSQLite {
		metric.DBWriteWaitSeconds.Observe(wait.Seconds())
		if wait > time.Second {
			slog.Warn("db.busy", "wait_ms", wait.Milliseconds(), "caller", databaseWriteCaller())
		}
	}
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := d.applyRemoteRestoreSeedGuard(ctx, tx, restoreSeedBatch); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func databaseWriteCaller() string {
	pcs := make([]uintptr, 16)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		packageFrame := strings.Contains(frame.Function, "/src/server/service/database.")
		testFrame := strings.Contains(frame.Function, ".Test")
		if frame.Function != "" &&
			(!packageFrame || testFrame) &&
			!strings.HasPrefix(frame.Function, "runtime.") &&
			!strings.HasPrefix(frame.Function, "testing.") {
			return frame.Function
		}
		if !more {
			break
		}
	}
	return "unknown"
}

func (d *AppDatabase) applyRemoteRestoreSeedGuard(ctx context.Context, tx *sql.Tx, restoreSeedBatch bool) error {
	if d.driver != DriverLibSQL {
		return nil
	}
	if !restoreSeedBatch {
		return checkRemoteRestoreSeedLock(tx)
	}
	result, err := tx.ExecContext(ctx, `UPDATE restore_seed_locks SET lease_until = datetime('now', '+30 minutes') WHERE lock_id = 'remote_seed' AND lease_until > CURRENT_TIMESTAMP`)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrRestoreSeedInProgress
	}
	return nil
}

func transactionTimeoutForDriver(driver Driver, bulk bool) time.Duration {
	if driver == DriverSQLite {
		return TimeoutWrite
	}
	if bulk {
		return TimeoutBulk
	}
	return TimeoutTransaction
}

func (d *AppDatabase) writeToDegradedMirror(ctx context.Context, fn func(*sql.Tx) error, restoreSeedBatch bool) error {
	if restoreSeedBatch {
		return errors.New("restore seed batches are unavailable while the remote database is degraded")
	}
	if d == nil || d.cache == nil || !d.cache.offlineWritesEnabled.Load() {
		return errors.New("journaled mirror writes are not ready")
	}
	return d.cache.writeJournaled(ctx, fn)
}

func checkRemoteRestoreSeedLock(tx *sql.Tx) error {
	var lockTableExists int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'restore_seed_locks'`).Scan(&lockTableExists); err != nil {
		return err
	}
	if lockTableExists == 0 {
		return nil
	}
	var active int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM restore_seed_locks WHERE lock_id = 'remote_seed' AND lease_until > CURRENT_TIMESTAMP`).Scan(&active); err != nil {
		return err
	}
	if active != 0 {
		return ErrRestoreSeedInProgress
	}
	return nil
}

// VacuumInto performs a SQLite online snapshot outside a transaction through
// the store's writer handle, as required for backups.
func (d *AppDatabase) VacuumInto(ctx context.Context, destination string) error {
	if d == nil || d.db == nil || d.driver != DriverSQLite {
		return errors.New("SQLite snapshot requires an available local writer handle")
	}
	ctx, cancel := withDefaultTimeout(ctx, TimeoutBulk)
	defer cancel()
	statement := "VACUUM INTO '" + strings.ReplaceAll(destination, "'", "''") + "'"
	return instrumentQuery(statement, func() error {
		_, err := d.db.ExecContext(ctx, statement)
		return err
	})
}

// WithSerializableRetry executes fn in a serializable-isolation transaction,
// retrying on transient serialization/lock conflicts per AI.md PART 10
// (SQLITE_BUSY / "database is locked" via isSerializationError). Used for
// correctness-critical multi-statement writes that need strict consistency.
func (d *AppDatabase) WithSerializableRetry(ctx context.Context, fn func(*sql.Tx) error) error {
	return d.write(ctx, fn, false, &sql.TxOptions{Isolation: sql.LevelSerializable})
}

// HandleQueryError translates database errors to appropriate error codes
// Per AI.md PART 10
func HandleQueryError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("TIMEOUT: request timed out")
	case errors.Is(err, sql.ErrNoRows):
		return errors.New("NOT_FOUND: resource not found")
	case errors.Is(err, context.Canceled):
		return errors.New("CANCELED: request was canceled")
	default:
		return fmt.Errorf("SERVER_ERROR: database error: %w", err)
	}
}
