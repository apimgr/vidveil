// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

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
	cache, err := openReadCache(ReadCacheConfig{Enabled: true, Path: privateReadCachePath(t), MaxAge: time.Hour})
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

func TestOpenReadCacheRejectsSharedDirectoryWithoutChangingMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal("make shared-mode fixture:", err)
	}
	if _, err := openReadCache(ReadCacheConfig{Enabled: true, Path: filepath.Join(dir, "cache.db")}); err == nil {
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
	if _, err := openReadCache(ReadCacheConfig{Enabled: true, Path: path}); err == nil {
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
		_, err := tx.ExecContext(ctx, `INSERT INTO health_stats(name,value,updated_at) VALUES('requests_total',7,100)`)
		return err
	}); err != nil {
		t.Fatal("seed remote fixture:", err)
	}
	cache, err := openReadCache(ReadCacheConfig{
		Enabled: true, Path: privateReadCachePath(t), MaxAge: time.Hour, OfflineMode: true,
	})
	if err != nil {
		t.Fatal("open cache:", err)
	}
	defer func() { _ = cache.app.Close() }()
	if err := cache.Sync(ctx, remote.readDB, DriverSQLite); err != nil {
		t.Fatal("initial cache sync:", err)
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
	if err := cache.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM cache_meta WHERE table_name='app_secrets'`).Scan(&got); err != nil {
		t.Fatal("check secret cache metadata:", err)
	}
	if got != 0 {
		t.Fatal("app_secrets must never be synchronized into the cache")
	}
	closedRemote, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "unavailable.db"))
	if err != nil {
		t.Fatal("open offline remote handle:", err)
	}
	if err := closedRemote.Close(); err != nil {
		t.Fatal("close offline remote handle:", err)
	}
	cache.remoteUp.Store(false)
	reader := cachedReadPool{remote: closedRemote, cache: cache}
	rows, err := reader.QueryContext(ctx, `SELECT value FROM health_stats WHERE name=?`, "requests_total")
	if err != nil {
		t.Fatal("offline cache read:", err)
	}
	if !rows.Next() || rows.Scan(&got) != nil || got != 7 {
		_ = rows.Close()
		t.Fatal("offline cache did not return the synchronized value")
	}
	_ = rows.Close()
	cache.offline = false
	if _, err := reader.QueryContext(ctx, `SELECT value FROM health_stats WHERE name=?`, "requests_total"); err == nil {
		t.Fatal("offline_mode=false unexpectedly fell back to cache")
	}
	cache.offline = true
	if _, err := cache.db.ExecContext(ctx, `UPDATE cache_meta SET synced_at=? WHERE table_name='health_stats'`, time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("age cache metadata:", err)
	}
	if cache.isUsable(ctx, "health_stats") {
		t.Fatal("stale table is cacheable")
	}
	if _, err := cache.db.ExecContext(ctx, `UPDATE cache_meta SET synced_at=? WHERE table_name='health_stats'`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal("refresh cache metadata:", err)
	}
	writeThroughDB := *remote
	writeThroughDB.cache = cache
	writeThroughDB.EnableReadCacheWrites()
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

func TestReadCacheClearsAfterFailedRefresh(t *testing.T) {
	cache, err := openReadCache(ReadCacheConfig{
		Enabled: true, Path: privateReadCachePath(t), MaxAge: time.Hour, OfflineMode: true,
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
	(&AppDatabase{readDB: remote, driver: DriverLibSQL, cache: cache}).refreshCacheAfterWrite()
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
		Enabled: true, Path: privateReadCachePath(t), MaxAge: time.Hour, OfflineMode: true,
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
	cache, err := openReadCache(ReadCacheConfig{Enabled: true, Path: privateReadCachePath(t), MaxAge: time.Hour, OfflineMode: true})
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
	cache, err := openReadCache(ReadCacheConfig{Enabled: true, Path: privateReadCachePath(t), MaxAge: time.Hour, OfflineMode: true})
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
