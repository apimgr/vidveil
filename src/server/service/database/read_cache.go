// SPDX-License-Identifier: MIT
// AI.md PART 10: local SQLite mirror for remote databases.
package database

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/server/service/logging"
)

type readCache struct {
	app                  *AppDatabase
	owner                *AppDatabase
	db                   *sql.DB
	readDB               *sql.DB
	path                 string
	maxAge               time.Duration
	mu                   sync.RWMutex
	syncMu               sync.Mutex
	syncGate             sync.RWMutex
	dirty                map[string]bool
	remoteUp             atomic.Bool
	degraded             atomic.Bool
	writesEnabled        atomic.Bool
	offlineWritesEnabled atomic.Bool
	syncing              atomic.Bool
	degradedSince        atomic.Int64
	degradedLastLog      atomic.Int64
	encryptionKey        string
}

type journalTrigger struct {
	name string
	sql  string
}

func (c *readCache) markRemoteUnavailable(failure ...error) {
	if c == nil {
		return
	}
	c.remoteUp.Store(false)
	wasDegraded := c.degraded.Swap(true)
	if c.hasCompleteSnapshot(context.Background()) {
		c.offlineWritesEnabled.Store(true)
		now := time.Now().UTC()
		since := c.degradedSince.Load()
		if since == 0 {
			c.degradedSince.CompareAndSwap(0, now.Unix())
			since = c.degradedSince.Load()
		}
		if c.shouldLogRemoteUnavailable(now, wasDegraded) {
			c.emitRemoteUnavailable(wasDegraded, since, failure...)
		}
	}
}

func (c *readCache) shouldLogRemoteUnavailable(now time.Time, wasDegraded bool) bool {
	if !wasDegraded {
		return c.degradedLastLog.CompareAndSwap(0, now.Unix())
	}
	for {
		lastLog := c.degradedLastLog.Load()
		if lastLog == 0 {
			return c.degradedLastLog.CompareAndSwap(0, now.Unix())
		}
		if now.Unix()-lastLog < int64((15*time.Minute)/time.Second) {
			return false
		}
		if c.degradedLastLog.CompareAndSwap(lastLog, now.Unix()) {
			return true
		}
	}
}

func (c *readCache) emitRemoteUnavailable(wasDegraded bool, since int64, failure ...error) {
	errorText := "remote database connection failed"
	if len(failure) > 0 && failure[0] != nil {
		if sanitized := logging.SanitizeLogFields(map[string]interface{}{"error": failure[0].Error()}); sanitized != nil {
			if value, ok := sanitized["error"].(string); ok && value != "" {
				errorText = value
			}
		}
	}
	details := map[string]interface{}{
		"since": time.Unix(since, 0).UTC().Format(time.RFC3339),
		"error": errorText,
	}
	if !wasDegraded {
		c.auditEvent("db.degraded", details)
		c.lifecycleEvent("db.degraded", details)
		return
	}
	c.lifecycleEvent("db.degraded_repeat", details)
}

func (c *readCache) auditEvent(event string, details map[string]interface{}) {
	if c == nil {
		return
	}
	if c.owner != nil {
		c.owner.emitMirrorAudit(event, details)
		return
	}
	if c.app != nil {
		c.app.emitMirrorAudit(event, details)
	}
}

func (c *readCache) lifecycleEvent(event string, details map[string]interface{}) {
	if c != nil && c.owner != nil {
		c.owner.emitMirrorLifecycle(event, details)
	}
}

func openReadCache(cfg ReadCacheConfig) (*readCache, error) {
	cachePath, err := prepareReadCachePath(cfg.Path)
	if err != nil {
		return nil, err
	}
	return openReadCacheDatabase(cfg, cachePath)
}

func prepareReadCachePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("local SQLite database mirror path is required")
	}
	cachePath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve database cache path: %w", err)
	}
	cacheDir := filepath.Dir(cachePath)
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return "", fmt.Errorf("create database cache directory: %w", err)
	}
	dirInfo, err := os.Lstat(cacheDir)
	if err != nil {
		return "", fmt.Errorf("inspect database cache directory: %w", err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() || !cachePathPrivate(cacheDir, dirInfo) {
		return "", fmt.Errorf("database cache directory must be a private directory owned by the server process")
	}
	if err := prepareReadCacheFile(cachePath); err != nil {
		return "", err
	}
	return cachePath, nil
}

func openReadCacheDatabase(cfg ReadCacheConfig, cachePath string) (*readCache, error) {
	manager, err := NewSchemaManager(cachePath)
	if err != nil {
		return nil, fmt.Errorf("open SQLite database cache: %w", err)
	}
	if err := manager.EnsureSchema(); err != nil {
		_ = manager.Close()
		return nil, fmt.Errorf("initialize SQLite database cache schema: %w", err)
	}
	cacheApp := manager.GetAppDatabase()
	cache := &readCache{
		app: cacheApp, db: cacheApp.db, readDB: cacheApp.readDB, path: cachePath,
		maxAge: cfg.MaxAge, dirty: make(map[string]bool), encryptionKey: cfg.EncryptionKey,
	}
	if err := cacheApp.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS cache_meta (table_name TEXT PRIMARY KEY, synced_at TEXT NOT NULL, watermark TEXT NOT NULL DEFAULT '')`)
		return err
	}); err != nil {
		_ = manager.Close()
		return nil, fmt.Errorf("create SQLite database cache metadata: %w", err)
	}
	if err := cache.installJournal(context.Background()); err != nil {
		_ = manager.Close()
		return nil, fmt.Errorf("initialize SQLite mirror journal: %w", err)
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
	return cache, nil
}

func (c *readCache) installJournal(ctx context.Context) error {
	triggers, err := c.journalTriggers(ctx)
	if err != nil {
		return err
	}
	return c.installJournalSchema(ctx, triggers)
}

func (c *readCache) journalTriggers(ctx context.Context) ([]journalTrigger, error) {
	tables := make([]string, 0)
	for table := range databaseObjectNames() {
		if cacheableTable(table) && !strings.HasPrefix(table, "idx_") {
			tables = append(tables, table)
		}
	}
	sort.Strings(tables)
	triggers := make([]journalTrigger, 0, len(tables)*3)
	for _, table := range tables {
		columns, err := c.tableColumns(ctx, table)
		if err != nil {
			return nil, fmt.Errorf("inspect journal table %s: %w", table, err)
		}
		columnTypes, err := c.tableColumnTypes(ctx, table)
		if err != nil {
			return nil, fmt.Errorf("inspect journal column types for %s: %w", table, err)
		}
		keyColumns, err := c.primaryKeyColumns(ctx, table)
		if err != nil {
			return nil, fmt.Errorf("inspect journal key for %s: %w", table, err)
		}
		if len(columns) == 0 || len(keyColumns) == 0 {
			return nil, fmt.Errorf("journal table %s has no columns or primary key", table)
		}
		rowKey := sqliteJSONExpression(keyColumns, "NEW", nil)
		oldRowKey := sqliteJSONExpression(keyColumns, "OLD", nil)
		rowData := sqliteJSONExpression(columns, "NEW", columnTypes)
		baseRow := sqliteJSONExpression(columns, "OLD", columnTypes)
		updatedAt := "NULL"
		for _, column := range columns {
			if strings.EqualFold(column, "updated_at") {
				updatedAt = "CAST(OLD." + quoteIdentifier(column) + " AS TEXT)"
				break
			}
		}
		for _, operation := range []string{"insert", "update", "delete"} {
			name := "mirror_journal_" + table + "_" + operation
			statement, err := journalTriggerSQL(name, table, operation, rowKey, oldRowKey, rowData, baseRow, updatedAt)
			if err != nil {
				return nil, err
			}
			triggers = append(triggers, journalTrigger{name: name, sql: statement})
		}
	}
	return triggers, nil
}

func (c *readCache) installJournalSchema(ctx context.Context, triggers []journalTrigger) error {
	return c.app.Write(ctx, func(tx *sql.Tx) error {
		statements := []string{
			`CREATE TABLE IF NOT EXISTS mirror_control (id INTEGER PRIMARY KEY CHECK (id=1), journal_enabled INTEGER NOT NULL DEFAULT 0)`,
			`INSERT OR IGNORE INTO mirror_control(id,journal_enabled) VALUES(1,0)`,
			`CREATE TABLE IF NOT EXISTS mirror_journal (seq INTEGER PRIMARY KEY AUTOINCREMENT, table_name TEXT NOT NULL, row_key TEXT NOT NULL, op TEXT NOT NULL CHECK (op IN ('insert','update','delete')), row_data TEXT, base_updated_at TEXT, base_row TEXT, written_at TEXT NOT NULL)`,
		}
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		for _, item := range triggers {
			if _, err := tx.ExecContext(ctx, item.sql); err != nil {
				return fmt.Errorf("create %s: %w", item.name, err)
			}
		}
		return nil
	})
}

func sqliteJSONExpression(columns []string, row string, columnTypes map[string]string) string {
	parts := make([]string, 0, len(columns)*2)
	for _, column := range columns {
		value := row + "." + quoteIdentifier(column)
		if strings.Contains(strings.ToUpper(columnTypes[strings.ToLower(column)]), "BLOB") {
			value = "CASE WHEN " + value + " IS NULL THEN NULL ELSE json_object('$blob_hex',hex(" + value + ")) END"
		}
		parts = append(parts, "'"+strings.ReplaceAll(column, "'", "''")+"'", value)
	}
	return "json_object(" + strings.Join(parts, ",") + ")"
}

func decodeJournalObject(encoded string) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(encoded))
	decoder.UseNumber()
	var values map[string]any
	if err := decoder.Decode(&values); err != nil {
		return nil, err
	}
	decoded, err := decodeJournalValue(values)
	if err != nil {
		return nil, err
	}
	result, ok := decoded.(map[string]any)
	if !ok {
		return nil, errors.New("journal value is not a JSON object")
	}
	return result, nil
}

func decodeJournalValue(value any) (any, error) {
	switch typed := value.(type) {
	case json.Number:
		if integer, err := typed.Int64(); err == nil {
			return integer, nil
		}
		return typed.Float64()
	case map[string]any:
		if len(typed) == 1 {
			if hexValue, ok := typed["$blob_hex"].(string); ok {
				decoded, err := hex.DecodeString(hexValue)
				if err != nil {
					return nil, fmt.Errorf("decode journal BLOB value: %w", err)
				}
				return decoded, nil
			}
		}
		decoded := make(map[string]any, len(typed))
		for key, item := range typed {
			value, err := decodeJournalValue(item)
			if err != nil {
				return nil, err
			}
			decoded[key] = value
		}
		return decoded, nil
	case []any:
		decoded := make([]any, len(typed))
		for index, item := range typed {
			value, err := decodeJournalValue(item)
			if err != nil {
				return nil, err
			}
			decoded[index] = value
		}
		return decoded, nil
	default:
		return value, nil
	}
}

func journalTriggerSQL(name, table, operation, rowKey, oldRowKey, rowData, baseRow, updatedAt string) (string, error) {
	key := oldRowKey
	data := "NULL"
	base := "NULL"
	baseUpdatedAt := "NULL"
	switch operation {
	case "insert":
		key, data = rowKey, rowData
	case "update":
		key, data, base, baseUpdatedAt = oldRowKey, rowData, baseRow, updatedAt
	case "delete":
		base, baseUpdatedAt = baseRow, updatedAt
	default:
		return "", fmt.Errorf("unsupported journal trigger operation %q", operation)
	}
	return `CREATE TRIGGER IF NOT EXISTS ` + quoteIdentifier(name) + ` AFTER ` + strings.ToUpper(operation) + ` ON ` + quoteIdentifier(table) + ` WHEN (SELECT journal_enabled FROM mirror_control WHERE id=1)=1 BEGIN INSERT INTO mirror_journal(table_name,row_key,op,row_data,base_updated_at,base_row,written_at) VALUES('` + strings.ReplaceAll(table, "'", "''") + `',` + key + `,'` + operation + `',` + data + `,` + baseUpdatedAt + `,` + base + `,strftime('%Y-%m-%dT%H:%M:%fZ','now')); END`, nil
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
	if name == "" || strings.HasPrefix(name, "rate_limit") {
		return false
	}
	_, ok := databaseObjectNames()[name]
	return ok
}

func (c *readCache) encryptSecretRow(columns []string, row []any) error {
	if c == nil {
		return errors.New("database mirror is unavailable")
	}
	for index, column := range columns {
		if !strings.EqualFold(column, "value") {
			continue
		}
		if index >= len(row) || row[index] == nil {
			continue
		}
		var value string
		switch current := row[index].(type) {
		case string:
			value = current
		case []byte:
			value = string(current)
		default:
			return fmt.Errorf("app_secrets.%s has unsupported value type %T", column, row[index])
		}
		encrypted, err := encryptMirrorSecret(value, c.encryptionKey)
		if err != nil {
			return fmt.Errorf("encrypt mirrored app_secrets.%s: %w", column, err)
		}
		row[index] = encrypted
	}
	return nil
}

func (c *readCache) decryptSecretValues(query string, destinations []any) error {
	if c == nil || !queryReferencesTable(query, "app_secrets") {
		return nil
	}
	for _, destination := range destinations {
		var value string
		var assign func(string)
		switch target := destination.(type) {
		case *string:
			value, assign = *target, func(decrypted string) { *target = decrypted }
		case *sql.NullString:
			if !target.Valid {
				continue
			}
			value, assign = target.String, func(decrypted string) { target.String = decrypted }
		case *[]byte:
			value, assign = string(*target), func(decrypted string) { *target = []byte(decrypted) }
		case *any:
			switch current := (*target).(type) {
			case string:
				value, assign = current, func(decrypted string) { *target = decrypted }
			case []byte:
				value, assign = string(current), func(decrypted string) { *target = []byte(decrypted) }
			}
		}
		if assign == nil || !strings.HasPrefix(value, "enc:v1:") {
			continue
		}
		decrypted, err := decryptMirrorSecret(value, c.encryptionKey)
		if err != nil {
			return fmt.Errorf("decrypt mirrored app_secrets value: %w", err)
		}
		assign(decrypted)
	}
	return nil
}

func encryptMirrorSecret(value, key string) (string, error) {
	if strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	ciphertext, err := sealMirrorSecret(value, key)
	if err != nil {
		return "", err
	}
	return "enc:v1:" + base64.StdEncoding.EncodeToString(ciphertext), nil
}

func decryptMirrorSecret(value, key string) (string, error) {
	if !strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	sealed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(value, "enc:v1:"))
	if err != nil {
		return "", errors.New("invalid encrypted app_secrets value")
	}
	block, err := mirrorSecretCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(sealed) < aead.NonceSize() {
		return "", errors.New("invalid encrypted app_secrets nonce")
	}
	plaintext, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
	if err != nil {
		return "", errors.New("cannot decrypt mirrored app_secrets value")
	}
	return string(plaintext), nil
}

func sealMirrorSecret(value, key string) ([]byte, error) {
	block, err := mirrorSecretCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate mirror secret nonce: %w", err)
	}
	return aead.Seal(nonce, nonce, []byte(value), nil), nil
}

func mirrorSecretCipher(key string) (cipher.Block, error) {
	keyBytes, err := hex.DecodeString(key)
	if err != nil || len(keyBytes) != 32 {
		return nil, errors.New("security.encryption_key must be 32-byte hex")
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return nil, fmt.Errorf("initialize mirror secret cipher: %w", err)
	}
	return block, nil
}

func queryReferencesTable(query, table string) bool {
	for _, name := range queryTables(query) {
		if strings.EqualFold(name, table) {
			return true
		}
	}
	return false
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

func (c *readCache) isSynchronized(ctx context.Context, table string) bool {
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
	if err := c.readDB.QueryRowContext(ctx, `SELECT synced_at FROM cache_meta WHERE table_name = ?`, table).Scan(&synced); err != nil {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, synced)
	return err == nil
}

func (c *readCache) hasCompleteSnapshot(ctx context.Context) bool {
	if c == nil {
		return false
	}
	for table := range databaseObjectNames() {
		if cacheableTable(table) && !strings.HasPrefix(table, "idx_") && !c.isSynchronized(ctx, table) {
			return false
		}
	}
	return true
}

func (c *readCache) hasPendingJournal(ctx context.Context) (bool, error) {
	if c == nil {
		return false, errors.New("database mirror is unavailable")
	}
	var count int
	if err := c.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&count); err != nil {
		return false, fmt.Errorf("inspect pending database mirror journal: %w", err)
	}
	return count != 0, nil
}

func (c *readCache) writeJournaled(ctx context.Context, fn func(*sql.Tx) error) error {
	if c == nil || c.app == nil {
		return errors.New("database mirror is unavailable")
	}
	if fn == nil {
		return errors.New("database mirror write callback is required")
	}
	if !c.syncGate.TryRLock() {
		return ErrDatabaseSyncInProgress
	}
	defer c.syncGate.RUnlock()
	if c.syncing.Load() {
		return ErrDatabaseSyncInProgress
	}
	if !c.degraded.Load() {
		return ErrDatabaseSyncInProgress
	}
	if !c.hasCompleteSnapshot(ctx) {
		return errors.New("database mirror writes require a complete synchronized snapshot")
	}
	return c.app.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE mirror_control SET journal_enabled=1 WHERE id=1`); err != nil {
			return fmt.Errorf("enable database mirror journal: %w", err)
		}
		if err := fn(tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE mirror_control SET journal_enabled=0 WHERE id=1`); err != nil {
			return fmt.Errorf("disable database mirror journal: %w", err)
		}
		return nil
	})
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
	pending, err := c.hasPendingJournal(ctx)
	if err != nil {
		return err
	}
	if pending {
		return errors.New("cannot clear database mirror while journal entries are pending")
	}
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

func (c *readCache) syncLocked(ctx context.Context, remote *sql.DB, driver Driver) (resultErr error) {
	if err := c.probeSyncRemote(ctx, remote); err != nil {
		return err
	}
	defer func() {
		if isDatabaseConnectionError(resultErr) {
			c.markRemoteUnavailable(resultErr)
		}
	}()
	wasDegraded := c.degraded.Load()
	hadCompleteSnapshot := c.hasCompleteSnapshot(ctx)
	replay, err := c.replayPendingJournalAndLock(ctx, remote, driver)
	if err != nil {
		return err
	}
	syncGateHeld := true
	defer func() {
		if syncGateHeld {
			c.releaseSyncGate()
		}
	}()
	if err := c.syncTables(ctx, remote, driver, wasDegraded); err != nil {
		return err
	}
	c.finishSyncState()
	c.syncGate.Unlock()
	syncGateHeld = false
	c.reportSyncRecovery(wasDegraded, hadCompleteSnapshot, replay)
	return nil
}

type journalReplayResult struct {
	writes    int
	conflicts int
}

func (c *readCache) probeSyncRemote(ctx context.Context, remote *sql.DB) error {
	if err := remote.PingContext(ctx); err != nil {
		c.markRemoteUnavailable(err)
		return fmt.Errorf("probe remote database before mirror sync: %w", err)
	}
	c.remoteUp.Store(true)
	return nil
}

func (c *readCache) replayPendingJournalAndLock(ctx context.Context, remote *sql.DB, driver Driver) (journalReplayResult, error) {
	var result journalReplayResult
	for {
		writes, conflicts, err := c.replayJournal(ctx, remote, driver)
		result.writes += writes
		result.conflicts += conflicts
		if err != nil {
			return result, fmt.Errorf("replay local database mirror journal: %w", err)
		}
		c.syncGate.Lock()
		pending, err := c.hasPendingJournal(ctx)
		if err != nil {
			c.syncGate.Unlock()
			return result, err
		}
		if pending {
			c.syncGate.Unlock()
			continue
		}
		c.syncing.Store(true)
		return result, nil
	}
}

func (c *readCache) releaseSyncGate() {
	c.syncing.Store(false)
	c.syncGate.Unlock()
}

func (c *readCache) syncTables(ctx context.Context, remote *sql.DB, driver Driver, replace bool) error {
	tables, err := c.orderedCacheTables(ctx)
	if err != nil {
		return err
	}
	if replace {
		return c.fullSyncTables(ctx, remote, driver, tables)
	}
	return c.incrementalSyncTables(ctx, remote, driver, tables)
}

func (c *readCache) orderedCacheTables(ctx context.Context) ([]string, error) {
	tables := make([]string, 0)
	for name := range databaseObjectNames() {
		if cacheableTable(name) && !strings.HasPrefix(name, "idx_") {
			tables = append(tables, name)
		}
	}
	return c.orderTables(ctx, tables)
}

func (c *readCache) incrementalSyncTables(ctx context.Context, remote *sql.DB, driver Driver, tables []string) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin SQLite read-cache sync: %w", err)
	}
	for _, table := range tables {
		if err := ctx.Err(); err != nil {
			return rollbackSyncTransaction(tx, err)
		}
		if err := c.syncTable(ctx, tx, remote, driver, table, false); err != nil {
			return rollbackSyncTransaction(tx, fmt.Errorf("sync cached table %s: %w", table, err))
		}
	}
	for _, table := range reverseTableOrder(tables) {
		if err := ctx.Err(); err != nil {
			return rollbackSyncTransaction(tx, err)
		}
		if err := c.reconcileTableDeletions(ctx, tx, remote, driver, table); err != nil {
			return rollbackSyncTransaction(tx, fmt.Errorf("reconcile cached table %s: %w", table, err))
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit SQLite read-cache sync: %w", err)
	}
	return nil
}

func rollbackSyncTransaction(tx *sql.Tx, cause error) error {
	if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
		return errors.Join(cause, fmt.Errorf("rollback SQLite read-cache sync: %w", rollbackErr))
	}
	return cause
}

func (c *readCache) finishSyncState() {
	c.mu.Lock()
	c.dirty = make(map[string]bool)
	c.mu.Unlock()
	c.remoteUp.Store(true)
	c.offlineWritesEnabled.Store(true)
	c.degraded.Store(false)
	c.syncing.Store(false)
}

func (c *readCache) reportSyncRecovery(wasDegraded, hadCompleteSnapshot bool, replay journalReplayResult) {
	if wasDegraded && hadCompleteSnapshot {
		since := c.degradedSince.Load()
		duration := time.Duration(0)
		if since > 0 {
			duration = time.Since(time.Unix(since, 0))
		}
		details := map[string]interface{}{
			"duration": duration.String(), "replayed_writes": replay.writes, "conflicts": replay.conflicts,
		}
		c.auditEvent("db.recovered", details)
		c.lifecycleEvent("db.recovered", details)
	}
	c.degradedSince.Store(0)
	c.degradedLastLog.Store(0)
}

func (c *readCache) fullSyncTables(ctx context.Context, remote *sql.DB, driver Driver, tables []string) (resultErr error) {
	conn, err := c.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open SQLite connection for full mirror sync: %w", err)
	}
	defer closeFullSyncConnection(conn, &resultErr)
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
		return fmt.Errorf("disable SQLite mirror foreign keys for full sync: %w", err)
	}
	for _, table := range tables {
		if err := ctx.Err(); err != nil {
			return err
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin full sync transaction for %s: %w", table, err)
		}
		if err := c.syncTable(ctx, tx, remote, driver, table, true); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("full sync cached table %s: %w", table, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit full sync transaction for %s: %w", table, err)
		}
	}
	rows, err := conn.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return fmt.Errorf("verify full-sync foreign keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var table string
		var rowID any
		var parent string
		var foreignKey int
		if err := rows.Scan(&table, &rowID, &parent, &foreignKey); err != nil {
			return fmt.Errorf("read full-sync foreign-key violation: %w", err)
		}
		return fmt.Errorf("full sync left a foreign-key violation in %s", table)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read full-sync foreign-key check: %w", err)
	}
	return nil
}

func closeFullSyncConnection(conn *sql.Conn, resultErr *error) {
	if _, err := conn.ExecContext(context.Background(), `PRAGMA foreign_keys=ON`); err != nil {
		*resultErr = errors.Join(*resultErr, fmt.Errorf("restore SQLite mirror foreign keys: %w", err))
	}
	if err := conn.Close(); err != nil {
		*resultErr = errors.Join(*resultErr, fmt.Errorf("close SQLite full-sync connection: %w", err))
	}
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
	indegree, children, err := c.readForeignKeyDependencies(ctx, tables)
	if err != nil {
		return nil, err
	}
	return topologicallyOrderTables(tables, indegree, children)
}

func (c *readCache) readForeignKeyDependencies(ctx context.Context, tables []string) (map[string]int, map[string][]string, error) {
	known := make(map[string]bool, len(tables))
	indegree := make(map[string]int, len(tables))
	children := make(map[string][]string, len(tables))
	for _, table := range tables {
		known[table] = true
	}
	for _, table := range tables {
		rows, err := c.readDB.QueryContext(ctx, `SELECT id, seq, "table", "from", "to", on_update, on_delete, match FROM pragma_foreign_key_list(?)`, table)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id, sequence int
			var parent, from, to, onUpdate, onDelete, match string
			if err := rows.Scan(&id, &sequence, &parent, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				_ = rows.Close()
				return nil, nil, err
			}
			parent = strings.ToLower(parent)
			if known[parent] {
				children[parent] = append(children[parent], table)
				indegree[table]++
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, nil, err
		}
	}
	return indegree, children, nil
}

func topologicallyOrderTables(tables []string, indegree map[string]int, children map[string][]string) ([]string, error) {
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

func (c *readCache) syncTable(ctx context.Context, tx *sql.Tx, remote *sql.DB, driver Driver, table string, replace bool) error {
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
	updatedAt := updatedAtColumn(columns)
	watermark, initial, err := c.loadSyncWatermark(ctx, table, replace)
	if err != nil {
		return err
	}
	incremental := !replace && updatedAt != "" && !initial && watermark != ""
	remoteColumns, values, err := c.readRemoteTableRows(ctx, remote, driver, table, remoteTable, columns, updatedAt, watermark, incremental)
	if err != nil {
		return err
	}
	if updatedAt != "" {
		watermark, err = latestRemoteWatermark(ctx, remote, driver, remoteTable, updatedAt, watermark)
		if err != nil {
			return err
		}
	}
	return c.applySyncedTableRows(ctx, tx, table, keyColumns, remoteColumns, values, watermark, replace)
}

func updatedAtColumn(columns []string) string {
	for _, column := range columns {
		if strings.EqualFold(column, "updated_at") {
			return column
		}
	}
	return ""
}

func (c *readCache) loadSyncWatermark(ctx context.Context, table string, replace bool) (string, bool, error) {
	if replace {
		return "", true, nil
	}
	var watermark string
	if err := c.readDB.QueryRowContext(ctx, `SELECT watermark FROM cache_meta WHERE table_name = ?`, table).Scan(&watermark); err != nil {
		if err == sql.ErrNoRows {
			return "", true, nil
		}
		return "", false, err
	}
	return watermark, false, nil
}

func (c *readCache) readRemoteTableRows(ctx context.Context, remote *sql.DB, driver Driver, table, remoteTable string, columns []string, updatedAt, watermark string, incremental bool) ([]string, [][]any, error) {
	selectedColumns := make([]string, len(columns))
	for index, column := range columns {
		selectedColumns[index] = quoteIdentifier(column)
	}
	changedQuery := `SELECT ` + strings.Join(selectedColumns, `, `) + ` FROM ` + quoteIdentifier(remoteTable)
	if incremental {
		changedQuery += ` WHERE ` + quoteIdentifier(updatedAt) + ` >= ?`
	}
	changedQuery = translateDatabaseQuery(changedQuery, driver)
	args := []any(nil)
	if incremental {
		args = append(args, watermark)
	}
	rows, err := remote.QueryContext(ctx, changedQuery, args...)
	if err != nil {
		return nil, nil, err
	}
	return c.readRemoteRows(rows, table)
}

func (c *readCache) readRemoteRows(rows *sql.Rows, table string) ([]string, [][]any, error) {
	remoteColumns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return nil, nil, err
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
			return nil, nil, err
		}
		if table == "app_secrets" {
			if err := c.encryptSecretRow(remoteColumns, row); err != nil {
				_ = rows.Close()
				return nil, nil, err
			}
		}
		values = append(values, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, nil, err
	}
	return remoteColumns, values, nil
}

func latestRemoteWatermark(ctx context.Context, remote *sql.DB, driver Driver, remoteTable, updatedAt, current string) (string, error) {
	var latest any
	maxQuery := translateDatabaseQuery(`SELECT MAX(`+quoteIdentifier(updatedAt)+`) FROM `+quoteIdentifier(remoteTable), driver)
	if err := remote.QueryRowContext(ctx, maxQuery).Scan(&latest); err != nil {
		return "", err
	}
	if latest == nil {
		return current, nil
	}
	return fmt.Sprint(latest), nil
}

func (c *readCache) applySyncedTableRows(ctx context.Context, tx *sql.Tx, table string, keyColumns, remoteColumns []string, values [][]any, watermark string, replace bool) error {
	query := `INSERT INTO ` + quoteIdentifier(table) + ` (` + quoteIdentifiers(remoteColumns) + `) VALUES (` + placeholders(len(remoteColumns)) + `) ON CONFLICT (` + quoteIdentifiers(keyColumns) + `) DO UPDATE SET ` + updateAssignments(remoteColumns, keyColumns)
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if replace {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+quoteIdentifier(table)); err != nil {
			return err
		}
	}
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

func (c *readCache) tableColumnTypes(ctx context.Context, table string) (map[string]string, error) {
	rows, err := c.readDB.QueryContext(ctx, `PRAGMA table_info(`+quoteIdentifier(table)+`)`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columnTypes := make(map[string]string)
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, err
		}
		columnTypes[strings.ToLower(name)] = dataType
	}
	return columnTypes, rows.Err()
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
