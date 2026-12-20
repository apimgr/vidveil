// SPDX-License-Identifier: MIT
package maintenance

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/pgp"
)

func (m *MaintenanceManager) prepareRestoredSecrets(files []restoreFileEntry, tempDir string, manifest BackupManifest) ([]restoreFileEntry, func() error, error) {
	secrets, encodedInstallationSecret, err := decodeRestoreSecrets(files)
	if err != nil {
		return nil, nil, err
	}
	archiveFingerprint, err := restoreArchivePGPFingerprint(files, tempDir)
	if err != nil {
		return nil, nil, err
	}
	if m.appDB != nil && m.appDB.Driver() != database.DriverSQLite {
		return m.prepareRemoteRestoreSecrets(withoutRestoreSecretFile(files), secrets, encodedInstallationSecret, archiveFingerprint, manifest)
	}
	return m.prepareSQLiteRestoreSecrets(withoutRestoreSecretFile(files), secrets)
}

func decodeRestoreSecrets(files []restoreFileEntry) (map[string]string, string, error) {
	var secretFile *restoreFileEntry
	for i := range files {
		if files[i].name == "app_secrets.json" {
			secretFile = &files[i]
			break
		}
	}
	if secretFile == nil {
		return nil, "", fmt.Errorf("backup is missing app_secrets.json")
	}
	secretBytes, err := restoreEntryBytes(*secretFile)
	if err != nil {
		return nil, "", fmt.Errorf("read backed up app_secrets.json: %w", err)
	}
	var secrets map[string]string
	if err := json.Unmarshal(secretBytes, &secrets); err != nil {
		return nil, "", fmt.Errorf("decode backed up app_secrets.json: %w", err)
	}
	encoded := strings.TrimSpace(secrets["installation_secret"])
	if encoded == "" {
		return nil, "", fmt.Errorf("backed up app_secrets.json is missing installation_secret")
	}
	if _, err := base64.StdEncoding.DecodeString(encoded); err != nil {
		return nil, "", fmt.Errorf("backed up installation_secret is invalid")
	}
	return secrets, encoded, nil
}

func withoutRestoreSecretFile(files []restoreFileEntry) []restoreFileEntry {
	filtered := make([]restoreFileEntry, 0, len(files))
	for _, file := range files {
		if file.name != "app_secrets.json" {
			filtered = append(filtered, file)
		}
	}
	return filtered
}

func (m *MaintenanceManager) prepareRemoteRestoreSecrets(files []restoreFileEntry, secrets map[string]string, encodedInstallationSecret, archiveFingerprint string, manifest BackupManifest) ([]restoreFileEntry, func() error, error) {
	snapshot, remoteFiles := splitRemoteRestoreFiles(files, manifestUsesSQLiteSource(manifest))
	currentSecrets, err := readApplicationSecrets(m.appDB)
	if err != nil {
		return nil, nil, fmt.Errorf("read live remote application secrets: %w", err)
	}
	empty, err := remoteDatabaseIsEmpty(m.appDB)
	if err != nil {
		return nil, nil, fmt.Errorf("check live remote database before restore: %w", err)
	}
	if empty {
		return remoteFiles, m.seedEmptyRemoteRestore(snapshot, secrets), nil
	}
	if len(currentSecrets) == 0 {
		filtered, err := preserveLiveRestoreKeyMaterial(filterRestoreKeyMaterial(remoteFiles), m.paths.Config)
		if err != nil {
			return nil, nil, err
		}
		return filtered, func() error { return nil }, nil
	}
	return m.preserveRemoteKeyMaterial(remoteFiles, currentSecrets, archiveFingerprint, encodedInstallationSecret)
}

func splitRemoteRestoreFiles(files []restoreFileEntry, seedSQLiteSnapshot bool) (*restoreFileEntry, []restoreFileEntry) {
	var snapshot *restoreFileEntry
	remoteFiles := make([]restoreFileEntry, 0, len(files))
	for index := range files {
		file := &files[index]
		if file.name == "data/db/server.db" || file.name == "config/server.db" {
			if seedSQLiteSnapshot {
				snapshot = file
			}
			continue
		}
		remoteFiles = append(remoteFiles, *file)
	}
	return snapshot, remoteFiles
}

func (m *MaintenanceManager) seedEmptyRemoteRestore(snapshot *restoreFileEntry, secrets map[string]string) func() error {
	return func() error {
		if snapshot != nil {
			if err := seedRemoteDatabaseFromSQLite(m.appDB, snapshot.contentPath); err != nil {
				return err
			}
		}
		_, err := writeApplicationSecrets(m.appDB, secrets, true)
		return err
	}
}

func (m *MaintenanceManager) preserveRemoteKeyMaterial(files []restoreFileEntry, currentSecrets map[string]string, archiveFingerprint, encodedInstallationSecret string) ([]restoreFileEntry, func() error, error) {
	if len(currentSecrets) > 0 {
		currentMeta, err := pgp.GetKeypairMeta(m.appDB)
		if err != nil {
			return nil, nil, fmt.Errorf("read live remote PGP fingerprint: %w", err)
		}
		currentFingerprint := ""
		if currentMeta != nil {
			currentFingerprint = currentMeta.Fingerprint
		}
		if currentSecrets["installation_secret"] == encodedInstallationSecret && currentFingerprint == archiveFingerprint {
			return files, func() error { return nil }, nil
		}
		m.audit("restore.key_material_kept", "failure", map[string]interface{}{"reason": "installation_secret_or_pgp_fingerprint_mismatch"})
		fmt.Println("WARN restore.key_material_kept: remote application secrets or PGP fingerprint differ; archived key material was not installed")
	}
	filtered, err := preserveLiveRestoreKeyMaterial(filterRestoreKeyMaterial(files), m.paths.Config)
	if err != nil {
		return nil, nil, err
	}
	return filtered, func() error { return nil }, nil
}

func (m *MaintenanceManager) prepareSQLiteRestoreSecrets(files []restoreFileEntry, secrets map[string]string) ([]restoreFileEntry, func() error, error) {
	for _, file := range files {
		if file.name != "data/db/server.db" && file.name != "config/server.db" {
			continue
		}
		db, err := database.NewAppDatabase(database.DatabaseConfig{
			Driver: database.DriverSQLite, Path: file.contentPath, JournalMode: "WAL",
		})
		if err != nil {
			return nil, nil, fmt.Errorf("open restored SQLite snapshot for application secrets: %w", err)
		}
		_, writeErr := writeApplicationSecrets(db, secrets, false)
		closeErr := db.Close()
		if writeErr != nil || closeErr != nil {
			return nil, nil, fmt.Errorf("restore application secrets into SQLite snapshot: %w", errors.Join(writeErr, closeErr))
		}
		return files, func() error { return nil }, nil
	}
	dataRootReplaced := false
	for _, file := range files {
		if strings.HasPrefix(file.name, "data/") {
			dataRootReplaced = true
			break
		}
	}
	if !dataRootReplaced && m.appDB != nil && m.appDB.Driver() == database.DriverSQLite {
		return files, func() error {
			_, err := writeApplicationSecrets(m.appDB, secrets, false)
			return err
		}, nil
	}

	return files, func() error {
		manager, err := openRestoredDatabase(m.paths.Config, m.paths.Data)
		if err != nil {
			return err
		}
		defer func() { _ = manager.Close() }()
		targetDB := manager.GetAppDatabase()
		_, err = writeApplicationSecrets(targetDB, secrets, targetDB.Driver() != database.DriverSQLite)
		return err
	}, nil
}

func manifestUsesSQLiteSource(manifest BackupManifest) bool {
	switch strings.ToLower(strings.TrimSpace(manifest.SourceDriver)) {
	case string(database.DriverSQLite):
		return true
	case "":
		for _, content := range manifest.Contents {
			content = strings.Trim(strings.ReplaceAll(content, "\\", "/"), "/")
			if content == "server.db" || strings.HasSuffix(content, "/server.db") {
				return true
			}
		}
	}
	return false
}

const restoreDatabaseBatchSize = 500

var restoreDatabaseTables = []string{
	"rate_limits", "ip_blocks", "server_state", "settings", "update_check_state",
	"owners", "scheduler_tasks", "scheduler_history", "captcha_challenges",
	"notifications", "pgp_keypair", "security_pgp_key_metadata", "security_reports", "security_thanks", "favorites",
	"api_tokens", "health_stats", "health_request_buckets", "audit_log",
}

func remoteDatabaseIsEmpty(db *database.AppDatabase) (bool, error) {
	var secretCount int
	if err := db.Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
		return reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM app_secrets").Scan(&secretCount)
	}); err != nil {
		return false, err
	}
	if secretCount != 0 {
		return false, nil
	}
	for _, table := range restoreDatabaseTables {
		remoteTable := restoreRemoteTableName(db.Driver(), table)
		var count int
		err := db.Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
			query := "SELECT COUNT(*) FROM " + remoteTable
			if table == "owners" {
				query += " WHERE id <> 'system'"
			}
			return reader.QueryRowContext(ctx, query).Scan(&count)
		})
		if err != nil {
			return false, err
		}
		if count != 0 {
			return false, nil
		}
	}
	return true, nil
}

func restoreRemoteTableName(driver database.Driver, table string) string {
	if driver != database.DriverSQLite && table == "audit_log" {
		return "srv_audit_log"
	}
	return table
}

func seedRemoteDatabaseFromSQLite(target *database.AppDatabase, snapshotPath string) (retErr error) {
	if snapshotPath == "" {
		return fmt.Errorf("remote database seed snapshot has no content path")
	}
	if err := claimRemoteDatabaseForRestoreSeed(target); err != nil {
		return err
	}
	defer func() {
		retErr = errors.Join(retErr, target.WriteRestoreSeedBatch(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`DELETE FROM restore_seed_locks WHERE lock_id = 'remote_seed'`)
			return err
		}))
	}()
	source, err := database.NewAppDatabase(database.DatabaseConfig{
		Driver: database.DriverSQLite, Path: snapshotPath, JournalMode: "WAL",
	})
	if err != nil {
		return fmt.Errorf("open archived SQLite database for remote seed: %w", err)
	}
	defer func() {
		retErr = errors.Join(retErr, source.Close())
	}()

	for _, table := range restoreDatabaseTables {
		if !restoreTableShouldSeed(target.Driver(), table) {
			continue
		}
		columns, err := restoreTableColumns(source, table)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return fmt.Errorf("inspect archived %s table: %w", table, err)
		}
		targetTable := restoreRemoteTableName(target.Driver(), table)
		targetColumns, err := restoreTableColumns(target, targetTable)
		if err != nil {
			return fmt.Errorf("inspect remote %s table: %w", targetTable, err)
		}
		columns = intersectRestoreColumns(columns, targetColumns)
		if len(columns) == 0 {
			continue
		}
		if err := copyRestoreTable(source, target, table, targetTable, columns); err != nil {
			return fmt.Errorf("seed remote %s table: %w", table, err)
		}
	}
	return nil
}

func restoreTableShouldSeed(driver database.Driver, table string) bool {
	return driver == database.DriverSQLite || table != "security_pgp_key_metadata"
}

func claimRemoteDatabaseForRestoreSeed(target *database.AppDatabase) error {
	return target.Write(context.Background(), func(tx *sql.Tx) error {
		var active int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM restore_seed_locks WHERE lock_id = 'remote_seed' AND lease_until > CURRENT_TIMESTAMP`).Scan(&active); err != nil {
			return err
		}
		if active != 0 {
			return database.ErrRestoreSeedInProgress
		}
		for _, table := range restoreDatabaseTables {
			remoteTable := restoreRemoteTableName(target.Driver(), table)
			query := "SELECT COUNT(*) FROM " + remoteTable
			if table == "owners" {
				query += " WHERE id <> 'system'"
			}
			var count int
			if err := tx.QueryRow(query).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return fmt.Errorf("remote database became populated before restore seeding")
			}
		}
		_, err := tx.Exec(`INSERT INTO restore_seed_locks (lock_id, lease_until) VALUES ('remote_seed', datetime('now', '+30 minutes')) ON CONFLICT(lock_id) DO UPDATE SET lease_until = excluded.lease_until`)
		return err
	})
}

func restoreTableColumns(db *database.AppDatabase, table string) ([]string, error) {
	columns := make([]string, 0)
	err := db.Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
		rows, err := reader.QueryContext(ctx, "SELECT name FROM pragma_table_info(?) ORDER BY cid", table)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			columns = append(columns, name)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if len(columns) == 0 {
		return nil, sql.ErrNoRows
	}
	return columns, nil
}

func intersectRestoreColumns(source, target []string) []string {
	targetSet := make(map[string]struct{}, len(target))
	for _, column := range target {
		targetSet[column] = struct{}{}
	}
	columns := make([]string, 0, len(source))
	for _, column := range source {
		if _, ok := targetSet[column]; ok {
			columns = append(columns, column)
		}
	}
	return columns
}

func copyRestoreTable(source, target *database.AppDatabase, sourceTable, targetTable string, columns []string) error {
	quotedColumns := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	for i, column := range columns {
		quotedColumns[i] = `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
		placeholders[i] = "?"
	}
	insert := "INSERT OR IGNORE INTO " + targetTable + " (" + strings.Join(quotedColumns, ",") + ") VALUES (" + strings.Join(placeholders, ",") + ")"
	for offset := 0; ; offset += restoreDatabaseBatchSize {
		batch, err := readRestoreTableBatch(source, sourceTable, quotedColumns, columns, offset)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		if err := writeRestoreTableBatch(target, insert, batch); err != nil {
			return err
		}
		if len(batch) < restoreDatabaseBatchSize {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
}

func readRestoreTableBatch(source *database.AppDatabase, sourceTable string, quotedColumns []string, columns []string, offset int) ([][]interface{}, error) {
	batch := make([][]interface{}, 0, restoreDatabaseBatchSize)
	err := source.Read(context.Background(), func(ctx context.Context, reader dbstore.Reader) error {
		query := "SELECT " + strings.Join(quotedColumns, ",") + " FROM " + sourceTable + " ORDER BY rowid LIMIT ? OFFSET ?"
		rows, err := reader.QueryContext(ctx, query, restoreDatabaseBatchSize, offset)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			values := make([]interface{}, len(columns))
			pointers := make([]interface{}, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				return err
			}
			batch = append(batch, values)
		}
		return rows.Err()
	})
	return batch, err
}

func writeRestoreTableBatch(target *database.AppDatabase, insert string, batch [][]interface{}) error {
	return target.WriteRestoreSeedBatch(context.Background(), func(tx *sql.Tx) error {
		for _, values := range batch {
			if _, err := tx.Exec(insert, values...); err != nil {
				return err
			}
		}
		return nil
	})
}

func restoreEntryBytes(file restoreFileEntry) ([]byte, error) {
	if file.contentPath != "" {
		return os.ReadFile(file.contentPath)
	}
	return file.content, nil
}

func readApplicationSecrets(db *database.AppDatabase) (map[string]string, error) {
	return db.ReadApplicationSecrets(context.Background())
}

func writeApplicationSecrets(db *database.AppDatabase, secrets map[string]string, onlyIfEmpty bool) (bool, error) {
	keys := make([]string, 0, len(secrets))
	for key, value := range secrets {
		if strings.TrimSpace(key) == "" || value == "" {
			return false, fmt.Errorf("backup contains an empty application secret")
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	inserted := false
	err := db.Write(context.Background(), func(tx *sql.Tx) error {
		legacyKey, err := dbstore.ApplicationSecretsUseLegacyKey(context.Background(), tx)
		if err != nil {
			return fmt.Errorf("inspect application-secret columns: %w", err)
		}
		if onlyIfEmpty {
			var count int
			if err := tx.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM app_secrets").Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return nil
			}
		}
		for _, key := range keys {
			var count int
			if err := tx.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM app_secrets WHERE name = ?`, key).Scan(&count); err != nil {
				return err
			}
			if count > 0 {
				if _, err := tx.ExecContext(context.Background(), `UPDATE app_secrets SET value = ?, updated_at = ? WHERE name = ?`, secrets[key], time.Now().UTC().Format(time.RFC3339Nano), key); err != nil {
					return err
				}
				continue
			}
			if err := dbstore.InsertApplicationSecretRow(context.Background(), tx, legacyKey, key, secrets[key], time.Now().UTC().Format(time.RFC3339Nano), false); err != nil {
				return err
			}
		}
		inserted = true
		return nil
	})
	return inserted, err
}

func restoreArchivePGPFingerprint(files []restoreFileEntry, tempDir string) (string, error) {
	for _, file := range files {
		if file.name != "config/security/pgp.pub.asc" {
			continue
		}
		data, err := restoreEntryBytes(file)
		if err != nil {
			return "", fmt.Errorf("read backed up PGP public key: %w", err)
		}
		stagedConfig := filepath.Join(tempDir, "restore-key-fingerprint")
		securityDir := pgp.SecurityDir(stagedConfig)
		if err := os.MkdirAll(securityDir, 0700); err != nil {
			return "", fmt.Errorf("prepare backed up PGP fingerprint: %w", err)
		}
		if err := os.WriteFile(filepath.Join(securityDir, pgp.StagedPublicKeyFile), data, 0600); err != nil {
			return "", fmt.Errorf("stage backed up PGP public key: %w", err)
		}
		fingerprint, err := pgp.StagedFingerprint(stagedConfig)
		if err != nil {
			return "", fmt.Errorf("read backed up PGP fingerprint: %w", err)
		}
		return fingerprint, nil
	}
	return "", nil
}

func filterRestoreKeyMaterial(files []restoreFileEntry) []restoreFileEntry {
	filtered := make([]restoreFileEntry, 0, len(files))
	for _, file := range files {
		if strings.HasPrefix(file.name, "config/security/pgp.") || file.name == "config/security/keyservers.state" {
			continue
		}
		filtered = append(filtered, file)
	}
	return filtered
}

func preserveLiveRestoreKeyMaterial(files []restoreFileEntry, configDir string) ([]restoreFileEntry, error) {
	securityDir := pgp.SecurityDir(configDir)
	entries, err := os.ReadDir(securityDir)
	if os.IsNotExist(err) {
		return files, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect live PGP key material: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "pgp.") && name != "keyservers.state" {
			continue
		}
		path := filepath.Join(securityDir, name)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fmt.Errorf("inspect live PGP key material %q: %w", name, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("live PGP key material %q is not a regular file", name)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read live PGP key material %q: %w", name, err)
		}
		files = append(files, restoreFileEntry{
			name:    filepath.ToSlash(filepath.Join("config", "security", name)),
			mode:    int64(info.Mode().Perm()),
			content: content,
		})
	}
	return files, nil
}

func openRestoredDatabase(configDir, dataDir string) (*database.SchemaManager, error) {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return nil, fmt.Errorf("load restored database configuration: %w", err)
	}
	paths := config.GetAppPaths(configDir, dataDir)
	databaseURL := appConfig.Server.Database.URL
	manager, err := database.NewSchemaManagerWithConfig(database.DatabaseConfig{
		Driver: database.Driver(appConfig.Server.Database.Driver),
		URL:    databaseURL,
		Token:  appConfig.Server.Database.Token,
		Path:   config.SQLiteDatabasePath(databaseURL, paths.Data),
		Pool: database.PoolConfig{
			MaxOpen:     appConfig.Server.Database.Pool.MaxOpen,
			MaxIdle:     appConfig.Server.Database.Pool.MaxIdle,
			MaxLifetime: appConfig.Server.Database.Pool.MaxLifetime,
			MaxIdleTime: appConfig.Server.Database.Pool.MaxIdleTime,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("open restored database: %w", err)
	}
	return manager, nil
}
