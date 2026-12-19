// SPDX-License-Identifier: MIT
package database

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
)

func TestOpenReadCacheRequiresPersistentPath(t *testing.T) {
	if _, err := openReadCache(ReadCacheConfig{}); err == nil {
		t.Fatal("database mirror opened without a persistent path")
	}
}

func privateReadCachePath(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private-cache")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal("create private cache directory:", err)
	}
	return filepath.Join(dir, "cache.db")
}

func TestReadCacheSyncOrdersParentsBeforeChildren(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	remote := remoteManager.GetAppDatabase()
	if err := remote.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO owners(id) VALUES('cache-order-owner')`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO favorites(owner_id, visitor_id, url, title) VALUES('cache-order-owner', 'visitor', 'https://example.test/item', 'item')`)
		return err
	}); err != nil {
		t.Fatal("seed remote foreign-key rows:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	rows, err := cache.readDB.QueryContext(ctx, `SELECT id, seq, "table", "from", "to", on_update, on_delete, match FROM pragma_foreign_key_list(?)`, "favorites")
	if err != nil {
		t.Fatal("inspect cached favorite foreign keys:", err)
	}
	foundOwnerForeignKey := false
	for rows.Next() {
		var id, sequence int
		var parent, from, to, onUpdate, onDelete, match string
		if err := rows.Scan(&id, &sequence, &parent, &from, &to, &onUpdate, &onDelete, &match); err != nil {
			_ = rows.Close()
			t.Fatal("scan cached favorite foreign key:", err)
		}
		foundOwnerForeignKey = foundOwnerForeignKey || parent == "owners"
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		t.Fatal("read cached favorite foreign keys:", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal("close cached favorite foreign keys:", err)
	}
	if !foundOwnerForeignKey {
		var ddl string
		if err := cache.readDB.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='favorites'`).Scan(&ddl); err != nil {
			t.Fatal("cached favorites table is missing the owners foreign key; read table DDL:", err)
		}
		t.Fatalf("cached favorites table is missing the owners foreign key: %s", ddl)
	}

	ordered, err := cache.orderTables(ctx, []string{"favorites", "owners"})
	if err != nil {
		t.Fatal("order foreign-key tables:", err)
	}
	if len(ordered) != 2 || ordered[0] != "owners" || ordered[1] != "favorites" {
		t.Fatalf("sync order = %v, want parent owners before child favorites", ordered)
	}
	deletionOrder := reverseTableOrder(ordered)
	if deletionOrder[0] != "favorites" || deletionOrder[1] != "owners" {
		t.Fatalf("delete order = %v, want child favorites before parent owners", deletionOrder)
	}
	if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err != nil {
		t.Fatal("sync cache with foreign-key rows:", err)
	}
	var count int
	if err := cache.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM favorites WHERE owner_id='cache-order-owner'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("cached favorite count = %d, err=%v; want 1", count, err)
	}
}

func TestReadCacheSyncFullyRefreshesTablesWithoutUpdatedAt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	remote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remote.Close() }()
	for _, db := range []*sql.DB{remote, cache.db} {
		if _, err := db.ExecContext(ctx, `CREATE TABLE mirror_full_refresh (id TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
			t.Fatal("create table without updated_at:", err)
		}
	}
	if _, err := remote.ExecContext(ctx, `INSERT INTO mirror_full_refresh(id,value) VALUES('one','initial')`); err != nil {
		t.Fatal("seed remote fixture:", err)
	}
	if err := syncReadCacheTestTable(ctx, cache, remote, "mirror_full_refresh"); err != nil {
		t.Fatal("initial full-table sync:", err)
	}
	if _, err := remote.ExecContext(ctx, `UPDATE mirror_full_refresh SET value='updated' WHERE id='one'`); err != nil {
		t.Fatal("update remote fixture:", err)
	}
	if _, err := remote.ExecContext(ctx, `INSERT INTO mirror_full_refresh(id,value) VALUES('two','added')`); err != nil {
		t.Fatal("add remote fixture row:", err)
	}
	if err := syncReadCacheTestTable(ctx, cache, remote, "mirror_full_refresh"); err != nil {
		t.Fatal("second full-table sync:", err)
	}
	if _, err := remote.ExecContext(ctx, `DELETE FROM mirror_full_refresh WHERE id='one'`); err != nil {
		t.Fatal("delete remote fixture row:", err)
	}
	if err := syncReadCacheTestTable(ctx, cache, remote, "mirror_full_refresh"); err != nil {
		t.Fatal("third full-table sync:", err)
	}
	var count int
	if err := cache.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_full_refresh`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("cached row count = %d, err=%v; want one row after remote deletion", count, err)
	}
	var value string
	if err := cache.db.QueryRowContext(ctx, `SELECT value FROM mirror_full_refresh WHERE id='two'`).Scan(&value); err != nil || value != "added" {
		t.Fatalf("cached added-row value = %q, err=%v; want added", value, err)
	}
}

func syncReadCacheTestTable(ctx context.Context, cache *readCache, remote *sql.DB, table string) error {
	tx, err := cache.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := cache.syncTable(ctx, tx, remote, DriverSQLite, table, false); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := cache.reconcileTableDeletions(ctx, tx, remote, DriverSQLite, table); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func TestReadCacheRequiresCompleteSnapshotAndProtectsPendingJournal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	if cache.hasCompleteSnapshot(ctx) {
		t.Fatal("empty cache reported a complete snapshot")
	}
	cache.degraded.Store(true)
	if err := cache.writeJournaled(ctx, func(*sql.Tx) error { return nil }); err == nil || !strings.Contains(err.Error(), "complete synchronized snapshot") {
		t.Fatalf("write to incomplete mirror error = %v; want complete snapshot guard", err)
	}
	cache.degraded.Store(false)
	if err := cache.Sync(ctx, remoteManager.GetAppDatabase().readDB, DriverSQLite); err != nil {
		t.Fatal("synchronize cache:", err)
	}
	if !cache.hasCompleteSnapshot(ctx) {
		t.Fatal("fully synchronized cache was not recognized as complete")
	}
	db := &AppDatabase{cache: cache}
	if db.RemoteFallbackActive(ctx) {
		t.Fatal("healthy remote reported active local fallback")
	}
	cache.markRemoteUnavailable()
	if !db.RemoteFallbackActive(ctx) {
		t.Fatal("degraded remote with a complete mirror did not report active fallback")
	}
	cache.mu.Lock()
	cache.dirty["health_stats"] = true
	cache.mu.Unlock()
	if cache.hasCompleteSnapshot(ctx) {
		t.Fatal("cache with a dirty table was recognized as complete")
	}
	if db.RemoteFallbackActive(ctx) {
		t.Fatal("degraded remote reported fallback with a dirty table")
	}
	cache.mu.Lock()
	delete(cache.dirty, "health_stats")
	cache.mu.Unlock()
	cache.degraded.Store(false)
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO mirror_journal(table_name,row_key,op,row_data,written_at) VALUES('health_stats','{}','insert','{}',?)`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("add pending journal entry:", err)
	}
	if err := cache.Sync(ctx, remoteManager.GetAppDatabase().readDB, DriverSQLite); err == nil || !strings.Contains(err.Error(), "journal") {
		t.Fatalf("sync with malformed journal error = %v; want journal replay error", err)
	}
	if err := cache.clearAfterSyncFailure(ctx); err == nil || !strings.Contains(err.Error(), "journal entries are pending") {
		t.Fatalf("clear with pending journal error = %v; want journal protection error", err)
	}
	var journalCount int
	if err := cache.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount); err != nil || journalCount != 1 {
		t.Fatalf("journal count after protected operations = %d, err=%v; want 1", journalCount, err)
	}
}

func TestReadCacheSyncsStandardTablesOutsideRateLimitCounters(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	if err := cache.Sync(ctx, remoteManager.GetAppDatabase().readDB, DriverSQLite); err != nil {
		t.Fatal("sync standard tables:", err)
	}
	for _, table := range []string{"audit_log", "scheduler_tasks", "scheduler_history", "captcha_challenges", "restore_seed_locks"} {
		if !cache.isUsable(ctx, table) {
			t.Errorf("standard table %q was not synchronized into the mirror", table)
		}
	}
	for _, table := range []string{"rate_limits", "rate_limit_counters"} {
		if cache.isUsable(ctx, table) {
			t.Errorf("rate-limit counter table %q must remain outside the mirror", table)
		}
	}
}

func TestOpenReadCacheRejectsSharedDirectoryWithoutChangingMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal("make shared-mode fixture:", err)
	}
	if _, err := openReadCache(ReadCacheConfig{Path: filepath.Join(dir, "cache.db")}); err == nil {
		t.Fatal("cache in a non-private directory unexpectedly opened")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal("stat cache directory:", err)
	}
	if info.Mode().Perm() != 0755 {
		t.Fatalf("cache parent mode changed to %04o, want 0755", info.Mode().Perm())
	}
}

func TestOpenReadCacheRejectsSymlinkCacheFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private-cache")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal("create private cache directory:", err)
	}
	target := filepath.Join(t.TempDir(), "unrelated.db")
	if err := os.WriteFile(target, []byte("unrelated"), 0644); err != nil {
		t.Fatal("create symlink target:", err)
	}
	path := filepath.Join(dir, "cache.db")
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := openReadCache(ReadCacheConfig{Path: path}); err == nil {
		t.Fatal("cache symlink unexpectedly opened")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal("stat symlink target:", err)
	}
	if info.Mode().Perm() != 0644 {
		t.Fatalf("symlink target mode changed to %04o, want 0644", info.Mode().Perm())
	}
}

func TestReadCacheSyncFreshnessOfflineAndDeletion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	encryptionKey := strings.Repeat("01", 32)
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	remote := remoteManager.GetAppDatabase()
	if err := remote.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',7,100)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_secrets(name,value,updated_at) VALUES('installation_secret','c2VjcmV0',?)`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO app_secrets(name,value,updated_at) VALUES('installation_secret_previous','b2xk',?)`, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal("seed remote fixture:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{
		Path: privateReadCachePath(t), MaxAge: time.Hour, EncryptionKey: encryptionKey,
	})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	cache.degraded.Store(true)
	if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err != nil {
		t.Fatal("initial cache sync:", err)
	}
	if cache.degraded.Load() {
		t.Fatal("successful full synchronization did not clear degraded mode")
	}
	if !cache.isUsable(ctx, "health_stats") {
		t.Fatal("freshly synced table is not cacheable")
	}
	var got int
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name='requests_total'`).Scan(&got); err != nil {
		t.Fatal("read cached value:", err)
	}
	if got != 7 {
		t.Fatalf("cached value = %d, want 7", got)
	}
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('stale_local',9,100)`); err != nil {
		t.Fatal("seed stale local row:", err)
	}
	cache.degraded.Store(true)
	if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err != nil {
		t.Fatal("full mirror replacement:", err)
	}
	if err := cache.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM health_stats WHERE name='stale_local'`).Scan(&got); err != nil {
		t.Fatal("check full mirror replacement:", err)
	}
	if got != 0 {
		t.Fatal("full mirror sync retained a row absent from the remote database")
	}
	if err := cache.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cache_meta WHERE table_name='app_secrets'`).Scan(&got); err != nil {
		t.Fatal("check secret cache metadata:", err)
	}
	if got != 1 {
		t.Fatalf("app_secrets cache metadata rows = %d, want 1", got)
	}
	var encryptedSecret string
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name='installation_secret'`).Scan(&encryptedSecret); err != nil {
		t.Fatal("read encrypted mirror secret:", err)
	}
	if !strings.HasPrefix(encryptedSecret, "enc:v1:") || encryptedSecret == "c2VjcmV0" {
		t.Fatalf("mirror secret was not encrypted: %q", encryptedSecret)
	}
	cachedDB := &AppDatabase{db: remote.db, readDB: remote.readDB, cache: cache, driver: DriverSQLite}
	secrets, err := cachedDB.ReadApplicationSecrets(ctx)
	if err != nil {
		t.Fatal("read application secrets from fresh mirror:", err)
	}
	if secrets["installation_secret"] != "c2VjcmV0" {
		t.Fatalf("fresh mirror application secret = %q, want c2VjcmV0", secrets["installation_secret"])
	}
	closedRemote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "unavailable.db"))
	if err != nil {
		t.Fatal("open offline remote handle:", err)
	}
	if err := closedRemote.Close(); err != nil {
		t.Fatal("close offline remote handle:", err)
	}
	cache.markRemoteUnavailable()
	cachedDB.readDB = closedRemote
	secrets, err = cachedDB.ReadApplicationSecrets(ctx)
	if err != nil {
		t.Fatal("read application secrets from degraded mirror:", err)
	}
	if secrets["installation_secret"] != "c2VjcmV0" {
		t.Fatalf("degraded mirror application secret = %q, want c2VjcmV0", secrets["installation_secret"])
	}
	reader := cachedReadPool{remote: closedRemote, cache: cache}
	var currentSecret, previousSecret string
	if err := reader.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name=?`, "installation_secret").Scan(&currentSecret); err != nil {
		t.Fatal("read mirrored app secrets while offline:", err)
	}
	if err := reader.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name=?`, "installation_secret_previous").Scan(&previousSecret); err != nil {
		t.Fatal("read previous mirrored app secret while offline:", err)
	}
	if currentSecret != "c2VjcmV0" || previousSecret != "b2xk" {
		t.Fatalf("decrypted mirror secrets = %q, %q; want c2VjcmV0 and b2xk", currentSecret, previousSecret)
	}
	rows, err := reader.QueryContext(ctx, `SELECT value FROM health_stats WHERE name=?`, "requests_total")
	if err != nil {
		t.Fatal("offline cache read:", err)
	}
	if !rows.Next() || rows.Scan(&got) != nil || got != 7 {
		_ = rows.Close()
		t.Fatal("offline cache did not return the synchronized value")
	}
	_ = rows.Close()
	if _, err := cache.db.ExecContext(ctx, `UPDATE cache_meta SET synced_at=? WHERE table_name='health_stats'`, time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("age cache metadata:", err)
	}
	if cache.isUsable(ctx, "health_stats") {
		t.Fatal("stale table is cacheable")
	}
	rows, err = reader.QueryContext(ctx, `SELECT value FROM health_stats WHERE name=?`, "requests_total")
	if err != nil {
		t.Fatal("stale offline mirror read:", err)
	}
	if !rows.Next() || rows.Scan(&got) != nil || got != 7 {
		_ = rows.Close()
		t.Fatal("offline mirror did not serve its last synchronized snapshot")
	}
	_ = rows.Close()
	if err := reader.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name=?`, "requests_total").Scan(&got); err != nil || got != 7 {
		t.Fatalf("stale offline mirror row = %d, err=%v; want 7", got, err)
	}
	trackedCtx, cacheState := dbstore.WithCacheState(ctx)
	if err := reader.QueryRowContext(trackedCtx, `SELECT value FROM health_stats WHERE name=?`, "missing").Scan(&got); err != sql.ErrNoRows {
		t.Fatalf("missing offline mirror row error = %v, want sql.ErrNoRows", err)
	}
	if cacheState.IsUnavailable() {
		t.Fatal("an absent row in a synchronized offline mirror was marked unavailable")
	}
	if _, err := cache.db.ExecContext(ctx, `UPDATE cache_meta SET synced_at=? WHERE table_name='health_stats'`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("refresh cache metadata:", err)
	}
	if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err != nil {
		t.Fatal("reconcile recovered remote before write-through:", err)
	}
	writeThroughDB := &AppDatabase{
		connectMu: remote.connectMu, db: remote.db, readDB: remote.readDB,
		cache: cache, driver: remote.driver, config: remote.config, ctx: remote.ctx,
	}
	writeThroughDB.cache.writesEnabled.Store(true)
	if err := writeThroughDB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE health_stats SET value=8,updated_at=200 WHERE name='requests_total'`)
		return err
	}); err != nil {
		t.Fatal("write through remote fixture:", err)
	}
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name='requests_total'`).Scan(&got); err != nil || got != 8 {
		t.Fatalf("write-through cached value = %d, err=%v; want 8", got, err)
	}
	if err := writeThroughDB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM health_stats WHERE name='requests_total'`)
		return err
	}); err != nil {
		t.Fatal("delete remote fixture:", err)
	}
	if err := cache.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM health_stats WHERE name='requests_total'`).Scan(&got); err != nil {
		t.Fatal("check deleted cached row:", err)
	}
	if got != 0 {
		t.Fatal("remote deletion was not reconciled in the cache")
	}
}

func TestReadCacheJournalCapturesRowsInTheWriteTransaction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open local mirror:", err)
	}
	defer func() { _ = cache.app.Close() }()
	var journalTable int
	if err := cache.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='mirror_journal'`).Scan(&journalTable); err != nil {
		t.Fatal("inspect mirror journal:", err)
	}
	if journalTable != 1 {
		t.Fatal("local mirror schema does not include mirror_journal")
	}
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',1,100)`); err != nil {
		t.Fatal("seed existing row:", err)
	}
	tx, err := cache.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("begin journaled transaction:", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mirror_control SET journal_enabled=1 WHERE id=1`); err != nil {
		_ = tx.Rollback()
		t.Fatal("enable journal triggers:", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE health_stats SET value=2,updated_at=200 WHERE name='requests_total'`); err != nil {
		_ = tx.Rollback()
		t.Fatal("update existing row:", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM health_stats WHERE name='requests_total'`); err != nil {
		_ = tx.Rollback()
		t.Fatal("delete existing row:", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('searches_total',3,300)`); err != nil {
		_ = tx.Rollback()
		t.Fatal("insert new row:", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO security_reports(tracking_id,id_window,severity,component,body_enc,body_alg,contact_enc,token_hash) VALUES('journal-test',1,'low','test',X'00FF','aesgcm',X'00','token-hash')`); err != nil {
		_ = tx.Rollback()
		t.Fatal("insert report with encrypted binary data:", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mirror_control SET journal_enabled=0 WHERE id=1`); err != nil {
		_ = tx.Rollback()
		t.Fatal("disable journal triggers:", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal("commit journaled transaction:", err)
	}
	rows, err := cache.readDB.QueryContext(ctx, `SELECT op,row_key,row_data,base_updated_at,base_row FROM mirror_journal ORDER BY seq`)
	if err != nil {
		t.Fatal("query mirror journal:", err)
	}
	defer func() { _ = rows.Close() }()
	wantOps := []string{"update", "delete", "insert", "insert"}
	for index, wantOp := range wantOps {
		if !rows.Next() {
			t.Fatalf("journal has fewer than %d operations", len(wantOps))
		}
		var op, rowKey string
		var rowData, baseUpdatedAt, baseRow sql.NullString
		if err := rows.Scan(&op, &rowKey, &rowData, &baseUpdatedAt, &baseRow); err != nil {
			t.Fatal("scan mirror journal row:", err)
		}
		if op != wantOp {
			t.Errorf("journal operation %d = %q, want %q", index, op, wantOp)
		}
		var key map[string]any
		if err := json.Unmarshal([]byte(rowKey), &key); err != nil {
			t.Errorf("journal row key %q does not contain the primary key: %v", rowKey, err)
		} else if index < 3 && key["name"] == nil || index == 3 && key["tracking_id"] == nil {
			t.Errorf("journal row key %q does not contain the primary key", rowKey)
		}
		if index == 0 && (!rowData.Valid || !baseUpdatedAt.Valid || baseUpdatedAt.String != "100" || !baseRow.Valid) {
			t.Errorf("update journal entry missing row/base data: row=%+v base_updated_at=%+v base_row=%+v", rowData, baseUpdatedAt, baseRow)
		}
		if index == 1 && (rowData.Valid || !baseRow.Valid) {
			t.Errorf("delete journal entry row/base data = %+v/%+v, want null/full row", rowData, baseRow)
		}
		if index == 2 && (!rowData.Valid || baseRow.Valid || baseUpdatedAt.Valid) {
			t.Errorf("insert journal entry row/base data = %+v/%+v/%+v, want row and null base", rowData, baseUpdatedAt, baseRow)
		}
		if index == 3 {
			if !rowData.Valid {
				t.Fatal("BLOB journal row is null")
			}
			data, err := decodeJournalObject(rowData.String)
			if err != nil {
				t.Fatalf("decode BLOB journal row: %v", err)
			}
			body, ok := data["body_enc"].([]byte)
			if !ok || !bytes.Equal(body, []byte{0x00, 0xff}) {
				t.Errorf("encrypted BLOB journal encoding = %#v, want original bytes", data["body_enc"])
			}
		}
	}
	if rows.Next() {
		t.Fatal("journal contains more than one entry per mirrored row operation")
	}
	if err := rows.Err(); err != nil {
		t.Fatal("read mirror journal rows:", err)
	}
	var journalCount int
	if err := cache.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&journalCount); err != nil {
		t.Fatal("count mirror journal rows:", err)
	}
	rollbackTx, err := cache.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("begin rollback transaction:", err)
	}
	if _, err := rollbackTx.ExecContext(ctx, `UPDATE mirror_control SET journal_enabled=1 WHERE id=1`); err != nil {
		_ = rollbackTx.Rollback()
		t.Fatal("enable journal for rollback test:", err)
	}
	if _, err := rollbackTx.ExecContext(ctx, `UPDATE health_stats SET value=4,updated_at=400 WHERE name='searches_total'`); err != nil {
		_ = rollbackTx.Rollback()
		t.Fatal("write rollback test row:", err)
	}
	if err := rollbackTx.Rollback(); err != nil {
		t.Fatal("rollback mirror transaction:", err)
	}
	var afterRollback int
	if err := cache.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&afterRollback); err != nil {
		t.Fatal("count journal after rollback:", err)
	}
	if afterRollback != journalCount {
		t.Fatalf("journal count after rollback = %d, want %d", afterRollback, journalCount)
	}
}

func TestReadCacheJournaledWriteCommitsAtomically(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	if err := cache.Sync(ctx, remoteManager.GetAppDatabase().readDB, DriverSQLite); err != nil {
		t.Fatal("synchronize cache:", err)
	}
	cache.degraded.Store(true)
	if err := cache.writeJournaled(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('mirror_write',5,500)`)
		return err
	}); err != nil {
		t.Fatal("commit journaled write:", err)
	}
	var value, journalCount int
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name='mirror_write'`).Scan(&value); err != nil || value != 5 {
		t.Fatalf("mirror value = %d, err=%v; want 5", value, err)
	}
	if err := cache.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal WHERE table_name='health_stats' AND op='insert'`).Scan(&journalCount); err != nil || journalCount != 1 {
		t.Fatalf("insert journal count = %d, err=%v; want 1", journalCount, err)
	}
	cache.syncing.Store(true)
	if err := cache.writeJournaled(ctx, func(*sql.Tx) error { return nil }); !errors.Is(err, ErrDatabaseSyncInProgress) {
		t.Fatalf("write during full sync error = %v; want %v", err, ErrDatabaseSyncInProgress)
	}
	cache.syncing.Store(false)
	writeErr := errors.New("force transaction rollback")
	if err := cache.writeJournaled(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE health_stats SET value=9 WHERE name='mirror_write'`); err != nil {
			return err
		}
		return writeErr
	}); !errors.Is(err, writeErr) {
		t.Fatalf("failed journaled write error = %v; want callback error", err)
	}
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name='mirror_write'`).Scan(&value); err != nil || value != 5 {
		t.Fatalf("mirror value after rollback = %d, err=%v; want 5", value, err)
	}
	if err := cache.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal WHERE table_name='health_stats'`).Scan(&journalCount); err != nil || journalCount != 1 {
		t.Fatalf("journal count after rollback = %d, err=%v; want 1", journalCount, err)
	}
}

func TestReadCacheReplaysJournalAndKeepsRemoteConflicts(t *testing.T) {
	for _, test := range []struct {
		name           string
		remoteConflict bool
		wantValue      int
		wantConflicts  int
	}{
		{name: "apply local update", wantValue: 2},
		{name: "keep concurrent remote update", remoteConflict: true, wantValue: 3, wantConflicts: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "remote.db"))
			if err != nil {
				t.Fatal("open remote fixture:", err)
			}
			defer func() { _ = remoteManager.Close() }()
			if err := remoteManager.EnsureSchema(); err != nil {
				t.Fatal("initialize remote fixture:", err)
			}
			remote := remoteManager.GetAppDatabase()
			if err := remote.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('replay_test',1,100)`)
				return err
			}); err != nil {
				t.Fatal("seed remote row:", err)
			}
			var auditEvents int
			var auditDetails map[string]interface{}
			var recoveredConflicts int
			var lifecycleEvents []string
			cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
			if err != nil {
				t.Fatal("open cache:", err)
			}
			defer func() { _ = cache.app.Close() }()
			cache.app.SetMirrorAuditLogger(func(event string, details map[string]interface{}) {
				if event == "db.sync_conflict" {
					auditEvents++
					auditDetails = details
				}
				if event == "db.recovered" {
					recoveredConflicts, _ = details["conflicts"].(int)
				}
			})
			cache.owner = cache.app
			cache.owner.SetMirrorLifecycleHandler(func(event string, details map[string]interface{}) {
				lifecycleEvents = append(lifecycleEvents, event)
			})
			if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err != nil {
				t.Fatal("synchronize cache:", err)
			}
			cache.markRemoteUnavailable()
			if err := cache.writeJournaled(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE health_stats SET value=2,updated_at=200 WHERE name='replay_test'`)
				return err
			}); err != nil {
				t.Fatal("write degraded mirror:", err)
			}
			if test.remoteConflict {
				if err := remote.Write(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, `UPDATE health_stats SET value=3,updated_at=300 WHERE name='replay_test'`)
					return err
				}); err != nil {
					t.Fatal("write concurrent remote value:", err)
				}
			}
			if err := cache.Sync(ctx, remote.db, DriverSQLite); err != nil {
				t.Fatal("recover mirror from remote:", err)
			}
			var value int
			if err := remote.QueryRow(`SELECT value FROM health_stats WHERE name='replay_test'`).Scan(&value); err != nil || value != test.wantValue {
				t.Fatalf("remote value = %d, err=%v; want %d", value, err, test.wantValue)
			}
			var pending int
			if err := cache.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&pending); err != nil || pending != 0 {
				t.Fatalf("pending journal entries = %d, err=%v; want 0", pending, err)
			}
			if auditEvents != test.wantConflicts {
				t.Fatalf("conflict audit events = %d, want %d", auditEvents, test.wantConflicts)
			}
			if recoveredConflicts != test.wantConflicts {
				t.Fatalf("recovery audit conflict count = %d, want %d", recoveredConflicts, test.wantConflicts)
			}
			if cache.degraded.Load() {
				t.Fatal("successful full mirror sync left the database degraded")
			}
			if len(lifecycleEvents) != 2 || lifecycleEvents[0] != "db.degraded" || lifecycleEvents[1] != "db.recovered" {
				t.Fatalf("mirror lifecycle events = %v; want degraded then recovered", lifecycleEvents)
			}
			if test.remoteConflict && auditDetails["table"] != "health_stats" {
				t.Fatalf("conflict audit details = %#v; want table health_stats", auditDetails)
			}
		})
	}
}

func TestReadCacheReplaySkipsOperationsCommittedBeforeJournalRemoval(t *testing.T) {
	for _, test := range []struct {
		name string
		op   string
	}{
		{name: "insert", op: "insert"},
		{name: "update", op: "update"},
		{name: "delete", op: "delete"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "remote.db"))
			if err != nil {
				t.Fatal("open remote fixture:", err)
			}
			defer func() { _ = remoteManager.Close() }()
			if err := remoteManager.EnsureSchema(); err != nil {
				t.Fatal("initialize remote fixture:", err)
			}
			remote := remoteManager.GetAppDatabase()
			if test.op != "insert" {
				if err := remote.Write(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('replay_crash',1,100)`)
					return err
				}); err != nil {
					t.Fatal("seed remote row:", err)
				}
			}
			cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
			if err != nil {
				t.Fatal("open cache:", err)
			}
			defer func() { _ = cache.app.Close() }()
			if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err != nil {
				t.Fatal("synchronize cache:", err)
			}
			cache.markRemoteUnavailable()
			if err := cache.writeJournaled(ctx, func(tx *sql.Tx) error {
				switch test.op {
				case "insert":
					_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('replay_crash',2,200)`)
					return err
				case "update":
					_, err := tx.ExecContext(ctx, `UPDATE health_stats SET value=2,updated_at=200 WHERE name='replay_crash'`)
					return err
				default:
					_, err := tx.ExecContext(ctx, `DELETE FROM health_stats WHERE name='replay_crash'`)
					return err
				}
			}); err != nil {
				t.Fatal("write degraded mirror:", err)
			}
			if err := remote.Write(ctx, func(tx *sql.Tx) error {
				var query string
				switch test.op {
				case "insert":
					query = `INSERT INTO health_stats(name,value,updated_at) VALUES('replay_crash',2,200)`
				case "update":
					query = `UPDATE health_stats SET value=2,updated_at=200 WHERE name='replay_crash'`
				case "delete":
					query = `DELETE FROM health_stats WHERE name='replay_crash'`
				}
				_, err := tx.ExecContext(ctx, query)
				return err
			}); err != nil {
				t.Fatal("simulate remote commit before journal cleanup:", err)
			}
			var conflicts int
			cache.app.SetMirrorAuditLogger(func(event string, _ map[string]interface{}) {
				if event == "db.sync_conflict" {
					conflicts++
				}
			})
			if err := cache.Sync(ctx, remote.db, DriverSQLite); err != nil {
				t.Fatal("replay committed journal entry:", err)
			}
			var pending int
			if err := cache.readDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM mirror_journal`).Scan(&pending); err != nil || pending != 0 {
				t.Fatalf("pending journal entries = %d, err=%v; want 0", pending, err)
			}
			if conflicts != 0 {
				t.Fatalf("replay emitted %d conflicts for an already committed %s", conflicts, test.op)
			}
			var rows int
			if err := remote.QueryRowContext(ctx, `SELECT COUNT(*) FROM health_stats WHERE name='replay_crash'`).Scan(&rows); err != nil {
				t.Fatal("count remote row:", err)
			}
			if test.op == "delete" {
				if rows != 0 {
					t.Fatalf("remote delete left %d rows", rows)
				}
			} else {
				var value, updatedAt int
				if err := remote.QueryRowContext(ctx, `SELECT value,updated_at FROM health_stats WHERE name='replay_crash'`).Scan(&value, &updatedAt); err != nil {
					t.Fatal("read remote row:", err)
				}
				if rows != 1 || value != 2 || updatedAt != 200 {
					t.Fatalf("remote row = count %d, value %d, updated_at %d; want 1, 2, 200", rows, value, updatedAt)
				}
			}
		})
	}
}

func TestReadCacheClearsAfterFailedRefresh(t *testing.T) {
	cache, err := openReadCache(ReadCacheConfig{
		Path: privateReadCachePath(t), MaxAge: time.Hour,
	})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',3,100)`); err != nil {
		t.Fatal("seed cache:", err)
	}
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES('health_stats',?, '')`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("seed cache metadata:", err)
	}
	remote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "unavailable.db"))
	if err != nil {
		t.Fatal("open unavailable remote:", err)
	}
	if err := remote.Close(); err != nil {
		t.Fatal("close unavailable remote:", err)
	}
	(&AppDatabase{db: remote, readDB: remote, driver: DriverLibSQL, cache: cache}).refreshCacheAfterWrite()
	var count int
	if err := cache.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM health_stats`).Scan(&count); err != nil {
		t.Fatal("count cache rows:", err)
	}
	if count != 0 || cache.isUsable(ctx, "health_stats") {
		t.Fatal("failed refresh left stale cache data usable")
	}
}

func TestReadCacheFailedScheduledSyncPreservesLastSnapshot(t *testing.T) {
	cache, err := openReadCache(ReadCacheConfig{
		Path: privateReadCachePath(t), MaxAge: time.Hour,
	})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',3,100)`); err != nil {
		t.Fatal("seed cache:", err)
	}
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES('health_stats',?, '')`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("seed cache metadata:", err)
	}
	remote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "unavailable.db"))
	if err != nil {
		t.Fatal("open unavailable remote:", err)
	}
	if err := remote.Close(); err != nil {
		t.Fatal("close unavailable remote:", err)
	}
	if err := cache.Sync(ctx, remote, DriverLibSQL); err == nil {
		t.Fatal("sync with unavailable remote unexpectedly succeeded")
	}
	var got int
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name='requests_total'`).Scan(&got); err != nil || got != 3 {
		t.Fatalf("last cached value = %d, err=%v; want preserved value 3", got, err)
	}
	if !cache.isUsable(ctx, "health_stats") {
		t.Fatal("failed scheduled sync made the last fresh snapshot unusable")
	}
}

func TestReadCacheSyncRollsBackAllTableChangesOnFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	remote := remoteManager.GetAppDatabase()
	if err := remote.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',4,200) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`)
		return err
	}); err != nil {
		t.Fatal("seed remote fixture:", err)
	}
	if _, err := remote.db.ExecContext(ctx, `DROP TABLE settings`); err != nil {
		t.Fatal("remove late-sync table:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',3,100)`); err != nil {
		t.Fatal("seed cache:", err)
	}
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES('health_stats',?,'100')`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("seed cache metadata:", err)
	}
	if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err == nil {
		t.Fatal("sync unexpectedly succeeded after remote table removal")
	}
	if !cache.remoteUp.Load() {
		t.Fatal("a schema synchronization error incorrectly marked the remote database unreachable")
	}
	if cache.degraded.Load() {
		t.Fatal("a schema synchronization error incorrectly marked the mirror degraded")
	}
	var got int
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name='requests_total'`).Scan(&got); err != nil || got != 3 {
		t.Fatalf("cached value after failed batch = %d, err=%v; want unchanged value 3", got, err)
	}
	if !cache.isUsable(ctx, "health_stats") {
		t.Fatal("failed batch made the last committed table snapshot unusable")
	}
}

func TestReadCacheRebuildAfterRestore(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	remoteManager, err := NewSchemaManager(filepath.Join(t.TempDir(), "restore-remote.db"))
	if err != nil {
		t.Fatal("open remote fixture:", err)
	}
	defer func() { _ = remoteManager.Close() }()
	if err := remoteManager.EnsureSchema(); err != nil {
		t.Fatal("initialize remote fixture:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{Path: privateReadCachePath(t), MaxAge: time.Hour})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',1,1)`); err != nil {
		t.Fatal("seed stale cache:", err)
	}
	if _, err := cache.db.ExecContext(ctx, `INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES('health_stats',?,'1')`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("seed cache metadata:", err)
	}
	if err := remoteManager.GetAppDatabase().WriteRestoreSeedBatch(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',9,2)`)
		return err
	}); err != nil {
		t.Fatal("seed restored remote row:", err)
	}
	if err := (&AppDatabase{db: remoteManager.GetAppDatabase().db, readDB: remoteManager.GetAppDatabase().readDB, driver: DriverSQLite, cache: cache}).RebuildReadCache(ctx); err != nil {
		t.Fatal("rebuild restored cache:", err)
	}
	var got int
	if err := cache.readDB.QueryRowContext(ctx, `SELECT value FROM health_stats WHERE name='requests_total'`).Scan(&got); err != nil || got != 9 {
		t.Fatalf("rebuilt cache value = %d, err=%v; want 9", got, err)
	}
}
