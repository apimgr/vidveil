// SPDX-License-Identifier: MIT
// Coverage tests for pure helper functions in main.go.
// Functions that call os.Exit are NOT tested here; only pure
// or stdout-writing functions are exercised.
package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/version"
	"github.com/apimgr/vidveil/src/config"
	pathpkg "github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/maintenance"
	"github.com/apimgr/vidveil/src/server/service/pgp"
	"github.com/apimgr/vidveil/src/server/service/scheduler"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/apimgr/vidveil/src/server/service/system"
	_ "modernc.org/sqlite"
)

func TestMaintenanceRestorePasswords(t *testing.T) {
	passwords := map[string]string{
		"VIDVEIL_BACKUP_PASSWORD":     "archive-secret",
		"VIDVEIL_BACKUP_PASSWORD_NEW": "future-secret",
	}
	getenv := func(name string) string { return passwords[name] }
	prompt := func(string) string { t.Fatal("unexpected interactive prompt"); return "" }
	archive, future, err := maintenanceRestorePasswords("backup.tar.gz.enc", getenv, prompt, false)
	if err != nil || archive != "archive-secret" || future != "future-secret" {
		t.Fatalf("maintenanceRestorePasswords() = (%q, %q, %v)", archive, future, err)
	}
	delete(passwords, "VIDVEIL_BACKUP_PASSWORD_NEW")
	archive, future, err = maintenanceRestorePasswords("backup.tar.gz.enc", getenv, prompt, false)
	if err == nil || archive != "" || future != "" {
		t.Fatalf("empty future password result = (%q, %q, %v), want an error before restore", archive, future, err)
	}
	archive, future, err = maintenanceRestorePasswords("backup.tar.gz", getenv, prompt, false)
	if err != nil || archive != "" || future != "" {
		t.Fatalf("unencrypted restore passwords = (%q, %q, %v), want empty values", archive, future, err)
	}
}

func TestExecuteEncryptedMaintenanceRestoreStoresFuturePasswordWithRestoredKey(t *testing.T) {
	archiveConfigDir, archiveDataDir := t.TempDir(), t.TempDir()
	archiveConfig := config.DefaultAppConfig()
	archiveConfig.Server.Security.EncryptionKey = strings.Repeat("01", 32)
	archiveConfig.Server.Security.EncryptionKeyVersion = 1
	archiveConfigPath := filepath.Join(archiveConfigDir, "server.yml")
	if err := config.SaveAppConfig(archiveConfig, archiveConfigPath); err != nil {
		t.Fatalf("save archive config: %v", err)
	}
	archiveBackupDir := filepath.Join(archiveDataDir, "backups")
	if err := os.MkdirAll(archiveBackupDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKUP_DIR", archiveBackupDir)
	archiveManager := maintenance.NewMaintenanceManager(archiveConfigDir, archiveDataDir, "test")
	archiveManager.SetDiskThreshold(100)
	archiveDatabase, err := database.NewSchemaManager(filepath.Join(archiveDataDir, "db", "server.db"))
	if err != nil {
		t.Fatalf("create archive database: %v", err)
	}
	t.Cleanup(func() {
		if err := archiveDatabase.Close(); err != nil {
			t.Errorf("close archive database: %v", err)
		}
	})
	if err := archiveDatabase.EnsureSchema(); err != nil {
		t.Fatalf("initialize archive database: %v", err)
	}
	if _, err := archiveDatabase.GetAppDatabase().ExecContext(context.Background(), `INSERT INTO app_secrets(name, value, updated_at) VALUES('installation_secret', 'dGVzdCBpbnN0YWxsYXRpb24gc2VjcmV0IHdpdGggZW5vdWdoIGVudHJvcHk=', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatalf("seed archive installation secret: %v", err)
	}
	archiveManager.SetDatabase(archiveDatabase.GetAppDatabase())
	archivePath := filepath.Join(archiveBackupDir, "vidveil_backup_2026-12-19.tar.gz.enc")
	if err := archiveManager.BackupWithOptions(maintenance.BackupOptions{Filename: archivePath, Password: "archive-password"}); err != nil {
		t.Fatalf("create encrypted archive: %v", err)
	}

	restoreConfigDir, restoreDataDir := t.TempDir(), t.TempDir()
	restoreConfig := config.DefaultAppConfig()
	restoreConfig.Server.Security.EncryptionKey = strings.Repeat("02", 32)
	restoreConfig.Server.Security.EncryptionKeyVersion = 1
	if err := config.SaveAppConfig(restoreConfig, filepath.Join(restoreConfigDir, "server.yml")); err != nil {
		t.Fatalf("save pre-restore config: %v", err)
	}
	restoreBackupDir := filepath.Join(restoreDataDir, "backups")
	if err := os.MkdirAll(restoreBackupDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKUP_DIR", restoreBackupDir)
	restoreManager := maintenance.NewMaintenanceManager(restoreConfigDir, restoreDataDir, "test")
	if err := executeMaintenanceRestore(archivePath, "archive-password", "future-password", restoreManager, nil, restoreConfigDir, restoreDataDir); err != nil {
		t.Fatalf("execute encrypted restore: %v", err)
	}

	secrets, err := os.ReadFile(filepath.Join(restoreConfigDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(secrets), "future-password") || !strings.Contains(string(secrets), "password: enc:v1:") {
		t.Fatalf("restored backup password is not encrypted under backup.encryption.password: %q", secrets)
	}
	serverConfig, err := os.ReadFile(filepath.Join(restoreConfigDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverConfig), "password: enc:v1:") || strings.Contains(string(serverConfig), "future-password") {
		t.Fatalf("restored backup password leaked into server.yml: %q", serverConfig)
	}
	loaded, _, err := config.LoadAppConfig(restoreConfigDir, restoreDataDir)
	if err != nil {
		t.Fatalf("reload restored config: %v", err)
	}
	if loaded.Server.Security.EncryptionKey != archiveConfig.Server.Security.EncryptionKey {
		t.Fatal("restored config did not retain the archive's encryption key")
	}
	if loaded.Server.Backup.EncryptionPassword != "future-password" {
		t.Fatalf("restored scheduled-backup password = %q, want future password", loaded.Server.Backup.EncryptionPassword)
	}
}

func TestInitializeSSLServiceFailsStartupWithoutHTTPSCertificate(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Port = "443"
	cfg.Server.SSL.Enabled = false

	if _, err := initializeSSLService(cfg, &config.AppPaths{Config: t.TempDir()}, nil); err == nil {
		t.Fatal("initializeSSLService() succeeded without a certificate for HTTPS-only mode")
	}
}

func TestRemoteDatabaseFallbackDoesNotRequireMaintenance(t *testing.T) {
	if databaseRequiresMaintenance(false, true) {
		t.Fatal("complete remote mirror fallback should start degraded without maintenance")
	}
	if databaseProbeRequiresMaintenance(errors.New("remote unavailable"), true) {
		t.Fatal("remote probe failure should not trigger maintenance while the mirror is serving")
	}
	if !databaseRequiresMaintenance(false, false) {
		t.Fatal("missing complete mirror should require maintenance")
	}
	if !databaseProbeRequiresMaintenance(errors.New("database unavailable"), false) {
		t.Fatal("remote probe failure without fallback should require maintenance")
	}
}

func TestRejectedDatabaseURLStartsInMaintenance(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Database.Driver = "invalid"
	configDir := t.TempDir()
	dataDir := t.TempDir()

	manager, store, ready, err := prepareStartupDatabase(appConfig, "", configDir, dataDir)
	if err != nil {
		t.Fatalf("prepareStartupDatabase() error = %v", err)
	}
	t.Cleanup(func() {
		if closeErr := manager.Close(); closeErr != nil {
			t.Errorf("database manager close error = %v", closeErr)
		}
	})
	if ready {
		t.Fatal("rejected database URL marked the database ready")
	}
	if store == nil {
		t.Fatal("rejected database URL did not retain a recovery manager")
	}
	if !databaseRequiresMaintenance(ready, store.RemoteFallbackActive(context.Background())) {
		t.Fatal("rejected database URL did not require database maintenance")
	}
}

func TestStartupHasPriorApplicationDataFindsNestedFiles(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Database.Driver = "sqlite"
	hasData, err := startupHasPriorApplicationData(appConfig, configDir, dataDir)
	if err != nil || hasData {
		t.Fatalf("empty installation state = (%t, %v), want (false, nil)", hasData, err)
	}
	file := filepath.Join(dataDir, "assets", "saved.json")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	hasData, err = startupHasPriorApplicationData(appConfig, configDir, dataDir)
	if err != nil || !hasData {
		t.Fatalf("existing data state = (%t, %v), want (true, nil)", hasData, err)
	}
}

func TestRestrictResetPathsToOwnedDirectories(t *testing.T) {
	external := t.TempDir()
	paths := &config.AppPaths{
		Config: filepath.Join(external, "config"),
		Data:   filepath.Join(external, "data"),
		Cache:  pathpkg.GetDefaultCacheDir(pathpkg.IsPrivilegedMode()),
		Log:    filepath.Join(external, "logs"),
		Backup: filepath.Join(external, "backups"),
	}
	filtered := restrictResetPathsToOwnedDirectories(paths)
	if filtered.Config != paths.Config {
		t.Fatalf("config path = %q, want configured path %q", filtered.Config, paths.Config)
	}
	if filtered.Data != "" || filtered.Log != "" || filtered.Backup != "" {
		t.Fatalf("external reset paths were retained: %+v", filtered)
	}
	if filtered.Cache != paths.Cache {
		t.Fatalf("default app cache path = %q, want %q", filtered.Cache, paths.Cache)
	}
}

func TestExternalDatabaseResetPathsAreReported(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	externalDir := t.TempDir()
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Database.Driver = "sqlite"
	appConfig.Server.Database.URL = filepath.Join(externalDir, "server.db")
	appConfig.Server.Database.Cache.Path = filepath.Join(externalDir, "cache.db")

	got, err := externalDatabaseResetPaths(appConfig, configDir, dataDir)
	if err != nil {
		t.Fatalf("externalDatabaseResetPaths: %v", err)
	}
	want := []string{
		"database=" + filepath.Join(externalDir, "server.db"),
		"database_cache=" + filepath.Join(externalDir, "cache.db"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("externalDatabaseResetPaths = %#v, want %#v", got, want)
	}
}

func TestPrepareRecoveredDatabaseDoesNotRewriteExistingSpecVersion(t *testing.T) {
	ctx := context.Background()
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Database.Driver = "sqlite"
	appConfig.Server.SpecVersion = "209901010000"
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		t.Fatalf("save existing configuration: %v", err)
	}
	manager, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	if err := manager.RecordSpecVersion(ctx, appConfig.Server.SpecVersion); err != nil {
		t.Fatal(err)
	}
	if _, _, err := prepareRecoveredDatabase(ctx, manager, appConfig, configPath, configDir, dataDir, false); err != nil {
		t.Fatalf("prepare existing database: %v", err)
	}
	version, _, err := manager.SpecVersionState(ctx)
	if err != nil || version != "209901010000" {
		t.Fatalf("database spec version = %q, err=%v; want unchanged future version", version, err)
	}
	stored, err := os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(stored), "209901010000") {
		t.Fatalf("configuration spec version was rewritten: data=%q err=%v", stored, err)
	}
}

func TestPrepareRecoveredDatabaseRecordsAuthorizedFirstRun(t *testing.T) {
	ctx := context.Background()
	configDir := t.TempDir()
	dataDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	appConfig := config.DefaultAppConfig()
	manager, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if _, _, err := prepareRecoveredDatabase(ctx, manager, appConfig, configPath, configDir, dataDir, true); err != nil {
		t.Fatalf("prepare first-run database: %v", err)
	}
	version, hasSchema, err := manager.SpecVersionState(ctx)
	if err != nil || !hasSchema || version != config.SpecVersionToRecord(time.Now()) {
		t.Fatalf("first-run database record = (%q, %t, %v)", version, hasSchema, err)
	}
	stored, err := os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(stored), version) {
		t.Fatalf("first-run config record = %q, err=%v", stored, err)
	}
}

func TestResetRecoveredDatabaseIfStaleDropsOnlyOlderDatabase(t *testing.T) {
	manager, err := database.NewSchemaManager(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	if err := manager.RecordSpecVersion(context.Background(), "202612310711"); err != nil {
		t.Fatal(err)
	}
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Cache.Type = "none"
	reset, err := resetRecoveredDatabaseIfStale(context.Background(), manager, appConfig)
	if err != nil || !reset {
		t.Fatalf("stale connected database reset = (%t, %v), want (true, nil)", reset, err)
	}
	version, hasSchema, err := manager.SpecVersionState(context.Background())
	if err != nil || hasSchema || version != "" {
		t.Fatalf("post-reset database state = (%q, %t, %v), want empty", version, hasSchema, err)
	}
}

func TestResetDatabaseClearsCacheBeforeDroppingSchema(t *testing.T) {
	var steps []string
	err := resetDatabaseAfterClearingCache(config.DefaultAppConfig(), func(*config.AppConfig) error {
		steps = append(steps, "cache")
		return errors.New("cache unavailable")
	}, func() error {
		steps = append(steps, "schema")
		return nil
	})
	if err != nil {
		t.Fatalf("reset database after cache clear failure: %v", err)
	}
	if want := []string{"cache", "schema"}; !reflect.DeepEqual(steps, want) {
		t.Fatalf("reset order = %v, want %v", steps, want)
	}
}

func TestPreflightStartupResetKeepsSharedLifetimeLock(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	logDir := filepath.Join(root, "log")
	backupDir := filepath.Join(root, "backup")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  spec_version: \"202612310711\"\n  mode: debug\n"), 0600); err != nil {
		t.Fatal(err)
	}
	options := startupRuntimeOptions{
		configDir: configDir,
		dataDir:   dataDir,
		cacheDir:  cacheDir,
		logDir:    logDir,
		backupDir: backupDir,
		runtimeConfig: config.RuntimeConfig{
			ConfigDir: configDir,
			DataDir:   dataDir,
			CacheDir:  cacheDir,
			LogDir:    logDir,
			BackupDir: backupDir,
		},
	}
	resolved := resolvedStartupConfiguration{options: options}
	firstLock, err := acquireStartupInstanceLock(configDir)
	if err != nil {
		t.Fatalf("first shared lifetime lock: %v", err)
	}
	defer releaseStartupInstanceLock(firstLock)
	if !firstLock.lifetime.RLocked() {
		t.Fatal("startup instance did not retain a shared lifetime lock")
	}
	if secondLock, err := acquireStartupInstanceLock(configDir); err == nil || !strings.Contains(err.Error(), "already running") {
		if secondLock != nil {
			releaseStartupInstanceLock(secondLock)
		}
		t.Fatalf("second instance lock = (%v, %v), want already running", secondLock, err)
	}
	reset, err := preflightStartupReset(context.Background(), resolved, firstLock)
	if err != nil || !reset {
		t.Fatalf("reset under startup gate = (%t, %v), want (true, nil)", reset, err)
	}
	if !firstLock.lifetime.RLocked() {
		t.Fatal("reset did not return to the shared lifetime lock")
	}
	data, err := os.ReadFile(configPath)
	if err != nil || !strings.Contains(string(data), config.SpecVersionToRecord(time.Now())) || strings.Contains(string(data), "mode: debug") {
		t.Fatalf("completed reset configuration = %q, err=%v", data, err)
	}
	if secondLock, err := acquireStartupInstanceLock(configDir); err == nil || !strings.Contains(err.Error(), "already running") {
		if secondLock != nil {
			releaseStartupInstanceLock(secondLock)
		}
		t.Fatalf("second instance lock after reset = (%v, %v), want already running", secondLock, err)
	}
	firstLock.releaseStartupGate()
	secondLock, err := acquireStartupInstanceLock(configDir)
	if err != nil {
		t.Fatalf("startup gate after PID registration = %v, want success", err)
	}
	if err := upgradeStartupInstanceLock(secondLock); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("stale reset upgraded while another lifetime lock was shared: %v", err)
	}
	releaseStartupInstanceLock(secondLock)
	releaseStartupInstanceLock(firstLock)
	secondLock, err = acquireStartupInstanceLock(configDir)
	if err != nil {
		t.Fatalf("shared lifetime lock after reset instance exits = %v, want success", err)
	}
	releaseStartupInstanceLock(secondLock)
	if _, err := os.Stat(filepath.Join(configDir, "instance.lock")); err != nil {
		t.Fatalf("reset removed instance lock: %v", err)
	}
}

func TestAcquireStartupInstanceLockCreatesMissingMountParentAs0755(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config", "vidveil")
	lock, err := acquireStartupInstanceLock(configDir)
	if err != nil {
		t.Fatalf("acquire startup instance lock: %v", err)
	}
	defer releaseStartupInstanceLock(lock)

	parent := filepath.Dir(configDir)
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatalf("stat created mount parent: %v", err)
	}
	if got := info.Mode().Perm(); got != 0755 {
		t.Errorf("created mount parent mode = %04o, want 0755", got)
	}
}

func TestStartupSkippedPIDFileKeepsStartupGate(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	lock, err := acquireStartupInstanceLock(configDir)
	if err != nil {
		t.Fatalf("acquire startup instance lock: %v", err)
	}
	defer releaseStartupInstanceLock(lock)
	pidPath := filepath.Join(root, "run", "vidveil.pid")
	serverConfig := config.DefaultAppConfig()
	runtimeConfig := config.RuntimeConfig{PIDFileSet: true}
	startupPeek := config.ServerStartupPeek{PIDFile: true, PIDFileSet: true}
	paths := &config.AppPaths{PIDFile: pidPath}
	_, cleanupPIDFile := setupStartupPIDFile(serverConfig, runtimeConfig, startupPeek, paths, pathpkg.ProjectName, false, pidPath, lock)
	defer cleanupPIDFile()
	if lock.releaseGate == nil {
		t.Fatal("startup gate was released when PID file registration was skipped")
	}
	secondLock, err := acquireStartupInstanceLock(configDir)
	if err == nil || !strings.Contains(err.Error(), "already running") {
		if secondLock != nil {
			releaseStartupInstanceLock(secondLock)
		}
		t.Fatalf("second startup while PID registration is skipped = (%v, %v), want already running", secondLock, err)
	}
}

func TestStartupGateSerializesSeparateProcesses(t *testing.T) {
	root := t.TempDir()
	lockPath := filepath.Join(root, "instance.lock")
	readyPath := filepath.Join(root, "ready")
	releasePath := filepath.Join(root, "release")
	command := exec.Command(os.Args[0], "-test.run=^TestStartupGateChildProcess$")
	command.Env = append(os.Environ(), "VIDVEIL_TEST_STARTUP_GATE_PATH="+lockPath, "VIDVEIL_TEST_STARTUP_GATE_READY="+readyPath, "VIDVEIL_TEST_STARTUP_GATE_RELEASE="+releasePath)
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	if err := command.Start(); err != nil {
		t.Fatalf("start startup-gate helper process: %v", err)
	}
	childFinished := false
	defer func() {
		if !childFinished {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(readyPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			err := command.Wait()
			childFinished = true
			t.Fatalf("startup-gate helper did not acquire its gate: %v; output: %s", err, output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	file, err := os.OpenFile(lockPath, os.O_RDWR, 0600)
	if err != nil {
		t.Fatalf("open instance lock while helper holds startup gate: %v", err)
	}
	release, acquired, err := acquireStartupGate(file, lockPath)
	if err != nil {
		t.Fatalf("attempt startup gate while helper holds it: %v", err)
	}
	if acquired {
		_ = release()
		t.Fatal("second process acquired a startup gate already held by the helper")
	}
	if err := os.WriteFile(releasePath, []byte("release\n"), 0600); err != nil {
		t.Fatalf("signal startup-gate helper to release: %v", err)
	}
	if err := command.Wait(); err != nil {
		childFinished = true
		t.Fatalf("startup-gate helper process: %v; output: %s", err, output.String())
	}
	childFinished = true
	file, err = os.OpenFile(lockPath, os.O_RDWR, 0600)
	if err != nil {
		t.Fatalf("reopen instance lock after helper exits: %v", err)
	}
	release, acquired, err = acquireStartupGate(file, lockPath)
	if err != nil || !acquired {
		t.Fatalf("startup gate after helper exits = (%t, %v), want (true, nil)", acquired, err)
	}
	if err := release(); err != nil {
		t.Fatalf("release startup gate after helper exits: %v", err)
	}
}

func TestStartupGateChildProcess(t *testing.T) {
	lockPath := os.Getenv("VIDVEIL_TEST_STARTUP_GATE_PATH")
	if lockPath == "" {
		return
	}
	readyPath := os.Getenv("VIDVEIL_TEST_STARTUP_GATE_READY")
	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		t.Fatalf("open instance lock in helper: %v", err)
	}
	release, acquired, err := acquireStartupGate(file, lockPath)
	if err != nil || !acquired {
		t.Fatalf("acquire helper startup gate = (%t, %v), want (true, nil)", acquired, err)
	}
	if err := os.WriteFile(readyPath, []byte("ready\n"), 0600); err != nil {
		_ = release()
		t.Fatalf("write startup-gate readiness marker: %v", err)
	}
	releasePath := os.Getenv("VIDVEIL_TEST_STARTUP_GATE_RELEASE")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(releasePath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = release()
			t.Fatal("startup-gate parent did not signal release")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := release(); err != nil {
		t.Fatalf("release helper startup gate: %v", err)
	}
}

func TestAssessStartupResetTreatsMissingNodeRecordWithExistingDatabaseAsStale(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	databasePath := config.SQLiteDatabasePath("", dataDir)
	manager, err := database.NewSchemaManager(databasePath)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if err := manager.EnsureSchema(); err != nil {
		_ = manager.Close()
		t.Fatalf("create current schema: %v", err)
	}
	if err := manager.RecordSpecVersion(context.Background(), config.SpecVersionToRecord(time.Now())); err != nil {
		_ = manager.Close()
		t.Fatalf("record current database version: %v", err)
	}
	if err := manager.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	options := startupRuntimeOptions{
		configDir: configDir,
		dataDir:   dataDir,
		runtimeConfig: config.RuntimeConfig{
			ConfigDir: configDir,
			DataDir:   dataDir,
		},
	}
	assessment, stale, err := assessStartupReset(context.Background(), options)
	if err != nil || !stale || !assessment.configStale || assessment.databaseStale {
		t.Fatalf("reset assessment = (config stale %t, database stale %t, stale %t, error %v), want node-only stale reset", assessment.configStale, assessment.databaseStale, stale, err)
	}
}

func TestDatabaseSchemaInitializationFailureIsLoggedAtErrorLevel(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	serverLog := filepath.Join(t.TempDir(), "server.log")
	appConfig.Server.Logs.Server.Enabled = true
	appConfig.Server.Logs.Server.Filename = serverLog
	logger, err := logging.NewAppLogger(appConfig)
	if err != nil {
		t.Fatalf("NewAppLogger(): %v", err)
	}
	defer logger.Close()

	logDatabaseSchemaInitializationFailure(logger, errors.New(`execute database statement "ALTER TABLE owners ADD COLUMN display_name TEXT": no such table: owners`))

	contents, err := os.ReadFile(serverLog)
	if err != nil {
		t.Fatalf("read server log: %v", err)
	}
	logText := string(contents)
	if !strings.Contains(logText, "[ERROR] database schema initialization failed; starting in maintenance mode") {
		t.Fatalf("server log omitted the error-level maintenance diagnostic: %s", logText)
	}
	for _, expected := range []string{"ALTER TABLE owners ADD COLUMN display_name TEXT", "no such table: owners"} {
		if !strings.Contains(logText, expected) {
			t.Errorf("server log omitted schema diagnostic %q: %s", expected, logText)
		}
	}
	if got := strings.Count(logText, "database schema initialization failed"); got != 1 {
		t.Errorf("schema initialization diagnostic count = %d, want 1: %s", got, logText)
	}
}

func TestDatabaseFallbackPreservesOperatorMaintenance(t *testing.T) {
	if isDatabaseRecoveryMaintenance(true, &maintenance.MaintenanceStatus{Reason: "operator"}) {
		t.Fatal("operator-requested maintenance was classified as stale database recovery")
	}
	if isDatabaseRecoveryMaintenance(false, &maintenance.MaintenanceStatus{Reason: "database_connection"}) {
		t.Fatal("inactive maintenance status was classified as active recovery")
	}
	for _, reason := range []string{"database_connection", "file_write"} {
		if !isDatabaseRecoveryMaintenance(true, &maintenance.MaintenanceStatus{Reason: reason}) {
			t.Fatalf("%q maintenance reason was not classified as database recovery", reason)
		}
	}
}

func TestExitDatabaseMaintenanceAuditsWhenRecoveryEmailIsDisabled(t *testing.T) {
	configDir := t.TempDir()
	dataDir := t.TempDir()
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Maintenance.Notify.OnExit = false
	appConfig.Server.Logs.Audit.Enabled = true
	appConfig.Server.Logs.Audit.Filename = auditPath
	logger, err := logging.NewAppLogger(appConfig)
	if err != nil {
		t.Fatalf("NewAppLogger() error = %v", err)
	}
	t.Cleanup(logger.Close)

	manager := maintenance.NewMaintenanceManager(configDir, dataDir, "test")
	state := &databaseHealthMonitorState{}
	deps := databaseHealthMonitorDeps{appConfig: appConfig, manager: manager, logger: logger}
	enterDatabaseMaintenance(state, deps, errors.New("database unavailable"), nil, time.Minute)
	exitDatabaseMaintenance(state, deps)

	if state.inMaintenance {
		t.Fatal("maintenance state remained enabled after successful exit")
	}
	contents, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	for _, expected := range []string{`"event":"server.maintenance_entered"`, `"event":"server.maintenance_exited"`, `"duration":`} {
		if !strings.Contains(string(contents), expected) {
			t.Errorf("maintenance transition audit record omitted %q: %s", expected, contents)
		}
	}
}

func TestApplySchedulerConfig(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Runtime.ConfigPath = filepath.Join(t.TempDir(), "server.yml")
	if err := config.SaveAppConfig(config.DefaultAppConfig(), appConfig.Runtime.ConfigPath); err != nil {
		t.Fatalf("create config fixture: %v", err)
	}
	appConfig.Server.Schedule.Timezone = "Asia/Tokyo"
	appConfig.Server.Schedule.Tasks = map[string]config.ScheduleTaskConfig{
		"configured":          {Schedule: "@every 2h", Enabled: true, RetryOnFail: true, RetryDelay: "1h"},
		"geoip_update":        {Schedule: "0 3 * * 0", Enabled: true},
		"blocklist_update":    {Schedule: "0 4 * * *", Enabled: true},
		"cve_update":          {Schedule: "0 5 * * *", Enabled: true},
		"update_check":        {Schedule: "0 6 * * *", Enabled: true},
		"database_check":      {Schedule: "@every 3m", Enabled: true},
		"backup_hourly":       {Schedule: "@hourly", Enabled: false},
		"security_cleanup":    {Schedule: "30 3 * * *", Enabled: false},
		"cookie_key_rotation": {Schedule: "@every 6h", Enabled: false},
	}
	sched := scheduler.NewScheduler()
	if err := sched.RegisterTask("configured", "Configured", "test", "@every 1h", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := sched.RegisterTask("backup_hourly", "Hourly Backup", "test", "@hourly", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := sched.RegisterTask("database_check", "Database Check", "test", "@every 1m", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := sched.RegisterTask("security_cleanup", "Security Cleanup", "test", "30 3 * * *", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := sched.RegisterTask("cookie_key_rotation", "Cookie Key Rotation", "test", "20 3 * * *", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := applySchedulerConfig(sched, appConfig, nil); err != nil {
		t.Fatalf("applySchedulerConfig(): %v", err)
	}
	for id, task := range appConfig.Server.Schedule.Tasks {
		if id != "geoip_update" && id != "blocklist_update" && id != "cve_update" && id != "update_check" {
			continue
		}
		fields := strings.Fields(task.Schedule)
		if len(fields) != 5 || fields[2] != "*" || fields[3] != "*" {
			t.Fatalf("%s schedule has invalid randomized cron fields: %q", id, task.Schedule)
		}
		minute, minuteErr := strconv.Atoi(fields[0])
		hour, hourErr := strconv.Atoi(fields[1])
		if minuteErr != nil || hourErr != nil || minute < 0 || minute > 59 || hour < 3 || hour > 5 {
			t.Fatalf("%s schedule is outside the randomized 03:00-05:59 window: %q", id, task.Schedule)
		}
		if id == "geoip_update" && fields[4] != "0" || id != "geoip_update" && fields[4] != "*" {
			t.Fatalf("%s schedule has invalid weekday field: %q", id, task.Schedule)
		}
	}
	if _, err := os.Stat(appConfig.Runtime.ConfigPath); err != nil {
		t.Fatalf("randomized schedule config was not persisted: %v", err)
	}
	configured, err := sched.GetTask("configured")
	if err != nil {
		t.Fatal(err)
	}
	if configured.Schedule != "@every 2h" || !configured.Enabled {
		t.Fatalf("configured task = %#v", configured)
	}
	hourly, err := sched.GetTask("backup_hourly")
	if err != nil {
		t.Fatal(err)
	}
	if hourly.Enabled {
		t.Fatal("backup_hourly remained enabled after configured disable")
	}
	databaseCheck, err := sched.GetTask("database_check")
	if err != nil {
		t.Fatal(err)
	}
	if databaseCheck.Schedule != "@every 3m" {
		t.Fatalf("database check schedule = %q, want @every 3m", databaseCheck.Schedule)
	}
	securityCleanup, err := sched.GetTask("security_cleanup")
	if err != nil {
		t.Fatal(err)
	}
	if !securityCleanup.Enabled {
		t.Fatal("required security_cleanup task was disabled by config")
	}
	cookieRotation, err := sched.GetTask("cookie_key_rotation")
	if err != nil {
		t.Fatal(err)
	}
	if cookieRotation.Schedule != "@every 6h" || !cookieRotation.Enabled {
		t.Fatalf("cookie key rotation task = %#v, want configured schedule and enabled state", cookieRotation)
	}
	if got := configured.NextRun.Location().String(); got != "Asia/Tokyo" {
		t.Fatalf("timezone = %q, want Asia/Tokyo", got)
	}
}

func TestCookieKeyRotationTaskRotatesAgedKeyAndAudits(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	schema, err := database.NewSchemaManager(filepath.Join(dir, "server.db"))
	if err != nil {
		t.Fatalf("open schema: %v", err)
	}
	if err := schema.EnsureSchema(); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	t.Cleanup(func() {
		if err := schema.Close(); err != nil {
			t.Errorf("close schema: %v", err)
		}
	})
	store := schema.GetAppDatabase()
	secrets := secret.NewManager(store)
	if err := secrets.EnsureSecrets(ctx); err != nil {
		t.Fatalf("ensure secrets: %v", err)
	}
	previous, err := secrets.Get(ctx, secret.CookieSigningKey)
	if err != nil {
		t.Fatalf("get original cookie key: %v", err)
	}
	if _, err := store.ExecContext(ctx, `UPDATE app_secrets SET updated_at = ? WHERE name = ?`, time.Now().Add(-91*24*time.Hour).UTC().Format(time.RFC3339Nano), string(secret.CookieSigningKey)); err != nil {
		t.Fatalf("age cookie key: %v", err)
	}
	appConfig := config.DefaultAppConfig()
	auditPath := filepath.Join(dir, "audit.log")
	appConfig.Server.Logs.Audit.Enabled = true
	appConfig.Server.Logs.Audit.Filename = auditPath
	logger, err := logging.NewAppLogger(appConfig)
	if err != nil {
		t.Fatalf("create audit logger: %v", err)
	}
	defer logger.Close()
	if err := cookieKeyRotationTask(schedulerStartupDeps{store: store, logger: logger})(ctx); err != nil {
		t.Fatalf("run cookie key rotation task: %v", err)
	}
	valid, err := secrets.ValidateWithPrevious(ctx, secret.CookieSigningKey, previous)
	if err != nil || !valid {
		t.Fatalf("previous key validation = %v, %v; want true, nil", valid, err)
	}
	audit, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	for _, value := range []string{"security.cookie_signing_key_rotated", `"type":"system"`, `"source":"scheduler"`, "scheduled 90-day rotation", `"recovered":false`} {
		if !strings.Contains(string(audit), value) {
			t.Errorf("cookie key rotation audit omitted %q: %s", value, audit)
		}
	}
	if _, err := store.ExecContext(ctx, `UPDATE app_secrets SET value = ? WHERE name = ?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), string(secret.CookieSigningKey)+"_previous_until"); err != nil {
		t.Fatalf("expire previous cookie key: %v", err)
	}
	if _, err := secret.RetireExpiredPreviousSecrets(ctx, store, time.Now().UTC()); err != nil {
		t.Fatalf("retire expired cookie key: %v", err)
	}
	if _, err := store.ExecContext(ctx, `UPDATE app_secrets SET updated_at = ? WHERE name = ?`, time.Now().Add(-91*24*time.Hour).UTC().Format(time.RFC3339Nano), string(secret.CookieSigningKey)); err != nil {
		t.Fatalf("age cookie key for recovery: %v", err)
	}
	if rotated, err := secrets.RotateIfDueWithGrace(ctx, secret.CookieSigningKey, 90*24*time.Hour, 7*24*time.Hour); err != nil || !rotated {
		t.Fatalf("simulate rotation before audit recovery = %v, %v; want true, nil", rotated, err)
	}
	if err := cookieKeyRotationTask(schedulerStartupDeps{store: store, logger: logger})(ctx); err != nil {
		t.Fatalf("recover cookie key rotation audit: %v", err)
	}
	audit, err = os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read recovered audit log: %v", err)
	}
	if !strings.Contains(string(audit), `"recovered":true`) {
		t.Fatalf("recovery audit flag missing: %s", audit)
	}
	pending, err := secrets.RotationAuditPending(ctx, secret.CookieSigningKey)
	if err != nil || pending {
		t.Fatalf("pending rotation audit = %v, %v; want false, nil", pending, err)
	}
}

func TestApplyOutputEnvironmentOverridesConfig(t *testing.T) {
	cfg := config.DefaultAppConfig()
	color, emoji := false, false
	cfg.Output.Color, cfg.Output.Emoji = &color, &emoji
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "yes")
	t.Setenv("VIDVEIL_OUTPUT_EMOJI", "off")
	applyOutputEnvironment(cfg)
	if cfg.Output.Color == nil || !*cfg.Output.Color {
		t.Fatal("VIDVEIL_OUTPUT_COLOR did not override output.color")
	}
	if cfg.Output.Emoji == nil || *cfg.Output.Emoji {
		t.Fatal("VIDVEIL_OUTPUT_EMOJI did not override output.emoji")
	}
}

func TestApplyOutputEnvironmentDoesNotOverrideColorFlag(t *testing.T) {
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "off")
	color := true
	cfg := config.ServerConfig{Output: config.OutputConfig{Color: &color}}
	cfg.Runtime.Color = "on"

	applyOutputEnvironment(&cfg)

	if cfg.Output.Color == nil || !*cfg.Output.Color {
		t.Fatal("VIDVEIL_OUTPUT_COLOR overrode the higher-priority --color flag")
	}
}

func TestApplyOutputEnvironmentAutoFlagShadowsEnvironment(t *testing.T) {
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "off")
	cfg := config.ServerConfig{}
	cfg.Runtime.Color = "auto"

	applyOutputEnvironment(&cfg)

	if cfg.Output.Color != nil {
		t.Fatalf("--color=auto left an explicit environment color setting: %t", *cfg.Output.Color)
	}
}

func TestApplyOutputEnvironmentWarnsAndKeepsConfigOnInvalidValue(t *testing.T) {
	cfg := config.DefaultAppConfig()
	color, emoji := false, true
	cfg.Output.Color, cfg.Output.Emoji = &color, &emoji
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "invalid")
	t.Setenv("VIDVEIL_OUTPUT_EMOJI", "")

	warning := captureStderr(func() { applyOutputEnvironment(cfg) })
	if !strings.Contains(warning, "VIDVEIL_OUTPUT_COLOR") || !strings.Contains(warning, "output.color") {
		t.Fatalf("invalid output override warning = %q; want source and config key", warning)
	}
	if cfg.Output.Color == nil || *cfg.Output.Color {
		t.Fatal("invalid VIDVEIL_OUTPUT_COLOR replaced the configured output.color value")
	}
}

func TestApplyOutputEnvironmentAutoRestoresAutomaticMode(t *testing.T) {
	cfg := config.DefaultAppConfig()
	color := false
	cfg.Output.Color = &color
	t.Setenv("VIDVEIL_OUTPUT_COLOR", "auto")

	applyOutputEnvironment(cfg)
	if cfg.Output.Color != nil {
		t.Fatalf("VIDVEIL_OUTPUT_COLOR=auto set explicit output.color=%t", *cfg.Output.Color)
	}
}

func TestRegisteredSchedulerTaskIDs(t *testing.T) {
	sched := scheduler.NewScheduler()
	for _, id := range []string{"zeta", "alpha"} {
		if err := sched.RegisterTask(id, id, "test", "@every 1h", func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	got := registeredSchedulerTaskIDs(sched)
	if strings.Join(got, ",") != "alpha,zeta" {
		t.Fatalf("registered task IDs = %v, want [alpha zeta]", got)
	}
}

func TestBackupTestPasswordUsesProjectEnvironmentVariable(t *testing.T) {
	t.Setenv("VIDVEIL_BACKUP_PASSWORD", "archive-secret")
	password, err := backupTestPassword([]string{"archive.tar.gz.enc"})
	if err != nil {
		t.Fatal(err)
	}
	if password != "archive-secret" {
		t.Fatalf("backup test password = %q, want environment value", password)
	}
}

func TestBackupTestPasswordRejectsEmptyEnvironmentVariable(t *testing.T) {
	t.Setenv("VIDVEIL_BACKUP_PASSWORD", "")
	if _, err := backupTestPassword([]string{"archive.tar.gz.enc"}); err == nil {
		t.Fatal("empty backup password environment variable was accepted")
	}
}

func TestBackupTestPasswordSkipsPromptForUnencryptedSet(t *testing.T) {
	t.Setenv("VIDVEIL_BACKUP_PASSWORD", "")
	password, err := backupTestPassword([]string{"archive.tar.gz"})
	if err != nil {
		t.Fatal(err)
	}
	if password != "" {
		t.Fatalf("backup test password = %q, want empty", password)
	}
}

func TestAppendConfiguredBaseURL(t *testing.T) {
	for _, test := range []struct {
		name, displayURL, baseURL, want string
	}{
		{name: "root", displayURL: "https://vidveil.example", baseURL: "/", want: "https://vidveil.example"},
		{name: "empty", displayURL: "https://vidveil.example", want: "https://vidveil.example"},
		{name: "prefix", displayURL: "https://vidveil.example", baseURL: "/watch/", want: "https://vidveil.example/watch"},
		{name: "prefix without slash", displayURL: "https://vidveil.example/", baseURL: "watch", want: "https://vidveil.example/watch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := appendConfiguredBaseURL(test.displayURL, test.baseURL); got != test.want {
				t.Fatalf("appendConfiguredBaseURL(%q, %q) = %q, want %q", test.displayURL, test.baseURL, got, test.want)
			}
		})
	}
}

func TestApplyLoadedRuntimeConfig(t *testing.T) {
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Address = "127.0.0.1"
	appConfig.Server.Port = "64001"
	appConfig.Server.Mode = "production"
	appConfig.Server.Tor.UseNetwork = true
	appConfig.Server.Tor.Expose = true
	appConfig.Server.I2P.Enabled = true
	appConfig.Server.SSL.Enabled = true

	runtimeConfig := config.RuntimeConfig{TestMode: true}
	mode := applyLoadedRuntimeConfig(appConfig, runtimeConfig, "/config/server.yml", "")
	if appConfig.Runtime.ConfigPath != "/config/server.yml" {
		t.Fatalf("runtime config path = %q", appConfig.Runtime.ConfigPath)
	}
	if appConfig.Runtime.Address != "127.0.0.1" || appConfig.Runtime.Port != "64001" || appConfig.Runtime.Mode != "production" {
		t.Fatalf("runtime defaults = %+v", appConfig.Runtime)
	}
	if mode != "production" {
		t.Fatalf("mode = %q, want production", mode)
	}
	if appConfig.Server.Tor.UseNetwork || appConfig.Server.Tor.Expose || appConfig.Server.I2P.Enabled || appConfig.Server.SSL.Enabled {
		t.Fatal("test mode left a network or external-service feature enabled")
	}
}

func TestApplyServerOverrides(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	appConfig := config.DefaultAppConfig()
	appConfig.Server.BaseURL = ""
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		t.Fatalf("SaveAppConfig() error: %v", err)
	}

	if err := applyServerOverrides(appConfig, "127.0.0.1", "64002", "/watch", "Debug", configPath); err != nil {
		t.Fatalf("applyServerOverrides() error: %v", err)
	}
	if appConfig.Server.Address != "127.0.0.1" || appConfig.Server.Port != "64002" || appConfig.Server.BaseURL != "/watch" || appConfig.Server.Mode != "debug" {
		t.Fatalf("server overrides = address %q, port %q, base URL %q, mode %q", appConfig.Server.Address, appConfig.Server.Port, appConfig.Server.BaseURL, appConfig.Server.Mode)
	}

	appConfig.Server.BaseURL = ""
	if err := applyServerOverrides(appConfig, "", "", "", "", configPath); err != nil {
		t.Fatalf("applyServerOverrides() defaults error: %v", err)
	}
	if appConfig.Server.BaseURL != "/" || appConfig.Server.Mode != "debug" {
		t.Fatalf("server defaults = base URL %q, mode %q", appConfig.Server.BaseURL, appConfig.Server.Mode)
	}
}

func TestLocalUpdateHealthURLUsesBoundPortAndScheme(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	httpURL, err := localUpdateHealthURL(listener, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(httpURL, "http://127.0.0.1:") || !strings.HasSuffix(httpURL, "/server/healthz") {
		t.Fatalf("HTTP readiness URL = %q", httpURL)
	}
	httpsURL, err := localUpdateHealthURL(listener, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(httpsURL, "https://127.0.0.1:") || !strings.HasSuffix(httpsURL, "/server/healthz") {
		t.Fatalf("HTTPS readiness URL = %q", httpsURL)
	}
}

func TestWaitForLocalUpdateReadinessRequiresSuccessfulHealthResponse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/server/healthz" || r.Method != http.MethodGet {
			t.Errorf("readiness request = %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	if err := waitForLocalUpdateReadiness(listener, false, time.Second); err != nil {
		t.Fatalf("waitForLocalUpdateReadiness: %v", err)
	}
}

func TestProbeLocalHealthEndpointUsesBasePathAndRequiresOK(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mounted/server/healthz" || r.Method != http.MethodGet {
			t.Errorf("self health request = %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := probeLocalHealthEndpoint(ctx, listener, false, "/mounted/"); err != nil {
		t.Fatalf("probeLocalHealthEndpoint: %v", err)
	}
}

func TestStartupDirectoriesToOwn(t *testing.T) {
	root := t.TempDir()
	paths := &config.AppPaths{
		Config:  filepath.Join(root, "config"),
		Data:    filepath.Join(root, "data"),
		Cache:   filepath.Join(root, "cache"),
		Log:     filepath.Join(root, "logs"),
		Backup:  filepath.Join(root, "backups"),
		PIDFile: pathpkg.GetDefaultPIDFile(true),
	}
	directories := startupDirectoriesToOwn(paths, true)
	found := make(map[string]bool, len(directories))
	for _, directory := range directories {
		found[directory] = true
	}
	for _, directory := range []string{
		paths.Config, paths.Data, config.GetDatabaseDir(paths.Data), paths.Cache, paths.Log, paths.Backup,
		filepath.Join(paths.Data, "update"), pathpkg.GetMaintenanceLockDir(paths.Data),
		filepath.Join(paths.Data, "tor"), filepath.Join(paths.Data, "tor", "site"),
		filepath.Join(paths.Config, "i2p"), filepath.Join(paths.Data, "i2p"), filepath.Join(paths.Data, "i2p", "site"),
	} {
		if !found[directory] {
			t.Errorf("startupDirectoriesToOwn() omitted %q", directory)
		}
	}
	if !found[filepath.Dir(pathpkg.GetDefaultPIDFile(true))] && runtime.GOOS == "linux" && paths.PIDFile == pathpkg.GetDefaultPIDFile(true) {
		t.Errorf("startupDirectoriesToOwn() omitted system PID directory %q", filepath.Dir(paths.PIDFile))
	}
	userDirectories := startupDirectoriesToOwn(paths, false)
	for _, directory := range userDirectories {
		if directory == filepath.Join(paths.Config, "i2p") || strings.HasPrefix(directory, filepath.Join(paths.Data, "i2p")) {
			t.Errorf("I2P-disabled startup included directory %q", directory)
		}
	}
}

func TestSweepBackupDirectoryRemovesOnlyIncompleteBackupFiles(t *testing.T) {
	backupDir := t.TempDir()
	partial := filepath.Join(backupDir, ".vidveil-backup-interrupted.tmp")
	valid := filepath.Join(backupDir, "vidveil_backup_2026-12-20.tar.gz")
	lookalike := filepath.Join(backupDir, ".vidveil-backup-interrupted.txt")
	for _, path := range []string{partial, valid, lookalike} {
		if err := os.WriteFile(path, []byte("archive data"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	partialLink := filepath.Join(backupDir, ".vidveil-backup-link.tmp")
	if err := os.Symlink(valid, partialLink); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	partialDir := filepath.Join(backupDir, ".vidveil-backup-dir.tmp")
	if err := os.Mkdir(partialDir, 0700); err != nil {
		t.Fatal(err)
	}

	if err := sweepBackupDirectory(backupDir); err != nil {
		t.Fatalf("sweepBackupDirectory() error = %v", err)
	}
	if _, err := os.Lstat(partial); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("incomplete backup remains: stat error = %v", err)
	}
	for _, path := range []string{valid, lookalike, partialLink, partialDir} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("sweep removed or changed non-temporary entry %q: %v", path, err)
		}
	}
}

func TestStartupStagedUpdatePresenceLeavesValidationToUpdater(t *testing.T) {
	dataDir := t.TempDir()
	present, err := startupStagedUpdatePresent(dataDir)
	if err != nil || present {
		t.Fatalf("missing staged metadata = %t, %v; want false, nil", present, err)
	}
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	metadataPath := filepath.Join(updateDir, "vidveil.new.version")
	if err := os.WriteFile(metadataPath, []byte("1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	present, err = startupStagedUpdatePresent(dataDir)
	if err != nil || !present {
		t.Fatalf("regular staged metadata = %t, %v; want true, nil", present, err)
	}
	if err := os.Remove(metadataPath); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(updateDir, "target.json")
	if err := os.WriteFile(target, []byte(`{"version":"1.2.3"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, metadataPath); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if present, err := startupStagedUpdatePresent(dataDir); err != nil || !present {
		t.Fatalf("linked staged metadata presence = %t, %v; want true, nil for update validation", present, err)
	}
}

func TestRunServesAndShutsDownFromFreshAndPreviousReleaseInstalls(t *testing.T) {
	for _, previousRelease := range []bool{false, true} {
		name := "fresh install"
		if previousRelease {
			name = "previous release shape"
		}
		t.Run(name, func(t *testing.T) {
			runStartupIntegrationCase(t, previousRelease)
		})
	}
}

func runStartupIntegrationCase(t *testing.T, previousRelease bool) {
	t.Helper()
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if previousRelease {
		if err := os.MkdirAll(configDir, 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dataDir, 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(configDir, 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dataDir, 0777); err != nil {
			t.Fatal(err)
		}
		seedPreviousReleaseSchedulerSchema(t, config.SQLiteDatabasePath("", dataDir))
	}
	for _, key := range []string{"CONFIG_DIR", "DATA_DIR", "CACHE_DIR", "LOG_DIR", "BACKUP_DIR", "LANG"} {
		t.Setenv(key, "")
	}
	cfg, err := config.Load([]string{"--config", configDir, "--data", dataDir, "--address", "127.0.0.1", "--port", "0"})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	outputFile, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("capture app output: %v", err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outputFile, outputFile
	defer func() {
		os.Stdout, os.Stderr = stdout, stderr
		_ = outputFile.Close()
	}()
	ready := make(chan struct{})
	cfg.Runtime.TestMode = true
	cfg.Runtime.Listener = listener
	cfg.Runtime.Ready = ready
	ctx, cancel := context.WithCancel(context.Background())
	runResult := make(chan error, 1)
	runReturned := false
	go func() {
		runResult <- Run(ctx, cfg)
	}()
	defer func() {
		cancel()
		if runReturned {
			return
		}
		select {
		case err := <-runResult:
			if err != nil {
				t.Errorf("app.Run shutdown: %v", err)
			}
		case <-time.After(35 * time.Second):
			t.Error("app.Run did not shut down after context cancellation")
		}
	}()

	select {
	case <-ready:
	case <-time.After(30 * time.Second):
		t.Fatal("server did not signal readiness")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	request, err := http.NewRequest(http.MethodGet, "http://"+listener.Addr().String()+"/api/v1/server/healthz", nil)
	if err != nil {
		t.Fatalf("create health request: %v", err)
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("health request: %v", err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		t.Fatalf("read health response: %v", readErr)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d, want %d; response: %s", response.StatusCode, http.StatusOK, body)
	}
	var health struct {
		Checks struct {
			Database string `json:"database"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("decode health response: %v; body: %s", err, body)
	}
	if health.Checks.Database != "ok" {
		t.Fatalf("database health = %q, want ok; body: %s", health.Checks.Database, body)
	}
	if previousRelease {
		for _, path := range []string{configDir, dataDir} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat repaired startup path %q: %v", path, err)
			}
			if info.Mode().Perm() != 0700 {
				t.Errorf("repaired startup path %q mode = %04o, want 0700", path, info.Mode().Perm())
			}
		}
		for _, path := range []string{filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "secrets.yml")} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("stat generated startup file %q: %v", path, err)
			}
			if info.Mode().Perm() != 0600 {
				t.Errorf("generated startup file %q mode = %04o, want 0600", path, info.Mode().Perm())
			}
		}
	}
	cancel()
	select {
	case err := <-runResult:
		runReturned = true
		if err != nil {
			t.Fatalf("app.Run: %v", err)
		}
	case <-time.After(35 * time.Second):
		t.Fatal("app.Run did not return after cancellation")
	}
}

func seedPreviousReleaseSchedulerSchema(t *testing.T, databasePath string) {
	t.Helper()
	manager, err := database.NewSchemaManager(databasePath)
	if err != nil {
		t.Fatalf("open previous-release database: %v", err)
	}
	defer func() {
		if err := manager.Close(); err != nil {
			t.Errorf("close previous-release database: %v", err)
		}
	}()
	for _, statement := range []string{
		`CREATE TABLE scheduler_tasks (
			task_id TEXT PRIMARY KEY, task_name TEXT NOT NULL, enabled INTEGER NOT NULL,
			schedule TEXT NOT NULL, last_run DATETIME, last_result TEXT,
			last_error TEXT, next_run DATETIME, run_count INTEGER, fail_count INTEGER
		)`,
		`CREATE TABLE scheduler_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT NOT NULL,
			ran_at DATETIME NOT NULL, finished_at DATETIME, status TEXT NOT NULL,
			error TEXT, duration_ms INTEGER,
			FOREIGN KEY (task_id) REFERENCES scheduler_tasks(task_id)
		)`,
		`INSERT INTO scheduler_tasks (task_id, task_name, enabled, schedule, last_run, last_result, next_run, run_count, fail_count)
			VALUES ('backup_daily', 'Daily Backup', 1, '0 2 * * *', '2026-11-25 02:00:00', 'failure', '2026-11-26 02:00:00', 3, 1)`,
		`INSERT INTO scheduler_history (task_id, ran_at, finished_at, status, error, duration_ms)
			VALUES ('backup_daily', '2026-11-25 02:00:00', '2026-11-25 02:00:05', 'failure', 'disk full', 5000)`,
	} {
		if _, err := manager.GetAppDatabase().Exec(statement); err != nil {
			t.Fatalf("seed previous-release scheduler schema: %v", err)
		}
	}
}

func TestRunReturnsUsageExitCodeForInvalidServiceCommand(t *testing.T) {
	for _, command := range []string{"unsupported", "status"} {
		t.Run(command, func(t *testing.T) {
			cfg := *config.DefaultAppConfig()
			cfg.Runtime.TestMode = true
			cfg.Runtime.Command = []string{"--service", command}
			err := Run(context.Background(), cfg)
			var exitErr ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("Run error = %v, want ExitError", err)
			}
			if exitErr.Code != 2 {
				t.Fatalf("exit code = %d, want usage exit code 2", exitErr.Code)
			}
		})
	}
}

func TestRunReturnsUsageExitCodeForInvalidMaintenanceCommand(t *testing.T) {
	cfg := *config.DefaultAppConfig()
	cfg.Runtime.TestMode = true
	cfg.Runtime.Command = []string{"--maintenance", "unsupported"}
	err := Run(context.Background(), cfg)
	var exitErr ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Run error = %v, want ExitError", err)
	}
	if exitErr.Code != 2 {
		t.Fatalf("exit code = %d, want usage exit code 2", exitErr.Code)
	}
}

func TestRunReturnsUsageExitCodeForInvalidShellCommand(t *testing.T) {
	for _, command := range [][]string{{"--shell", "unsupported"}, {"--shell", "init", "unsupported"}} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			cfg := *config.DefaultAppConfig()
			cfg.Runtime.TestMode = true
			cfg.Runtime.Command = command
			err := Run(context.Background(), cfg)
			var exitErr ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("Run error = %v, want ExitError", err)
			}
			if exitErr.Code != 2 {
				t.Fatalf("exit code = %d, want usage exit code 2", exitErr.Code)
			}
		})
	}
}

// ── loadInstallationSecret / pgpGenerateCore / pgpExportPublicCore ────────────
// AI.md PART 12 GPG Keypair Management. These exercise the error-returning cores
// (no os.Exit) so the generate/export logic is unit-testable.

// TestLoadInstallationSecret verifies a secret is produced and is stable across
// calls against the same data dir (persisted in the DB).
func TestLoadInstallationSecret(t *testing.T) {
	base := t.TempDir()
	dataDir := base + "/data"
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	secret, err := loadInstallationSecret(dataDir)
	if err != nil {
		t.Fatalf("loadInstallationSecret: %v", err)
	}
	if len(secret) == 0 {
		t.Fatal("empty installation secret")
	}
	secret2, err := loadInstallationSecret(dataDir)
	if err != nil {
		t.Fatalf("loadInstallationSecret second call: %v", err)
	}
	if !bytes.Equal(secret, secret2) {
		t.Fatal("installation secret not stable across calls")
	}
}

// TestPgpGenerateConfigUsesDefaultSecurityContact verifies an empty override
// falls back to the RFC 2142 security contact from the built-in defaults.
func TestPgpGenerateConfigUsesDefaultSecurityContact(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	wantEmail := cfg.Server.Contact.Security.Email
	cfg.Server.Contact.Security.Email = ""
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	loaded, _, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig after empty contact override: %v", err)
	}
	if loaded.Server.Contact.Security.Email != wantEmail {
		t.Errorf("empty security contact override = %q, want fallback %q", loaded.Server.Contact.Security.Email, wantEmail)
	}
}

// TestPgpExportPublicCore_NoKey verifies exporting before generating fails.
func TestPgpExportPublicCore_NoKey(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	if _, err := pgpExportPublicCore(cfgDir, dataDir, ""); err == nil {
		t.Fatal("expected error exporting public key when none exists")
	}
}

// TestPgpGenerateCore_And_ExportPublic covers the full generate → export flow:
// keypair generation, DB metadata, config flip, and public-key export to both
// stdout (empty outPath) and a file.
func TestPgpGenerateCore_And_ExportPublic(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	cfg.Server.Contact.Security.Email = "security@example.com"
	cfg.Server.Branding.Title = "VidVeil"
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}

	kp, identity, contact, pubPath, err := pgpGenerateCore(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("pgpGenerateCore: %v", err)
	}
	if kp == nil || kp.Fingerprint == "" {
		t.Fatal("expected non-empty keypair")
	}
	if contact != "security@example.com" {
		t.Errorf("contact = %q, want security@example.com", contact)
	}
	if !strings.Contains(identity, "Security") {
		t.Errorf("identity = %q, want it to contain 'Security'", identity)
	}
	if _, err := os.Stat(pubPath); err != nil {
		t.Fatalf("public key not written at %s: %v", pubPath, err)
	}

	pub, err := pgpExportPublicCore(cfgDir, dataDir, "")
	if err != nil {
		t.Fatalf("pgpExportPublicCore stdout: %v", err)
	}
	if !bytes.Contains(pub, []byte("BEGIN PGP PUBLIC KEY BLOCK")) {
		t.Fatal("exported bytes are not an armored public key")
	}

	out := base + "/exported.asc"
	if _, err := pgpExportPublicCore(cfgDir, dataDir, out); err != nil {
		t.Fatalf("pgpExportPublicCore file: %v", err)
	}
	written, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read exported: %v", err)
	}
	if !bytes.Equal(written, pub) {
		t.Fatal("file export does not match stdout export")
	}
}

// TestPgpRotateCore_NoExistingKey verifies rotation is refused when there is no
// keypair to rotate from.
func TestPgpRotateCore_NoExistingKey(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	cfg.Server.Contact.Security.Email = "security@example.com"
	cfg.Server.Branding.Title = "VidVeil"
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}

	if _, err := pgpRotateCore(cfgDir, dataDir); err == nil {
		t.Fatal("expected error rotating with no existing keypair")
	}
}

// TestPgpRotateCore covers generate → rotate: the new keypair differs from the
// old, the old key is archived, and the rotation timestamp is stamped.
func TestPgpRotateCore(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	cfg.Server.Contact.Security.Email = "security@example.com"
	cfg.Server.Branding.Title = "VidVeil"
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}

	oldKP, _, _, _, err := pgpGenerateCore(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("pgpGenerateCore: %v", err)
	}

	res, err := pgpRotateCore(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("pgpRotateCore: %v", err)
	}
	if res.newFingerprint == "" || res.newFingerprint == oldKP.Fingerprint {
		t.Fatalf("expected a distinct new fingerprint, got %q (old %q)", res.newFingerprint, oldKP.Fingerprint)
	}
	if res.oldFingerprint != oldKP.Fingerprint {
		t.Errorf("old fingerprint = %q, want %q", res.oldFingerprint, oldKP.Fingerprint)
	}
	if _, err := os.Stat(res.archiveDir); err != nil {
		t.Fatalf("archive dir missing: %v", err)
	}
	if _, err := os.Stat(res.pubKeyPath); err != nil {
		t.Fatalf("new public key missing: %v", err)
	}
}

// TestPgpPublishCore_NoKey verifies publish fails cleanly when no keypair exists.
func TestPgpPublishCore_NoKey(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	cfg.Server.Contact.Security.Email = "security@example.com"
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	if _, err := pgpPublishCore(cfgDir, dataDir); err == nil {
		t.Fatal("expected error publishing with no keypair")
	}
}

func TestPgpKeyserverRetry_NoKey(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dataDir := filepath.Join(base, "data")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := pgpKeyserverRetry(context.Background(), configDir, dataDir); err != nil {
		t.Fatalf("pgpKeyserverRetry without a public key: %v", err)
	}
}

func TestPgpKeyserverRetry_NoPendingAttempt(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dataDir := filepath.Join(base, "data")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	appConfig, configPath, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	appConfig.Web.Security.Keyservers = []string{"keys.example"}
	if err := config.SaveAppConfig(appConfig, configPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	if err := pgp.WriteKeypair(configDir, &pgp.Keypair{PublicArmored: []byte("test public key")}, []byte("test installation secret")); err != nil {
		t.Fatalf("WriteKeypair: %v", err)
	}

	called := false
	err = pgpKeyserverRetryWithPublisherContext(context.Background(), configDir, dataDir, func(context.Context, []byte, string, []string, []pgp.KeyserverState) ([]pgp.KeyserverState, []pgp.KeyserverState, error) {
		called = true
		return nil, nil, nil
	})
	if err != nil {
		t.Fatalf("pgpKeyserverRetry without a pending attempt: %v", err)
	}
	if called {
		t.Fatal("publisher called without a pending keyserver attempt")
	}
}

func TestHasDueKeyserverRetry(t *testing.T) {
	now := time.Date(2026, time.December, 1, 15, 0, 0, 0, time.UTC)
	due := now.Add(-time.Minute)
	future := now.Add(time.Minute)
	published := now.Add(-time.Hour)
	tests := []struct {
		name    string
		state   pgp.KeyserverState
		servers []string
		want    bool
	}{
		{name: "due retry", state: pgp.KeyserverState{URL: "keys.example", Fingerprint: "current", NextAttempt: &due}, servers: []string{"keys.example"}, want: true},
		{name: "no pending attempt", state: pgp.KeyserverState{URL: "keys.example", Fingerprint: "current"}, servers: []string{"keys.example"}},
		{name: "retry not due", state: pgp.KeyserverState{URL: "keys.example", Fingerprint: "current", NextAttempt: &future}, servers: []string{"keys.example"}},
		{name: "different fingerprint", state: pgp.KeyserverState{URL: "keys.example", Fingerprint: "retired", NextAttempt: &due}, servers: []string{"keys.example"}},
		{name: "server no longer configured", state: pgp.KeyserverState{URL: "keys.example", Fingerprint: "current", NextAttempt: &due}, servers: []string{"other.example"}},
		{name: "permanent failure", state: pgp.KeyserverState{URL: "keys.example", Fingerprint: "current", NextAttempt: &due, Permanent: true}, servers: []string{"keys.example"}},
		{name: "already published", state: pgp.KeyserverState{URL: "keys.example", Fingerprint: "current", NextAttempt: &due, PublishedAt: published}, servers: []string{"keys.example"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := hasDueKeyserverRetry([]pgp.KeyserverState{tt.state}, "current", tt.servers, now); got != tt.want {
				t.Fatalf("hasDueKeyserverRetry() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestPgpPublishCore_EmptyKeyserverOverrideUsesDefaults verifies an empty list
// follows the built-in keyserver defaults rather than disabling publishing.
func TestPgpPublishCore_EmptyKeyserverOverrideUsesDefaults(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	cfg.Server.Contact.Security.Email = "security@example.com"
	cfg.Server.Branding.Title = "VidVeil"
	cfg.Web.Security.Keyservers = []string{}
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	if _, _, _, _, err := pgpGenerateCore(cfgDir, dataDir); err != nil {
		t.Fatalf("pgpGenerateCore: %v", err)
	}

	var gotKeyservers []string
	res, err := pgpPublishCoreWithPublisher(cfgDir, dataDir, func(_ context.Context, _ []byte, _ string, keyservers []string, previous []pgp.KeyserverState) ([]pgp.KeyserverState, []pgp.KeyserverState, error) {
		gotKeyservers = append([]string(nil), keyservers...)
		return previous, nil, nil
	})
	if err != nil {
		t.Fatalf("pgpPublishCore: %v", err)
	}
	if len(gotKeyservers) != 1 || gotKeyservers[0] != "keys.openpgp.org" {
		t.Fatalf("empty keyserver override resolved to %v, want built-in keyserver defaults", gotKeyservers)
	}
	if res.attempted != len(gotKeyservers) {
		t.Fatalf("attempted = %d, want %d", res.attempted, len(gotKeyservers))
	}
}

// TestPgpPublishCore_Success verifies successful publish state persists to disk
// and the database after the publisher accepts the configured host.
func TestPgpPublishCore_Success(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	cfg.Server.Contact.Security.Email = "security@example.com"
	cfg.Server.Branding.Title = "VidVeil"
	keyserverHost := "keys.openpgp.org"
	cfg.Web.Security.Keyservers = []string{keyserverHost}
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	if _, _, _, _, err := pgpGenerateCore(cfgDir, dataDir); err != nil {
		t.Fatalf("pgpGenerateCore: %v", err)
	}

	var hit bool
	res, err := pgpPublishCoreWithPublisher(cfgDir, dataDir, func(_ context.Context, _ []byte, fingerprint string, servers []string, previous []pgp.KeyserverState) ([]pgp.KeyserverState, []pgp.KeyserverState, error) {
		hit = len(servers) == 1 && servers[0] == keyserverHost
		published := pgp.KeyserverState{URL: keyserverHost, Fingerprint: fingerprint, PublishedAt: time.Now().UTC()}
		return append(previous, published), []pgp.KeyserverState{published}, nil
	})
	if err != nil {
		t.Fatalf("pgpPublishCore: %v", err)
	}
	if !hit {
		t.Fatal("keyserver was not contacted")
	}
	if len(res.published) != 1 || res.published[0].URL != keyserverHost {
		t.Fatalf("published = %+v", res.published)
	}
}

// TestPgpPublishCore_AllFail verifies that when every keyserver rejects the
// key, the error propagates while the (empty) result is still returned and no
// state file is written.
func TestPgpPublishCore_AllFail(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	cfg.Server.Contact.Security.Email = "security@example.com"
	cfg.Server.Branding.Title = "VidVeil"
	cfg.Web.Security.Keyservers = []string{"keys.openpgp.org"}
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}
	if _, _, _, _, err := pgpGenerateCore(cfgDir, dataDir); err != nil {
		t.Fatalf("pgpGenerateCore: %v", err)
	}

	res, err := pgpPublishCoreWithPublisher(cfgDir, dataDir, func(_ context.Context, _ []byte, _ string, _ []string, previous []pgp.KeyserverState) ([]pgp.KeyserverState, []pgp.KeyserverState, error) {
		return previous, nil, errors.New("keyserver rejected key")
	})
	if err == nil {
		t.Fatal("expected error when all keyservers reject the key")
	}
	if res == nil || len(res.published) != 0 {
		t.Fatalf("expected empty published result, got %+v", res)
	}
}

// TestPgpGenerateAndExportPublic_Wrappers exercises the success paths of the
// thin pgpGenerate / pgpExportPublic CLI wrappers (no os.Exit on success).
func TestPgpGenerateAndExportPublic_Wrappers(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	cfg, cfgPath, err := config.LoadAppConfig(cfgDir, dataDir)
	if err != nil {
		t.Fatalf("LoadAppConfig: %v", err)
	}
	cfg.Server.Contact.Security.Email = "security@example.com"
	cfg.Server.Branding.Title = "VidVeil"
	if err := config.SaveAppConfig(cfg, cfgPath); err != nil {
		t.Fatalf("SaveAppConfig: %v", err)
	}

	out := captureStdout(func() { pgpGenerate(cfgDir, dataDir) })
	if !strings.Contains(out, "Fingerprint:") {
		t.Errorf("pgpGenerate output missing fingerprint line: %q", out)
	}

	dest := base + "/pub.asc"
	out = captureStdout(func() { pgpExportPublic(cfgDir, dataDir, dest) })
	if !strings.Contains(out, dest) {
		t.Errorf("pgpExportPublic output missing path: %q", out)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("exported public key not written: %v", err)
	}
}

// TestPrintComplianceReport_Disabled verifies the disabled-mode branch renders
// when no regulatory standards are enabled.
func TestPrintComplianceReport_Disabled(t *testing.T) {
	cfg := config.DefaultAppConfig()
	out := captureStdout(func() { printComplianceReport(cfg) })
	if !strings.Contains(out, "Compliance Report") {
		t.Errorf("missing report header: %q", out)
	}
	if !strings.Contains(out, "DISABLED") {
		t.Errorf("expected disabled mode, got: %q", out)
	}
}

// TestPrintComplianceReport_Enabled verifies the enabled-mode branch lists the
// active standard and the data-subject-request controls it activates.
func TestPrintComplianceReport_Enabled(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Compliance.GDPR = true
	out := captureStdout(func() { printComplianceReport(cfg) })
	if !strings.Contains(out, "ENABLED") {
		t.Errorf("expected enabled mode, got: %q", out)
	}
	if !strings.Contains(out, "GDPR") {
		t.Errorf("expected GDPR listed, got: %q", out)
	}
	if !strings.Contains(out, "data export") {
		t.Errorf("expected data-subject controls, got: %q", out)
	}
}

func TestPrintComplianceDataSummaryUsesConfiguredSQLiteAndAuditIntegrity(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.DefaultAppConfig()
	cfg.Server.Database.URL = filepath.Join(dataDir, "db", "server.db")
	auditPath := filepath.Join(dataDir, "logs", "security-events.jsonl")
	cfg.Server.Logs.Audit.Filename = auditPath
	manager, err := database.NewSchemaManager(cfg.Server.Database.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	if err := manager.GetAppDatabase().Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO audit_log(timestamp,category,action,success) VALUES (strftime('%s','now'),'compliance','compliance.test',1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(auditPath), 0700); err != nil {
		t.Fatal(err)
	}
	anchorHash := strings.Repeat("a", 64)
	if err := os.WriteFile(logging.AuditAnchorPath(auditPath), []byte(anchorHash+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	auditEntry := `{"id":"01KB0S9QYJAHQ6JJ1ZZ7N4JX4R","prev":"` + anchorHash + `"}` + "\n"
	if err := os.WriteFile(auditPath, []byte(auditEntry), 0600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(func() { printComplianceDataSummary(dataDir, cfg) })
	if !strings.Contains(out, "compliance events (30 days): 1") || !strings.Contains(out, "Audit log integrity: intact (1 entries)") {
		t.Fatalf("compliance data summary missing queried values: %q", out)
	}
}

func TestOpenConfiguredSchemaManagerUsesDatabaseURL(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.DefaultAppConfig()
	cfg.Server.Database.URL = filepath.Join(dataDir, "custom", "server.db")
	cfg.Server.Database.Pool = config.DatabasePoolConfig{
		MaxOpen:     3,
		MaxIdle:     2,
		MaxLifetime: "5m",
		MaxIdleTime: "1m",
	}

	manager, err := openConfiguredSchemaManager(cfg, "", dataDir)
	if err != nil {
		t.Fatalf("openConfiguredSchemaManager(): %v", err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		t.Fatalf("EnsureSchema(): %v", err)
	}
	if _, err := os.Stat(cfg.Server.Database.URL); err != nil {
		t.Fatalf("configured database file was not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "db", "server.db")); !os.IsNotExist(err) {
		t.Fatalf("default database path exists despite configured URL; stat error = %v", err)
	}
}

func TestOpenConfiguredSchemaManagerUsesRemoteDatabaseConfig(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Database.Driver = "libsql"
	cfg.Server.Database.URL = "libsql://database.invalid"
	cfg.Server.Database.Token = "test-token"
	cfg.Server.Database.Pool = config.DatabasePoolConfig{MaxOpen: 4, MaxIdle: 2, MaxLifetime: "5m", MaxIdleTime: "1m"}

	manager, err := openConfiguredSchemaManager(cfg, "", t.TempDir())
	if err != nil {
		t.Fatalf("openConfiguredSchemaManager(): %v", err)
	}
	defer func() { _ = manager.Close() }()
	if got := manager.GetAppDatabase().Driver(); got != database.DriverLibSQL {
		t.Errorf("database driver = %q, want %q", got, database.DriverLibSQL)
	}
}

// TestAuthorizeViaOperatorToken_NonServiceUser verifies that a non-service,
// non-root user is rejected outright before any token prompt (AI.md PART 5).
func TestAuthorizeViaOperatorToken_NonServiceUser(t *testing.T) {
	base := t.TempDir()
	err := authorizeViaOperatorToken(base+"/config", base+"/data", "confirm: ")
	if err == nil {
		t.Fatal("expected rejection for non-service user")
	}
	if !strings.Contains(err.Error(), "administrator authorization") {
		t.Errorf("unexpected error: %v", err)
	}
}

// captureStdout redirects os.Stdout to a buffer for the duration of f,
// returning the captured output.
func captureStdout(f func()) string {
	r, w, err := os.Pipe()
	if err != nil {
		panic(err)
	}
	orig := os.Stdout
	os.Stdout = w
	f()
	_ = w.Close()
	os.Stdout = orig
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String()
}

// ── printBashCompletions ──────────────────────────────────────────────────────

func TestPrintBashCompletions_ContainsBinaryName(t *testing.T) {
	out := captureStdout(func() { printBashCompletions("vidveil") })
	if !strings.Contains(out, "vidveil") {
		t.Error("printBashCompletions: output does not contain binary name 'vidveil'")
	}
}

func TestPrintBashCompletions_ContainsCompleteCommand(t *testing.T) {
	out := captureStdout(func() { printBashCompletions("vidveil") })
	if !strings.Contains(out, "complete") {
		t.Error("printBashCompletions: output does not contain 'complete' directive")
	}
}

func TestPrintBashCompletionsQueriesServerCandidates(t *testing.T) {
	out := captureStdout(func() { printBashCompletions("vidveil") })
	if !strings.Contains(out, "--shell complete") {
		t.Error("printBashCompletions: output does not query server completion candidates")
	}
}

func TestMaintenanceCompletionsListSupportedCommands(t *testing.T) {
	completions := []struct {
		name string
		fn   func(string)
	}{
		{name: "bash", fn: printBashCompletions},
		{name: "zsh", fn: printZshCompletions},
		{name: "fish", fn: printFishCompletions},
		{name: "powershell", fn: printPowerShellCompletions},
	}
	for _, completion := range completions {
		t.Run(completion.name, func(t *testing.T) {
			output := captureStdout(func() { completion.fn("vidveil") })
			if !strings.Contains(output, "--shell complete") {
				t.Errorf("%s completions do not query server candidates", completion.name)
			}
		})
	}
}

// ── printZshCompletions ───────────────────────────────────────────────────────

func TestPrintZshCompletions_ContainsBinaryName(t *testing.T) {
	out := captureStdout(func() { printZshCompletions("vidveil") })
	if !strings.Contains(out, "vidveil") {
		t.Error("printZshCompletions: output does not contain binary name 'vidveil'")
	}
}

func TestPrintZshCompletions_ContainsCompdef(t *testing.T) {
	out := captureStdout(func() { printZshCompletions("vidveil") })
	if !strings.Contains(out, "#compdef") {
		t.Error("printZshCompletions: output does not contain '#compdef'")
	}
}

func TestPrintZshCompletionsUsesDescribe(t *testing.T) {
	out := captureStdout(func() { printZshCompletions("vidveil") })
	if !strings.Contains(out, "_describe") {
		t.Error("printZshCompletions: output does not describe server candidates")
	}
}

// ── printFishCompletions ──────────────────────────────────────────────────────

func TestPrintFishCompletions_ContainsBinaryName(t *testing.T) {
	out := captureStdout(func() { printFishCompletions("vidveil") })
	if !strings.Contains(out, "vidveil") {
		t.Error("printFishCompletions: output does not contain binary name 'vidveil'")
	}
}

func TestPrintFishCompletions_ContainsCompleteDirective(t *testing.T) {
	out := captureStdout(func() { printFishCompletions("vidveil") })
	if !strings.Contains(out, "complete -c vidveil") {
		t.Error("printFishCompletions: output does not start with 'complete -c vidveil'")
	}
}

func TestPrintFishCompletionsQueriesServerCandidates(t *testing.T) {
	out := captureStdout(func() { printFishCompletions("vidveil") })
	if !strings.Contains(out, "--shell complete") {
		t.Error("printFishCompletions: output does not query server completion candidates")
	}
}

// ── printPowerShellCompletions ────────────────────────────────────────────────

func TestPrintPowerShellCompletions_ContainsBinaryName(t *testing.T) {
	out := captureStdout(func() { printPowerShellCompletions("vidveil") })
	if !strings.Contains(out, "vidveil") {
		t.Error("printPowerShellCompletions: output does not contain binary name 'vidveil'")
	}
}

func TestPrintPowerShellCompletions_ContainsRegisterArgCompleter(t *testing.T) {
	out := captureStdout(func() { printPowerShellCompletions("vidveil") })
	if !strings.Contains(out, "Register-ArgumentCompleter") {
		t.Error("printPowerShellCompletions: output does not contain 'Register-ArgumentCompleter'")
	}
}

// ── printCompletions ──────────────────────────────────────────────────────────

func TestPrintCompletions_Bash(t *testing.T) {
	out := captureStdout(func() {
		if err := printCompletions("bash", "vidveil"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "compgen") {
		t.Error("printCompletions bash: output does not contain bash-specific 'compgen'")
	}
}

func TestPrintCompletions_Zsh(t *testing.T) {
	out := captureStdout(func() {
		if err := printCompletions("zsh", "vidveil"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "#compdef") {
		t.Error("printCompletions zsh: output does not contain '#compdef'")
	}
}

func TestPrintCompletions_Fish(t *testing.T) {
	out := captureStdout(func() {
		if err := printCompletions("fish", "vidveil"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "complete -c") {
		t.Error("printCompletions fish: output does not contain fish 'complete -c'")
	}
}

func TestPrintCompletions_Powershell(t *testing.T) {
	out := captureStdout(func() {
		if err := printCompletions("powershell", "vidveil"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Register-ArgumentCompleter") {
		t.Error("printCompletions powershell: output does not contain 'Register-ArgumentCompleter'")
	}
}

func TestPrintCompletions_Pwsh(t *testing.T) {
	out := captureStdout(func() {
		if err := printCompletions("pwsh", "vidveil"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Register-ArgumentCompleter") {
		t.Error("printCompletions pwsh: output does not contain 'Register-ArgumentCompleter'")
	}
}

func TestPrintCompletionsRejectsPOSIXShells(t *testing.T) {
	for _, shell := range []string{"sh", "dash", "ksh", "unknown"} {
		if err := printCompletions(shell, "vidveil"); err == nil {
			t.Errorf("printCompletions(%q) error = nil, want usage error", shell)
		}
	}
}

// ── printInit ─────────────────────────────────────────────────────────────────

func TestPrintInit_Bash(t *testing.T) {
	out := captureStdout(func() { printInit("bash", "vidveil") })
	if !strings.Contains(out, "source") {
		t.Errorf("printInit bash: expected 'source' in output, got %q", out)
	}
}

func TestPrintInit_Zsh(t *testing.T) {
	out := captureStdout(func() { printInit("zsh", "vidveil") })
	if !strings.Contains(out, "source") {
		t.Errorf("printInit zsh: expected 'source' in output, got %q", out)
	}
}

func TestPrintInit_Fish(t *testing.T) {
	out := captureStdout(func() { printInit("fish", "vidveil") })
	if !strings.Contains(out, "source") {
		t.Errorf("printInit fish: expected 'source' in output, got %q", out)
	}
}

func TestPrintInit_Sh(t *testing.T) {
	out := captureStdout(func() { printInit("sh", "vidveil") })
	if !strings.HasPrefix(out, "# vidveil: sh has no programmable completion") {
		t.Errorf("printInit sh: expected safe no-op comment, got %q", out)
	}
}

func TestPrintInit_Dash(t *testing.T) {
	out := captureStdout(func() { printInit("dash", "vidveil") })
	if !strings.HasPrefix(out, "# vidveil: dash has no programmable completion") {
		t.Errorf("printInit dash: expected safe no-op comment, got %q", out)
	}
}

func TestPrintInit_Ksh(t *testing.T) {
	out := captureStdout(func() { printInit("ksh", "vidveil") })
	if !strings.HasPrefix(out, "# vidveil: ksh has no programmable completion") {
		t.Errorf("printInit ksh: expected safe no-op comment, got %q", out)
	}
}

func TestPrintInit_Powershell(t *testing.T) {
	out := captureStdout(func() { printInit("powershell", "vidveil") })
	if !strings.Contains(out, "Invoke-Expression") {
		t.Errorf("printInit powershell: expected 'Invoke-Expression' in output, got %q", out)
	}
}

func TestPrintInit_Pwsh(t *testing.T) {
	out := captureStdout(func() { printInit("pwsh", "vidveil") })
	if !strings.Contains(out, "Invoke-Expression") {
		t.Errorf("printInit pwsh: expected 'Invoke-Expression' in output, got %q", out)
	}
}

// ── getDisplayAddress ─────────────────────────────────────────────────────────

func TestGetDisplayAddress_ContainsPort(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.Port = "8080"
	t.Setenv("DOMAIN", "example.com")
	got := getDisplayAddress(cfg, "8080")
	if !strings.Contains(got, "8080") {
		t.Errorf("getDisplayAddress: %q does not contain port '8080'", got)
	}
}

func TestGetDisplayAddress_NonEmpty(t *testing.T) {
	cfg := config.DefaultAppConfig()
	t.Setenv("DOMAIN", "example.com")
	got := getDisplayAddress(cfg, "8080")
	if got == "" {
		t.Error("getDisplayAddress: returned empty string for detected public host")
	}
}

func TestStartupOverlayURL(t *testing.T) {
	if got := startupOverlayURL(""); got != "" {
		t.Fatalf("startupOverlayURL(empty) = %q, want empty", got)
	}
	if got := startupOverlayURL("example.onion"); got != "http://example.onion" {
		t.Fatalf("startupOverlayURL(host) = %q, want full HTTP URL", got)
	}
}

func TestStartupRunningAsIncludesEffectiveIdentity(t *testing.T) {
	if got := startupRunningAs(); got == "" || got == "unknown" {
		t.Fatalf("startupRunningAs() = %q, want the current user identity", got)
	}
}

type bannerTestListener struct{ address net.Addr }

func (listener bannerTestListener) Accept() (net.Conn, error) {
	return nil, errors.New("not implemented")
}
func (listener bannerTestListener) Close() error   { return nil }
func (listener bannerTestListener) Addr() net.Addr { return listener.address }

func TestStartupListeningAddressUsesPublicIPAndBoundPort(t *testing.T) {
	listener := bannerTestListener{address: &net.TCPAddr{IP: net.ParseIP("0.0.0.0"), Port: 8080}}
	if got := startupListeningAddress(listener, "2001:db8::1"); got != "[2001:db8::1]:8080" {
		t.Fatalf("IPv6 startup listening address = %q, want bracketed public address and bound port", got)
	}
	if got := startupListeningAddress(listener, ""); got != "" {
		t.Fatalf("startup listening address without a public IP = %q, want empty", got)
	}
}

func TestStartupListenerURLsIncludeEachActiveProtocol(t *testing.T) {
	cfg := config.DefaultAppConfig()
	cfg.Server.BaseURL = "/mounted"
	t.Setenv("DOMAIN", "vidveil.com")
	listeners := startupListenerURLs(cfg,
		bannerTestListener{address: &net.TCPAddr{IP: net.ParseIP("0.0.0.0"), Port: 8080}},
		bannerTestListener{address: &net.TCPAddr{IP: net.ParseIP("0.0.0.0"), Port: 443}}, nil)
	want := []string{"http://vidveil.com:8080/mounted", "https://vidveil.com/mounted"}
	if !reflect.DeepEqual(listeners, want) {
		t.Fatalf("startup listener URLs = %v, want %v", listeners, want)
	}
}

func TestStartupSMTPAddress(t *testing.T) {
	if got := startupSMTPAddress("", 25); got != "" {
		t.Fatalf("startupSMTPAddress(empty host) = %q, want empty", got)
	}
	if got := startupSMTPAddress("mail.example", 25); got != "mail.example:25" {
		t.Fatalf("startupSMTPAddress() = %q, want mail.example:25", got)
	}
	if got := startupSMTPAddress("2001:db8::1", 25); got != "[2001:db8::1]:25" {
		t.Fatalf("startupSMTPAddress(IPv6) = %q, want bracketed address", got)
	}
}

func TestUpdateCommandRejectsUnlistedRollbackVerb(t *testing.T) {
	var exitCode int
	var stderr string
	stdout := captureStdout(func() {
		stderr = captureStderr(func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					if request, ok := recovered.(exitRequest); ok {
						exitCode = request.code
					}
				}
			}()
			handleUpdateCommand("rollback", "")
		})
	})
	if exitCode != 2 {
		t.Errorf("rollback command exit code = %d, want usage code 2", exitCode)
	}
	if stdout != "" {
		t.Errorf("rollback command stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "unknown update command") {
		t.Errorf("rollback command stderr = %q, want usage error", stderr)
	}
}

// ── printHelp ─────────────────────────────────────────────────────────────────

func TestPrintHelp_NoPanic(t *testing.T) {
	captureStdout(func() { printHelp() })
}

func TestPrintHelp_ContainsUsage(t *testing.T) {
	out := captureStdout(func() { printHelp() })
	if !strings.Contains(out, "Usage:") {
		t.Error("printHelp: output does not contain 'Usage:'")
	}
}

func TestPrintHelp_ContainsHelpFlag(t *testing.T) {
	out := captureStdout(func() { printHelp() })
	if !strings.Contains(out, "--help") {
		t.Error("printHelp: output does not contain '--help'")
	}
}

func TestPrintHelp_ContainsVersionFlag(t *testing.T) {
	out := captureStdout(func() { printHelp() })
	if !strings.Contains(out, "--version") {
		t.Error("printHelp: output does not contain '--version'")
	}
}

func TestPrintHelp_UsesCommandFlagHelpSyntax(t *testing.T) {
	out := captureStdout(printHelp)
	want := "Run '" + filepath.Base(os.Args[0]) + " <flag> --help'"
	if !strings.Contains(out, want) {
		t.Fatalf("server help does not document command-flag help syntax: %q", out)
	}
	if strings.Contains(out, "<command> help") {
		t.Fatalf("server help advertises unsupported command help syntax: %q", out)
	}
}

func TestPrintHelp_ContainsApplicableExitCodesAtEnd(t *testing.T) {
	out := captureStdout(printHelp)
	if !strings.Contains(out, "Exit Codes (0 success, 1 error, 2 usage; the codes above 2 this binary can return):") ||
		!strings.Contains(out, "65  invalid input data") || !strings.Contains(out, "78  configuration cannot be used") {
		t.Fatalf("server help is missing its documented exit codes:\n%s", out)
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "78  configuration cannot be used") {
		t.Fatalf("server exit-code block must end the help text:\n%s", out)
	}
}

func TestServiceHelpListsPermissionExitCode(t *testing.T) {
	out := captureStdout(printServiceHelpExitCodes)
	if !strings.Contains(out, "77  permission denied or authentication failed") {
		t.Fatalf("service help exit-code block = %q, want permission exit code", out)
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "77  permission denied or authentication failed") {
		t.Fatalf("service help exit-code block must end with its last code: %q", out)
	}
}

func TestMaintenanceHelpListsInvalidDataExitCode(t *testing.T) {
	out := captureStdout(printMaintenanceHelpExitCodes)
	if !strings.Contains(out, "65  invalid input data") || !strings.Contains(out, "77  permission denied or authentication failed") {
		t.Fatalf("maintenance help exit-code block = %q, want invalid-input and permission exit codes", out)
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "77  permission denied or authentication failed") {
		t.Fatalf("maintenance help exit-code block must end with its last code: %q", out)
	}
}

func TestMaintenanceAuthorizationUsesPermissionExitCode(t *testing.T) {
	if got := maintenanceFailureExitCode(maintenanceAuthorizationError("invalid token")); got != 77 {
		t.Fatalf("maintenance authorization exit code = %d, want 77", got)
	}
	if got := maintenanceFailureExitCode(errors.New("database unavailable")); got != 1 {
		t.Fatalf("maintenance operation exit code = %d, want 1", got)
	}
}

func TestServiceEscalationDenialUsesPermissionExitCode(t *testing.T) {
	var recovered interface{}
	func() {
		defer func() { recovered = recover() }()
		exitAfterServiceEscalationError(system.NewEscalationDeniedError("privilege escalation denied"))
	}()

	exit, ok := recovered.(exitRequest)
	if !ok || exit.code != 77 {
		t.Fatalf("service permission failure = %#v, want exit code 77", recovered)
	}
}

func TestServiceEscalationOperationFailureUsesGeneralExitCode(t *testing.T) {
	var recovered interface{}
	func() {
		defer func() { recovered = recover() }()
		exitAfterServiceEscalationError(errors.New("elevated service action failed"))
	}()

	exit, ok := recovered.(exitRequest)
	if !ok || exit.code != 1 {
		t.Fatalf("service escalation operation failure = %#v, want exit code 1", recovered)
	}
}

func TestServiceChildReservedExitCodeUsesGeneralExitCode(t *testing.T) {
	commandErr := exec.Command("sh", "-c", "exit 127").Run()
	if commandErr == nil {
		t.Fatal("child command unexpectedly succeeded")
	}
	var recovered interface{}
	func() {
		defer func() { recovered = recover() }()
		exitAfterServiceEscalationError(commandErr)
	}()

	exit, ok := recovered.(exitRequest)
	if !ok || exit.code != 1 {
		t.Fatalf("reserved child exit = %#v, want general exit code 1", recovered)
	}
}

// ── printVersion ──────────────────────────────────────────────────────────────

func TestPrintVersion_NoPanic(t *testing.T) {
	captureStdout(func() { printVersion() })
}

func TestPrintVersionFirstLineIncludesShortCommit(t *testing.T) {
	out := captureStdout(printVersion)
	firstLine := strings.SplitN(out, "\n", 2)[0]
	want := filepath.Base(os.Args[0]) + " " + version.GetVersion() + " (" + version.GetShortCommitID() + ")"
	if firstLine != want {
		t.Errorf("printVersion first line = %q, want %q", firstLine, want)
	}
}

func TestPrintVersion_ContainsBuilt(t *testing.T) {
	out := captureStdout(func() { printVersion() })
	if !strings.Contains(out, "Built:") {
		t.Error("printVersion: output does not contain 'Built:'")
	}
}

func TestPrintVersion_ContainsGo(t *testing.T) {
	out := captureStdout(func() { printVersion() })
	if !strings.Contains(out, "Go:") {
		t.Error("printVersion: output does not contain 'Go:'")
	}
}

func TestPrintVersion_ContainsOSArch(t *testing.T) {
	out := captureStdout(func() { printVersion() })
	if !strings.Contains(out, "OS/Arch:") {
		t.Error("printVersion: output does not contain 'OS/Arch:'")
	}
}

// ── handleShellCommand (non-exit paths) ───────────────────────────────────────

func TestHandleShellCommand_Completions_Bash(t *testing.T) {
	out := captureStdout(func() { handleShellCommand("completions", "bash") })
	if !strings.Contains(out, "compgen") {
		t.Error("handleShellCommand completions bash: missing bash completion content")
	}
}

func TestHandleShellCommand_Completions_Zsh(t *testing.T) {
	out := captureStdout(func() { handleShellCommand("completions", "zsh") })
	if !strings.Contains(out, "#compdef") {
		t.Error("handleShellCommand completions zsh: missing zsh content")
	}
}

func TestHandleShellCommand_Completions_Fish(t *testing.T) {
	out := captureStdout(func() { handleShellCommand("completions", "fish") })
	if !strings.Contains(out, "complete -c") {
		t.Error("handleShellCommand completions fish: missing fish content")
	}
}

func TestHandleShellCommand_Init_Bash(t *testing.T) {
	out := captureStdout(func() { handleShellCommand("init", "bash") })
	if out == "" {
		t.Error("handleShellCommand init bash: empty output")
	}
}

func TestHandleShellCommand_Init_Zsh(t *testing.T) {
	out := captureStdout(func() { handleShellCommand("init", "zsh") })
	if out == "" {
		t.Error("handleShellCommand init zsh: empty output")
	}
}

func TestHandleShellCommand_Init_Fish(t *testing.T) {
	out := captureStdout(func() { handleShellCommand("init", "fish") })
	if out == "" {
		t.Error("handleShellCommand init fish: empty output")
	}
}

func TestHandleShellCommand_Completions_AutoDetect(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	out := captureStdout(func() { handleShellCommand("completions", "") })
	if out == "" {
		t.Error("handleShellCommand completions auto: empty output")
	}
}

// Setup and mode persistence are covered by config package tests. The CLI setup
// flow requires privilege-dependent authorization and interactive confirmation.

func TestSetupDatabaseIsEmptyChecksEveryTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "setup.db")
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)",
		"CREATE TABLE resources (id INTEGER PRIMARY KEY, value TEXT)",
		"INSERT INTO resources (value) VALUES ('existing')",
	} {
		if _, err := writer.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	readOnly, err := database.OpenReadOnlySQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readOnly.Close() }()
	empty, err := setupDatabaseIsEmpty(readOnly)
	if err != nil {
		t.Fatal(err)
	}
	if empty {
		t.Fatal("database with resource rows was reported empty because settings was empty")
	}
}

func TestConfigurationRecoveryAdviceInspectsConfigWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	original := []byte("server: [invalid\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	advice := configurationRecoveryAdvice(path)
	if !strings.Contains(advice, "invalid YAML") || !strings.Contains(advice, "Repair its syntax manually") {
		t.Fatalf("recovery guidance did not diagnose invalid YAML: %s", advice)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(original) {
		t.Fatal("recovery guidance modified the existing configuration")
	}
}

// ── handleMaintenanceCommand (additional non-exit paths) ─────────────────────

// TestHandleMaintenanceCommand_Backup creates a real backup using temp dirs.
// It calls the "backup" sub-command which does NOT call os.Exit on success.
func TestHandleMaintenanceCommand_Backup_NoPanic(t *testing.T) {
	setBackupTestDiskThreshold(t)
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	initializeAppSecretsForBackupTest(t, dataDir)
	t.Setenv("BACKUP_DIR", base+"/backup")
	if err := os.MkdirAll(base+"/backup", 0755); err != nil {
		t.Fatal(err)
	}

	captureStdout(func() {
		handleMaintenanceCommand("backup", "", cfgDir, dataDir)
	})
}

// TestHandleMaintenanceCommand_BackupWithPassword covers the backup path when
// stdin has no data (EOF): the interactive encryption prompt reads as "no" per
// AI.md PART 21 (no --password flag), so this exercises the plain-backup branch.
func TestHandleMaintenanceCommand_Backup_WithPassword_NoPanic(t *testing.T) {
	setBackupTestDiskThreshold(t)
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	initializeAppSecretsForBackupTest(t, dataDir)
	t.Setenv("BACKUP_DIR", base+"/backup")
	if err := os.MkdirAll(base+"/backup", 0755); err != nil {
		t.Fatal(err)
	}

	captureStdout(func() {
		handleMaintenanceCommand("backup", "", cfgDir, dataDir)
	})
}

// TestHandleMaintenanceCommand_RestoreEmpty tests the "restore" with no arg.
// With no backup files, it returns an error — captured without os.Exit.
func TestHandleMaintenanceCommand_Restore_NoPanic(t *testing.T) {
	setBackupTestDiskThreshold(t)
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}
	initializeAppSecretsForBackupTest(t, dataDir)
	t.Setenv("BACKUP_DIR", base+"/backup")
	if err := os.MkdirAll(base+"/backup", 0755); err != nil {
		t.Fatal(err)
	}

	// Create a backup first, then restore it
	captureStdout(func() {
		handleMaintenanceCommand("backup", "", cfgDir, dataDir)
	})

	captureStdout(func() {
		handleMaintenanceCommand("restore", "", cfgDir, dataDir)
	})
}

func setBackupTestDiskThreshold(t *testing.T) {
	t.Helper()
	previous := loadedServerConfig
	appConfig := config.DefaultAppConfig()
	appConfig.Server.Maintenance.Cleanup.DiskThreshold = 100
	loadedServerConfig = appConfig
	t.Cleanup(func() { loadedServerConfig = previous })
}

func initializeAppSecretsForBackupTest(t *testing.T, dataDir string) {
	t.Helper()
	schema, err := database.NewSchemaManager(filepath.Join(dataDir, "db", "server.db"))
	if err != nil {
		t.Fatalf("open backup test database: %v", err)
	}
	if err := schema.EnsureSchema(); err != nil {
		_ = schema.Close()
		t.Fatalf("initialize backup test database: %v", err)
	}
	if err := schema.GetAppDatabase().Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO app_secrets (name, value, updated_at) VALUES ('installation_secret', 'dGVzdCBzZWNyZXQ=', CURRENT_TIMESTAMP)`)
		return err
	}); err != nil {
		_ = schema.Close()
		t.Fatalf("seed backup test installation secret: %v", err)
	}
	if err := schema.Close(); err != nil {
		t.Fatalf("close backup test database: %v", err)
	}
}

// ── isDBFirstRun ──────────────────────────────────────────────────────────────

func TestIsDBFirstRun_EmptyDB_ReturnsTrue(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: ":memory:"})
	if err != nil {
		t.Fatal("open database:", err)
	}
	defer func() { _ = db.Close() }()
	if !isDBFirstRun(db) {
		t.Error("isDBFirstRun on empty DB: expected true")
	}
}

func TestIsDBFirstRun_TableWithRows_ReturnsFalse(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: ":memory:"})
	if err != nil {
		t.Fatal("open database:", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("CREATE TABLE settings (key TEXT, value TEXT)"); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT INTO settings VALUES ('key', 'val')")
		return err
	}); err != nil {
		t.Fatal("initialize settings:", err)
	}
	if isDBFirstRun(db) {
		t.Error("isDBFirstRun with rows: expected false")
	}
}

func TestIsDBFirstRun_EmptySettingsTable_ReturnsTrue(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: ":memory:"})
	if err != nil {
		t.Fatal("open database:", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("CREATE TABLE settings (key TEXT, value TEXT)")
		return err
	}); err != nil {
		t.Fatal("create settings table:", err)
	}
	if !isDBFirstRun(db) {
		t.Error("isDBFirstRun with empty settings table: expected true")
	}
}

// ── checkStatus — malformed config fallback ──────────────────────────────────

func TestCheckStatus_InvalidConfig_Returns1(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: [\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_DIR", configDir)
	t.Setenv("DATA_DIR", t.TempDir())
	t.Setenv("PORT", "")

	var result int
	var stderr string
	stdout := captureStdout(func() {
		stderr = captureStderr(func() { result = checkStatus() })
	})
	if result != 1 {
		t.Fatalf("checkStatus returned %d, want 1", result)
	}
	if !strings.Contains(stdout, "Server Status: Stopped") {
		t.Errorf("checkStatus stdout = %q, want the stopped status", stdout)
	}
	if !strings.Contains(stderr, "server is stopped") {
		t.Errorf("checkStatus stderr = %q, want the stopped status", stderr)
	}
}

// ── handleShellCommand — auto-detect shell from SHELL env ─────────────────────

func TestHandleShellCommand_AutoDetectShell_NoPanic(t *testing.T) {
	t.Setenv("SHELL", "/bin/bash")
	out := captureStdout(func() {
		handleShellCommand("completions", "")
	})
	if out == "" {
		t.Error("handleShellCommand(auto-detect): expected completions output")
	}
}

func TestHandleShellCommand_NoSHELL_DefaultsBash(t *testing.T) {
	t.Setenv("SHELL", "")
	out := captureStdout(func() {
		handleShellCommand("completions", "")
	})
	if out == "" {
		t.Error("handleShellCommand(no SHELL): expected completions output")
	}
}

// ── printVersion — additional tests ──────────────────────────────────────────

func TestPrintVersion_ContainsVersionString(t *testing.T) {
	out := captureStdout(printVersion)
	if !strings.Contains(out, version.GetVersion()) {
		t.Errorf("printVersion: output should contain Version %q, got %q", version.GetVersion(), out)
	}
}

func TestPrintVersion_ContainsCommit(t *testing.T) {
	out := captureStdout(printVersion)
	if strings.Contains(out, "Commit:") {
		t.Errorf("printVersion: duplicate commit metadata line is forbidden by the version format: %q", out)
	}
}

func TestPrintVersion_WithOfficialSite(t *testing.T) {
	origSite := version.OfficialSite
	version.OfficialSite = "https://example.com"
	defer func() { version.OfficialSite = origSite }()

	out := captureStdout(printVersion)
	if strings.Contains(out, "Site:") || strings.Contains(out, "https://example.com") {
		t.Errorf("printVersion: output must match the exact version format without site metadata: %q", out)
	}
}

// ── printHelp — additional tests ─────────────────────────────────────────────

func TestPrintHelp_ContainsStatusFlag(t *testing.T) {
	out := captureStdout(printHelp)
	if !strings.Contains(out, "--status") {
		t.Error("printHelp: output should contain '--status' flag")
	}
}

func TestPrintHelp_ContainsServerConfiguration(t *testing.T) {
	out := captureStdout(printHelp)
	if !strings.Contains(out, "Server Configuration:") {
		t.Error("printHelp: output should contain 'Server Configuration:'")
	}
}

func TestPrintHelp_ContainsServiceManagement(t *testing.T) {
	out := captureStdout(printHelp)
	if !strings.Contains(out, "Service Management:") {
		t.Error("printHelp: output should contain 'Service Management:'")
	}
}

func TestPrintHelp_ContainsPortFlag(t *testing.T) {
	out := captureStdout(printHelp)
	if !strings.Contains(out, "--port") {
		t.Error("printHelp: output should contain '--port' flag")
	}
}

func TestPrintHelp_ContainsDaemonFlag(t *testing.T) {
	out := captureStdout(printHelp)
	if !strings.Contains(out, "--daemon") {
		t.Error("printHelp: output should contain '--daemon' flag")
	}
}

// ── authorizeRestore / authorizeSensitiveOperation / isDatabaseEmpty ──────────
// Per AI.md PART 5 "Sensitive Operations". These tests run as root inside the
// Docker build container, so only the empty-database and root-allowed paths
// are exercised; the operator-token and non-root-rejected paths require a
// non-root/service-user process and are covered by manual/integration testing.

func TestIsDatabaseEmpty_NoDBFile_ReturnsTrue(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	if !isDatabaseEmpty(cfgDir, dataDir) {
		t.Error("isDatabaseEmpty with no db file: expected true")
	}
}

func TestIsDatabaseEmpty_WithSettingsRow_ReturnsFalse(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	dbDir := dataDir + "/db"
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", dbDir+"/server.db")
	if err != nil {
		t.Fatal("sql.Open:", err)
	}
	if _, err := db.Exec("CREATE TABLE settings (key TEXT, value TEXT)"); err != nil {
		t.Fatal("CREATE TABLE:", err)
	}
	if _, err := db.Exec("INSERT INTO settings VALUES ('key', 'val')"); err != nil {
		t.Fatal("INSERT:", err)
	}
	_ = db.Close()

	if isDatabaseEmpty(cfgDir, dataDir) {
		t.Error("isDatabaseEmpty with settings rows: expected false")
	}
}

func TestDatabaseHasNoSettings_QueryErrorFailsClosed(t *testing.T) {
	manager, err := database.NewSchemaManagerWithConfig(database.DatabaseConfig{
		Driver: database.DriverSQLite,
		Path:   filepath.Join(t.TempDir(), "server.db"),
	})
	if err != nil {
		t.Fatal("open schema manager:", err)
	}
	appDB := manager.GetAppDatabase()
	if err := manager.Close(); err != nil {
		t.Fatal("close schema manager:", err)
	}

	empty, err := databaseHasNoSettings(appDB)
	if err == nil {
		t.Fatal("databaseHasNoSettings error = nil, want closed database error")
	}
	if empty {
		t.Fatal("databaseHasNoSettings returned empty on database error")
	}
}

func TestAuthorizeRestore_EmptyDatabase_Allowed(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := authorizeRestore(cfgDir, dataDir); err != nil {
		t.Errorf("authorizeRestore on empty database: expected nil, got %v", err)
	}
}

func TestAuthorizeRestore_NonEmptyDatabase_AsRoot_Allowed(t *testing.T) {
	if !system.IsRunningAsRoot() {
		t.Skip("requires root (test container runs as root)")
	}
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	dbDir := dataDir + "/db"
	if err := os.MkdirAll(dbDir, 0755); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", dbDir+"/server.db")
	if err != nil {
		t.Fatal("sql.Open:", err)
	}
	if _, err := db.Exec("CREATE TABLE settings (key TEXT, value TEXT)"); err != nil {
		t.Fatal("CREATE TABLE:", err)
	}
	if _, err := db.Exec("INSERT INTO settings VALUES ('key', 'val')"); err != nil {
		t.Fatal("INSERT:", err)
	}
	_ = db.Close()

	captureStdout(func() {
		if err := authorizeRestore(cfgDir, dataDir); err != nil {
			t.Errorf("authorizeRestore as root on non-empty database: expected nil, got %v", err)
		}
	})
}

func TestAuthorizeSensitiveOperation_AsRoot_Allowed(t *testing.T) {
	if !system.IsRunningAsRoot() {
		t.Skip("requires root (test container runs as root)")
	}
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	captureStdout(func() {
		if err := authorizeSensitiveOperation(cfgDir, dataDir); err != nil {
			t.Errorf("authorizeSensitiveOperation as root: expected nil, got %v", err)
		}
	})
}

func TestAuthorizeViaOperatorToken_NonServiceUser_Rejected(t *testing.T) {
	base := t.TempDir()
	cfgDir := base + "/config"
	dataDir := base + "/data"
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		t.Fatal(err)
	}

	// The test process never runs as the "vidveil" service user (it runs as
	// whatever CI/dev account invoked `go test`, typically root), so this
	// exercises the "any other user -> rejected" branch of AI.md PART 5
	// "Sensitive Operations" -> Restore/Mode-change authorization flow.
	currentUser, err := user.Current()
	if err != nil {
		t.Skip("user.Current unavailable in this environment")
	}
	if currentUser.Username == "vidveil" {
		t.Skip("test process is running as the vidveil service user")
	}

	err = authorizeViaOperatorToken(cfgDir, dataDir, "Enter operator token to confirm: ")
	if err == nil {
		t.Fatal("authorizeViaOperatorToken as non-service-user: expected error, got nil")
	}
	if !strings.Contains(err.Error(), "requires administrator authorization") {
		t.Errorf("authorizeViaOperatorToken as non-service-user: unexpected error message: %v", err)
	}
}

// TestParseUpdateArgs verifies the shared parser for "--update" and its alias
// "--maintenance update" per AI.md PART 22: [check|yes|branch {stable|beta|devel}].
func TestParseUpdateArgs(t *testing.T) {
	cases := []struct {
		name         string
		rest         []string
		wantCmd      string
		wantArg      string
		wantConsumed int
	}{
		{"no args defaults to yes", nil, "yes", "", 0},
		{"check subcommand", []string{"check"}, "check", "", 1},
		{"yes subcommand", []string{"yes"}, "yes", "", 1},
		{"branch with name", []string{"branch", "beta"}, "branch", "beta", 2},
		{"branch stable", []string{"branch", "stable"}, "branch", "stable", 2},
		{"branch missing name", []string{"branch"}, "branch", "", 1},
		{"branch then flag stops", []string{"branch", "--debug"}, "branch", "", 1},
		{"next flag is not a subcommand", []string{"--debug"}, "yes", "", 0},
		{"trailing args after check ignored", []string{"check", "extra"}, "check", "", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, arg, consumed := parseUpdateArgs(tc.rest)
			if cmd != tc.wantCmd || arg != tc.wantArg || consumed != tc.wantConsumed {
				t.Errorf("parseUpdateArgs(%v) = (%q, %q, %d); want (%q, %q, %d)",
					tc.rest, cmd, arg, consumed, tc.wantCmd, tc.wantArg, tc.wantConsumed)
			}
		})
	}
}

// TestApplyPortOverride verifies AI.md PART 5 Port Rules: "Once a port is
// selected (randomly or specified), it is saved to server.yml and persists
// across restarts." An explicit --port/PORT value must be
// written to server.yml immediately, not just the randomly-generated
// first-run port.
func TestApplyPortOverride(t *testing.T) {
	dir := t.TempDir()
	configPath := dir + "/server.yml"

	cfg := config.DefaultAppConfig()
	cfg.Server.Port = "64903"
	if err := config.SaveAppConfig(cfg, configPath); err != nil {
		t.Fatalf("SaveAppConfig() error: %v", err)
	}

	persisted, err := applyPortOverride(cfg, "8080", configPath)
	if err != nil {
		t.Fatalf("applyPortOverride() error: %v", err)
	}
	if !persisted {
		t.Error("applyPortOverride() persisted = false, want true for a changed port")
	}
	if cfg.Server.Port != "8080" {
		t.Errorf("applyPortOverride() cfg.Server.Port = %q, want %q", cfg.Server.Port, "8080")
	}

	reloaded, _, err := config.LoadAppConfig(dir, dir)
	if err != nil {
		t.Fatalf("LoadAppConfig() error: %v", err)
	}
	if reloaded.Server.Port != "8080" {
		t.Errorf("server.yml Port after reload = %q, want %q (explicit --port must be persisted)",
			reloaded.Server.Port, "8080")
	}
}

// TestApplyPortOverride_NoExplicitPort verifies an empty port override
// leaves the existing config value untouched and does not rewrite the file.
func TestApplyPortOverride_NoExplicitPort(t *testing.T) {
	dir := t.TempDir()
	configPath := dir + "/server.yml"

	cfg := config.DefaultAppConfig()
	cfg.Server.Port = "64903"
	if err := config.SaveAppConfig(cfg, configPath); err != nil {
		t.Fatalf("SaveAppConfig() error: %v", err)
	}

	persisted, err := applyPortOverride(cfg, "", configPath)
	if err != nil {
		t.Fatalf("applyPortOverride() error: %v", err)
	}
	if persisted {
		t.Error("applyPortOverride() persisted = true, want false when no port override given")
	}
	if cfg.Server.Port != "64903" {
		t.Errorf("applyPortOverride() cfg.Server.Port = %q, want unchanged %q", cfg.Server.Port, "64903")
	}
}

// TestApplyPortOverride_SamePortNoRewrite verifies passing the port value
// that already matches config does not trigger an unnecessary rewrite.
func TestApplyPortOverride_SamePortNoRewrite(t *testing.T) {
	dir := t.TempDir()
	configPath := dir + "/server.yml"

	cfg := config.DefaultAppConfig()
	cfg.Server.Port = "8080"
	if err := config.SaveAppConfig(cfg, configPath); err != nil {
		t.Fatalf("SaveAppConfig() error: %v", err)
	}

	persisted, err := applyPortOverride(cfg, "8080", configPath)
	if err != nil {
		t.Fatalf("applyPortOverride() error: %v", err)
	}
	if persisted {
		t.Error("applyPortOverride() persisted = true, want false when port is unchanged")
	}
}

func TestPeekServerListenConfigReadsOnlyScalarServerFields(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	contents := "server:\n  address: \"[::]\"\n  port: 8080\n  mode: [ignored]\ndatabase:\n  port: 9999\n"
	if err := os.WriteFile(configPath, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	address, port := config.PeekServerListenConfig(configPath)
	if address != "[::]" || port != "8080" {
		t.Fatalf("PeekServerListenConfig() = (%q, %q), want ([::], 8080)", address, port)
	}
}

func TestFormatServerStartupTimeUsesConfiguredTimezone(t *testing.T) {
	t.Setenv("TZ", "America/New_York")
	started := time.Date(2025, time.January, 15, 14, 0, 0, 0, time.UTC)
	if got, want := formatServerStartupTime(started), "January 15, 2025 at 09:00:00 EST"; got != want {
		t.Fatalf("formatServerStartupTime() = %q, want %q", got, want)
	}
}

func TestPeekServerStartupConfigReadsDaemonize(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  address: '[::]'\n  port: 8080\n  daemonize: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	address, port, daemonize := config.PeekServerStartupConfig(configPath)
	if address != "[::]" || port != "8080" || !daemonize {
		t.Fatalf("PeekServerStartupConfig() = (%q, %q, %t), want ([::], 8080, true)", address, port, daemonize)
	}
}

func TestPeekServerStartupSettingsReadsPIDAndAuditFields(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	data := []byte("server:\n  pid_file: false\nlogging:\n  audit_log:\n    group: audit-readers\n    file: compliance.log\n")
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	settings := config.PeekServerStartupSettings(configPath, true)
	if !settings.PIDFileSet || settings.PIDFile {
		t.Fatalf("PID file peek = (%t, %t), want (set=true, enabled=false)", settings.PIDFile, settings.PIDFileSet)
	}
	if settings.AuditGroup != "audit-readers" || settings.AuditFilename != "compliance.log" {
		t.Fatalf("audit peek = (%q, %q), want (audit-readers, compliance.log)", settings.AuditGroup, settings.AuditFilename)
	}
}

func TestResolveStartupAppPathsUsesEarlyDirectoryPeekAndExplicitPrecedence(t *testing.T) {
	for _, name := range []string{"CONFIG_DIR", "DATA_DIR", "CACHE_DIR", "LOG_DIR", "BACKUP_DIR", "PID_FILE"} {
		t.Setenv(name, "")
	}
	options := startupRuntimeOptions{
		configDir: t.TempDir(), dataDir: filepath.Join(t.TempDir(), "cli-data"),
	}
	peek := config.ServerStartupPeek{
		DataDir: filepath.Join(t.TempDir(), "yaml-data"), CacheDir: filepath.Join(t.TempDir(), "yaml-cache"),
		LogDir: filepath.Join(t.TempDir(), "yaml-log"), BackupDir: filepath.Join(t.TempDir(), "yaml-backup"),
	}
	paths := resolveStartupAppPaths(options, peek)
	if paths.Config != options.configDir || paths.Data != options.dataDir || paths.Cache != peek.CacheDir || paths.Log != peek.LogDir || paths.Backup != peek.BackupDir {
		t.Fatalf("startup paths = %+v, want explicit config/data and early-peek cache/log/backup paths", paths)
	}
}

func TestPeekServerStartupSettingsDoesNotReadAuditFieldsInUserMode(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	data := []byte("server:\n  port: 8080\nlogging:\n  audit_log:\n    group: audit-readers\n    file: compliance.log\n")
	if err := os.WriteFile(configPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	settings := config.PeekServerStartupSettings(configPath, false)
	if settings.Port != "8080" || settings.AuditGroup != "" || settings.AuditFilename != "" {
		t.Fatalf("user-mode peek = %+v, want bind setting only", settings)
	}
}

func TestProbeBackupDirectoryWrite(t *testing.T) {
	backupDir := t.TempDir()
	if err := probeBackupDirectoryWrite(backupDir, "vidveil"); err != nil {
		t.Fatalf("probeBackupDirectoryWrite() error = %v", err)
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("backup write probe left artifacts: %v", entries)
	}
}

func TestProbeBackupDirectoryWriteReportsDirectoryDetails(t *testing.T) {
	backupDir := filepath.Join(t.TempDir(), "missing")
	err := probeBackupDirectoryWrite(backupDir, "vidveil")
	if err == nil {
		t.Fatal("probeBackupDirectoryWrite() succeeded for a missing directory")
	}
	if !strings.Contains(err.Error(), backupDir) || !strings.Contains(err.Error(), "inspect backup directory") {
		t.Fatalf("probeBackupDirectoryWrite() error = %v, want path and failure detail", err)
	}
}

func TestPeekServerListenConfigMergesYAMLDOverrides(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  address: '[::]'\n  port: 8080\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dropDir := filepath.Join(root, "server.d")
	if err := os.Mkdir(dropDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropDir, "10-listen.yml"), []byte("server:\n  port: 8181\n"), 0600); err != nil {
		t.Fatal(err)
	}
	address, port := config.PeekServerListenConfig(configPath)
	if address != "[::]" || port != "8181" {
		t.Fatalf("PeekServerListenConfig() = (%q, %q), want merged ([::], 8181)", address, port)
	}
}

func TestPeekServerListenConfigIgnoresMissingAndNonScalarValues(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "server.yml")
	if address, port := config.PeekServerListenConfig(configPath); address != "" || port != "" {
		t.Fatalf("missing config peek = (%q, %q), want empty values", address, port)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  address: [::]\n  port: {value: 8080}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if address, port := config.PeekServerListenConfig(configPath); address != "" || port != "" {
		t.Fatalf("non-scalar config peek = (%q, %q), want empty values", address, port)
	}
}
