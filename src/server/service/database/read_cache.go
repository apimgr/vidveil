// SPDX-License-Identifier: MIT
// AI.md PART 10: optional SQLite read cache for remote libSQL.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type readCache struct {
	app           *AppDatabase
	db            *sql.DB
	readDB        *sql.DB
	path          string
	maxAge        time.Duration
	offline       bool
	mu            sync.RWMutex
	syncMu        sync.Mutex
	dirty         map[string]bool
	remoteUp      atomic.Bool
	writesEnabled atomic.Bool
}

var uncachedTables = map[string]bool{
	"app_secrets":            true,
	"audit_log":              true,
	"audit_log_mirror":       true,
	"rate_limits":            true,
	"rate_limit_counters":    true,
	"health_request_buckets": true,
	"captcha_challenges":     true,
	"restore_seed_locks":     true,
	"scheduled_tasks":        true,
	"task_history":           true,
}

func openReadCache(cfg ReadCacheConfig) (*readCache, error) {
	if !cfg.Enabled || cfg.Path == "" {
		return nil, nil
	}
	cachePath, err := filepath.Abs(cfg.Path)
	if err != nil {
		return nil, fmt.Errorf("resolve database cache path: %w", err)
	}
	cacheDir := filepath.Dir(cachePath)
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return nil, fmt.Errorf("create database cache directory: %w", err)
	}
	dirInfo, err := os.Lstat(cacheDir)
	if err != nil {
		return nil, fmt.Errorf("inspect database cache directory: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() || !cachePathPrivate(cacheDir, dirInfo) {
		return nil, fmt.Errorf("database cache directory must be a private directory owned by the server process")
	}
	if err := prepareReadCacheFile(cachePath); err != nil {
		return nil, err
	}
	manager, err := NewSchemaManager(cachePath)
	if err != nil {
		return nil, fmt.Errorf("open SQLite database cache: %w", err)
	}
	if err := manager.EnsureSchema(); err != nil {
		_ = manager.Close()
		return nil, fmt.Errorf("initialize SQLite database cache schema: %w", err)
	}
	cacheApp := manager.GetAppDatabase()
	if err := cacheApp.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS cache_meta (table_name TEXT PRIMARY KEY, synced_at TEXT NOT NULL, watermark TEXT NOT NULL DEFAULT '')`)
		return err
	}); err != nil {
		_ = manager.Close()
		return nil, fmt.Errorf("create SQLite database cache metadata: %w", err)
	}
	fileInfo, err := os.Lstat(cachePath)
	if err != nil || fileInfo.Mode()&os.ModeSymlink != 0 || !fileInfo.Mode().IsRegular() || !cachePathPrivate(cachePath, fileInfo) {
		_ = manager.Close()
		if err != nil {
			return nil, fmt.Errorf("inspect SQLite database cache: %w", err)
		}
		return nil, fmt.Errorf("SQLite database cache must be a regular file owned by the server process")
	}
	if err := os.Chmod(cachePath, 0600); err != nil {
		_ = manager.Close()
		return nil, fmt.Errorf("secure SQLite database cache: %w", err)
	}
	return &readCache{app: cacheApp, db: cacheApp.db, readDB: cacheApp.readDB, path: cachePath, maxAge: cfg.MaxAge, offline: cfg.OfflineMode, dirty: make(map[string]bool)}, nil
}

func prepareReadCacheFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		file, createErr := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if createErr != nil {
			return fmt.Errorf("create private SQLite database cache: %w", createErr)
		}
		if closeErr := file.Close(); closeErr != nil {
			return fmt.Errorf("close private SQLite database cache: %w", closeErr)
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return fmt.Errorf("inspect SQLite database cache: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !cachePathPrivate(path, info) {
		return fmt.Errorf("SQLite database cache must be a regular file owned by the server process")
	}
	if err := os.Chmod(path, 0600); err != nil {
		return fmt.Errorf("secure SQLite database cache: %w", err)
	}
	return nil
}

func cacheableTable(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || uncachedTables[name] || strings.HasPrefix(name, "audit_") || strings.HasPrefix(name, "rate_limit") {
		return false
	}
	_, ok := databaseObjectNames()[name]
	return ok
}

func reverseTableOrder(tables []string) []string {
	reversed := make([]string, len(tables))
	for index, table := range tables {
		reversed[len(tables)-1-index] = table
	}
	return reversed
}

func (c *readCache) isUsable(ctx context.Context, table string) bool {
	if c == nil || !cacheableTable(table) {
		return false
	}
	c.mu.RLock()
	dirty := c.dirty[table]
	c.mu.RUnlock()
	if dirty {
		return false
	}
	var synced string
	err := c.readDB.QueryRowContext(ctx, `SELECT synced_at FROM cache_meta WHERE table_name = ?`, table).Scan(&synced)
	if err != nil {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, synced)
	return err == nil && time.Since(at) <= c.maxAge
}

func (c *readCache) markAllDirty() {
	if c == nil {
		return
	}
	c.mu.Lock()
	for table := range databaseObjectNames() {
		if cacheableTable(table) && !strings.HasPrefix(table, "idx_") {
			c.dirty[table] = true
		}
	}
	c.mu.Unlock()
}

func (c *readCache) clearAfterSyncFailure(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	return c.clearAfterSyncFailureLocked(ctx)
}

func (c *readCache) clearAfterSyncFailureLocked(ctx context.Context) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		c.markAllDirty()
		return err
	}
	tables := make([]string, 0)
	for table := range databaseObjectNames() {
		if cacheableTable(table) && !strings.HasPrefix(table, "idx_") {
			tables = append(tables, table)
		}
	}
	ordered, orderErr := c.orderTables(ctx, tables)
	if orderErr != nil {
		_ = tx.Rollback()
		c.markAllDirty()
		return orderErr
	}
	for _, table := range reverseTableOrder(ordered) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+quoteIdentifier(table)); err != nil {
			_ = tx.Rollback()
			c.markAllDirty()
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cache_meta`); err != nil {
		_ = tx.Rollback()
		c.markAllDirty()
		return err
	}
	if err := tx.Commit(); err != nil {
		c.markAllDirty()
		return err
	}
	c.mu.Lock()
	c.dirty = make(map[string]bool)
	c.mu.Unlock()
	return nil
}

func (c *readCache) Sync(ctx context.Context, remote *sql.DB, driver Driver) error {
	if c == nil || remote == nil {
		return errors.New("database cache or remote database is unavailable")
	}
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	return c.syncLocked(ctx, remote, driver)
}

func (c *readCache) syncLocked(ctx context.Context, remote *sql.DB, driver Driver) error {
	c.remoteUp.Store(false)
	tables := make([]string, 0)
	for name := range databaseObjectNames() {
		if cacheableTable(name) && !strings.HasPrefix(name, "idx_") {
			tables = append(tables, name)
		}
	}
	var orderErr error
	tables, orderErr = c.orderTables(ctx, tables)
	if orderErr != nil {
		return orderErr
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin SQLite read-cache sync: %w", err)
	}
	rollback := func(err error) error {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			return errors.Join(err, fmt.Errorf("rollback SQLite read-cache sync: %w", rollbackErr))
		}
		return err
	}
	for _, table := range tables {
		if err := ctx.Err(); err != nil {
			return rollback(err)
		}
		if err := c.syncTable(ctx, tx, remote, driver, table); err != nil {
			return rollback(fmt.Errorf("sync cached table %s: %w", table, err))
		}
	}
	for _, table := range reverseTableOrder(tables) {
		if err := ctx.Err(); err != nil {
			return rollback(err)
		}
		if err := c.reconcileTableDeletions(ctx, tx, remote, driver, table); err != nil {
			return rollback(fmt.Errorf("reconcile cached table %s: %w", table, err))
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit SQLite read-cache sync: %w", err)
	}
	c.mu.Lock()
	c.dirty = make(map[string]bool)
	c.mu.Unlock()
	c.remoteUp.Store(true)
	return nil
}

func (c *readCache) syncAfterWrite(ctx context.Context, remote *sql.DB, driver Driver) error {
	if c == nil || remote == nil {
		return errors.New("database cache or remote database is unavailable")
	}
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	c.markAllDirty()
	if err := c.syncLocked(ctx, remote, driver); err != nil {
		clearErr := c.clearAfterSyncFailureLocked(ctx)
		return errors.Join(err, clearErr)
	}
	return nil
}

func (c *readCache) orderTables(ctx context.Context, tables []string) ([]string, error) {
	sort.Strings(tables)
	known := make(map[string]bool, len(tables))
	indegree := make(map[string]int, len(tables))
	children := make(map[string][]string, len(tables))
	for _, table := range tables {
		known[table] = true
	}
	for _, table := range tables {
		rows, err := c.readDB.QueryContext(ctx, `SELECT id, seq, "table", "from", "to", on_update, on_delete, match FROM pragma_foreign_key_list(?)`, table)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, sequence int
			var parent, from, to, onUpdate, onDelete, match string
			if err := rows.Scan(&id, &sequence, &parent, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				_ = rows.Close()
				return nil, err
			}
			parent = strings.ToLower(parent)
			if known[parent] {
				children[parent] = append(children[parent], table)
				indegree[table]++
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	queue := make([]string, 0, len(tables))
	for _, table := range tables {
		if indegree[table] == 0 {
			queue = append(queue, table)
		}
	}
	ordered := make([]string, 0, len(tables))
	for len(queue) > 0 {
		table := queue[0]
		queue = queue[1:]
		ordered = append(ordered, table)
		for _, child := range children[table] {
			indegree[child]--
			if indegree[child] == 0 {
				queue = append(queue, child)
			}
		}
	}
	if len(ordered) != len(tables) {
		return nil, fmt.Errorf("database cache schema has a foreign-key cycle")
	}
	return ordered, nil
}

func (c *readCache) syncTable(ctx context.Context, tx *sql.Tx, remote *sql.DB, driver Driver, table string) error {
	remoteTable := mapDatabaseName(table, driver)
	keyColumns, err := c.primaryKeyColumns(ctx, table)
	if err != nil {
		return err
	}
	if len(keyColumns) == 0 {
		return fmt.Errorf("table has no primary key")
	}
	columns, err := c.tableColumns(ctx, table)
	if err != nil {
		return err
	}
	if len(columns) == 0 {
		return nil
	}
	updatedAt := ""
	for _, column := range columns {
		if strings.EqualFold(column, "updated_at") {
			updatedAt = column
			break
		}
	}
	var watermark string
	initial := true
	if err := c.readDB.QueryRowContext(ctx, `SELECT watermark FROM cache_meta WHERE table_name = ?`, table).Scan(&watermark); err == nil {
		initial = false
	} else if err != sql.ErrNoRows {
		return err
	}
	selectedColumns := make([]string, len(columns))
	for index, column := range columns {
		selectedColumns[index] = quoteIdentifier(column)
	}
	changedQuery := `SELECT ` + strings.Join(selectedColumns, `, `) + ` FROM ` + quoteIdentifier(remoteTable)
	if updatedAt != "" && !initial && watermark != "" {
		changedQuery += ` WHERE ` + quoteIdentifier(updatedAt) + ` >= ?`
	}
	changedQuery = translateDatabaseQuery(changedQuery, driver)
	args := []any(nil)
	if updatedAt != "" && !initial && watermark != "" {
		args = append(args, watermark)
	}
	rows, err := remote.QueryContext(ctx, changedQuery, args...)
	if err != nil {
		return err
	}
	remoteColumns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return err
	}
	values := make([][]any, 0)
	for rows.Next() {
		row := make([]any, len(remoteColumns))
		pointers := make([]any, len(remoteColumns))
		for i := range row {
			pointers[i] = &row[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			_ = rows.Close()
			return err
		}
		values = append(values, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if updatedAt != "" {
		var latest any
		maxQuery := translateDatabaseQuery(`SELECT MAX(`+quoteIdentifier(updatedAt)+`) FROM `+quoteIdentifier(remoteTable), driver)
		if err := remote.QueryRowContext(ctx, maxQuery).Scan(&latest); err != nil {
			return err
		}
		if latest != nil {
			watermark = fmt.Sprint(latest)
		}
	}
	query := `INSERT INTO ` + quoteIdentifier(table) + ` (` + quoteIdentifiers(remoteColumns) + `) VALUES (` + placeholders(len(remoteColumns)) + `) ON CONFLICT (` + quoteIdentifiers(keyColumns) + `) DO UPDATE SET ` + updateAssignments(remoteColumns, keyColumns)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	for _, row := range values {
		if _, err := tx.ExecContext(ctx, query, row...); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES(?,?,?) ON CONFLICT(table_name) DO UPDATE SET synced_at=excluded.synced_at, watermark=excluded.watermark`, table, stamp, watermark); err != nil {
		return err
	}
	return nil
}

func (c *readCache) reconcileTableDeletions(ctx context.Context, tx *sql.Tx, remote *sql.DB, driver Driver, table string) error {
	remoteTable := mapDatabaseName(table, driver)
	keyColumns, err := c.primaryKeyColumns(ctx, table)
	if err != nil {
		return err
	}
	remoteKeys, err := readKeySet(ctx, remote, driver, remoteTable, keyColumns)
	if err != nil {
		return err
	}
	localKeys, err := readKeyRows(ctx, c.readDB, table, keyColumns)
	if err != nil {
		return err
	}
	deleteQuery := `DELETE FROM ` + quoteIdentifier(table) + ` WHERE ` + keyPredicate(keyColumns)
	for _, key := range localKeys {
		if _, exists := remoteKeys[keySetKey(key)]; exists {
			continue
		}
		if _, err := tx.ExecContext(ctx, deleteQuery, key...); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE cache_meta SET synced_at=? WHERE table_name=?`, time.Now().UTC().Format(time.RFC3339Nano), table); err != nil {
		return err
	}
	return nil
}

func (c *readCache) tableColumns(ctx context.Context, table string) ([]string, error) {
	rows, err := c.readDB.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columns := make([]string, 0)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, err
		}
		columns = append(columns, name)
	}
	return columns, rows.Err()
}

func (c *readCache) primaryKeyColumns(ctx context.Context, table string) ([]string, error) {
	rows, err := c.readDB.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	primary := make(map[int]string)
	for rows.Next() {
		var cid, notNull, order int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &order); err != nil {
			return nil, err
		}
		if order > 0 {
			primary[order] = name
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	orders := make([]int, 0, len(primary))
	for order := range primary {
		orders = append(orders, order)
	}
	sort.Ints(orders)
	columns := make([]string, 0, len(orders))
	for _, order := range orders {
		columns = append(columns, primary[order])
	}
	return columns, nil
}

func readKeyRows(ctx context.Context, db *sql.DB, table string, columns []string) ([][]any, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+quoteIdentifiers(columns)+` FROM `+quoteIdentifier(table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return collectValues(rows, len(columns))
}

func readKeySet(ctx context.Context, db *sql.DB, driver Driver, table string, columns []string) (map[string]struct{}, error) {
	query := translateDatabaseQuery(`SELECT `+quoteIdentifiers(columns)+` FROM `+quoteIdentifier(table), driver)
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	values, err := collectValues(rows, len(columns))
	if err != nil {
		return nil, err
	}
	keys := make(map[string]struct{}, len(values))
	for _, value := range values {
		keys[keySetKey(value)] = struct{}{}
	}
	return keys, nil
}

func collectValues(rows *sql.Rows, count int) ([][]any, error) {
	values := make([][]any, 0)
	for rows.Next() {
		row := make([]any, count)
		pointers := make([]any, count)
		for i := range row {
			pointers[i] = &row[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		values = append(values, row)
	}
	return values, rows.Err()
}

func keySetKey(values []any) string { return fmt.Sprintf("%#v", values) }

func keyPredicate(columns []string) string {
	parts := make([]string, len(columns))
	for i, column := range columns {
		parts[i] = quoteIdentifier(column) + " = ?"
	}
	return strings.Join(parts, " AND ")
}

func updateAssignments(columns, keyColumns []string) string {
	keys := make(map[string]bool, len(keyColumns))
	for _, column := range keyColumns {
		keys[strings.ToLower(column)] = true
	}
	assignments := make([]string, 0, len(columns))
	for _, column := range columns {
		if !keys[strings.ToLower(column)] {
			assignments = append(assignments, quoteIdentifier(column)+" = excluded."+quoteIdentifier(column))
		}
	}
	if len(assignments) == 0 {
		return quoteIdentifier(keyColumns[0]) + " = excluded." + quoteIdentifier(keyColumns[0])
	}
	return strings.Join(assignments, ",")
}

func quoteIdentifier(identifier string) string {
	return `"` + strings.ReplaceAll(identifier, `"`, `""`) + `"`
}

func quoteIdentifiers(identifiers []string) string {
	quoted := make([]string, len(identifiers))
	for i, identifier := range identifiers {
		quoted[i] = quoteIdentifier(identifier)
	}
	return strings.Join(quoted, ",")
}

func placeholders(count int) string {
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}
