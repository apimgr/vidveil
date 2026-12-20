// SPDX-License-Identifier: MIT
package maintenance

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/server/service/database"
)

func TestManifestUsesSQLiteSourceForRemoteRestoreSeed(t *testing.T) {
	tests := []struct {
		name     string
		manifest BackupManifest
		want     bool
	}{
		{name: "sqlite source", manifest: BackupManifest{SourceDriver: "sqlite"}, want: true},
		{name: "remote source with database path", manifest: BackupManifest{SourceDriver: "postgres", Contents: []string{"data/db/server.db"}}},
		{name: "legacy archive database path", manifest: BackupManifest{Contents: []string{"data/db/server.db"}}, want: true},
		{name: "legacy archive without database path", manifest: BackupManifest{Contents: []string{"data/"}}},
		{name: "unknown source", manifest: BackupManifest{SourceDriver: "unknown", Contents: []string{"server.db"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := manifestUsesSQLiteSource(test.manifest); got != test.want {
				t.Errorf("manifestUsesSQLiteSource() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestRestoreWritesAppSecretsIntoRestoredSQLiteDatabase(t *testing.T) {
	manager, tempDir := newMaintMgrWithTempDirs(t)
	backupPath := filepath.Join(tempDir, "app-secrets-restore.tar.gz")
	if err := manager.BackupWithOptions(BackupOptions{Filename: backupPath}); err != nil {
		t.Fatalf("create backup: %v", err)
	}

	restoreRoot := filepath.Join(tempDir, "restore")
	restored := NewMaintenanceManager(filepath.Join(restoreRoot, "config"), filepath.Join(restoreRoot, "data"), "1.0.0")
	restored.paths.Backup = manager.paths.Backup
	if err := restored.Restore(backupPath); err != nil {
		t.Fatalf("restore backup: %v", err)
	}

	db, err := database.NewAppDatabase(database.DatabaseConfig{
		Driver: database.DriverSQLite,
		Path:   filepath.Join(restored.paths.Data, "db", "server.db"),
	})
	if err != nil {
		t.Fatalf("open restored database: %v", err)
	}
	defer func() { _ = db.Close() }()
	var value string
	if err := db.Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name = 'installation_secret'`).Scan(&value)
	}); err != nil {
		t.Fatalf("read restored installation secret: %v", err)
	}
	if value == "" {
		t.Fatal("restored installation_secret is empty")
	}
}

func TestWriteApplicationSecretsPreservesExistingRowsWhenOnlyIfEmpty(t *testing.T) {
	tempRoot := t.TempDir()
	dbDir, err := os.MkdirTemp(tempRoot, "vidveil-restore-secrets-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dbDir); err != nil {
			t.Errorf("remove temporary database directory: %v", err)
		}
	})
	db, err := database.NewAppDatabase(database.DatabaseConfig{
		Driver: database.DriverSQLite,
		Path:   filepath.Join(dbDir, "server.db"),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE app_secrets (name TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO app_secrets (name, value, updated_at) VALUES ('installation_secret', 'live-secret', CURRENT_TIMESTAMP)`)
		return err
	}); err != nil {
		t.Fatalf("initialize app_secrets: %v", err)
	}

	inserted, err := writeApplicationSecrets(db, map[string]string{
		"installation_secret": "archive-secret",
		"cookie_signing_key":  "archive-cookie",
	}, true)
	if err != nil {
		t.Fatalf("write only-if-empty secrets: %v", err)
	}
	if inserted {
		t.Fatal("writeApplicationSecrets reported replacing populated rows")
	}
	var liveSecret string
	if err := db.Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name = 'installation_secret'`).Scan(&liveSecret)
	}); err != nil {
		t.Fatalf("read live installation secret: %v", err)
	}
	if liveSecret != "live-secret" {
		t.Fatalf("installation_secret = %q, want live-secret", liveSecret)
	}
}

func TestSeedRemoteDatabaseCopiesNonSecretRowsFromSQLiteSnapshot(t *testing.T) {
	tempRoot := t.TempDir()
	dbDir, err := os.MkdirTemp(tempRoot, "vidveil-restore-seed-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dbDir); err != nil {
			t.Errorf("remove temporary database directory: %v", err)
		}
	})

	sourceManager, err := database.NewSchemaManager(filepath.Join(dbDir, "archive.db"))
	if err != nil {
		t.Fatalf("open archive database: %v", err)
	}
	defer func() { _ = sourceManager.Close() }()
	if err := sourceManager.EnsureSchema(); err != nil {
		t.Fatalf("initialize archive schema: %v", err)
	}
	if err := sourceManager.GetAppDatabase().Write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO settings (key, value, type) VALUES ('site_title', 'Archive title', 'string')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO rate_limits (key, count, prev_count, window_start, updated_at) VALUES ('archive-rate', 3, 2, 100, 110)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO ip_blocks (ip, reason, blocked_at, expires_at) VALUES ('192.0.2.1', 'archive test', 100, 200)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO server_state (key, value) VALUES ('archive-state', 'ready')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO update_check_state (id, channel, current_version, latest_version, available, checked_at) VALUES ('server', 'stable', '1.0.0', '1.1.0', 1, 123)`)
		return err
	}); err != nil {
		t.Fatalf("write archived non-secret row: %v", err)
	}

	targetManager, err := database.NewSchemaManager(filepath.Join(dbDir, "remote.db"))
	if err != nil {
		t.Fatalf("open remote database: %v", err)
	}
	defer func() { _ = targetManager.Close() }()
	if err := targetManager.EnsureSchema(); err != nil {
		t.Fatalf("initialize remote schema: %v", err)
	}
	if err := seedRemoteDatabaseFromSQLite(targetManager.GetAppDatabase(), filepath.Join(dbDir, "archive.db")); err != nil {
		t.Fatalf("seed remote database: %v", err)
	}
	var value string
	if err := targetManager.GetAppDatabase().Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'site_title'`).Scan(&value)
	}); err != nil {
		t.Fatalf("read seeded non-secret row: %v", err)
	}
	if value != "Archive title" {
		t.Fatalf("seeded setting = %q, want Archive title", value)
	}
	for table, want := range map[string]int{
		"rate_limits":        1,
		"ip_blocks":          1,
		"server_state":       1,
		"update_check_state": 1,
	} {
		var count int
		if err := targetManager.GetAppDatabase().Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
			return reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count)
		}); err != nil {
			t.Fatalf("count seeded %s rows: %v", table, err)
		}
		if count != want {
			t.Errorf("seeded %s rows = %d, want %d", table, count, want)
		}
	}
}

func TestRestoreTableShouldSeedKeepsPGPMetadataLocalOnly(t *testing.T) {
	tests := []struct {
		name   string
		driver database.Driver
		table  string
		want   bool
	}{
		{name: "sqlite metadata is restored with the database", driver: database.DriverSQLite, table: "security_pgp_key_metadata", want: true},
		{name: "remote metadata is adopted from the active key", driver: database.DriverPostgres, table: "security_pgp_key_metadata", want: false},
		{name: "remote reports still seed from a SQLite archive", driver: database.DriverPostgres, table: "security_reports", want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := restoreTableShouldSeed(test.driver, test.table); got != test.want {
				t.Fatalf("restoreTableShouldSeed(%q, %q) = %t, want %t", test.driver, test.table, got, test.want)
			}
		})
	}
}

func TestRemoteDatabaseIsEmptyRequiresNoApplicationSecretsOrData(t *testing.T) {
	tempRoot := t.TempDir()
	dbDir, err := os.MkdirTemp(tempRoot, "vidveil-restore-empty-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dbDir); err != nil {
			t.Errorf("remove temporary database directory: %v", err)
		}
	})
	manager, err := database.NewSchemaManager(filepath.Join(dbDir, "remote.db"))
	if err != nil {
		t.Fatalf("open remote database: %v", err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		t.Fatalf("initialize remote schema: %v", err)
	}
	empty, err := remoteDatabaseIsEmpty(manager.GetAppDatabase())
	if err != nil {
		t.Fatalf("check schema-only database: %v", err)
	}
	if !empty {
		t.Fatal("schema-only database with the reserved system owner was not considered empty")
	}
	if err := manager.GetAppDatabase().Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO app_secrets (name, value, updated_at) VALUES ('installation_secret', 'generated-live-secret', CURRENT_TIMESTAMP)`)
		return err
	}); err != nil {
		t.Fatalf("write generated application secret: %v", err)
	}
	empty, err = remoteDatabaseIsEmpty(manager.GetAppDatabase())
	if err != nil {
		t.Fatalf("check initialized empty database: %v", err)
	}
	if empty {
		t.Fatal("database containing generated application secrets was considered empty")
	}
	if err := manager.GetAppDatabase().Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO settings (key, value) VALUES ('site_title', 'Live title')`)
		return err
	}); err != nil {
		t.Fatalf("write live non-secret row: %v", err)
	}
	empty, err = remoteDatabaseIsEmpty(manager.GetAppDatabase())
	if err != nil {
		t.Fatalf("recheck populated database: %v", err)
	}
	if empty {
		t.Fatal("database with a live non-secret row was considered empty")
	}
}

func TestPreserveLiveRestoreKeyMaterialKeepsFilesOutsideArchiveSnapshot(t *testing.T) {
	tempRoot := t.TempDir()
	configDir, err := os.MkdirTemp(tempRoot, "vidveil-restore-key-material-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(configDir); err != nil {
			t.Errorf("remove temporary key directory: %v", err)
		}
	})
	securityDir := filepath.Join(configDir, "security")
	if err := os.MkdirAll(securityDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(securityDir, "pgp.pub.asc"), []byte("live-public-key"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(securityDir, "keyservers.state"), []byte("live-state"), 0600); err != nil {
		t.Fatal(err)
	}

	files, err := preserveLiveRestoreKeyMaterial(filterRestoreKeyMaterial([]restoreFileEntry{
		{name: "config/security/pgp.pub.asc", content: []byte("archive-public-key")},
		{name: "config/security/server.yml", content: []byte("archive-security-config")},
	}), configDir)
	if err != nil {
		t.Fatalf("preserve live key material: %v", err)
	}
	got := make(map[string]string, len(files))
	for _, file := range files {
		got[file.name] = string(file.content)
	}
	if got["config/security/pgp.pub.asc"] != "live-public-key" {
		t.Fatalf("restored public key = %q, want live key", got["config/security/pgp.pub.asc"])
	}
	if got["config/security/keyservers.state"] != "live-state" {
		t.Fatalf("restored keyserver state = %q, want live state", got["config/security/keyservers.state"])
	}
	if got["config/security/server.yml"] != "archive-security-config" {
		t.Fatal("unrelated archived security configuration was not kept")
	}
}
