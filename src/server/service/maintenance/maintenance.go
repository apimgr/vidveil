// SPDX-License-Identifier: MIT
// AI.md PART 21: Backup & Restore | PART 22: Update Command
package maintenance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	cryptoRand "crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/config"
	projectpath "github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/pgp"
	"github.com/apimgr/vidveil/src/server/service/system"
	"golang.org/x/crypto/argon2"
	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

var maintenanceOperationMu sync.Mutex

// ErrBackupPasswordWhitespace reports a backup password with boundary whitespace.
var ErrBackupPasswordWhitespace = errors.New("backup password must not start or end with whitespace")

// MaintenanceManager handles maintenance operations
type MaintenanceManager struct {
	paths             *config.AppPaths
	appDB             *database.AppDatabase
	sourceDriver      string
	databaseCachePath string
	version           string
	buildEpoch        int64
	limits            RestoreLimits
	diskThreshold     int
	diskSpaceFn       func(string) (uint64, uint64, error)
	// logger is optional — when nil, audit events per AI.md PART 21 "Audit Events"
	// are silently skipped. Set via SetLogger once a logger is available.
	logger                *logging.AppLogger
	updateFailureNotifier func(previousVersion, attemptedVersion, failureStage, reason string)
	backupStateMu         sync.Mutex
	backupWarningMu       sync.Mutex
	backupWarningShown    bool
	backupDirExplicit     bool
}

// SetBackupDirectoryExplicit records whether startup resolved backup.dir from
// a flag, environment variable, or server.yml instead of a default.
func (m *MaintenanceManager) SetBackupDirectoryExplicit(explicit bool) {
	if m != nil {
		m.backupDirExplicit = explicit
	}
}

// CheckBackupEncryptionConfiguration emits the PART 21 startup warning without
// retaining the configured password in the maintenance service.
func (m *MaintenanceManager) CheckBackupEncryptionConfiguration(password string) {
	if strings.TrimSpace(password) != "" {
		return
	}
	m.backupWarningMu.Lock()
	defer m.backupWarningMu.Unlock()
	if m.backupWarningShown {
		return
	}
	m.backupWarningShown = true
	if m.logger != nil {
		m.logger.Warn("backup encryption is not configured", map[string]interface{}{"setting": "backup.encryption.password", "file": "secrets.yml"})
		return
	}
	log.Print("WARN: backup encryption is not configured; set backup.encryption.password in secrets.yml")
}

type backupDirectoryState struct {
	PrimaryDir  string   `json:"primary_dir"`
	WrittenDirs []string `json:"written_dirs"`
}

// SetUpdateFailureNotifier wires the operator notification used after a
// readiness rollback. The callback receives versions and a fixed failure
// description, never local filesystem paths or secrets.
func (m *MaintenanceManager) SetUpdateFailureNotifier(notify func(previousVersion, attemptedVersion, failureStage, reason string)) {
	if m != nil {
		m.updateFailureNotifier = notify
	}
}

func (m *MaintenanceManager) notifyUpdateFailure(previousVersion, attemptedVersion, failureStage, reason string) {
	if m != nil && m.updateFailureNotifier != nil {
		m.updateFailureNotifier(previousVersion, attemptedVersion, failureStage, reason)
	}
}

// SetDatabase wires the shared application database for remote-safe secret
// export and driver-aware backup behavior.
func (m *MaintenanceManager) SetDatabase(db *database.AppDatabase) {
	m.appDB = db
	m.sourceDriver = string(database.DriverSQLite)
	if db != nil {
		m.sourceDriver = string(db.Driver())
	}
}

func (m *MaintenanceManager) sourceDriverName() string {
	if m.sourceDriver == "" {
		return string(database.DriverSQLite)
	}
	return m.sourceDriver
}

// SetDatabaseCachePath excludes the derived SQLite read replica from backups.
func (m *MaintenanceManager) SetDatabaseCachePath(path string) {
	if strings.TrimSpace(path) != "" {
		m.databaseCachePath = filepath.Clean(path)
	}
}

// RestoreLimits are the validated byte and entry ceilings for backup restore.
type RestoreLimits struct {
	MaxArchiveBytes  uint64
	MaxExpandedBytes uint64
	MaxFiles         int
	MaxPathLength    int
}

func DefaultRestoreLimits() RestoreLimits {
	return RestoreLimits{
		MaxArchiveBytes: 20 << 30, MaxExpandedBytes: 50 << 30,
		MaxFiles: 1000000, MaxPathLength: 4096,
	}
}

// RestoreLimitsFromConfig converts the server.yml restore policy to runtime limits.
func RestoreLimitsFromConfig(cfg config.RestoreConfig) (RestoreLimits, error) {
	limits := DefaultRestoreLimits()
	var err error
	if limits.MaxArchiveBytes, err = config.ParseSizeBytes(cfg.MaxArchiveSize); err != nil {
		return RestoreLimits{}, fmt.Errorf("restore.max_archive_size: %w", err)
	}
	if limits.MaxExpandedBytes, err = config.ParseSizeBytes(cfg.MaxExpandedSize); err != nil {
		return RestoreLimits{}, fmt.Errorf("restore.max_expanded_size: %w", err)
	}
	maxInt64 := uint64(^uint64(0) >> 1)
	if limits.MaxArchiveBytes > maxInt64-(1<<20) {
		return RestoreLimits{}, fmt.Errorf("restore.max_archive_size leaves no room for multipart framing")
	}
	if limits.MaxExpandedBytes >= maxInt64 {
		return RestoreLimits{}, fmt.Errorf("restore.max_expanded_size is too large")
	}
	if cfg.MaxFiles < 1 {
		return RestoreLimits{}, fmt.Errorf("restore.max_files must be at least 1")
	}
	if cfg.MaxPathLength < 1 {
		return RestoreLimits{}, fmt.Errorf("restore.max_path_length must be at least 1")
	}
	limits.MaxFiles = cfg.MaxFiles
	limits.MaxPathLength = cfg.MaxPathLength
	return limits, nil
}

func (m *MaintenanceManager) SetRestoreLimits(limits RestoreLimits) {
	m.limits = limits
}

func (m *MaintenanceManager) ConfigureRestore(cfg config.RestoreConfig) error {
	limits, err := RestoreLimitsFromConfig(cfg)
	if err != nil {
		return err
	}
	m.SetRestoreLimits(limits)
	return nil
}

// SetLogger attaches the audit logger used for PART 21 backup and PART 22
// update rollback events. Safe to call with nil.
func (m *MaintenanceManager) SetLogger(logger *logging.AppLogger) {
	m.logger = logger
}

// audit emits an audit event via the attached logger, if any. The actor is
// always system because these maintenance actions are not end-user requests.
func (m *MaintenanceManager) audit(event, result string, details map[string]interface{}) {
	if m.logger == nil {
		return
	}
	m.logger.Audit(event, "system", "system", "", result, details)
}

func (m *MaintenanceManager) auditUpdateRollbackStarted(previousVersion, attemptedVersion, failureStage, reason string) {
	m.audit("update.rollback_started", "failure", map[string]interface{}{
		"previous_version":  previousVersion,
		"attempted_version": attemptedVersion,
		"failure_stage":     failureStage,
		"reason":            reason,
	})
}

func (m *MaintenanceManager) auditUpdateRolledBack(previousVersion, attemptedVersion, failureStage, reason string) {
	m.audit("update.rolled_back", "failure", map[string]interface{}{
		"previous_version":  previousVersion,
		"attempted_version": attemptedVersion,
		"failure_stage":     failureStage,
		"reason":            reason,
	})
}

func (m *MaintenanceManager) auditUpdateRollbackFailed(previousVersion, attemptedVersion, failureStage, reason string) {
	m.audit("update.rollback_failed", "failure", map[string]interface{}{
		"previous_version":  previousVersion,
		"attempted_version": attemptedVersion,
		"failure_stage":     failureStage,
		"reason":            reason,
	})
}

// BackupOptions configures backup behavior per AI.md PART 21
type BackupOptions struct {
	// Filename is output filename (auto-generated if empty)
	Filename   string
	Type       string
	SnapshotAt time.Time
	BaseBackup string
	BaseSHA256 string
	BaseFiles  map[string]BackupFile
	// Password is encryption password (empty = no encryption)
	Password string
	// IncludeSSL determines if SSL certificates are included
	IncludeSSL bool
	// IncludeData determines if data directory is included
	IncludeData bool
	// MaxBackups is maximum daily backups to keep (0 = use default 1)
	MaxBackups int
	// KeepWeekly is weekly backups (Sunday) to keep (0 = disabled)
	KeepWeekly int
	// KeepMonthly is monthly backups (1st) to keep (0 = disabled)
	KeepMonthly int
	// KeepYearly is yearly backups (Jan 1st) to keep (0 = disabled)
	KeepYearly int
	// MaxTotalSize is a target for total backup directory size per AI.md PART 21.
	// Accepts a percentage ("10%") or absolute size ("50G", "50GB"); "" or "0" disables the cap.
	MaxTotalSize string
	// ComplianceMode mirrors server.compliance.IsEnabled() per AI.md PART 21
	// "Compliance Mode Enforcement": when true, Password MUST be set - the backup
	// is rejected before any file is written.
	ComplianceMode bool
}

// BackupManifest contains backup metadata per AI.md PART 21
type BackupManifest struct {
	Version          string       `json:"version"`
	SourceDriver     string       `json:"source_driver"`
	CreatedAt        string       `json:"created_at"`
	CreatedBy        string       `json:"created_by"`
	AppVersion       string       `json:"app_version"`
	Contents         []string     `json:"contents"`
	Encrypted        bool         `json:"encrypted"`
	EncryptionMethod string       `json:"encryption_method,omitempty"`
	Type             string       `json:"type"`
	SnapshotAt       string       `json:"snapshot_at"`
	Files            []BackupFile `json:"files"`
	SHA256           string       `json:"sha256"`
	BaseBackup       string       `json:"base_backup,omitempty"`
	BaseSHA256       string       `json:"base_sha256,omitempty"`
	Deleted          []string     `json:"deleted,omitempty"`
}

// BackupFile records content metadata for one regular archive entry.
type BackupFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime"`
	SHA256 string `json:"sha256"`
}

type backupSnapshot struct {
	database  string
	temporary string
}

func (m *MaintenanceManager) exportAppSecrets(snapshot *backupSnapshot) ([]byte, error) {
	db := m.appDB
	owned := false
	if db == nil && snapshot != nil && snapshot.database != "" {
		var err error
		db, err = database.OpenReadOnlySQLite(snapshot.database)
		if err != nil {
			return nil, fmt.Errorf("open local SQLite snapshot: %w", err)
		}
		owned = true
	}
	if db == nil {
		return nil, fmt.Errorf("application database is unavailable for secret export")
	}
	if owned {
		defer func() { _ = db.Close() }()
	}
	ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutSimpleSelect)
	defer cancel()
	secrets, err := db.ReadApplicationSecrets(ctx)
	if err != nil {
		return nil, fmt.Errorf("read app_secrets: %w", err)
	}
	if secrets["installation_secret"] == "" {
		return nil, fmt.Errorf("installation_secret is missing")
	}
	encoded, err := json.Marshal(secrets)
	if err != nil {
		return nil, fmt.Errorf("encode app_secrets: %w", err)
	}
	return encoded, nil
}

// BackupTestResult reports the independent checks performed by the operator backup test.
type BackupTestResult struct {
	Filename           string
	ChecksumVerified   bool
	ManifestVerified   bool
	DatabaseVerified   bool
	PGPKeypairVerified bool
}

// NewMaintenanceManager creates a new maintenance manager
func NewMaintenanceManager(configDir, dataDir, version string) *MaintenanceManager {
	return &MaintenanceManager{
		paths:             config.GetAppPaths(configDir, dataDir),
		databaseCachePath: filepath.Join(config.GetDatabaseDir(dataDir), "cache.db"),
		version:           version,
		sourceDriver:      string(database.DriverSQLite),
		limits:            DefaultRestoreLimits(),
		diskThreshold:     90,
		diskSpaceFn:       diskSpace,
	}
}

// SetDiskThreshold configures the backup disk-usage limit as a percentage.
func (m *MaintenanceManager) SetDiskThreshold(percent int) {
	if percent >= 1 && percent <= 100 {
		m.diskThreshold = percent
	}
}

func (m *MaintenanceManager) diskSpaceForPath(path string) (uint64, uint64, error) {
	if m.diskSpaceFn != nil {
		return m.diskSpaceFn(path)
	}
	return diskSpace(path)
}

// Backup creates a backup of configuration and data (simple version)
func (m *MaintenanceManager) Backup(backupFile string) error {
	// Default per AI.md PART 21: MaxBackups=1
	return m.BackupWithOptions(BackupOptions{
		Filename:    backupFile,
		IncludeData: true,
		MaxBackups:  1,
	})
}

// BackupIncremental creates an hourly incremental backup per AI.md PART 21.
// Always writes to a fixed filename so only one file is kept (replaced each hour).
func (m *MaintenanceManager) BackupIncremental(backupFile string) error {
	return m.BackupIncrementalWithPassword(backupFile, "")
}

func (m *MaintenanceManager) BackupIncrementalWithPassword(backupFile, password string) error {
	return m.withMaintenanceOperation(func() error {
		m.syncFallbackBackupsBeforeWrite()
		return m.backupIncremental(backupFile, password)
	})
}

func (m *MaintenanceManager) backupIncremental(backupFile, password string) error {
	targetDir, err := m.chooseBackupDirectory()
	if err != nil {
		return err
	}
	defaultFilename := backupFile == ""
	if backupFile == "" {
		// Fixed filename per PART 21: only the newest hourly incremental is kept.
		ext := ".tar.gz"
		if password != "" {
			ext += ".enc"
		}
		backupFile = filepath.Join(targetDir, "vidveil-hourly"+ext)
	}
	options := BackupOptions{
		Filename:    backupFile,
		Password:    password,
		IncludeData: true,
		MaxBackups:  1,
		Type:        "incremental",
		SnapshotAt:  time.Now().UTC(),
	}
	baseInfo, baseManifest, err := m.latestFullManifestInDirectory(password, targetDir)
	if err != nil {
		return fmt.Errorf("hourly incremental requires a valid full backup: %w", err)
	}
	options.BaseBackup = baseInfo.Filename
	options.BaseSHA256 = baseManifest.SHA256
	options.BaseFiles = make(map[string]BackupFile, len(baseManifest.Files))
	for _, file := range baseManifest.Files {
		options.BaseFiles[file.Path] = file
	}
	if err := m.backupWithOptions(options, false); err != nil {
		return err
	}
	if defaultFilename {
		return removeStaleIncrementalExtension(backupFile, password)
	}
	return nil
}

func removeStaleIncrementalExtension(currentFile, password string) error {
	staleFile := strings.TrimSuffix(currentFile, ".enc")
	if password == "" {
		staleFile = currentFile + ".enc"
	}
	if err := os.Remove(staleFile); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale incremental %q: %w", staleFile, err)
	}
	return nil
}

func (m *MaintenanceManager) snapshotDatabase() (*backupSnapshot, error) {
	source := filepath.Join(m.paths.Data, "db", "server.db")
	info, err := os.Lstat(source)
	if os.IsNotExist(err) {
		return &backupSnapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("database path is not a regular file")
	}
	temporary, err := m.newBackupTempDir("snapshot")
	if err != nil {
		return nil, err
	}
	databasePath := filepath.Join(temporary, "server.db")
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: source})
	if err != nil {
		_ = os.RemoveAll(temporary)
		return nil, err
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.VacuumInto(ctx, databasePath); err != nil {
		_ = os.RemoveAll(temporary)
		return nil, err
	}
	if err := os.Chmod(databasePath, 0600); err != nil {
		_ = os.RemoveAll(temporary)
		return nil, err
	}
	if err := os.Chtimes(databasePath, info.ModTime(), info.ModTime()); err != nil {
		_ = os.RemoveAll(temporary)
		return nil, err
	}
	return &backupSnapshot{database: databasePath, temporary: temporary}, nil
}

func (m *MaintenanceManager) newBackupTempDir(purpose string) (string, error) {
	if m.paths == nil || strings.TrimSpace(m.paths.Cache) == "" {
		return "", fmt.Errorf("cache directory is unavailable for backup temporary files")
	}
	tempRoot := filepath.Join(m.paths.Cache, "tmp")
	if err := os.MkdirAll(tempRoot, 0700); err != nil {
		return "", fmt.Errorf("create backup temporary directory %q: %w", tempRoot, err)
	}
	info, err := os.Lstat(tempRoot)
	if err != nil {
		return "", fmt.Errorf("inspect backup temporary directory %q: %w", tempRoot, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("backup temporary path %q is not a directory", tempRoot)
	}
	if err := os.Chmod(tempRoot, 0700); err != nil {
		return "", fmt.Errorf("protect backup temporary directory %q: %w", tempRoot, err)
	}
	name := "vidveil-backup-"
	if purpose != "" {
		name += purpose + "-"
	}
	temporary, err := os.MkdirTemp(tempRoot, name)
	if err != nil {
		return "", fmt.Errorf("create backup temporary directory under %q: %w", tempRoot, err)
	}
	if err := os.Chmod(temporary, 0700); err != nil {
		return "", errors.Join(fmt.Errorf("protect backup temporary directory %q: %w", temporary, err), os.RemoveAll(temporary))
	}
	return temporary, nil
}

func (m *MaintenanceManager) snapshotForBackup() (*backupSnapshot, error) {
	if m.appDB != nil && m.appDB.Driver() != database.DriverSQLite {
		return &backupSnapshot{}, nil
	}
	return m.snapshotDatabase()
}

// BackupDailyFull creates the scheduled backup_daily run per AI.md PART 21
// "Backup Creation Flow" / "Backup Files Created": a retention-controlled full
// backup named {project_name}_backup_YYYY-MM-DD.tar.gz[.enc] plus a daily
// incremental named {project_name}-daily.tar.gz[.enc] (always exactly 1 file,
// replaced each run and never subject to count-based retention deletion).
// opts carries encryption/inclusion/retention settings sourced from the caller's
// server.backup.retention configuration.
func (m *MaintenanceManager) BackupDailyFull(opts BackupOptions) error {
	return m.withMaintenanceOperation(func() error {
		m.syncFallbackBackupsBeforeWrite()
		return m.backupDailyFull(opts)
	})
}

func (m *MaintenanceManager) backupDailyFull(opts BackupOptions) (retErr error) {
	snapshot := time.Now().UTC()
	if opts.SnapshotAt.IsZero() {
		opts.SnapshotAt = snapshot
	}
	dbSnapshot, err := m.snapshotForBackup()
	if err != nil {
		return fmt.Errorf("snapshot backup database: %w", err)
	}
	if dbSnapshot.temporary != "" {
		defer func() {
			if err := os.RemoveAll(dbSnapshot.temporary); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove backup database snapshot: %w", err))
			}
		}()
	}
	return m.runDailyBackup(opts, snapshot, dbSnapshot)
}

func (m *MaintenanceManager) runDailyBackup(opts BackupOptions, snapshot time.Time, dbSnapshot *backupSnapshot) error {
	targetDir, err := m.chooseBackupDirectory()
	if err != nil {
		return err
	}
	if err := sweepBackupDirectory(targetDir); err != nil {
		return fmt.Errorf("sweep backup directory %q: %w", targetDir, err)
	}
	extension := dailyBackupExtension(opts.Password)
	fullOpts := dailyFullOptions(opts, snapshot, targetDir, extension)
	hasIncremental, err := m.createDailyIncremental(opts, snapshot, extension, targetDir, dbSnapshot)
	if err != nil {
		return err
	}
	if err := m.backupWithDatabaseSnapshot(fullOpts, false, dbSnapshot); err != nil {
		return fmt.Errorf("daily full backup failed: %w", err)
	}
	if err := m.applyRetentionInDirectory(targetDir, opts.MaxBackups, opts.KeepWeekly, opts.KeepMonthly, opts.KeepYearly, opts.MaxTotalSize); err != nil {
		fmt.Printf("Warning: failed to apply retention policy after verified backup pair: %v\n", err)
	}
	m.reportDailyIncremental(opts, extension, targetDir, hasIncremental)
	return nil
}

func dailyBackupExtension(password string) string {
	if password != "" {
		return ".tar.gz.enc"
	}
	return ".tar.gz"
}

func dailyFullOptions(opts BackupOptions, snapshot time.Time, backupDir, extension string) BackupOptions {
	fullOpts := opts
	fullOpts.Type = "full"
	fullOpts.SnapshotAt = snapshot
	if fullOpts.Filename != "" {
		return fullOpts
	}
	dateName := filepath.Join(backupDir, fmt.Sprintf("vidveil_backup_%s%s", snapshot.Format("2006-01-02"), extension))
	fullOpts.Filename = dateName
	if _, err := os.Stat(dateName); err != nil {
		return fullOpts
	}
	stamp := snapshot.Format("2006-01-02_150405")
	fullOpts.Filename = filepath.Join(backupDir, fmt.Sprintf("vidveil_backup_%s%s", stamp, extension))
	for suffix := 2; ; suffix++ {
		if _, err := os.Stat(fullOpts.Filename); os.IsNotExist(err) {
			return fullOpts
		}
		fullOpts.Filename = filepath.Join(backupDir, fmt.Sprintf("vidveil_backup_%s_%d%s", stamp, suffix, extension))
	}
}

func (m *MaintenanceManager) createDailyIncremental(opts BackupOptions, snapshot time.Time, extension, targetDir string, dbSnapshot *backupSnapshot) (bool, error) {
	baseInfo, baseManifest, baseErr := m.latestFullManifestInDirectory(opts.Password, targetDir)
	if baseErr == nil {
		dailyOpts := dailyIncrementalOptions(opts, snapshot, extension, targetDir, baseInfo, baseManifest)
		if err := m.backupWithDatabaseSnapshot(dailyOpts, false, dbSnapshot); err != nil {
			return false, fmt.Errorf("daily incremental backup failed: %w", err)
		}
		if err := removeStaleIncrementalExtension(dailyOpts.Filename, dailyOpts.Password); err != nil {
			return false, err
		}
		return true, nil
	}
	if !errors.Is(baseErr, os.ErrNotExist) {
		m.reportSkippedDailyIncremental(baseErr, opts.Password)
	}
	return false, nil
}

func dailyIncrementalOptions(opts BackupOptions, snapshot time.Time, extension, backupDir string, baseInfo BackupInfo, manifest *BackupManifest) BackupOptions {
	dailyOpts := opts
	dailyOpts.Type = "incremental"
	dailyOpts.SnapshotAt = snapshot
	dailyOpts.BaseBackup = baseInfo.Filename
	dailyOpts.BaseSHA256 = manifest.SHA256
	dailyOpts.BaseFiles = make(map[string]BackupFile, len(manifest.Files))
	for _, file := range manifest.Files {
		dailyOpts.BaseFiles[file.Path] = file
	}
	dailyOpts.Filename = filepath.Join(backupDir, fmt.Sprintf("vidveil-daily%s", extension))
	dailyOpts.MaxBackups = 1
	dailyOpts.KeepWeekly = 0
	dailyOpts.KeepMonthly = 0
	dailyOpts.KeepYearly = 0
	dailyOpts.MaxTotalSize = ""
	return dailyOpts
}

func (m *MaintenanceManager) reportSkippedDailyIncremental(baseErr error, password string) {
	passwordChanged, keyErr := m.latestFullPasswordChanged(password)
	if keyErr == nil && passwordChanged {
		fmt.Println("Info: backup password changed; skipping daily incremental and creating a new full backup")
		return
	}
	fmt.Printf("Warning: skipping daily incremental because the previous full is corrupt or unavailable: %v\n", errors.Join(baseErr, keyErr))
}

func (m *MaintenanceManager) reportDailyIncremental(opts BackupOptions, extension, backupDir string, created bool) {
	filename := filepath.Join(backupDir, fmt.Sprintf("vidveil-daily%s", extension))
	var size int64
	if created {
		if info, err := os.Stat(filename); err == nil {
			size = info.Size()
		}
	}
	m.audit("backup.daily_updated", "success", map[string]interface{}{
		"filename": filepath.Base(filename),
		"size":     size,
	})
}

func (m *MaintenanceManager) latestFullPasswordChanged(password string) (bool, error) {
	backups, err := m.ListBackups()
	if err != nil {
		return false, err
	}
	for _, backup := range backups {
		if !strings.HasPrefix(backup.Filename, "vidveil_backup_") {
			continue
		}
		if !strings.HasSuffix(backup.Filename, ".enc") {
			return false, nil
		}
		data, err := os.ReadFile(backup.Path)
		if err != nil {
			return false, err
		}
		keyID, err := backupKeyIDForPassword(data, password)
		if err != nil {
			return false, err
		}
		return keyID != string(data[45:53]), nil
	}
	return false, os.ErrNotExist
}

func backupKeyIDForPassword(data []byte, password string) (string, error) {
	if len(data) < 71 || string(data[:5]) != "BKUP1" {
		return "", fmt.Errorf("invalid encrypted backup header")
	}
	memoryKiB := binary.BigEndian.Uint32(data[21:25])
	iterations := binary.BigEndian.Uint32(data[25:29])
	parallelism := binary.BigEndian.Uint32(data[29:33])
	baseLen := int(binary.BigEndian.Uint16(data[53:55]))
	if baseLen > 255 || len(data) < 55+baseLen+16 || validateBackupKDFParameters(memoryKiB, iterations, parallelism) != nil || !validBackupKeyID(data[45:53]) {
		return "", fmt.Errorf("invalid encrypted backup header")
	}
	base := data[55 : 55+baseLen]
	if strings.ContainsAny(string(base), `/\\`) || strings.ContainsRune(string(base), 0) || !utf8.Valid(base) || string(base) == "." || string(base) == ".." {
		return "", fmt.Errorf("invalid encrypted backup base filename")
	}
	key := argon2.IDKey([]byte(password), data[5:21], iterations, memoryKiB, uint8(parallelism), 32)
	keyIDMAC := hmac.New(sha256.New, key)
	_, _ = keyIDMAC.Write([]byte("key-id"))
	return hex.EncodeToString(keyIDMAC.Sum(nil))[:8], nil
}

func validateBackupKDFParameters(memoryKiB, iterations, parallelism uint32) error {
	if memoryKiB < 8192 || memoryKiB > 65536 || iterations < 1 || iterations > 3 || parallelism < 1 || parallelism > 4 || memoryKiB < 8*parallelism {
		return fmt.Errorf("Argon2id parameters outside supported limits")
	}
	return nil
}

func validBackupKeyID(value []byte) bool {
	if len(value) != 8 {
		return false
	}
	for _, char := range value {
		switch {
		case char >= '0' && char <= '9':
		case char >= 'a' && char <= 'f':
		default:
			return false
		}
	}
	return true
}

func (m *MaintenanceManager) latestFullManifestInDirectory(password, directory string) (BackupInfo, *BackupManifest, error) {
	backups, err := m.ListBackups()
	if err != nil {
		return BackupInfo{}, nil, err
	}
	filtered := backups[:0]
	for _, backup := range backups {
		if sameBackupDirectory(filepath.Dir(backup.Path), directory) {
			filtered = append(filtered, backup)
		}
	}
	return m.latestFullManifestInBackups(filtered, password)
}

func (m *MaintenanceManager) latestFullManifestInBackups(backups []BackupInfo, password string) (BackupInfo, *BackupManifest, error) {
	sort.Slice(backups, func(i, j int) bool { return backupInfoNewer(backups[i], backups[j]) })
	for _, backup := range backups {
		if !strings.HasPrefix(backup.Filename, "vidveil_backup_") {
			continue
		}
		data, err := os.ReadFile(backup.Path)
		if err != nil {
			return BackupInfo{}, nil, err
		}
		if strings.HasSuffix(backup.Filename, ".enc") {
			if password == "" {
				return BackupInfo{}, nil, fmt.Errorf("encrypted base requires the configured password")
			}
			data, err = m.decryptBackup(data, password)
			if err != nil {
				return BackupInfo{}, nil, err
			}
		}
		manifest, err := parseBackupManifest(data)
		if err != nil {
			return BackupInfo{}, nil, err
		}
		if manifest.Type != "full" || manifest.SHA256 == "" || backupManifestChecksum(manifest.Files) != manifest.SHA256 {
			return BackupInfo{}, nil, fmt.Errorf("previous full backup manifest is invalid")
		}
		return backup, &manifest, nil
	}
	return BackupInfo{}, nil, os.ErrNotExist
}

func parseBackupManifest(archiveData []byte) (manifest BackupManifest, retErr error) {
	reader, err := gzip.NewReader(bytes.NewReader(archiveData))
	if err != nil {
		return BackupManifest{}, err
	}
	defer func() { retErr = errors.Join(retErr, reader.Close()) }()
	tr := tar.NewReader(reader)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return BackupManifest{}, err
		}
		if header.Name != "manifest.json" {
			continue
		}
		var manifest BackupManifest
		if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&manifest); err != nil {
			return BackupManifest{}, err
		}
		return manifest, nil
	}
	return BackupManifest{}, fmt.Errorf("backup missing manifest.json")
}

func (m *MaintenanceManager) latestSnapshotBackup() (string, error) {
	files, err := m.DefaultBackupTestFiles()
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", fmt.Errorf("no dated full backup files found in %s", m.paths.Backup)
	}
	return files[0], nil
}

// DefaultBackupTestFiles returns the newest dated full backup followed by
// every present fixed-name daily and hourly incremental archive.
func (m *MaintenanceManager) DefaultBackupTestFiles() ([]string, error) {
	backups, err := m.ListBackups()
	if err != nil {
		return nil, err
	}
	const prefix = "vidveil_backup_"
	var latest *BackupInfo
	var latestDate time.Time
	for i := range backups {
		name := backups[i].Filename
		base := strings.TrimSuffix(strings.TrimSuffix(name, ".enc"), ".tar.gz")
		if !strings.HasPrefix(base, prefix) {
			continue
		}
		dateText := strings.TrimPrefix(base, prefix)
		if len(dateText) < len("2006-01-02") {
			continue
		}
		date, err := time.Parse("2006-01-02", dateText[:10])
		if err != nil || !validBackupDateSuffix(dateText[10:]) {
			continue
		}
		if latest == nil || date.After(latestDate) || (date.Equal(latestDate) && backups[i].Modified.After(latest.Modified)) {
			latest = &backups[i]
			latestDate = date
		}
	}
	if latest == nil {
		return nil, fmt.Errorf("no dated full backup files found in %s", m.paths.Backup)
	}
	files := []string{latest.Path}
	for _, name := range []string{"vidveil-daily.tar.gz", "vidveil-daily.tar.gz.enc", "vidveil-hourly.tar.gz", "vidveil-hourly.tar.gz.enc"} {
		for _, backup := range backups {
			if backup.Filename == name {
				files = append(files, backup.Path)
			}
		}
	}
	return files, nil
}

func validBackupDateSuffix(suffix string) bool {
	if suffix == "" {
		return true
	}
	if !strings.HasPrefix(suffix, "_") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(suffix, "_"), "_")
	if len(parts) < 1 || len(parts) > 2 || len(parts[0]) != 6 {
		return false
	}
	for _, digit := range parts[0] {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	if len(parts) == 2 {
		if parts[1] == "" {
			return false
		}
		for _, digit := range parts[1] {
			if digit < '0' || digit > '9' {
				return false
			}
		}
	}
	return true
}

func backupHeaderBaseName(data []byte) (string, error) {
	if len(data) < 55 || string(data[:5]) != "BKUP1" {
		return "", fmt.Errorf("invalid encrypted backup header")
	}
	baseLen := int(binary.BigEndian.Uint16(data[53:55]))
	if baseLen > 255 || len(data) < 55+baseLen+16 {
		return "", fmt.Errorf("invalid encrypted backup header")
	}
	base := data[55 : 55+baseLen]
	if strings.ContainsAny(string(base), `/\\`) || strings.ContainsRune(string(base), 0) || !utf8.Valid(base) || string(base) == "." || string(base) == ".." {
		return "", fmt.Errorf("invalid encrypted backup base filename")
	}
	return string(base), nil
}

func (m *MaintenanceManager) combineIncrementalRestore(backupFile, password, tempDir string, incremental *restoreArchive) error {
	base, err := m.readIncrementalBaseArchive(backupFile, password, tempDir, incremental)
	if err != nil {
		return err
	}
	combined, err := mergeIncrementalRestoreFiles(base.files, incremental)
	if err != nil {
		return err
	}
	if err := validateCombinedRestoreFiles(combined, m.limits); err != nil {
		return err
	}
	incremental.files = combined
	return nil
}

func (m *MaintenanceManager) readIncrementalBaseArchive(backupFile, password, tempDir string, incremental *restoreArchive) (*restoreArchive, error) {
	baseName := incremental.manifest.BaseBackup
	if baseName == "" || filepath.Base(baseName) != baseName || baseName == "." || baseName == ".." || strings.ContainsAny(baseName, `/\\`) {
		return nil, fmt.Errorf("ERR_BASE_CORRUPT: invalid base backup filename")
	}
	basePath := filepath.Join(filepath.Dir(backupFile), baseName)
	baseData, err := readBackupArchiveLimited(basePath, m.limits.MaxArchiveBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("ERR_BASE_MISSING: cannot read base backup %q: %w", baseName, err)
		}
		return nil, fmt.Errorf("ERR_BASE_CORRUPT: cannot read base backup %q: %w", baseName, err)
	}
	if strings.HasSuffix(baseName, ".enc") {
		if password == "" {
			return nil, fmt.Errorf("ERR_BASE_CORRUPT: encrypted base requires the incremental password")
		}
		baseData, err = m.decryptBackup(baseData, password)
		if err != nil {
			return nil, fmt.Errorf("ERR_BASE_CORRUPT: cannot decrypt base backup: %w", err)
		}
	}
	base, err := loadRestoreArchiveToTemp(baseData, tempDir, m.limits)
	if err != nil {
		return nil, fmt.Errorf("ERR_BASE_CORRUPT: cannot read base archive: %w", err)
	}
	if base.manifest.Type != "full" || validateBackupManifest(base.manifest, base.records) != nil || base.manifest.SHA256 != incremental.manifest.BaseSHA256 {
		return nil, fmt.Errorf("ERR_BASE_CORRUPT: base manifest checksum does not match incremental")
	}
	return base, nil
}

func mergeIncrementalRestoreFiles(baseFiles []restoreFileEntry, incremental *restoreArchive) ([]restoreFileEntry, error) {
	merged := make(map[string]restoreFileEntry, len(baseFiles)+len(incremental.files))
	for _, file := range baseFiles {
		merged[file.name] = file
	}
	for _, file := range incremental.files {
		merged[file.name] = file
	}
	for _, deleted := range incremental.manifest.Deleted {
		if err := validateArchiveEntryName(deleted); err != nil {
			return nil, fmt.Errorf("ERR_BASE_CORRUPT: invalid deleted path %q", deleted)
		}
		delete(merged, deleted)
	}
	combined := make([]restoreFileEntry, 0, len(merged))
	for _, file := range merged {
		combined = append(combined, file)
	}
	sort.Slice(combined, func(i, j int) bool { return combined[i].name < combined[j].name })
	return combined, nil
}

func validateCombinedRestoreFiles(files []restoreFileEntry, limits RestoreLimits) error {
	if len(files) > limits.MaxFiles {
		return fmt.Errorf("restore archive exceeds max_files of %d after combining base and incremental", limits.MaxFiles)
	}
	var expanded uint64
	for _, file := range files {
		if len(file.name) > limits.MaxPathLength {
			return fmt.Errorf("restore entry path exceeds max_path_length of %d bytes after combining base and incremental", limits.MaxPathLength)
		}
		size, err := combinedRestoreEntrySize(file)
		if err != nil {
			return err
		}
		if size > limits.MaxExpandedBytes-expanded {
			return fmt.Errorf("restore archive exceeds max_expanded_size of %d bytes after combining base and incremental", limits.MaxExpandedBytes)
		}
		expanded += size
	}
	return nil
}

func combinedRestoreEntrySize(file restoreFileEntry) (uint64, error) {
	if file.contentPath == "" {
		return uint64(len(file.content)), nil
	}
	info, err := os.Stat(file.contentPath)
	if err != nil {
		return 0, fmt.Errorf("inspect combined restore entry %q: %w", file.name, err)
	}
	if info.Size() < 0 {
		return 0, fmt.Errorf("combined restore entry %q has a negative size", file.name)
	}
	return uint64(info.Size()), nil
}

func readBackupArchiveLimited(path string, maxBytes uint64) (data []byte, retErr error) {
	if maxBytes == 0 {
		maxBytes = DefaultRestoreLimits().MaxArchiveBytes
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect base archive: %w", err)
	}
	if info.Size() < 0 || uint64(info.Size()) > maxBytes {
		return nil, fmt.Errorf("base archive exceeds configured maximum of %d bytes", maxBytes)
	}
	readLimit := int64(maxBytes)
	if maxBytes >= uint64(^uint64(0)>>1) {
		readLimit = int64(^uint64(0)>>1) - 1
	}
	data, err = io.ReadAll(io.LimitReader(file, readLimit+1))
	if err != nil {
		return nil, fmt.Errorf("read base archive: %w", err)
	}
	if uint64(len(data)) > maxBytes {
		return nil, fmt.Errorf("base archive exceeds configured maximum of %d bytes", maxBytes)
	}
	return data, nil
}

// BackupWithOptions creates a backup with full options per AI.md PART 21
func (m *MaintenanceManager) BackupWithOptions(opts BackupOptions) error {
	return m.withMaintenanceOperation(func() error {
		m.syncFallbackBackupsBeforeWrite()
		return m.backupWithOptions(opts, true)
	})
}

func (m *MaintenanceManager) backupWithOptions(opts BackupOptions, applyRetention bool) (retErr error) {
	if opts.SnapshotAt.IsZero() {
		opts.SnapshotAt = time.Now().UTC()
	}
	var dbSnapshot *backupSnapshot
	var err error
	dbSnapshot, err = m.snapshotForBackup()
	if err != nil {
		return fmt.Errorf("snapshot backup database: %w", err)
	}
	if dbSnapshot.temporary != "" {
		defer func() {
			if err := os.RemoveAll(dbSnapshot.temporary); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove backup database snapshot: %w", err))
			}
		}()
	}
	return m.backupWithDatabaseSnapshot(opts, applyRetention, dbSnapshot)
}

func (m *MaintenanceManager) prepareBackupTarget(opts BackupOptions) (string, string, error) {
	backupDir, err := m.chooseBackupDirectory()
	if err != nil {
		return "", "", err
	}
	if err := sweepBackupDirectory(backupDir); err != nil {
		return "", "", fmt.Errorf("sweep backup directory %q: %w", backupDir, err)
	}
	if strings.TrimSpace(opts.Filename) != "" && sameBackupDirectory(filepath.Dir(opts.Filename), m.paths.Backup) {
		opts.Filename = filepath.Join(backupDir, filepath.Base(opts.Filename))
	}
	backupFile, err := backupTargetFilename(opts, backupDir)
	if err != nil {
		return "", "", err
	}
	finalDir := filepath.Dir(backupFile)
	if err := m.checkBackupTargetSpace(finalDir); err != nil {
		return "", "", err
	}
	return backupFile, finalDir, nil
}

func (m *MaintenanceManager) backupStatePath() string {
	return filepath.Join(m.paths.Data, "backup.state")
}

func (m *MaintenanceManager) fallbackBackupDir() string { return filepath.Join(m.paths.Data, "backup") }

func (m *MaintenanceManager) readBackupDirectoryState() backupDirectoryState {
	var state backupDirectoryState
	data, err := os.ReadFile(m.backupStatePath())
	if err == nil {
		_ = json.Unmarshal(data, &state)
	}
	return state
}

func (m *MaintenanceManager) writeBackupDirectoryState(state backupDirectoryState) error {
	if err := os.MkdirAll(m.paths.Data, 0750); err != nil {
		return fmt.Errorf("create backup state directory %q: %w", m.paths.Data, err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode backup directory state: %w", err)
	}
	temporary, err := os.CreateTemp(m.paths.Data, ".backup.state-*.tmp")
	if err != nil {
		return fmt.Errorf("stage backup directory state: %w", err)
	}
	tempPath := temporary.Name()
	defer os.Remove(tempPath)
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(append(data, '\n')); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, m.backupStatePath()); err != nil {
		return fmt.Errorf("replace backup directory state: %w", err)
	}
	return nil
}

func (m *MaintenanceManager) resolvedPrimaryBackupDir() string {
	primary := filepath.Clean(m.paths.Backup)
	if m.backupDirExplicit || os.Getenv("BACKUP_DIR") != "" {
		return primary
	}
	state := m.readBackupDirectoryState()
	defaultDir := projectpath.GetDefaultBackupDir(projectpath.IsPrivilegedMode())
	if state.PrimaryDir != "" && (sameBackupDirectory(primary, defaultDir) || sameBackupDirectory(primary, m.fallbackBackupDir())) {
		return filepath.Clean(state.PrimaryDir)
	}
	return primary
}

func (m *MaintenanceManager) backupDirAvailable(dir string, requireMarker bool) error {
	result := make(chan error, 1)
	go func() { result <- m.probeBackupDir(dir, requireMarker) }()
	select {
	case err := <-result:
		return err
	case <-time.After(30 * time.Second):
		return fmt.Errorf("backup directory probe timed out after 30 seconds")
	}
}

func (m *MaintenanceManager) probeBackupDir(dir string, requireMarker bool) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create directory: %w", err)
	}
	if requireMarker {
		marker := filepath.Join(dir, ".vidveil-backup")
		if _, err := os.Stat(marker); err != nil {
			return fmt.Errorf("required mount marker %q is unavailable: %w", marker, err)
		}
	}
	probe, err := os.CreateTemp(dir, ".vidveil-backup-probe-*")
	if err != nil {
		return fmt.Errorf("write probe failed: %w", err)
	}
	probePath := probe.Name()
	if err := probe.Close(); err != nil {
		_ = os.Remove(probePath)
		return fmt.Errorf("close write probe: %w", err)
	}
	if err := os.Remove(probePath); err != nil {
		return fmt.Errorf("remove write probe: %w", err)
	}
	return nil
}

func (m *MaintenanceManager) chooseBackupDirectory() (string, error) {
	primary, fallback := m.resolvedPrimaryBackupDir(), m.fallbackBackupDir()
	runningUID := "unknown"
	if current, err := user.Current(); err == nil {
		runningUID = current.Uid
	}
	if sameBackupDirectory(primary, fallback) {
		if err := m.backupDirAvailable(fallback, false); err != nil {
			return "", fmt.Errorf("backup directory %q unavailable (running uid=%s): %w", fallback, runningUID, err)
		}
		return fallback, nil
	}
	state := m.readBackupDirectoryState()
	primaryWasUsed := false
	for _, used := range state.WrittenDirs {
		if sameBackupDirectory(used, primary) {
			primaryWasUsed = true
			break
		}
	}
	if primaryErr := m.backupDirAvailable(primary, primaryWasUsed); primaryErr == nil {
		if !primaryWasUsed {
			marker := filepath.Join(primary, ".vidveil-backup")
			if _, err := os.Stat(marker); os.IsNotExist(err) {
				if writeErr := os.WriteFile(marker, []byte("vidveil backup mount\n"), 0600); writeErr != nil {
					fmt.Printf("Warning: create backup mount marker %s failed: %v\n", marker, writeErr)
				}
			}
		}
		if err := m.syncFallbackBackupsToPrimary(primary); err != nil {
			fmt.Printf("Warning: backup fallback sync from %s to %s failed: %v\n", fallback, primary, err)
		}
		return primary, nil
	} else if fallbackErr := m.backupDirAvailable(fallback, false); fallbackErr != nil {
		return "", fmt.Errorf("neither backup directory is available: primary %q: %v; fallback %q: %v; running uid=%s", primary, primaryErr, fallback, fallbackErr, runningUID)
	} else {
		fmt.Printf("Warning: backup directory %s is unavailable; writing to fallback %s\n", primary, fallback)
		return fallback, nil
	}
}

// SyncFallbackBackups is called at startup and by each disk_check run.
func (m *MaintenanceManager) SyncFallbackBackups() error {
	return m.withMaintenanceOperation(func() error {
		return m.syncFallbackBackups()
	})
}

func (m *MaintenanceManager) syncFallbackBackups() error {
	primary := m.resolvedPrimaryBackupDir()
	if sameBackupDirectory(primary, m.fallbackBackupDir()) {
		return nil
	}
	state := m.readBackupDirectoryState()
	primaryWasUsed := false
	for _, used := range state.WrittenDirs {
		if sameBackupDirectory(used, primary) {
			primaryWasUsed = true
			break
		}
	}
	if err := m.backupDirAvailable(primary, primaryWasUsed); err != nil {
		return err
	}
	return m.syncFallbackBackupsToPrimary(primary)
}

func (m *MaintenanceManager) syncFallbackBackupsBeforeWrite() {
	err := m.syncFallbackBackups()
	if err == nil {
		return
	}
	primary, fallback := m.resolvedPrimaryBackupDir(), m.fallbackBackupDir()
	if m.logger != nil {
		m.logger.Warn("backup fallback sync deferred", map[string]interface{}{"primary": primary, "fallback": fallback, "error": err.Error()})
		return
	}
	log.Printf("WARN: backup fallback sync deferred; primary=%s fallback=%s error=%v", primary, fallback, err)
}

func (m *MaintenanceManager) syncFallbackBackupsToPrimary(primary string) error {
	fallback := m.fallbackBackupDir()
	entries, err := os.ReadDir(fallback)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read fallback backup directory %q: %w", fallback, err)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		left, right := isRollingIncremental(entries[i].Name()), isRollingIncremental(entries[j].Name())
		if left != right {
			return !left
		}
		return entries[i].Name() < entries[j].Name()
	})
	var failures []error
	for _, entry := range entries {
		if entry.IsDir() || !isManagedBackupArchive(entry.Name()) {
			continue
		}
		source, destination := filepath.Join(fallback, entry.Name()), filepath.Join(primary, entry.Name())
		sourceInfo, statErr := os.Stat(source)
		if statErr != nil {
			failures = append(failures, fmt.Errorf("inspect fallback backup %q: %w", source, statErr))
			continue
		}
		if destinationInfo, destErr := os.Stat(destination); destErr == nil && !sourceInfo.ModTime().After(destinationInfo.ModTime()) {
			if removeErr := os.Remove(source); removeErr != nil {
				failures = append(failures, fmt.Errorf("remove synced fallback backup %q: %w", source, removeErr))
			}
			continue
		}
		if err := m.copyVerifiedBackup(source, destination); err != nil {
			failures = append(failures, err)
			continue
		}
		if err := os.Remove(source); err != nil {
			failures = append(failures, fmt.Errorf("remove synced fallback backup %q: %w", source, err))
		}
	}
	return errors.Join(failures...)
}

func (m *MaintenanceManager) copyVerifiedBackup(source, destination string) error {
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open fallback backup %q: %w", source, err)
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return fmt.Errorf("inspect fallback backup %q: %w", source, err)
	}
	if existing, statErr := os.Stat(destination); statErr == nil && !info.ModTime().After(existing.ModTime()) {
		return nil
	}
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".vidveil-backup-sync-*.tmp")
	if err != nil {
		return fmt.Errorf("stage fallback backup %q: %w", source, err)
	}
	tempPath := temporary.Name()
	defer os.Remove(tempPath)
	if err := temporary.Chmod(0600); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := copyBackupToTemporaryFile(temporary, input, source); err != nil {
		return err
	}
	if err := os.Chtimes(tempPath, info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	if err := os.Rename(tempPath, destination); err != nil {
		return fmt.Errorf("install synced backup %q: %w", destination, err)
	}
	return nil
}

func copyBackupToTemporaryFile(temporary *os.File, input *os.File, source string) error {
	hashCopy := sha256.New()
	if _, err := io.Copy(io.MultiWriter(temporary, hashCopy), input); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("copy fallback backup %q: %w", source, err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := verifyBackupSourceHash(input, hashCopy.Sum(nil), source); err != nil {
		return err
	}
	return nil
}

func verifyBackupSourceHash(input *os.File, copiedHash []byte, source string) error {
	hashSource := sha256.New()
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(hashSource, input); err != nil {
		return err
	}
	if !bytes.Equal(copiedHash, hashSource.Sum(nil)) {
		return fmt.Errorf("fallback backup checksum mismatch for %q", source)
	}
	return nil
}

func sweepBackupDirectory(backupDir string) error {
	entries, err := os.ReadDir(backupDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".vidveil-backup-") && strings.HasSuffix(entry.Name(), ".tmp") && entry.Type().IsRegular() {
			if err := os.Remove(filepath.Join(backupDir, entry.Name())); err != nil {
				failures = append(failures, fmt.Errorf("remove incomplete backup %q: %w", entry.Name(), err))
			}
		}
	}
	return errors.Join(failures...)
}

func backupTargetFilename(opts BackupOptions, backupDirectory string) (string, error) {
	backupFile := opts.Filename
	if backupFile == "" {
		timestamp := time.Now().UTC().Format("2006-01-02_150405")
		extension := ".tar.gz"
		if opts.Password != "" {
			extension = ".tar.gz.enc"
		}
		backupFile = filepath.Join(backupDirectory, fmt.Sprintf("vidveil_backup_%s%s", timestamp, extension))
	}
	if opts.Type != "incremental" {
		if _, err := os.Stat(backupFile); err == nil {
			return "", fmt.Errorf("backup file already exists: %s", backupFile)
		} else if !os.IsNotExist(err) {
			return "", fmt.Errorf("inspect backup target: %w", err)
		}
	}
	return backupFile, nil
}

func (m *MaintenanceManager) checkBackupTargetSpace(backupDir string) error {
	if err := m.checkDiskSpace(backupDir); err != nil {
		fmt.Printf("backup.skipped_disk_full: %v\n", err)
		total, free, _ := m.diskSpaceForPath(backupDir)
		usagePct := 0.0
		if total > 0 {
			usagePct = float64(total-free) / float64(total) * 100
		}
		m.audit("backup.skipped_disk_full", "failure", map[string]interface{}{
			"free_bytes": free,
			"disk_usage": fmt.Sprintf("%.1f%%", usagePct),
			"threshold":  fmt.Sprintf("%d%%", m.diskThreshold),
			"reason":     err.Error(),
		})
		return err
	}
	return nil
}

type backupArchiveBuilder struct {
	manager            *MaintenanceManager
	options            BackupOptions
	tarWriter          *tar.Writer
	contentHash        hash.Hash
	contents           []string
	manifestFiles      []BackupFile
	currentFiles       []BackupFile
	syslogTLSFiles     []configuredTLSFile
	referencedTLSFiles []configuredTLSFile
}

func (m *MaintenanceManager) backupWithDatabaseSnapshot(opts BackupOptions, applyRetention bool, dbSnapshot *backupSnapshot) error {
	if opts.Password == "" {
		m.CheckBackupEncryptionConfiguration("")
	}
	if opts.Password != strings.TrimSpace(opts.Password) {
		return ErrBackupPasswordWhitespace
	}
	if opts.ComplianceMode && opts.Password == "" {
		return fmt.Errorf("compliance mode requires backup encryption: set a backup password")
	}
	if m.appDB != nil && m.appDB.Driver() != database.DriverSQLite {
		log.Printf("INFO remote database driver=%s; database contents are backed up by its provider", m.sourceDriverName())
	}
	secretData, err := m.exportAppSecrets(dbSnapshot)
	if err != nil {
		return fmt.Errorf("export application secrets for backup: %w", err)
	}
	backupFile, backupDir, err := m.prepareBackupTarget(opts)
	if err != nil {
		return err
	}
	archiveData, err := m.buildBackupArchive(opts, dbSnapshot, secretData)
	if err != nil {
		return err
	}
	finalData, checksum, err := m.encodeBackupArchive(archiveData, opts)
	if err != nil {
		return err
	}
	if err := m.writeVerifiedBackup(backupDir, backupFile, finalData, checksum, opts.Password); err != nil {
		return err
	}
	m.recordBackupCreated(backupDir, backupFile, finalData, checksum, opts, applyRetention)
	return nil
}

func (m *MaintenanceManager) buildBackupArchive(opts BackupOptions, dbSnapshot *backupSnapshot, secretData []byte) ([]byte, error) {
	var archiveBuffer bytes.Buffer
	gzipWriter := gzip.NewWriter(&archiveBuffer)
	builder := &backupArchiveBuilder{
		manager:     m,
		options:     opts,
		tarWriter:   tar.NewWriter(gzipWriter),
		contentHash: sha256.New(),
	}
	if err := builder.resolveReferencedTLSFiles(); err != nil {
		return nil, err
	}
	if err := builder.addConfigFiles(secretData); err != nil {
		return nil, err
	}
	if err := builder.addDataFiles(dbSnapshot); err != nil {
		return nil, err
	}
	if err := builder.addSSLFiles(); err != nil {
		return nil, err
	}
	if err := builder.writeManifest(); err != nil {
		return nil, err
	}
	if err := builder.tarWriter.Close(); err != nil {
		return nil, fmt.Errorf("close backup tar archive: %w", err)
	}
	if err := gzipWriter.Close(); err != nil {
		return nil, fmt.Errorf("close backup gzip archive: %w", err)
	}
	return archiveBuffer.Bytes(), nil
}

func (b *backupArchiveBuilder) resolveReferencedTLSFiles() error {
	var err error
	b.syslogTLSFiles, err = b.manager.configuredSyslogTLSFiles()
	if err != nil {
		return fmt.Errorf("resolve configured remote syslog TLS files: %w", err)
	}
	cacheTLSFiles, err := b.manager.configuredCacheTLSFiles()
	if err != nil {
		return fmt.Errorf("resolve configured cache TLS files: %w", err)
	}
	b.referencedTLSFiles, err = mergeConfiguredTLSFiles(b.syslogTLSFiles, cacheTLSFiles)
	if err != nil {
		return fmt.Errorf("merge configured TLS files: %w", err)
	}
	manualSSLFiles, err := b.manager.configuredExternalSSLFiles()
	if err != nil {
		return fmt.Errorf("resolve configured manual SSL files: %w", err)
	}
	b.referencedTLSFiles, err = mergeConfiguredTLSFiles(b.referencedTLSFiles, manualSSLFiles)
	if err != nil {
		return fmt.Errorf("merge configured TLS files: %w", err)
	}
	return nil
}

func (b *backupArchiveBuilder) addConfigFiles(secretData []byte) error {
	configFiles := []struct {
		relativePath string
		required     bool
	}{
		{relativePath: "server.yml", required: true},
		{relativePath: "secrets.yml"},
		{relativePath: filepath.Join("security", "pgp.pub.asc")},
		{relativePath: filepath.Join("security", "pgp.priv.asc.enc")},
		{relativePath: filepath.Join("security", "keyservers.state")},
	}
	for _, file := range configFiles {
		sourcePath := filepath.Join(b.manager.paths.Config, file.relativePath)
		archivePath := filepath.ToSlash(filepath.Join("config", file.relativePath))
		if err := b.addSelectedConfigFile(sourcePath, archivePath, file.required); err != nil {
			return fmt.Errorf("failed to backup config file %s: %w", sourcePath, err)
		}
	}
	configExcludes := []string{b.manager.paths.SSL, b.manager.databaseCachePath}
	for _, file := range b.referencedTLSFiles {
		configExcludes = append(configExcludes, file.sourcePath)
	}
	configDirs := []string{"server.d", "template"}
	for _, name := range configDirs {
		sourcePath := filepath.Join(b.manager.paths.Config, name)
		if err := b.addSelectedConfigDirectory(sourcePath, filepath.ToSlash(filepath.Join("config", name)), configExcludes...); err != nil {
			return fmt.Errorf("failed to backup config directory %s: %w", sourcePath, err)
		}
	}
	b.contents = append(b.contents, "config/")
	secretFile, secretRecord, err := addBytesToTar(b.tarWriter, "app_secrets.json", secretData, b.options.BaseFiles, b.contentHash)
	if err != nil {
		return fmt.Errorf("backup application secrets: %w", err)
	}
	if secretFile != nil {
		b.manifestFiles = append(b.manifestFiles, *secretFile)
	}
	b.currentFiles = append(b.currentFiles, secretRecord)
	b.contents = append(b.contents, "app_secrets.json")
	return nil
}

func (b *backupArchiveBuilder) addSelectedConfigFile(sourcePath, archivePath string, required bool) error {
	info, err := os.Lstat(sourcePath)
	if errors.Is(err, os.ErrNotExist) && !required {
		return nil
	}
	if err != nil {
		if os.IsPermission(err) {
			return selectedInputPermissionError(sourcePath, err)
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("selected config file is not a regular file (mode %s)", info.Mode().Perm())
	}
	entry, err := prepareBackupEntry(sourcePath, archivePath, "config", strings.TrimPrefix(archivePath, "config/"), info, b.options.BaseFiles)
	if err != nil {
		if os.IsPermission(err) {
			return selectedInputPermissionError(sourcePath, err)
		}
		return err
	}
	archived, written, err := writeBackupEntry(b.tarWriter, sourcePath, info, entry, b.contentHash)
	if err != nil {
		if os.IsPermission(err) {
			return selectedInputPermissionError(sourcePath, err)
		}
		return err
	}
	b.currentFiles = append(b.currentFiles, entry.file)
	if written {
		b.manifestFiles = append(b.manifestFiles, archived)
	}
	return nil
}

func (b *backupArchiveBuilder) addSelectedConfigDirectory(sourcePath, archivePath string, excluded ...string) error {
	info, err := os.Lstat(sourcePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		if os.IsPermission(err) {
			return selectedInputPermissionError(sourcePath, err)
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("selected config path is not a directory (mode %s)", info.Mode().Perm())
	}
	files, current, err := b.manager.addDirToTar(b.tarWriter, sourcePath, archivePath, b.contentHash, b.options.BaseFiles, excluded...)
	if err != nil {
		return err
	}
	b.manifestFiles = append(b.manifestFiles, files...)
	b.currentFiles = append(b.currentFiles, current...)
	return nil
}

func (b *backupArchiveBuilder) addDataFiles(snapshot *backupSnapshot) error {
	if b.options.IncludeData {
		databaseSource := filepath.Join(b.manager.paths.Data, "db", "server.db")
		files, current, err := b.manager.addDirToTar(b.tarWriter, b.manager.paths.Data, "data", b.contentHash, b.options.BaseFiles, databaseSource, b.manager.databaseCachePath)
		if err != nil {
			return fmt.Errorf("failed to backup data: %w", err)
		}
		b.manifestFiles = append(b.manifestFiles, files...)
		b.currentFiles = append(b.currentFiles, current...)
		b.contents = append(b.contents, "data/")
	} else {
		assetsDir := filepath.Join(b.manager.paths.Data, "assets")
		info, err := os.Lstat(assetsDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect selected data assets directory %q: %w", assetsDir, err)
		}
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("selected data assets path %q is not a directory", assetsDir)
			}
			files, current, err := b.manager.addDirToTar(b.tarWriter, assetsDir, "data/assets", b.contentHash, b.options.BaseFiles)
			if err != nil {
				return fmt.Errorf("failed to backup data assets: %w", err)
			}
			b.manifestFiles = append(b.manifestFiles, files...)
			b.currentFiles = append(b.currentFiles, current...)
			b.contents = append(b.contents, "data/assets/")
		}
	}
	if snapshot == nil || snapshot.database == "" {
		return nil
	}
	archived, record, err := addSnapshotFileToTar(b.tarWriter, snapshot.database, "data/db/server.db", b.options.BaseFiles, b.contentHash)
	if err != nil {
		return fmt.Errorf("failed to backup SQLite database: %w", err)
	}
	if archived != nil {
		b.manifestFiles = append(b.manifestFiles, *archived)
	}
	b.currentFiles = append(b.currentFiles, record)
	b.contents = append(b.contents, "data/db/server.db")
	return nil
}

func (b *backupArchiveBuilder) addSSLFiles() error {
	if b.options.IncludeSSL {
		if _, err := os.Stat(b.manager.paths.SSL); err == nil {
			excluded := make([]string, 0, len(b.referencedTLSFiles))
			for _, file := range b.referencedTLSFiles {
				excluded = append(excluded, file.sourcePath)
			}
			files, current, err := b.manager.addDirToTar(b.tarWriter, b.manager.paths.SSL, "ssl", b.contentHash, b.options.BaseFiles, excluded...)
			if err != nil {
				return fmt.Errorf("failed to backup ssl: %w", err)
			}
			b.manifestFiles = append(b.manifestFiles, files...)
			b.currentFiles = append(b.currentFiles, current...)
			b.contents = append(b.contents, "ssl/")
		}
	}
	if err := b.addReferencedTLSFiles(); err != nil {
		return err
	}
	if hasTLSFileUnderSSL(b.referencedTLSFiles) && !stringSliceContains(b.contents, "ssl/") {
		b.contents = append(b.contents, "ssl/")
	}
	return nil
}

func (b *backupArchiveBuilder) addReferencedTLSFiles() error {
	for _, file := range b.referencedTLSFiles {
		archived, current, err := addSnapshotFileToTar(b.tarWriter, file.sourcePath, file.archivePath, b.options.BaseFiles, b.contentHash)
		if err != nil {
			return fmt.Errorf("backup configured TLS file %s: %w", file.archivePath, err)
		}
		if archived != nil {
			b.manifestFiles = append(b.manifestFiles, *archived)
		}
		b.currentFiles = append(b.currentFiles, current)
	}
	return nil
}

func (b *backupArchiveBuilder) writeManifest() error {
	manifest := b.backupManifest()
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode backup manifest: %w", err)
	}
	header := &tar.Header{Name: "manifest.json", Mode: 0644, Size: int64(len(manifestData)), ModTime: time.Now()}
	if err := b.tarWriter.WriteHeader(header); err != nil {
		return fmt.Errorf("failed to write manifest header: %w", err)
	}
	if _, err := b.tarWriter.Write(manifestData); err != nil {
		return fmt.Errorf("failed to write manifest: %w", err)
	}
	return nil
}

func (b *backupArchiveBuilder) backupManifest() BackupManifest {
	snapshotAt := b.options.SnapshotAt
	if snapshotAt.IsZero() {
		snapshotAt = time.Now().UTC()
	}
	backupType := b.options.Type
	if backupType == "" {
		backupType = "full"
	}
	manifest := BackupManifest{
		Version: "1.0.0", SourceDriver: b.manager.sourceDriverName(), CreatedAt: time.Now().Format(time.RFC3339),
		CreatedBy: "system", AppVersion: b.manager.version, Contents: b.contents,
		Encrypted: b.options.Password != "", Type: backupType,
		SnapshotAt: snapshotAt.UTC().Format(time.RFC3339), Files: b.manifestFiles,
		SHA256: backupManifestChecksum(b.manifestFiles), BaseBackup: b.options.BaseBackup,
		BaseSHA256: b.options.BaseSHA256, Deleted: backupDeletedPaths(b.options.BaseFiles, b.currentFiles),
	}
	if b.options.Password != "" {
		manifest.EncryptionMethod = "AES-256-GCM"
	}
	return manifest
}

func (m *MaintenanceManager) encodeBackupArchive(archiveData []byte, opts BackupOptions) ([]byte, string, error) {
	checksum := sha256.Sum256(archiveData)
	checksumString := "sha256:" + hex.EncodeToString(checksum[:])
	if opts.Password == "" {
		return archiveData, checksumString, nil
	}
	finalData, err := m.encryptBackupWithBase(archiveData, opts.Password, opts.BaseBackup)
	if err != nil {
		return nil, "", fmt.Errorf("failed to encrypt backup: %w", err)
	}
	return finalData, checksumString, nil
}

func (m *MaintenanceManager) writeVerifiedBackup(backupDir, backupFile string, finalData []byte, checksum, password string) (retErr error) {
	tmp, err := os.CreateTemp(backupDir, ".vidveil-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary backup file: %w", err)
	}
	tmpBackup := tmp.Name()
	defer func() {
		if err := os.Remove(tmpBackup); err != nil && !os.IsNotExist(err) {
			retErr = errors.Join(retErr, fmt.Errorf("remove temporary backup %q: %w", tmpBackup, err))
		}
	}()
	if err := writeBackupTempFile(tmp, finalData); err != nil {
		return err
	}
	if err := m.verifyBackup(tmpBackup, checksum, password); err != nil {
		return m.handleBackupVerificationFailure(tmpBackup, backupFile, err)
	}
	if err := replaceBackupFile(tmpBackup, backupFile); err != nil {
		return fmt.Errorf("install verified backup: %w", err)
	}
	return nil
}

func writeBackupTempFile(tmp *os.File, data []byte) error {
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set temporary backup permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary backup: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temporary backup: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary backup: %w", err)
	}
	return nil
}

func (m *MaintenanceManager) handleBackupVerificationFailure(tmpBackup, backupFile string, cause error) error {
	if removeErr := os.Remove(tmpBackup); removeErr != nil && !os.IsNotExist(removeErr) {
		return fmt.Errorf("backup verification failed: %w (remove failed archive: %v)", cause, removeErr)
	}
	m.audit("backup.verification_failed", "failure", map[string]interface{}{
		"filename": filepath.Base(backupFile),
		"check":    cause.Error(),
	})
	return fmt.Errorf("backup verification failed: %w", cause)
}

func (m *MaintenanceManager) recordBackupCreated(backupDir, backupFile string, finalData []byte, checksum string, opts BackupOptions, applyRetention bool) {
	fmt.Printf("Backup created: %s\n", backupFile)
	fmt.Printf("Checksum: %s\n", checksum)
	m.audit("backup.created", "success", map[string]interface{}{
		"filename": filepath.Base(backupFile), "size": len(finalData),
		"encrypted": opts.Password != "", "verified": true,
	})
	m.backupStateMu.Lock()
	state := m.readBackupDirectoryState()
	primary := m.resolvedPrimaryBackupDir()
	if state.PrimaryDir == "" {
		state.PrimaryDir = primary
	}
	found := false
	for _, used := range state.WrittenDirs {
		if sameBackupDirectory(used, backupDir) {
			found = true
			break
		}
	}
	if !found {
		state.WrittenDirs = append(state.WrittenDirs, backupDir)
	}
	if err := m.writeBackupDirectoryState(state); err != nil {
		fmt.Printf("Warning: failed to persist backup directory state: %v\n", err)
	}
	m.backupStateMu.Unlock()
	if !applyRetention {
		return
	}
	maxBackups := opts.MaxBackups
	if maxBackups == 0 {
		maxBackups = 1
	}
	if err := m.applyRetentionInDirectory(backupDir, maxBackups, opts.KeepWeekly, opts.KeepMonthly, opts.KeepYearly, opts.MaxTotalSize); err != nil {
		fmt.Printf("Warning: failed to apply retention policy after verified backup: %v\n", err)
	}
}

func sameBackupDirectory(first, second string) bool {
	firstAbs, err := filepath.Abs(filepath.Clean(first))
	if err != nil {
		return false
	}
	secondAbs, err := filepath.Abs(filepath.Clean(second))
	if err != nil {
		return false
	}
	return firstAbs == secondAbs
}

// checkDiskSpace aborts the backup per AI.md PART 21 if free space is less than
// 2x the most recent existing backup's size, or if disk usage exceeds 90%.
// DiskSpace returns the total and free bytes for the filesystem containing
// path. Exported for the /server/healthz disk check (AI.md PART 13); the
// platform-specific implementation lives in diskspace_{unix,windows}.go.
func DiskSpace(path string) (total, free uint64, err error) {
	return diskSpace(path)
}

// CleanupDiskPressure removes only expired runtime files and applies the
// configured PART 21 backup retention policy to the startup-resolved directory.
func (m *MaintenanceManager) CleanupDiskPressure(retention config.BackupRetentionConfig, logDir string, logRetentionDays int) (int64, error) {
	var freed int64
	err := m.withMaintenanceOperation(func() error {
		var failures []error
		cutoff := time.Now().AddDate(0, 0, -logRetentionDays)
		logFreed, err := removeExpiredRegularFiles(logDir, cutoff)
		freed += logFreed
		if err != nil {
			failures = append(failures, fmt.Errorf("clean expired logs: %w", err))
		}

		tempRoot, err := projectpath.ProjectTempRoot()
		if err == nil {
			var tempFreed int64
			tempFreed, err = cleanupProjectTemporaryFiles(filepath.Join(tempRoot, "runs"), time.Now().Add(-24*time.Hour))
			freed += tempFreed
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("clean expired temporary files: %w", err))
		}

		backupTargetDir, targetErr := m.chooseBackupDirectory()
		if targetErr != nil {
			failures = append(failures, fmt.Errorf("resolve backup directory during disk cleanup: %w", targetErr))
			return errors.Join(failures...)
		}
		backupBytesBefore, _ := directoryRegularFileBytes(backupTargetDir)
		maxBackups := retention.MaxBackups
		if maxBackups < 1 {
			maxBackups = 1
		}
		if err := m.applyRetentionInDirectory(backupTargetDir, maxBackups, retention.KeepWeekly, retention.KeepMonthly, retention.KeepYearly, retention.MaxTotalSize); err != nil {
			failures = append(failures, fmt.Errorf("apply backup retention during disk cleanup: %w", err))
		} else {
			backupBytesAfter, _ := directoryRegularFileBytes(backupTargetDir)
			if backupBytesBefore > backupBytesAfter {
				freed += backupBytesBefore - backupBytesAfter
			}
		}
		return errors.Join(failures...)
	})
	return freed, err
}

func removeExpiredRegularFiles(root string, cutoff time.Time) (int64, error) {
	var freed int64
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) && path == root {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		freed += info.Size()
		return nil
	})
	return freed, err
}

func cleanupProjectTemporaryFiles(root string, cutoff time.Time) (int64, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var freed int64
	var failures []error
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := entry.Info()
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", entry.Name(), err))
			continue
		}
		if !info.ModTime().Before(cutoff) || projectpath.ProjectRunIsActive(path) {
			continue
		}
		bytes, err := directoryRegularFileBytes(path)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", entry.Name(), err))
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", entry.Name(), err))
			continue
		}
		freed += bytes
	}
	return freed, errors.Join(failures...)
}

func directoryRegularFileBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, err
}

func (m *MaintenanceManager) checkDiskSpace(backupDir string) error {
	total, free, err := m.diskSpaceForPath(backupDir)
	if err != nil {
		// Can't determine disk space (e.g. unsupported platform) - don't block the backup.
		return nil
	}

	if total > 0 {
		used := total - free
		if float64(used)/float64(total) > float64(m.diskThreshold)/100 {
			return fmt.Errorf("disk usage exceeds %d%% threshold, aborting backup", m.diskThreshold)
		}
	}

	backups, err := m.ListBackups()
	if err == nil && len(backups) > 0 {
		sort.Slice(backups, func(i, j int) bool { return backupInfoNewer(backups[i], backups[j]) })
		mostRecentSize := uint64(backups[0].Size)
		if mostRecentSize > 0 && free < 2*mostRecentSize {
			return fmt.Errorf("free space (%s) is less than 2x most recent backup size (%s), aborting backup",
				formatBytes(int64(free)), formatBytes(int64(mostRecentSize)))
		}
	}

	return nil
}

// encryptBackup encrypts data using AES-256-GCM with Argon2id key derivation
func (m *MaintenanceManager) encryptBackup(data []byte, password string) ([]byte, error) {
	return m.encryptBackupWithBase(data, password, "")
}

func (m *MaintenanceManager) encryptBackupWithBase(data []byte, password, baseName string) ([]byte, error) {
	const memoryKiB uint32 = 64 * 1024
	const iterations uint32 = 3
	const parallelism uint32 = 4
	if err := validateBackupBaseName(baseName); err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(cryptoRand.Reader, salt); err != nil {
		return nil, err
	}
	key := argon2.IDKey([]byte(password), salt, iterations, memoryKiB, uint8(parallelism), 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(cryptoRand.Reader, nonce); err != nil {
		return nil, err
	}
	header := encodeBackupEncryptionHeader(salt, nonce, key, memoryKiB, iterations, parallelism, baseName)
	return append(header, gcm.Seal(nil, nonce, data, header)...), nil
}

func validateBackupBaseName(baseName string) error {
	if len(baseName) > 255 || strings.ContainsAny(baseName, `/\`) || strings.ContainsRune(baseName, 0) || !utf8.ValidString(baseName) || baseName == "." || baseName == ".." {
		return fmt.Errorf("invalid backup base filename")
	}
	return nil
}

func encodeBackupEncryptionHeader(salt, nonce, key []byte, memoryKiB, iterations, parallelism uint32, baseName string) []byte {
	keyIDMAC := hmac.New(sha256.New, key)
	_, _ = keyIDMAC.Write([]byte("key-id"))
	keyID := hex.EncodeToString(keyIDMAC.Sum(nil))[:8]
	base := []byte(baseName)
	header := make([]byte, 55+len(base))
	copy(header[:5], "BKUP1")
	copy(header[5:21], salt)
	binary.BigEndian.PutUint32(header[21:25], memoryKiB)
	binary.BigEndian.PutUint32(header[25:29], iterations)
	binary.BigEndian.PutUint32(header[29:33], parallelism)
	copy(header[33:45], nonce)
	copy(header[45:53], keyID)
	binary.BigEndian.PutUint16(header[53:55], uint16(len(base)))
	copy(header[55:], base)
	return header
}

// decryptBackup decrypts AES-256-GCM encrypted data
func (m *MaintenanceManager) decryptBackup(data []byte, password string) ([]byte, error) {
	// Fixed header (55 bytes) and the AES-GCM authentication tag are required.
	if len(data) < 55+16 {
		return nil, fmt.Errorf("invalid encrypted data")
	}
	if string(data[:5]) != "BKUP1" {
		return nil, fmt.Errorf("invalid encrypted backup header")
	}
	salt := data[5:21]
	memoryKiB := binary.BigEndian.Uint32(data[21:25])
	iterations := binary.BigEndian.Uint32(data[25:29])
	parallelism := binary.BigEndian.Uint32(data[29:33])
	baseLen := int(binary.BigEndian.Uint16(data[53:55]))
	headerLen := 55 + baseLen
	if baseLen > 255 || len(data) < headerLen+16 || validateBackupKDFParameters(memoryKiB, iterations, parallelism) != nil || !validBackupKeyID(data[45:53]) {
		return nil, fmt.Errorf("invalid encrypted backup header")
	}
	base := data[55:headerLen]
	if strings.ContainsAny(string(base), `/\\`) || strings.ContainsRune(string(base), 0) || !utf8.Valid(base) || string(base) == "." || string(base) == ".." {
		return nil, fmt.Errorf("invalid encrypted backup base filename")
	}
	nonce := data[33:45]
	ciphertext := data[headerLen:]
	key := argon2.IDKey([]byte(password), salt, iterations, memoryKiB, uint8(parallelism), 32)

	// Create AES-GCM cipher
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	keyIDMAC := hmac.New(sha256.New, key)
	_, _ = keyIDMAC.Write([]byte("key-id"))
	if !hmac.Equal(data[45:53], []byte(hex.EncodeToString(keyIDMAC.Sum(nil))[:8])) {
		return nil, fmt.Errorf("decryption failed (wrong password?)")
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, data[:headerLen])
	if err != nil {
		return nil, fmt.Errorf("decryption failed (wrong password?)")
	}

	return plaintext, nil
}

// verifyBackup verifies backup integrity per AI.md PART 21 (7 checks):
// 1. File exists  2. Size > 0  3. Checksum valid  4. Decrypt test
// 5. Manifest readable  6. Content extraction  7. Database integrity
type verifiedBackupArchive struct {
	manifestData  []byte
	databaseData  []byte
	manifestFiles []BackupFile
}

func (m *MaintenanceManager) verifyBackup(backupFile, expectedChecksum, password string) (retErr error) {
	data, headerBase, err := m.readBackupForVerification(backupFile, expectedChecksum, password)
	if err != nil {
		return err
	}
	tmpDir, err := m.newBackupTempDir("verify")
	if err != nil {
		return fmt.Errorf("failed to create backup verification directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(tmpDir); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("remove backup verification directory: %w", err))
		}
	}()
	gzReader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("invalid gzip: %w", err)
	}
	defer func() {
		if err := gzReader.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close backup gzip reader: %w", err))
		}
	}()
	archive, err := extractBackupForVerification(tmpDir, tar.NewReader(gzReader))
	if err != nil {
		return err
	}
	manifest, err := parseVerifiedBackupManifest(archive)
	if err != nil {
		return err
	}
	if err := m.verifyIncrementalBackupBase(backupFile, password, headerBase, manifest); err != nil {
		return err
	}
	if archive.databaseData != nil {
		if err := verifySQLiteIntegrity(archive.databaseData); err != nil {
			return fmt.Errorf("database integrity check failed: %w", err)
		}
	}
	return nil
}

func (m *MaintenanceManager) readBackupForVerification(backupFile, expectedChecksum, password string) ([]byte, string, error) {
	info, err := os.Stat(backupFile)
	if err != nil {
		return nil, "", fmt.Errorf("backup file missing: %w", err)
	}
	if info.Size() == 0 {
		return nil, "", fmt.Errorf("backup file is empty")
	}
	data, err := os.ReadFile(backupFile)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read backup: %w", err)
	}
	headerBase := ""
	if password != "" {
		headerBase, err = backupHeaderBaseName(data)
		if err != nil {
			return nil, "", fmt.Errorf("decrypt test failed: %w", err)
		}
		data, err = m.decryptBackup(data, password)
		if err != nil {
			return nil, "", fmt.Errorf("decrypt test failed: %w", err)
		}
	}
	checksum := sha256.Sum256(data)
	actualChecksum := "sha256:" + hex.EncodeToString(checksum[:])
	if actualChecksum != expectedChecksum {
		return nil, "", fmt.Errorf("checksum mismatch: expected %s, got %s", expectedChecksum, actualChecksum)
	}
	return data, headerBase, nil
}

func extractBackupForVerification(tmpDir string, tarReader *tar.Reader) (*verifiedBackupArchive, error) {
	archive := &verifiedBackupArchive{}
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			return archive, nil
		}
		if err != nil {
			return nil, fmt.Errorf("invalid tar: %w", err)
		}
		if err := extractBackupVerificationEntry(tmpDir, tarReader, header, archive); err != nil {
			return nil, err
		}
	}
}

func extractBackupVerificationEntry(tmpDir string, tarReader *tar.Reader, header *tar.Header, archive *verifiedBackupArchive) error {
	cleanName := filepath.Clean(header.Name)
	destPath := filepath.Join(tmpDir, cleanName)
	if header.Typeflag == tar.TypeDir {
		if err := os.MkdirAll(destPath, 0700); err != nil {
			return fmt.Errorf("failed to extract directory %s: %w", header.Name, err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0700); err != nil {
		return fmt.Errorf("failed to create parent for %s: %w", header.Name, err)
	}
	contents, err := io.ReadAll(tarReader)
	if err != nil {
		return fmt.Errorf("failed to extract %s: %w", header.Name, err)
	}
	if err := os.WriteFile(destPath, contents, 0600); err != nil {
		return fmt.Errorf("failed to write extracted %s: %w", header.Name, err)
	}
	archive.recordExtractedBackupEntry(cleanName, header, contents)
	return nil
}

func (archive *verifiedBackupArchive) recordExtractedBackupEntry(cleanName string, header *tar.Header, contents []byte) {
	if cleanName == "manifest.json" {
		archive.manifestData = contents
	} else if header.Typeflag == tar.TypeReg {
		digest := sha256.Sum256(contents)
		archive.manifestFiles = append(archive.manifestFiles, BackupFile{
			Path: header.Name, Size: int64(len(contents)), MTime: header.ModTime.Unix(), SHA256: hex.EncodeToString(digest[:]),
		})
	}
	if filepath.Base(cleanName) == "server.db" {
		archive.databaseData = contents
	}
}

func parseVerifiedBackupManifest(archive *verifiedBackupArchive) (BackupManifest, error) {
	if archive.manifestData == nil {
		return BackupManifest{}, fmt.Errorf("missing manifest.json")
	}
	var manifest BackupManifest
	if err := json.Unmarshal(archive.manifestData, &manifest); err != nil {
		return BackupManifest{}, fmt.Errorf("manifest.json not parseable: %w", err)
	}
	if manifest.Version == "" {
		return BackupManifest{}, fmt.Errorf("manifest.json missing version field")
	}
	if err := validateBackupManifest(manifest, archive.manifestFiles); err != nil {
		return BackupManifest{}, err
	}
	return manifest, nil
}

func (m *MaintenanceManager) verifyIncrementalBackupBase(backupFile, password, headerBase string, manifest BackupManifest) error {
	if manifest.Type != "incremental" {
		return nil
	}
	if headerBase != "" && headerBase != manifest.BaseBackup {
		return fmt.Errorf("ERR_BASE_CORRUPT: encrypted header and manifest name different base backups")
	}
	baseName := manifest.BaseBackup
	if baseName == "" || filepath.Base(baseName) != baseName || baseName == "." || baseName == ".." || strings.ContainsAny(baseName, `/\\`) {
		return fmt.Errorf("ERR_BASE_CORRUPT: invalid base backup filename")
	}
	baseData, err := os.ReadFile(filepath.Join(filepath.Dir(backupFile), baseName))
	if err != nil {
		return fmt.Errorf("ERR_BASE_MISSING: cannot read base backup %q: %w", baseName, err)
	}
	if strings.HasSuffix(baseName, ".enc") {
		if password == "" {
			return fmt.Errorf("ERR_BASE_CORRUPT: encrypted base requires the incremental password")
		}
		baseData, err = m.decryptBackup(baseData, password)
		if err != nil {
			return fmt.Errorf("ERR_BASE_CORRUPT: cannot decrypt base backup: %w", err)
		}
	}
	baseManifest, err := parseBackupManifest(baseData)
	if err != nil || baseManifest.Type != "full" || baseManifest.SHA256 != manifest.BaseSHA256 {
		return fmt.Errorf("ERR_BASE_CORRUPT: base manifest checksum does not match incremental")
	}
	return nil
}

// TestBackup validates an archive without writing to live configuration or data.
type backupTestFilePaths struct {
	databasePath            string
	publicKeyPath           string
	encryptedPrivateKeyPath string
	appSecretsPath          string
}

func (m *MaintenanceManager) TestBackup(backupFile, password string) (result BackupTestResult, retErr error) {
	result.Filename = backupFile
	if password != strings.TrimSpace(password) {
		return result, ErrBackupPasswordWhitespace
	}
	backupFile, err := m.resolveBackupTestFilename(backupFile)
	if err != nil {
		return result, err
	}
	result.Filename = backupFile
	if strings.HasSuffix(backupFile, ".enc") && password == "" {
		return result, fmt.Errorf("backup password required to test encrypted backup")
	}
	tempDir, entry, err := m.loadBackupTestArchive(backupFile, password)
	if tempDir != "" {
		defer func() {
			if err := os.RemoveAll(tempDir); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove backup test temporary directory: %w", err))
			}
		}()
	}
	if err != nil {
		return result, err
	}
	result.ChecksumVerified = true
	result.ManifestVerified = true
	paths := locateBackupTestFiles(entry.files)
	if paths.appSecretsPath == "" {
		return result, fmt.Errorf("backup is missing app_secrets.json")
	}
	appSecrets, err := readBackupTestSecrets(paths.appSecretsPath)
	if err != nil {
		return result, err
	}
	if paths.databasePath != "" {
		if err := verifyBackupTestDatabase(paths.databasePath); err != nil {
			return result, err
		}
		result.DatabaseVerified = true
	}
	if paths.publicKeyPath == "" || paths.encryptedPrivateKeyPath == "" {
		return result, fmt.Errorf("backup is missing the PGP keypair")
	}
	if err := verifyBackupTestPGP(paths.publicKeyPath, paths.encryptedPrivateKeyPath, appSecrets, tempDir); err != nil {
		return result, err
	}
	result.PGPKeypairVerified = true
	return result, nil
}

func (m *MaintenanceManager) resolveBackupTestFilename(backupFile string) (string, error) {
	if backupFile != "" {
		return backupFile, nil
	}
	return m.latestSnapshotBackup()
}

func (m *MaintenanceManager) loadBackupTestArchive(backupFile, password string) (string, *restoreArchive, error) {
	archiveData, err := os.ReadFile(backupFile)
	if err != nil {
		return "", nil, fmt.Errorf("read backup: %w", err)
	}
	if strings.HasSuffix(backupFile, ".enc") || password != "" {
		archiveData, err = m.decryptBackup(archiveData, password)
		if err != nil {
			return "", nil, fmt.Errorf("password_mismatch: decrypt backup: %w", err)
		}
	}
	tempDir, err := m.newBackupTempDir("test")
	if err != nil {
		return "", nil, fmt.Errorf("create backup test temporary directory: %w", err)
	}
	entry, err := loadRestoreArchiveToTemp(archiveData, tempDir, m.limits)
	if err != nil {
		return tempDir, nil, err
	}
	if err := validateBackupManifest(entry.manifest, entry.records); err != nil {
		return tempDir, nil, err
	}
	if entry.manifest.Type == "incremental" {
		if err := m.combineIncrementalRestore(backupFile, password, tempDir, entry); err != nil {
			return tempDir, nil, err
		}
	}
	return tempDir, entry, nil
}

func locateBackupTestFiles(files []restoreFileEntry) backupTestFilePaths {
	var paths backupTestFilePaths
	for _, file := range files {
		switch file.name {
		case "data/db/server.db", "config/server.db":
			paths.databasePath = file.contentPath
		case "app_secrets.json":
			paths.appSecretsPath = file.contentPath
		case "config/security/pgp.pub.asc":
			paths.publicKeyPath = file.contentPath
		case "config/security/pgp.priv.asc.enc":
			paths.encryptedPrivateKeyPath = file.contentPath
		}
	}
	return paths
}

func readBackupTestSecrets(path string) (map[string]string, error) {
	secretBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read backed up app_secrets.json: %w", err)
	}
	var appSecrets map[string]string
	if err := json.Unmarshal(secretBytes, &appSecrets); err != nil {
		return nil, fmt.Errorf("decode backed up app_secrets.json: %w", err)
	}
	return appSecrets, nil
}

func verifyBackupTestDatabase(path string) (retErr error) {
	databaseBytes, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read backed up database: %w", err)
	}
	if err := verifySQLiteIntegrity(databaseBytes); err != nil {
		return fmt.Errorf("verify backed up database: %w", err)
	}
	db, err := database.OpenReadOnlySQLite(path)
	if err != nil {
		return fmt.Errorf("open backed up database: %w", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close verified backup database: %w", err))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutSimpleSelect)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("verify backed up database: %w", err)
	}
	return nil
}

func verifyBackupTestPGP(publicKeyPath, encryptedPrivateKeyPath string, appSecrets map[string]string, tempDir string) error {
	encodedSecret := appSecrets["installation_secret"]
	if encodedSecret == "" {
		return fmt.Errorf("backed up app_secrets.json is missing installation_secret")
	}
	installationSecret, err := base64.StdEncoding.DecodeString(encodedSecret)
	if err != nil {
		return fmt.Errorf("decode backed up installation_secret: %w", err)
	}
	encryptedPrivateKey, err := os.ReadFile(encryptedPrivateKeyPath)
	if err != nil {
		return fmt.Errorf("read backed up encrypted PGP private key: %w", err)
	}
	privateKey, err := pgp.DecryptPrivateKey(encryptedPrivateKey, installationSecret)
	if err != nil {
		return fmt.Errorf("decrypt backed up PGP private key: %w", err)
	}
	keypair, _, _, err := pgp.ParsePrivateKey(privateKey)
	if err != nil {
		return fmt.Errorf("parse backed up PGP private key: %w", err)
	}
	publicKey, err := os.ReadFile(publicKeyPath)
	if err != nil {
		return fmt.Errorf("read backed up PGP public key: %w", err)
	}
	fingerprint, err := backupTestPublicFingerprint(tempDir, publicKey)
	if err != nil {
		return err
	}
	if keypair.Fingerprint != fingerprint {
		return fmt.Errorf("backed up PGP public and private key fingerprints do not match")
	}
	return nil
}

func backupTestPublicFingerprint(tempDir string, publicKey []byte) (string, error) {
	verificationConfig := filepath.Join(tempDir, "verify-config")
	securityDir := filepath.Join(verificationConfig, "security")
	if err := os.MkdirAll(securityDir, 0700); err != nil {
		return "", fmt.Errorf("prepare PGP fingerprint verification: %w", err)
	}
	publicKeyPath := filepath.Join(securityDir, pgp.StagedPublicKeyFile)
	if err := os.WriteFile(publicKeyPath, publicKey, 0600); err != nil {
		return "", fmt.Errorf("stage backed up PGP public key: %w", err)
	}
	fingerprint, err := pgp.StagedFingerprint(verificationConfig)
	if err != nil {
		return "", fmt.Errorf("read backed up PGP public fingerprint: %w", err)
	}
	return fingerprint, nil
}

// verifySQLiteIntegrity checks the SQLite magic header per AI.md PART 21
// The first 16 bytes of every SQLite file must be "SQLite format 3\x00"
func verifySQLiteIntegrity(data []byte) error {
	const sqliteMagic = "SQLite format 3\x00"
	if len(data) < len(sqliteMagic) {
		return fmt.Errorf("file too small to be a SQLite database (%d bytes)", len(data))
	}
	if string(data[:len(sqliteMagic)]) != sqliteMagic {
		return fmt.Errorf("invalid SQLite header")
	}
	return nil
}

// applyRetention removes old backups to stay under max limit (legacy wrapper)
func (m *MaintenanceManager) applyRetention(maxBackups int) error {
	return m.applyRetentionWithOptions(maxBackups, 0, 0, 0, "")
}

// applyRetentionWithOptions removes old backups per AI.md PART 21 retention policy
// Priority order: yearly > monthly > weekly > daily, followed by max_total_size pruning.
func (m *MaintenanceManager) applyRetentionWithOptions(maxBackups, keepWeekly, keepMonthly, keepYearly int, maxTotalSize string) error {
	return m.applyRetentionInDirectory("", maxBackups, keepWeekly, keepMonthly, keepYearly, maxTotalSize)
}

func (m *MaintenanceManager) applyRetentionInDirectory(directory string, maxBackups, keepWeekly, keepMonthly, keepYearly int, maxTotalSize string) error {
	if maxBackups <= 0 {
		maxBackups = 1
	}
	allBackups, err := m.ListBackups()
	if err != nil {
		return err
	}
	if directory != "" {
		filtered := allBackups[:0]
		for _, backup := range allBackups {
			if sameBackupDirectory(filepath.Dir(backup.Path), directory) {
				filtered = append(filtered, backup)
			}
		}
		allBackups = filtered
	}
	backups := sortableFullBackups(allBackups)
	sort.Slice(backups, func(i, j int) bool { return backupInfoNewer(backups[i], backups[j]) })
	keep := selectRetentionBackups(backups, maxBackups, keepWeekly, keepMonthly, keepYearly)
	deleted := m.deleteUnretainedBackups(backups, keep, protectedBackupBases(allBackups))
	if len(deleted) > 0 {
		m.audit("backup.retention_cleanup", "success", map[string]interface{}{
			"deleted_files": deleted, "reason": "retention_policy", "remaining": len(keep),
		})
	}
	if err := m.enforceMaxTotalSize(maxTotalSize, protectedBackupBases(allBackups), directory); err != nil {
		fmt.Printf("Warning: failed to enforce max_total_size: %v\n", err)
	}
	return nil
}

func sortableFullBackups(backups []BackupInfo) []BackupInfo {
	fullBackups := make([]BackupInfo, 0, len(backups))
	for _, backup := range backups {
		if !isRollingIncremental(backup.Filename) {
			fullBackups = append(fullBackups, backup)
		}
	}
	return fullBackups
}

func backupFilenameDate(filename string) (time.Time, bool) {
	base := strings.TrimSuffix(strings.TrimSuffix(filename, ".enc"), ".tar.gz")
	marker := projectpath.ProjectName + "_backup_"
	index := strings.Index(base, marker)
	if index < 0 {
		return time.Time{}, false
	}
	value := base[index+len(marker):]
	if len(value) < len("2006-01-02") {
		return time.Time{}, false
	}
	date, err := time.Parse("2006-01-02", value[:len("2006-01-02")])
	return date, err == nil
}

func backupInfoNewer(first, second BackupInfo) bool {
	firstDate, firstOK := backupFilenameDate(first.Filename)
	secondDate, secondOK := backupFilenameDate(second.Filename)
	if firstOK && secondOK && !firstDate.Equal(secondDate) {
		return firstDate.After(secondDate)
	}
	return first.Modified.After(second.Modified)
}

func selectRetentionBackups(backups []BackupInfo, maxBackups, keepWeekly, keepMonthly, keepYearly int) map[int]string {
	keep := make(map[int]string)
	markYearlyBackups(backups, keepYearly, keep)
	markMonthlyBackups(backups, keepMonthly, keep)
	markWeeklyBackups(backups, keepWeekly, keep)
	markDailyBackups(len(backups), maxBackups, keep)
	return keep
}

func markYearlyBackups(backups []BackupInfo, limit int, keep map[int]string) {
	count := 0
	for index, backup := range backups {
		date, ok := backupFilenameDate(backup.Filename)
		if limit > 0 && count < limit && ok && date.Month() == time.January && date.Day() == 1 {
			keep[index] = "yearly"
			count++
		}
	}
}

func markMonthlyBackups(backups []BackupInfo, limit int, keep map[int]string) {
	count := 0
	for index, backup := range backups {
		if _, retained := keep[index]; retained {
			continue
		}
		date, ok := backupFilenameDate(backup.Filename)
		if limit > 0 && count < limit && ok && date.Day() == 1 {
			keep[index] = "monthly"
			count++
		}
	}
}

func markWeeklyBackups(backups []BackupInfo, limit int, keep map[int]string) {
	count := 0
	for index, backup := range backups {
		if _, retained := keep[index]; retained {
			continue
		}
		date, ok := backupFilenameDate(backup.Filename)
		if limit > 0 && count < limit && ok && date.Weekday() == time.Sunday {
			keep[index] = "weekly"
			count++
		}
	}
}

func markDailyBackups(total, limit int, keep map[int]string) {
	count := 0
	for index := 0; index < total; index++ {
		if _, retained := keep[index]; retained {
			continue
		}
		if count < limit {
			keep[index] = "daily"
			count++
		}
	}
}

func (m *MaintenanceManager) deleteUnretainedBackups(backups []BackupInfo, keep map[int]string, protected map[string]bool) []string {
	var deleted []string
	for index, backup := range backups {
		if _, retained := keep[index]; retained || protected[backup.Filename] {
			continue
		}
		if isRollingIncremental(backup.Filename) {
			continue
		}
		if err := os.Remove(backup.Path); err != nil {
			fmt.Printf("Warning: failed to delete old backup %s: %v\n", backup.Filename, err)
			continue
		}
		fmt.Printf("Deleted old backup: %s\n", backup.Filename)
		deleted = append(deleted, backup.Filename)
	}
	return deleted
}

func isRollingIncremental(filename string) bool {
	return filename == projectpath.ProjectName+"-daily.tar.gz" || filename == projectpath.ProjectName+"-daily.tar.gz.enc" ||
		filename == projectpath.ProjectName+"-hourly.tar.gz" || filename == projectpath.ProjectName+"-hourly.tar.gz.enc"
}

func isManagedBackupArchive(filename string) bool {
	if isRollingIncremental(filename) {
		return true
	}
	return strings.HasPrefix(filename, projectpath.ProjectName+"_backup_") &&
		(strings.HasSuffix(filename, ".tar.gz") || strings.HasSuffix(filename, ".tar.gz.enc"))
}

func protectedBackupBases(backups []BackupInfo) map[string]bool {
	protected := make(map[string]bool)
	for _, backup := range backups {
		if !isRollingIncremental(backup.Filename) {
			continue
		}
		data, err := os.ReadFile(backup.Path)
		if err != nil {
			continue
		}
		base := ""
		if strings.HasSuffix(backup.Filename, ".enc") {
			base, err = backupHeaderBaseName(data)
		} else {
			var manifest BackupManifest
			manifest, err = parseBackupManifest(data)
			if err == nil {
				base = manifest.BaseBackup
			}
		}
		if err == nil && base != "" && filepath.Base(base) == base && !strings.ContainsAny(base, `/\\`) {
			protected[base] = true
		}
	}
	return protected
}

// parseSizeString parses a max_total_size value per AI.md PART 21. Accepted forms:
//   - percentage: "10%" (percentage of total disk size for the backup dir's filesystem)
//   - suffixed size: "50G", "50GB", "500M", "500MB", "1T", "1TB" (case-insensitive)
//   - bare bytes: "1048576"
//   - "" or "0" disables the cap (returns 0, false, nil)
func (m *MaintenanceManager) parseSizeString(s, path string) (bytesLimit uint64, enabled bool, err error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, false, nil
	}

	if strings.HasSuffix(s, "%") {
		pctStr := strings.TrimSuffix(s, "%")
		pct, err := strconv.ParseFloat(pctStr, 64)
		if err != nil {
			return 0, false, fmt.Errorf("invalid percentage %q: %w", s, err)
		}
		total, _, err := diskSpace(path)
		if err != nil {
			return 0, false, fmt.Errorf("failed to determine disk size: %w", err)
		}
		return uint64(pct / 100 * float64(total)), true, nil
	}

	upper := strings.ToUpper(s)
	multipliers := []struct {
		suffixes []string
		mult     uint64
	}{
		{[]string{"TB", "T"}, 1024 * 1024 * 1024 * 1024},
		{[]string{"GB", "G"}, 1024 * 1024 * 1024},
		{[]string{"MB", "M"}, 1024 * 1024},
		{[]string{"KB", "K"}, 1024},
	}
	for _, m := range multipliers {
		for _, suf := range m.suffixes {
			if strings.HasSuffix(upper, suf) {
				numStr := strings.TrimSpace(upper[:len(upper)-len(suf)])
				n, err := strconv.ParseFloat(numStr, 64)
				if err != nil {
					return 0, false, fmt.Errorf("invalid size %q: %w", s, err)
				}
				return uint64(n * float64(m.mult)), true, nil
			}
		}
	}

	// Bare bytes
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("invalid size %q: %w", s, err)
	}
	return n, true, nil
}

// enforceMaxTotalSize deletes oldest unprotected full/manual backups toward the configured target.
func (m *MaintenanceManager) enforceMaxTotalSize(maxTotalSize string, protectedArgs ...interface{}) error {
	protected := map[string]bool{}
	directory := ""
	if len(protectedArgs) > 0 {
		if value, ok := protectedArgs[0].(map[string]bool); ok && value != nil {
			protected = value
		}
	}
	if len(protectedArgs) > 1 {
		if value, ok := protectedArgs[1].(string); ok {
			directory = value
		}
	}
	if directory == "" {
		directory = m.resolvedPrimaryBackupDir()
	}
	limit, enabled, err := m.parseSizeString(maxTotalSize, directory)
	if err != nil || !enabled || limit == 0 {
		return err
	}
	backups, err := m.ListBackups()
	if err != nil {
		return err
	}
	filtered := backups[:0]
	for _, backup := range backups {
		if sameBackupDirectory(filepath.Dir(backup.Path), directory) {
			filtered = append(filtered, backup)
		}
	}
	backups = filtered
	if uint64(backupTotalSize(backups)) <= limit {
		return nil
	}
	deleted := m.deleteBackupsToSizeLimit(backups, protected, limit)
	if len(deleted) > 0 {
		m.audit("backup.retention_cleanup", "success", map[string]interface{}{
			"deleted_files": deleted, "reason": "max_total_size_target", "remaining": len(backups) - len(deleted),
		})
	}
	return m.warnIfProtectedBackupsExceedLimit(protected, limit)
}

func backupTotalSize(backups []BackupInfo) int64 {
	var total int64
	for _, backup := range backups {
		total += backup.Size
	}
	return total
}

func (m *MaintenanceManager) deleteBackupsToSizeLimit(backups []BackupInfo, protected map[string]bool, limit uint64) []string {
	sort.Slice(backups, func(i, j int) bool { return backupInfoNewer(backups[j], backups[i]) })
	var total int64
	for _, backup := range backups {
		total += backup.Size
	}
	var deleted []string
	for _, backup := range backups {
		if uint64(total) <= limit {
			break
		}
		if isRollingIncremental(backup.Filename) || protected[backup.Filename] {
			continue
		}
		if err := os.Remove(backup.Path); err != nil {
			fmt.Printf("Warning: failed to delete old backup %s: %v\n", backup.Filename, err)
			continue
		}
		fmt.Printf("Deleted old backup (max_total_size target): %s\n", backup.Filename)
		deleted = append(deleted, backup.Filename)
		total -= backup.Size
	}
	return deleted
}

func (m *MaintenanceManager) warnIfProtectedBackupsExceedLimit(protected map[string]bool, limit uint64) error {
	remaining, err := m.ListBackups()
	if err != nil {
		return err
	}
	var protectedSize int64
	for _, backup := range remaining {
		if isRollingIncremental(backup.Filename) || protected[backup.Filename] {
			protectedSize += backup.Size
		}
	}
	if uint64(protectedSize) <= limit {
		return nil
	}
	fields := map[string]interface{}{"protected_bytes": protectedSize, "target_bytes": limit}
	if m.logger != nil {
		m.logger.Warn("backup.cap_exceeded_protected_restore_set", fields)
	} else {
		fmt.Printf("WARN backup.cap_exceeded_protected_restore_set: protected_bytes=%d target_bytes=%d\n", protectedSize, limit)
	}
	return nil
}

func (m *MaintenanceManager) Restore(backupFile string) error {
	return m.RestoreWithPassword(backupFile, "")
}

// RestoreWithPassword restores from a backup file with optional decryption
func (m *MaintenanceManager) RestoreWithPassword(backupFile, password string) (retErr error) {
	return m.withMaintenanceOperation(func() error {
		return m.restoreWithPassword(backupFile, password)
	})
}

func (m *MaintenanceManager) restoreWithPassword(backupFile, password string) (retErr error) {
	if password != strings.TrimSpace(password) {
		return ErrBackupPasswordWhitespace
	}
	if backupFile == "" {
		var err error
		backupFile, err = m.latestSnapshotBackup()
		if err != nil {
			return err
		}
	}
	data, headerBase, err := m.readRestoreBackup(backupFile, password)
	if err != nil {
		return err
	}
	tempDir, err := m.newBackupTempDir("restore")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(tempDir); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("remove expanded restore temporary directory: %w", err))
		}
	}()
	entry, err := m.prepareRestoreArchive(backupFile, password, data, headerBase, tempDir)
	if err != nil {
		return err
	}
	return m.applyRestoreArchive(backupFile, tempDir, entry)
}

func (m *MaintenanceManager) readRestoreBackup(backupFile, password string) ([]byte, string, error) {
	if m.limits.MaxArchiveBytes == 0 {
		m.limits = DefaultRestoreLimits()
	}
	archiveFile, err := os.Open(backupFile)
	if err != nil {
		return nil, "", fmt.Errorf("failed to read backup file: %w", err)
	}
	info, err := archiveFile.Stat()
	if err != nil {
		return nil, "", errors.Join(fmt.Errorf("inspect backup file: %w", err), archiveFile.Close())
	}
	if info.Size() < 0 || uint64(info.Size()) > m.limits.MaxArchiveBytes {
		return nil, "", errors.Join(fmt.Errorf("backup archive exceeds configured maximum of %d bytes", m.limits.MaxArchiveBytes), archiveFile.Close())
	}
	data, err := io.ReadAll(io.LimitReader(archiveFile, int64(m.limits.MaxArchiveBytes)+1))
	if err != nil {
		return nil, "", errors.Join(fmt.Errorf("failed to read backup file: %w", err), archiveFile.Close())
	}
	if err := archiveFile.Close(); err != nil {
		return nil, "", fmt.Errorf("close backup file: %w", err)
	}
	if uint64(len(data)) > m.limits.MaxArchiveBytes {
		return nil, "", fmt.Errorf("backup archive exceeds configured maximum of %d bytes", m.limits.MaxArchiveBytes)
	}
	return m.decryptRestoreBackup(data, backupFile, password)
}

func (m *MaintenanceManager) decryptRestoreBackup(data []byte, backupFile, password string) ([]byte, string, error) {
	headerBase := ""
	if strings.HasSuffix(backupFile, ".enc") || password != "" {
		if password == "" {
			return nil, "", fmt.Errorf("backup is encrypted, password required")
		}
		var err error
		headerBase, err = backupHeaderBaseName(data)
		if err != nil {
			return nil, "", fmt.Errorf("failed to decrypt backup: %w", err)
		}
		data, err = m.decryptBackup(data, password)
		if err != nil {
			return nil, "", fmt.Errorf("failed to decrypt backup: %w", err)
		}
	}
	if uint64(len(data)) > m.limits.MaxArchiveBytes {
		return nil, "", fmt.Errorf("decrypted backup archive exceeds configured maximum of %d bytes", m.limits.MaxArchiveBytes)
	}
	return data, headerBase, nil
}

func (m *MaintenanceManager) prepareRestoreArchive(backupFile, password string, data []byte, headerBase, tempDir string) (*restoreArchive, error) {
	entry, err := loadRestoreArchiveToTemp(data, tempDir, m.limits)
	if err != nil {
		return nil, err
	}
	if entry.manifest.Version == "" {
		return nil, fmt.Errorf("invalid backup: manifest.json missing or has empty version")
	}
	if err := validateBackupManifest(entry.manifest, entry.records); err != nil {
		return nil, err
	}
	if entry.manifest.Type == "incremental" {
		if headerBase != "" && headerBase != entry.manifest.BaseBackup {
			return nil, fmt.Errorf("ERR_BASE_CORRUPT: encrypted header and manifest name different base backups")
		}
		if err := m.combineIncrementalRestore(backupFile, password, tempDir, entry); err != nil {
			return nil, err
		}
	}
	if entry.manifest.AppVersion != "" && entry.manifest.AppVersion != m.version {
		fmt.Printf("Warning: backup was created by app version %s, current version is %s\n", entry.manifest.AppVersion, m.version)
	}
	return entry, nil
}

func (m *MaintenanceManager) applyRestoreArchive(backupFile, tempDir string, entry *restoreArchive) error {
	files, err := restoreExternalSSLFiles(entry.files, filepath.Join(m.paths.Config, "ssl"))
	if err != nil {
		return fmt.Errorf("prepare external SSL files for restore: %w", err)
	}
	restoreFiles, applySecrets, err := m.prepareRestoredSecrets(files, tempDir, entry.manifest)
	if err != nil {
		return fmt.Errorf("prepare application secrets for restore: %w", err)
	}
	if err := restoreFilesAtomically(restoreFiles, map[string]string{
		"config": m.paths.Config,
		"data":   m.paths.Data,
		"ssl":    m.paths.SSL,
	}); err != nil {
		return fmt.Errorf("restore files: %w", err)
	}
	if err := applySecrets(); err != nil {
		m.audit("backup.restore_failed", "failure", map[string]interface{}{"filename": filepath.Base(backupFile)})
		return fmt.Errorf("restore application secrets: %w", err)
	}
	m.audit("backup.restored", "success", map[string]interface{}{"filename": filepath.Base(backupFile)})
	fmt.Printf("Restored from: %s\n", backupFile)
	return nil
}

func ensureRestorePathHasNoSymlinks(root, target string) error {
	root = filepath.Clean(root)
	target = filepath.Clean(target)
	relative, err := filepath.Rel(root, target)
	if err != nil {
		return fmt.Errorf("cannot resolve restore target: %w", err)
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return fmt.Errorf("restore target escapes its root")
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve restore root %q: %w", root, err)
	}

	current := resolvedRoot
	for _, component := range append([]string{"."}, strings.Split(relative, string(filepath.Separator))...) {
		if component != "." {
			current = filepath.Join(current, component)
		}
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect restore path %q: %w", current, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("restore path %q traverses a symbolic link", current)
		}
	}
	return nil
}

// restoreFileEntry is a validated tar entry staged for Phase 2 extraction.
type restoreFileEntry struct {
	name        string
	isDir       bool
	mode        int64
	content     []byte
	contentPath string
}

// validateArchiveEntryName rejects tar entry names that are absolute, contain a
// ".." traversal element, or use backslash separators (a Windows traversal
// vector that path.Clean on Linux would not strip). Called while parsing, before
// any entry is buffered, so a malicious archive never reaches the filesystem.
func validateArchiveEntryName(name string) error {
	if name == "" {
		return errors.New("empty entry name")
	}
	if strings.ContainsRune(name, '\x00') {
		return errors.New("entry name contains a null byte")
	}
	if len(name) >= 2 && ((name[0] >= 'a' && name[0] <= 'z') || (name[0] >= 'A' && name[0] <= 'Z')) && name[1] == ':' {
		return errors.New("entry name contains a drive-letter path")
	}
	if strings.Contains(name, `\`) {
		return errors.New("entry name contains a backslash separator")
	}
	if path.IsAbs(name) || filepath.IsAbs(name) {
		return errors.New("entry name is absolute")
	}
	if volume := filepath.VolumeName(name); volume != "" {
		return errors.New("entry name carries a volume name")
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == ".." {
			return errors.New("entry name contains a parent-directory reference")
		}
	}
	return nil
}

// resolveRestoreTarget joins an archive entry name onto its extraction root and
// re-checks that the result stays inside that root. This is defense in depth
// behind validateArchiveEntryName: it holds even if a new entry name form is
// introduced upstream.
func resolveRestoreTarget(root, entryName string) (string, error) {
	cleanRoot := filepath.Clean(root)
	target := filepath.Clean(filepath.Join(cleanRoot, entryName))
	rel, err := filepath.Rel(cleanRoot, target)
	if err != nil {
		return "", fmt.Errorf("cannot resolve %q under %q: %w", entryName, root, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("entry %q escapes %q", entryName, root)
	}
	return target, nil
}

// restoreArchive holds a parsed, validated backup archive prior to extraction.
type restoreArchive struct {
	manifest    BackupManifest
	files       []restoreFileEntry
	contentHash hash.Hash
	records     []BackupFile
}

type restoreEntryStore func(header *tar.Header, content io.Reader) (restoreFileEntry, error)

// loadRestoreArchive reads archive contents into memory for unit tests and callers
// that need the parsed entry data directly.
func loadRestoreArchive(data []byte) (*restoreArchive, error) {
	return loadRestoreArchiveWithStore(data, func(header *tar.Header, source io.Reader) (restoreFileEntry, error) {
		content, err := io.ReadAll(source)
		if err != nil {
			return restoreFileEntry{}, err
		}
		return restoreFileEntry{name: header.Name, mode: header.Mode, content: content}, nil
	})
}

// loadRestoreArchiveToTemp streams regular file contents to private files so
// production restores do not retain expanded archive data in memory.
func loadRestoreArchiveToTemp(data []byte, tempDir string, configured ...RestoreLimits) (archive *restoreArchive, retErr error) {
	limits := DefaultRestoreLimits()
	if len(configured) > 0 {
		limits = configured[0]
	}
	var stagedFiles []string
	defer func() {
		if retErr == nil {
			return
		}
		for _, stagedPath := range stagedFiles {
			if err := os.Remove(stagedPath); err != nil && !os.IsNotExist(err) {
				retErr = errors.Join(retErr, fmt.Errorf("remove partial restore entry: %w", err))
			}
		}
	}()
	return loadRestoreArchiveWithStore(data, func(header *tar.Header, source io.Reader) (restoreFileEntry, error) {
		file, err := os.CreateTemp(tempDir, "entry-")
		if err != nil {
			return restoreFileEntry{}, fmt.Errorf("create temporary entry for %s: %w", header.Name, err)
		}
		path := file.Name()
		stagedFiles = append(stagedFiles, path)
		if _, err := io.Copy(file, source); err != nil {
			return restoreFileEntry{}, errors.Join(fmt.Errorf("write temporary entry for %s: %w", header.Name, err), file.Close())
		}
		if err := file.Sync(); err != nil {
			return restoreFileEntry{}, errors.Join(fmt.Errorf("sync temporary entry for %s: %w", header.Name, err), file.Close())
		}
		if err := file.Close(); err != nil {
			return restoreFileEntry{}, fmt.Errorf("close temporary entry for %s: %w", header.Name, err)
		}
		return restoreFileEntry{name: header.Name, mode: header.Mode, contentPath: path}, nil
	}, limits)
}

// loadRestoreArchiveWithStore validates a decrypted archive and recomputes the
// content-addressable hash used by BackupWithOptions (name+NUL+content+NUL per
// regular file, in tar order) before returning parsed manifest and file data.
func loadRestoreArchiveWithStore(data []byte, store restoreEntryStore, configured ...RestoreLimits) (result *restoreArchive, retErr error) {
	limits := DefaultRestoreLimits()
	if len(configured) > 0 {
		limits = configured[0]
	}
	expandedLimit, err := validateRestoreArchiveLimits(data, limits)
	if err != nil {
		return nil, err
	}
	gzReader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to read gzip: %w", err)
	}
	defer func() {
		if err := gzReader.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close restore gzip reader: %w", err))
		}
	}()
	limitedReader := &restoreExpandedLimitReader{reader: gzReader, limit: expandedLimit}
	archive := &restoreArchive{contentHash: sha256.New()}
	if err := parseRestoreTarEntries(tar.NewReader(limitedReader), limitedReader, store, limits, archive); err != nil {
		return nil, err
	}
	if limitedReader.exceeded {
		return nil, fmt.Errorf("restore archive exceeds max_expanded_size")
	}
	return archive, nil
}

func validateRestoreArchiveLimits(data []byte, limits RestoreLimits) (uint64, error) {
	if limits.MaxArchiveBytes == 0 || limits.MaxExpandedBytes == 0 || limits.MaxFiles < 1 || limits.MaxPathLength < 1 {
		return 0, fmt.Errorf("restore limits must all be positive")
	}
	if uint64(len(data)) > limits.MaxArchiveBytes {
		return 0, fmt.Errorf("restore archive exceeds max_archive_size of %d bytes", limits.MaxArchiveBytes)
	}
	if limits.MaxExpandedBytes >= uint64(^uint64(0)>>1) {
		return 0, fmt.Errorf("configured restore expanded limit is too large")
	}
	return limits.MaxExpandedBytes, nil
}

type restoreArchiveParseState struct {
	manifestSeen       bool
	fileCount          int
	advertisedExpanded uint64
}

func parseRestoreTarEntries(reader *tar.Reader, limited *restoreExpandedLimitReader, store restoreEntryStore, limits RestoreLimits, archive *restoreArchive) error {
	state := restoreArchiveParseState{}
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to read tar: %w", err)
		}
		if err := processRestoreTarEntry(header, reader, store, limits, archive, &state); err != nil {
			return err
		}
		if limited.exceeded {
			return fmt.Errorf("restore archive exceeds max_expanded_size")
		}
	}
}

func processRestoreTarEntry(header *tar.Header, reader *tar.Reader, store restoreEntryStore, limits RestoreLimits, archive *restoreArchive, state *restoreArchiveParseState) error {
	if err := validateRestoreTarEntry(header, limits, state); err != nil {
		return err
	}
	if header.Name == "manifest.json" {
		return readRestoreManifest(reader, archive, state)
	}
	if !isRelevantRestoreEntry(header.Name) {
		return nil
	}
	if header.Typeflag == tar.TypeDir {
		archive.files = append(archive.files, restoreFileEntry{name: header.Name, isDir: true, mode: header.Mode})
		return nil
	}
	return storeRestoreArchiveFile(header, reader, store, archive)
}

func validateRestoreTarEntry(header *tar.Header, limits RestoreLimits, state *restoreArchiveParseState) error {
	if err := validateArchiveEntryName(header.Name); err != nil {
		return fmt.Errorf("invalid backup entry %q: %w", header.Name, err)
	}
	if len(header.Name) > limits.MaxPathLength {
		return fmt.Errorf("restore entry path exceeds max_path_length of %d bytes", limits.MaxPathLength)
	}
	if header.Mode&0o6000 != 0 {
		return fmt.Errorf("backup entry %q has setuid or setgid permission bits", header.Name)
	}
	if header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeReg {
		return fmt.Errorf("backup entry %q uses an unsupported special file type", header.Name)
	}
	state.fileCount++
	if state.fileCount > limits.MaxFiles {
		return fmt.Errorf("restore archive exceeds max_files of %d", limits.MaxFiles)
	}
	if header.Typeflag == tar.TypeReg {
		if header.Size < 0 {
			return fmt.Errorf("restore entry %q has a negative size", header.Name)
		}
		entrySize := uint64(header.Size)
		if entrySize > limits.MaxExpandedBytes-state.advertisedExpanded {
			return fmt.Errorf("restore archive exceeds max_expanded_size")
		}
		state.advertisedExpanded += entrySize
	}
	return nil
}

func readRestoreManifest(reader *tar.Reader, archive *restoreArchive, state *restoreArchiveParseState) error {
	if state.manifestSeen {
		return fmt.Errorf("backup contains multiple manifest.json entries")
	}
	state.manifestSeen = true
	manifestData, err := io.ReadAll(reader)
	if err != nil {
		return fmt.Errorf("failed to read manifest: %w", err)
	}
	if err := json.Unmarshal(manifestData, &archive.manifest); err != nil {
		return fmt.Errorf("failed to parse manifest: %w", err)
	}
	return nil
}

func isRelevantRestoreEntry(name string) bool {
	return name == "app_secrets.json" || strings.HasPrefix(name, "config/") ||
		strings.HasPrefix(name, "data/") || strings.HasPrefix(name, "ssl/") ||
		name == "ssl-external/cert.pem" || name == "ssl-external/key.pem"
}

func storeRestoreArchiveFile(header *tar.Header, reader *tar.Reader, store restoreEntryStore, archive *restoreArchive) error {
	_, _ = archive.contentHash.Write([]byte(header.Name))
	_, _ = archive.contentHash.Write([]byte{0})
	fileHasher := sha256.New()
	entry, err := store(header, io.TeeReader(reader, io.MultiWriter(archive.contentHash, fileHasher)))
	if err != nil {
		return fmt.Errorf("read file %s: %w", header.Name, err)
	}
	_, _ = archive.contentHash.Write([]byte{0})
	archive.records = append(archive.records, BackupFile{
		Path: header.Name, Size: header.Size, MTime: header.ModTime.Unix(), SHA256: hex.EncodeToString(fileHasher.Sum(nil)),
	})
	archive.files = append(archive.files, entry)
	return nil
}

type restoreExpandedLimitReader struct {
	reader   io.Reader
	limit    uint64
	read     uint64
	exceeded bool
}

func (r *restoreExpandedLimitReader) Read(p []byte) (int, error) {
	remaining := r.limit - r.read
	if remaining == 0 {
		var probe [1]byte
		n, err := r.reader.Read(probe[:])
		if n > 0 {
			r.exceeded = true
			return 0, fmt.Errorf("restore archive expansion limit exceeded")
		}
		return 0, err
	}
	if uint64(len(p)) > remaining {
		p = p[:int(remaining)]
	}
	n, err := r.reader.Read(p)
	r.read += uint64(n)
	return n, err
}

const updateHTTPTimeout = 30 * time.Second

func updateContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, updateHTTPTimeout)
}

// CheckUpdate checks for available updates with a bounded request lifetime.
func (m *MaintenanceManager) CheckUpdate() (*UpdateInfo, error) {
	return m.CheckUpdateContext(context.Background())
}

// CheckUpdateContext checks the configured release channel using the caller's
// cancellation signal and a bounded HTTP timeout.
func (m *MaintenanceManager) CheckUpdateContext(parent context.Context) (*UpdateInfo, error) {
	return m.CheckUpdateContextWithDefer(parent, 0)
}

// CheckUpdateContextWithDefer checks the newest eligible release. Deferral is
// applied only to scheduled stable and beta channel checks.
func (m *MaintenanceManager) CheckUpdateContextWithDefer(parent context.Context, deferDays int) (*UpdateInfo, error) {
	ctx, cancel := updateContext(parent)
	defer cancel()
	return m.checkUpdate(ctx, deferDays)
}

func (m *MaintenanceManager) checkUpdate(ctx context.Context, deferDays int) (*UpdateInfo, error) {
	branch := m.GetUpdateBranch()
	currentVersion := normalizeReleaseTag(m.version)
	releases, err := m.fetchAllReleasesContext(ctx)
	if err != nil {
		return nil, err
	}
	currentPublishedAt, hasCurrentRelease := currentReleasePublishedAt(releases, currentVersion)
	if deferDays > 0 && branch != "devel" {
		cutoff := time.Now().UTC().AddDate(0, 0, -deferDays)
		eligible := make([]GitHubRelease, 0, len(releases))
		for _, candidate := range releases {
			if !candidate.PublishedAt.IsZero() && !candidate.PublishedAt.After(cutoff) {
				eligible = append(eligible, candidate)
			}
		}
		releases = eligible
	}
	release := selectLatestRelease(branch, releases)
	if release == nil {
		return &UpdateInfo{CurrentVersion: currentVersion, LatestVersion: currentVersion}, nil
	}
	latestVersion := normalizeReleaseTag(release.TagName)

	info := &UpdateInfo{
		CurrentVersion:  currentVersion,
		LatestVersion:   latestVersion,
		UpdateAvailable: isNewerRelease(latestVersion, currentVersion, release.PublishedAt, currentPublishedAt, hasCurrentRelease, m.buildEpoch),
		ReleaseURL:      release.HTMLURL,
		ReleaseNotes:    release.Body,
		PublishedAt:     release.PublishedAt,
	}
	if !info.UpdateAvailable {
		info.LatestVersion = currentVersion
	}
	// Find download URL for current platform
	platform := fmt.Sprintf("%s_%s", runtime.GOOS, runtime.GOARCH)
	for _, asset := range release.Assets {
		if strings.Contains(strings.ToLower(asset.Name), strings.ToLower(platform)) {
			info.DownloadURL = asset.BrowserDownloadURL
			break
		}
	}

	return info, nil
}

// SetBuildEpoch provides the current binary's embedded build time for devel
// channel comparisons.
func (m *MaintenanceManager) SetBuildEpoch(buildEpoch int64) {
	m.buildEpoch = buildEpoch
}

// fetchLatestRelease fetches the latest stable release
func (m *MaintenanceManager) fetchLatestRelease() (*GitHubRelease, error) {
	ctx, cancel := updateContext(context.Background())
	defer cancel()
	return m.fetchLatestReleaseContext(ctx)
}

func (m *MaintenanceManager) fetchLatestReleaseContext(ctx context.Context) (*GitHubRelease, error) {
	releases, err := m.fetchAllReleasesContext(ctx)
	if err != nil {
		return nil, err
	}
	return selectLatestRelease("stable", releases), nil
}

// matchesBranch implements cumulative update channels per AI.md PART 22: each
// channel also accepts every release from all more-stable channels. Stable
// matches every channel; beta = {stable, beta}; devel = {stable, beta, devel}.
func matchesBranch(r GitHubRelease, branch string) bool {
	tag := normalizeReleaseTag(r.TagName)
	if !r.Prerelease {
		return isStableVersion(tag)
	}
	isBeta := isBetaVersion(tag)
	isDevel := r.TagName == "devel"
	switch branch {
	case "beta":
		return isBeta
	case "devel":
		return isBeta || isDevel
	default:
		return false
	}
}

func normalizeReleaseTag(tag string) string {
	tag = strings.TrimSpace(tag)
	if len(tag) > 0 && (tag[0] == 'v' || tag[0] == 'V') {
		return tag[1:]
	}
	return tag
}

// fetchLatestBetaRelease returns the highest stable or beta candidate by the
// PART 22 version and publication-time ordering.
func (m *MaintenanceManager) fetchLatestBetaRelease() (*GitHubRelease, error) {
	ctx, cancel := updateContext(context.Background())
	defer cancel()
	return m.fetchLatestBetaReleaseContext(ctx)
}

func (m *MaintenanceManager) fetchLatestBetaReleaseContext(ctx context.Context) (*GitHubRelease, error) {
	releases, err := m.fetchAllReleasesContext(ctx)
	if err != nil {
		return nil, err
	}

	return selectLatestRelease("beta", releases), nil
}

// fetchLatestDevelRelease returns the eligible release with the newest
// published_at timestamp.
func (m *MaintenanceManager) fetchLatestDevelRelease() (*GitHubRelease, error) {
	ctx, cancel := updateContext(context.Background())
	defer cancel()
	return m.fetchLatestDevelReleaseContext(ctx)
}

func (m *MaintenanceManager) fetchLatestDevelReleaseContext(ctx context.Context) (*GitHubRelease, error) {
	releases, err := m.fetchAllReleasesContext(ctx)
	if err != nil {
		return nil, err
	}

	return selectLatestRelease("devel", releases), nil
}

func selectLatestRelease(branch string, releases []GitHubRelease) *GitHubRelease {
	switch branch {
	case "beta":
		return selectLatestBetaRelease(releases)
	case "devel":
		return selectLatestDevelReleaseFromList(releases)
	default:
		return selectLatestStableRelease(releases)
	}
}

func selectLatestBetaRelease(releases []GitHubRelease) *GitHubRelease {
	var stable, beta *GitHubRelease
	for i := range releases {
		release := &releases[i]
		switch {
		case matchesBranch(*release, "stable"):
			if stable == nil || compareVersions(normalizeReleaseTag(release.TagName), normalizeReleaseTag(stable.TagName)) > 0 {
				stable = release
			}
		case isBetaVersion(normalizeReleaseTag(release.TagName)) && release.Prerelease:
			if beta == nil || compareBetaReleases(*release, *beta) > 0 {
				beta = release
			}
		}
	}
	if stable == nil || beta != nil && beta.PublishedAt.After(stable.PublishedAt) {
		return beta
	}
	return stable
}

func compareBetaReleases(a, b GitHubRelease) int {
	aTag, bTag := normalizeReleaseTag(a.TagName), normalizeReleaseTag(b.TagName)
	aTimestamp, bTimestamp := isTimestampBetaVersion(aTag), isTimestampBetaVersion(bTag)
	if aTimestamp && bTimestamp || !aTimestamp && !bTimestamp {
		return compareVersions(aTag, bTag)
	}
	if a.PublishedAt.After(b.PublishedAt) {
		return 1
	}
	if a.PublishedAt.Before(b.PublishedAt) {
		return -1
	}
	return 0
}

func selectLatestDevelReleaseFromList(releases []GitHubRelease) *GitHubRelease {
	var latest *GitHubRelease
	for i := range releases {
		release := &releases[i]
		if !matchesBranch(*release, "devel") {
			continue
		}
		if latest == nil || release.PublishedAt.After(latest.PublishedAt) ||
			(release.PublishedAt.Equal(latest.PublishedAt) && releaseTiePriority(*release) > releaseTiePriority(*latest)) {
			latest = release
		}
	}
	return latest
}

func selectLatestStableRelease(releases []GitHubRelease) *GitHubRelease {
	var latest *GitHubRelease
	for i := range releases {
		release := &releases[i]
		if !matchesBranch(*release, "stable") {
			continue
		}
		if latest == nil || compareVersions(normalizeReleaseTag(release.TagName), normalizeReleaseTag(latest.TagName)) > 0 {
			latest = release
		}
	}
	return latest
}

func releaseTiePriority(release GitHubRelease) int {
	if matchesBranch(release, "stable") {
		return 2
	}
	if isBetaVersion(normalizeReleaseTag(release.TagName)) {
		return 1
	}
	return 0
}

func findReleaseByTag(releases []GitHubRelease, tag string) (*GitHubRelease, bool) {
	tag = normalizeReleaseTag(tag)
	for i := range releases {
		if normalizeReleaseTag(releases[i].TagName) == tag {
			return &releases[i], true
		}
	}
	return nil, false
}

func currentReleasePublishedAt(releases []GitHubRelease, version string) (time.Time, bool) {
	release, ok := findReleaseByTag(releases, version)
	if !ok {
		return time.Time{}, false
	}
	return release.PublishedAt, true
}

// fetchAllReleases fetches all releases (sorted by date, newest first)
func (m *MaintenanceManager) fetchAllReleases() ([]GitHubRelease, error) {
	ctx, cancel := updateContext(context.Background())
	defer cancel()
	return m.fetchAllReleasesContext(ctx)
}

func (m *MaintenanceManager) fetchAllReleasesContext(ctx context.Context) ([]GitHubRelease, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/apimgr/vidveil/releases?per_page=50", nil)
	if err != nil {
		return nil, fmt.Errorf("create release-list request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch releases: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return []GitHubRelease{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub API returned status %d", resp.StatusCode)
	}

	var releases []GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, fmt.Errorf("failed to parse releases: %w", err)
	}

	return releases, nil
}

// verifyUpdateChecksum fetches the release's sha256.txt asset (a sibling of
// the binary asset in the same release directory) and verifies that data
// matches the entry for this binary. Per AI.md PART 22 the source of truth is
// the sha256.txt asset, NOT a per-file .sha256 sidecar. Each line is
// "{sha256}  {filename}". A missing sha256.txt (404) is a hard failure — we
// refuse to install an unverified binary. The download URL must use HTTPS to
// prevent MITM substitution.
func verifyUpdateChecksum(downloadURL string, data []byte) error {
	ctx, cancel := updateContext(context.Background())
	defer cancel()
	return verifyUpdateChecksumContext(ctx, downloadURL, data)
}

func verifyUpdateChecksumContext(ctx context.Context, downloadURL string, data []byte) error {
	if !strings.HasPrefix(downloadURL, "https://") {
		return fmt.Errorf("refusing update: download URL must use HTTPS, got %q", downloadURL)
	}
	assetName, checksumsURL, err := checksumAssetURLs(downloadURL)
	if err != nil {
		return err
	}
	body, err := fetchUpdateChecksums(ctx, checksumsURL)
	if err != nil {
		return err
	}
	return compareUpdateChecksum(assetName, body, data)
}

func checksumAssetURLs(downloadURL string) (string, string, error) {
	slash := strings.LastIndex(downloadURL, "/")
	if slash < 0 {
		return "", "", fmt.Errorf("malformed download URL: %q", downloadURL)
	}
	return downloadURL[slash+1:], downloadURL[:slash+1] + "sha256.txt", nil
}

func fetchUpdateChecksums(ctx context.Context, checksumsURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create checksum request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("checksum fetch failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("sha256.txt not published at %s; refusing to install unverified binary", checksumsURL)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("checksum endpoint returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read sha256.txt: %w", err)
	}
	return body, nil
}

func compareUpdateChecksum(assetName string, body, data []byte) error {
	var expectedHex string
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == assetName {
			expectedHex = fields[0]
			break
		}
	}
	if expectedHex == "" {
		return fmt.Errorf("no checksum entry for %s in sha256.txt", assetName)
	}
	actualSum := sha256.Sum256(data)
	actualHex := hex.EncodeToString(actualSum[:])
	if !strings.EqualFold(expectedHex, actualHex) {
		return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", assetName, expectedHex, actualHex)
	}
	return nil
}

func (m *MaintenanceManager) ApplyUpdate(downloadURL string) error {
	return m.ApplyUpdateContext(context.Background(), downloadURL)
}

// ApplyUpdateContext downloads and verifies an update with caller cancellation
// and a bounded timeout before replacing the running executable.
func (m *MaintenanceManager) ApplyUpdateContext(parent context.Context, downloadURL string) error {
	ctx, cancel := updateContext(parent)
	defer cancel()
	return m.applyUpdate(ctx, downloadURL)
}

type updateRollbackMetadata struct {
	Version  string `json:"version"`
	GOOS     string `json:"goos"`
	GOARCH   string `json:"goarch"`
	OwnerUID uint32 `json:"owner_uid"`
	Mode     uint32 `json:"mode"`
	SHA256   string `json:"sha256"`
}

// StageUpdateContext downloads and verifies a release into {data_dir}/update.
// The privileged startup path independently resolves the release and verifies
// the staged bytes again before replacing the installed executable.
func (m *MaintenanceManager) StageUpdateContext(parent context.Context, version, downloadURL string) error {
	ctx, cancel := updateContext(parent)
	defer cancel()
	if err := validateStageUpdateRequest(version, downloadURL); err != nil {
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable before staging update: %w", err)
	}
	if err := ensureNoPendingStage(executable); err != nil {
		return err
	}
	data, err := downloadStagedUpdate(ctx, downloadURL)
	if err != nil {
		return err
	}
	if err := persistStagedUpdate(m.paths.Data, version, data); err != nil {
		return err
	}
	m.audit("update.staged", "success", map[string]interface{}{"version": normalizeReleaseTag(version)})
	return nil
}

func validateStageUpdateRequest(version, downloadURL string) error {
	version = normalizeReleaseTag(version)
	if !validStagedUpdateVersion(version) || downloadURL == "" || !strings.HasPrefix(downloadURL, "https://") {
		return fmt.Errorf("invalid staged update release metadata")
	}
	return nil
}

func ensureNoPendingStage(executable string) error {
	pending, err := PendingUpdateArtifactPresent(executable)
	if err != nil {
		return err
	}
	if pending {
		return fmt.Errorf("an update is pending readiness or rollback; refusing to stage another version")
	}
	return nil
}

func downloadStagedUpdate(ctx context.Context, downloadURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create staged update request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download staged update: %w", err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		return nil, errors.Join(fmt.Errorf("read staged update: %w", readErr), closeErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close staged update response: %w", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("staged update download returned status %d", resp.StatusCode)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("staged update binary is empty")
	}
	if err := verifyUpdateChecksumContext(ctx, downloadURL, data); err != nil {
		return nil, fmt.Errorf("staged update checksum verification failed: %w", err)
	}
	return data, nil
}

func persistStagedUpdate(dataDir, version string, data []byte) error {
	updateDir := filepath.Join(dataDir, "update")
	if err := removeStagedUpdateFiles(updateDir); err != nil {
		return fmt.Errorf("remove prior staged update files: %w", err)
	}
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		return fmt.Errorf("create staged update directory: %w", err)
	}
	if err := os.Chmod(updateDir, 0700); err != nil {
		return fmt.Errorf("secure staged update directory: %w", err)
	}
	if err := writeUpdateFileAtomic(filepath.Join(updateDir, "vidveil.new"), data, 0755); err != nil {
		return err
	}
	digest := sha256.Sum256(data)
	if err := writeUpdateFileAtomic(filepath.Join(updateDir, "vidveil.new.sha256"), []byte(hex.EncodeToString(digest[:])+"\n"), 0600); err != nil {
		return err
	}
	if err := writeUpdateSelector(filepath.Join(updateDir, projectpath.ProjectName+".new.version"), []byte(normalizeReleaseTag(version)+"\n")); err != nil {
		return err
	}
	return nil
}

func (m *MaintenanceManager) RecordUpdateSkipped(version, reason string) {
	m.audit("update.install_skipped", "success", map[string]interface{}{"version": version, "reason": reason})
}

func validStagedUpdateVersion(version string) bool {
	if version == "" || strings.ContainsAny(version, `/\\`) || strings.ContainsRune(version, 0) {
		return false
	}
	if version != "devel" {
		normalized := normalizeReleaseTag(version)
		if !isBetaVersion(normalized) && !isStableVersion(normalized) {
			return false
		}
	}
	for _, r := range version {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.', r == '-', r == '+':
		default:
			return false
		}
	}
	return true
}

// FailStagedUpdate removes untrusted staged files after a failed privileged
// verification and records the failed version without exposing file contents.
func (m *MaintenanceManager) FailStagedUpdate(cause error) error {
	updateDir := filepath.Join(m.paths.Data, "update")
	ownerUID, ownerErr := stagedUpdateOwnerUID(updateProcessIsElevated())
	var readErr error
	var stagedVersion string
	if ownerErr != nil {
		readErr = ownerErr
	} else {
		stagedVersion, readErr = readStagedUpdateVersion(filepath.Join(updateDir, projectpath.ProjectName+".new.version"), ownerUID)
	}
	var removeErr error
	for _, name := range []string{"vidveil.new", "vidveil.new.sha256", projectpath.ProjectName + ".new.version"} {
		if err := os.Remove(filepath.Join(updateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			removeErr = errors.Join(removeErr, err)
		}
	}
	if cause != nil {
		m.audit("update.failed", "failure", map[string]interface{}{"version": stagedVersion})
	}
	return errors.Join(readErrUnlessAbsent(readErr), removeErr)
}

func readErrUnlessAbsent(err error) error {
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read failed staged update metadata: %w", err)
	}
	return nil
}

// ApplyStagedUpdateContext resolves the recorded release from GitHub again,
// verifies the staged binary against its official checksum, and applies it
// under the privilege and readiness rules for the installed binary.
func (m *MaintenanceManager) ApplyStagedUpdateContext(parent context.Context) error {
	return m.applyStagedUpdateContext(parent, false)
}

// ApplyStagedUpdateAtStartupContext applies the selector during startup step 7b.
func (m *MaintenanceManager) ApplyStagedUpdateAtStartupContext(parent context.Context) error {
	return m.applyStagedUpdateContext(parent, true)
}

func (m *MaintenanceManager) applyStagedUpdateContext(parent context.Context, startup bool) error {
	updateDir := filepath.Join(m.paths.Data, "update")
	elevated := updateProcessIsElevated()
	expectedUID, err := stagedUpdateOwnerUID(elevated)
	if err != nil {
		return err
	}
	version, err := readStagedUpdateVersion(filepath.Join(updateDir, projectpath.ProjectName+".new.version"), expectedUID)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx, cancel := updateContext(parent)
	defer cancel()
	downloadURL, err := m.resolveStagedRelease(ctx, version)
	if err != nil {
		return err
	}
	executable, candidatePath, candidateData, err := prepareStagedUpdateCandidate(updateDir, expectedUID, elevated)
	if err != nil {
		return err
	}
	defer func() { _ = removeUpdateCandidate(candidatePath) }()
	if err := verifyStagedUpdateCandidate(ctx, downloadURL, candidateData); err != nil {
		return err
	}
	if err := m.applyStagedCandidate(executable, candidatePath, candidateData, version, expectedUID, elevated, startup); err != nil {
		return err
	}
	return nil
}

func stagedUpdateOwnerUID(elevated bool) (uint32, error) {
	if runtime.GOOS == "windows" {
		return 0, nil
	}
	if !elevated {
		return uint32(os.Geteuid()), nil
	}
	serviceUser, err := user.Lookup(system.ServiceUserName())
	if err != nil {
		return 0, fmt.Errorf("resolve service account for staged update: %w", err)
	}
	uid, err := strconv.ParseUint(serviceUser.Uid, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("parse service account UID: %w", err)
	}
	return uint32(uid), nil
}

func readStagedUpdateVersion(metadataPath string, expectedUID uint32) (string, error) {
	metadataData, err := readStagedUpdateMetadataBytes(metadataPath, expectedUID)
	if err != nil {
		return "", fmt.Errorf("read staged update selector: %w", err)
	}
	version := strings.TrimSuffix(string(metadataData), "\n")
	if len(metadataData) > 64 || !strings.HasSuffix(string(metadataData), "\n") || !validStagedUpdateVersion(version) || strings.ContainsAny(version, "\r\n") {
		return "", fmt.Errorf("staged update selector is invalid")
	}
	return version, nil
}

func readStagedUpdateMetadataBytes(metadataPath string, expectedUID uint32) ([]byte, error) {
	return validateStagedMetadataOwnedBy(metadataPath, expectedUID)
}

func writeUpdateSelector(path string, data []byte) error {
	return writeUpdateFileAtomic(path, data, 0600)
}

func (m *MaintenanceManager) resolveStagedRelease(ctx context.Context, version string) (string, error) {
	releases, err := m.fetchAllReleasesContext(ctx)
	if err != nil {
		return "", fmt.Errorf("re-fetch staged release metadata: %w", err)
	}
	var release *GitHubRelease
	for i := range releases {
		if normalizeReleaseTag(releases[i].TagName) == normalizeReleaseTag(version) {
			release = &releases[i]
			break
		}
	}
	if release == nil {
		return "", fmt.Errorf("staged release %q is no longer available", version)
	}
	currentVersion := normalizeReleaseTag(m.version)
	currentRelease, hasCurrentRelease := findReleaseByTag(releases, currentVersion)
	var currentPublishedAt time.Time
	if hasCurrentRelease {
		currentPublishedAt = currentRelease.PublishedAt
	}
	if !isNewerRelease(version, currentVersion, release.PublishedAt, currentPublishedAt, hasCurrentRelease, m.buildEpoch) {
		return "", fmt.Errorf("staged release %q is not newer than running version %q", version, m.version)
	}
	assetName := fmt.Sprintf("vidveil_%s_%s", runtime.GOOS, runtime.GOARCH)
	for _, asset := range release.Assets {
		if asset.Name == assetName || asset.Name == assetName+".exe" {
			return asset.BrowserDownloadURL, nil
		}
	}
	return "", fmt.Errorf("official release has no binary for %s/%s", runtime.GOOS, runtime.GOARCH)
}

func prepareStagedUpdateCandidate(updateDir string, expectedUID uint32, elevated bool) (string, string, []byte, error) {
	data, err := readStagedUpdateOwnedBy(filepath.Join(updateDir, "vidveil.new"), expectedUID)
	if err != nil {
		return "", "", nil, fmt.Errorf("read staged update binary: %w", err)
	}
	executable, err := os.Executable()
	if err != nil {
		return "", "", nil, fmt.Errorf("resolve running executable: %w", err)
	}
	if elevated {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return "", "", nil, fmt.Errorf("resolve running executable symlink: %w", err)
		}
		if err := requireProtectedInstallDirectory(executable); err != nil {
			return "", "", nil, err
		}
	} else if _, err := requireUserOwnedInstallPath(executable); err != nil {
		return "", "", nil, err
	}
	if runtime.GOOS != "windows" {
		pending, err := PendingUpdateArtifactPresent(executable)
		if err != nil {
			return "", "", nil, err
		}
		if pending {
			return "", "", nil, fmt.Errorf("an update is pending readiness or rollback; refusing to apply another version")
		}
	}
	candidatePath, err := protectedUpdateCandidate(filepath.Dir(executable), data)
	if err != nil {
		return "", "", nil, err
	}
	candidateData, err := os.ReadFile(candidatePath)
	if err != nil {
		return "", "", nil, fmt.Errorf("read protected update candidate: %w", err)
	}
	return executable, candidatePath, candidateData, nil
}

func verifyStagedUpdateCandidate(ctx context.Context, downloadURL string, data []byte) error {
	if err := verifyUpdateChecksumContext(ctx, downloadURL, data); err != nil {
		return fmt.Errorf("protected update candidate checksum verification failed: %w", err)
	}
	return nil
}

func (m *MaintenanceManager) applyStagedCandidate(executable, candidatePath string, candidateData []byte, version string, expectedUID uint32, elevated, startup bool) error {
	if runtime.GOOS == "windows" {
		manager := system.NewServiceManager("vidveil", executable, m.paths.Config, m.paths.Data)
		if manager.SystemServiceInstalled() {
			return m.applyWindowsServiceUpdate(executable, candidatePath, candidateData, version)
		}
		return m.applyWindowsUserUpdate(executable, candidatePath, candidateData, version)
	}
	if !elevated {
		return m.applyPerUserStagedCandidate(executable, candidatePath, candidateData, version, expectedUID)
	}
	return m.applyElevatedUnixStagedCandidate(executable, candidatePath, candidateData, version, expectedUID, startup)
}

func (m *MaintenanceManager) applyElevatedUnixStagedCandidate(executable, candidatePath string, candidateData []byte, version string, expectedUID uint32, startup bool) error {
	binaryPath, metadataPath := updateRollbackPathsForInstall(executable)
	priorRollback, err := m.prepareElevatedUpdateRollback(executable, binaryPath, metadataPath, version, expectedUID)
	if err != nil {
		return err
	}
	manager := system.NewServiceManager(projectpath.ProjectName, executable, m.paths.Config, m.paths.Data)
	supervised := !startup && manager.SystemServiceInstalled()
	if err := m.writeElevatedUpdatePending(executable, version, expectedUID, supervised, priorRollback, binaryPath, metadataPath); err != nil {
		return err
	}
	if err := m.replaceElevatedUpdateBinary(executable, candidatePath, candidateData, version, expectedUID, supervised, priorRollback, binaryPath, metadataPath); err != nil {
		return err
	}
	if err := removeStagedUpdateFiles(filepath.Join(m.paths.Data, "update")); err != nil {
		return fmt.Errorf("remove applied staged update files: %w", err)
	}
	if !supervised {
		if err := os.Setenv(updateAttemptEnvName(), version); err != nil {
			return fmt.Errorf("set update attempt marker: %w", err)
		}
		return restartUpdatedExecutable(executable)
	}
	if err := manager.Restart(); err != nil {
		return fmt.Errorf("restart system service for update readiness: %w", err)
	}
	return m.supervisePerUserUpdate(manager, executable, version, expectedUID)
}

func (m *MaintenanceManager) prepareElevatedUpdateRollback(executable, binaryPath, metadataPath, version string, expectedUID uint32) (updateRollbackSlot, error) {
	priorRollback, err := readUpdateRollbackSlot(binaryPath, metadataPath, expectedUID, true)
	if err != nil {
		return updateRollbackSlot{}, fmt.Errorf("preserve previous update rollback snapshot: %w", err)
	}
	if priorRollback.exists {
		return updateRollbackSlot{}, fmt.Errorf("a previous update snapshot exists without a pending update record; refusing replacement")
	}
	if err := clearStagedUpdateMarkers(m.paths.Data, version); err != nil {
		return updateRollbackSlot{}, err
	}
	if err := saveUpdateRollbackSnapshot(executable, m.version); err != nil {
		return updateRollbackSlot{}, fmt.Errorf("snapshot installed binary before update: %w", err)
	}
	return priorRollback, nil
}

func (m *MaintenanceManager) writeElevatedUpdatePending(executable, version string, expectedUID uint32, supervised bool, priorRollback updateRollbackSlot, binaryPath, metadataPath string) error {
	pending := pendingUpdateMetadata{PreviousVersion: m.version, AttemptedVersion: version, InstallPath: executable}
	if supervised {
		pending.Attempt = version
	}
	if err := writePendingUpdate(pendingUpdatePath(executable), pending); err != nil {
		return errors.Join(err, restoreUpdateRollbackSlot(binaryPath, metadataPath, priorRollback))
	}
	if supervised {
		if err := writeUpdateAttemptMarker(m.paths.Data, version, expectedUID); err != nil {
			rollbackErr := restoreUpdateRollbackSlot(binaryPath, metadataPath, priorRollback)
			rollbackErr = errors.Join(rollbackErr, removeUpdateFileIfExists(pendingUpdatePath(executable)))
			return errors.Join(fmt.Errorf("write system-service update attempt marker: %w", err), rollbackErr)
		}
	}
	return nil
}

func (m *MaintenanceManager) replaceElevatedUpdateBinary(executable, candidatePath string, candidateData []byte, version string, expectedUID uint32, supervised bool, priorRollback updateRollbackSlot, binaryPath, metadataPath string) error {
	if err := replaceRunningBinary(executable, candidatePath, candidateData); err != nil {
		rollbackErr := restoreUpdateRollbackSlot(binaryPath, metadataPath, priorRollback)
		rollbackErr = errors.Join(rollbackErr, removeUpdateFileIfExists(pendingUpdatePath(executable)))
		if supervised {
			rollbackErr = errors.Join(rollbackErr, removeUpdateFileIfExists(updateAttemptPath(m.paths.Data, version)))
		}
		return errors.Join(fmt.Errorf("replace executable with staged update: %w", err), rollbackErr)
	}
	return nil
}

func clearStagedUpdateMarkers(dataDir, version string) error {
	readyPath := updateReadyPath(dataDir, version)
	if err := os.Remove(readyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear stale update readiness marker: %w", err)
	}
	for _, marker := range []string{updateAttemptPath(dataDir, version), updateAttemptConsumedPath(dataDir, version)} {
		if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clear stale user update marker: %w", err)
		}
	}
	return nil
}

func saveUpdateRollbackSnapshot(executable, version string) error {
	return saveUpdateRollbackSnapshotPaths(executable, version, executable+".previous", executable+".previous.json", 0)
}

func saveUpdateRollbackSnapshotPaths(executable, version, binaryPath, metadataPath string, expectedOwner uint32) error {
	info, err := os.Stat(executable)
	if err != nil {
		return fmt.Errorf("inspect installed executable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("installed executable is not a regular file")
	}
	data, err := os.ReadFile(executable)
	if err != nil {
		return fmt.Errorf("read installed executable for rollback: %w", err)
	}
	ownerUID, ownerErr := updateFileOwnerUID(executable, info)
	if ownerErr != nil {
		return ownerErr
	}
	if ownerUID != expectedOwner {
		return fmt.Errorf("installed executable owner does not match the update privilege")
	}
	digest := sha256.Sum256(data)
	metadata, err := json.Marshal(updateRollbackMetadata{
		Version: version, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		OwnerUID: ownerUID, Mode: uint32(info.Mode().Perm()), SHA256: hex.EncodeToString(digest[:]),
	})
	if err != nil {
		return fmt.Errorf("encode update rollback metadata: %w", err)
	}
	if err := writeUpdateRollbackPair(binaryPath, data, metadataPath, metadata); err != nil {
		return err
	}
	return nil
}

func writeUpdateRollbackPair(binaryPath string, binary []byte, metadataPath string, metadata []byte) (retErr error) {
	return writeUpdateRollbackPairWith(binaryPath, binary, metadataPath, metadata, os.Rename)
}

type stagedRollbackFile struct {
	target string
	data   []byte
	temp   string
	backup string
	moved  bool
	added  bool
}

func writeUpdateRollbackPairWith(binaryPath string, binary []byte, metadataPath string, metadata []byte, rename func(string, string) error) (retErr error) {
	dir := filepath.Dir(binaryPath)
	if filepath.Dir(metadataPath) != dir {
		return fmt.Errorf("rollback files must share a directory")
	}
	files := []stagedRollbackFile{{target: binaryPath, data: binary}, {target: metadataPath, data: metadata}}
	defer cleanupRollbackStagedFiles(files)
	if err := stageRollbackFiles(files, dir); err != nil {
		return err
	}
	if err := preserveRollbackFiles(files, dir, rename); err != nil {
		return rollbackStagedFiles(files, rename, err, false)
	}
	if err := installRollbackFiles(files, rename); err != nil {
		return rollbackStagedFiles(files, rename, err, false)
	}
	if err := syncUpdateDirectory(dir); err != nil {
		return rollbackStagedFiles(files, rename, fmt.Errorf("sync update rollback directory: %w", err), true)
	}
	retireRollbackBackups(files)
	return nil
}

func cleanupRollbackStagedFiles(files []stagedRollbackFile) {
	for i := range files {
		if files[i].temp != "" {
			_ = os.Remove(files[i].temp)
		}
	}
}

func stageRollbackFiles(files []stagedRollbackFile, dir string) error {
	for i := range files {
		f, err := os.CreateTemp(dir, ".rollback-stage-*")
		if err != nil {
			return fmt.Errorf("create rollback staging file: %w", err)
		}
		files[i].temp = f.Name()
		if err := f.Chmod(0600); err != nil {
			return errors.Join(fmt.Errorf("secure rollback staging file: %w", err), f.Close())
		}
		if err := secureUpdateFile(f.Name()); err != nil {
			return errors.Join(fmt.Errorf("secure rollback staging ACL: %w", err), f.Close())
		}
		if _, err := f.Write(files[i].data); err != nil {
			return errors.Join(fmt.Errorf("write rollback staging file: %w", err), f.Close())
		}
		if err := f.Sync(); err != nil {
			return errors.Join(fmt.Errorf("sync rollback staging file: %w", err), f.Close())
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("close rollback staging file: %w", err)
		}
	}
	return nil
}

func preserveRollbackFiles(files []stagedRollbackFile, dir string, rename func(string, string) error) error {
	for i := range files {
		f, err := os.CreateTemp(dir, ".rollback-prior-*")
		if err != nil {
			return fmt.Errorf("reserve rollback backup path: %w", err)
		}
		files[i].backup = f.Name()
		if err := f.Close(); err != nil {
			return fmt.Errorf("close rollback backup path: %w", err)
		}
		if err := os.Remove(files[i].backup); err != nil {
			return fmt.Errorf("prepare rollback backup path: %w", err)
		}
		if err := rename(files[i].target, files[i].backup); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("preserve previous rollback file: %w", err)
			}
			files[i].backup = ""
		} else {
			files[i].moved = true
		}
	}
	return nil
}

func installRollbackFiles(files []stagedRollbackFile, rename func(string, string) error) error {
	for i := range files {
		if err := rename(files[i].temp, files[i].target); err != nil {
			return fmt.Errorf("install rollback file: %w", err)
		}
		files[i].temp = ""
		files[i].added = true
	}
	return nil
}

func rollbackStagedFiles(files []stagedRollbackFile, rename func(string, string) error, cause error, syncFailure bool) error {
	for i := len(files) - 1; i >= 0; i-- {
		if files[i].added {
			if err := os.Remove(files[i].target); err != nil && !errors.Is(err, os.ErrNotExist) {
				message := "remove incomplete rollback file"
				if syncFailure {
					message = "remove uncommitted rollback file"
				}
				cause = errors.Join(cause, fmt.Errorf("%s: %w", message, err))
			}
		}
		if files[i].moved {
			if err := rename(files[i].backup, files[i].target); err != nil {
				message := "restore previous rollback file"
				if syncFailure {
					message = "restore prior rollback file after sync failure"
				}
				cause = errors.Join(cause, fmt.Errorf("%s: %w", message, err))
			} else {
				files[i].backup = ""
			}
		}
	}
	return cause
}

func retireRollbackBackups(files []stagedRollbackFile) {
	for i := range files {
		if files[i].backup != "" {
			if err := os.Remove(files[i].backup); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("maintenance: could not remove retired update rollback file: %v", err)
			}
		}
	}
}

func (m *MaintenanceManager) saveUserUpdateRollbackSnapshot(executable, version string) error {
	binaryPath, metadataPath := updateRollbackPathsForInstall(executable)
	ownerUID := uint32(os.Geteuid())
	if runtime.GOOS == "windows" {
		ownerUID = 0
	}
	return saveUpdateRollbackSnapshotPaths(executable, version, binaryPath, metadataPath, ownerUID)
}

// RollbackUpdateContext restores the last binary snapshot for this install mode.
func (m *MaintenanceManager) RollbackUpdateContext(_ context.Context) error {
	executable, elevated, ownerUID, err := resolveRollbackInstall()
	if err != nil {
		return err
	}
	binaryPath, _, metadataData, data, err := readRollbackSnapshot(executable, ownerUID, elevated)
	if err != nil {
		return fmt.Errorf("read update rollback metadata: %w", err)
	}
	metadata, err := validateRollbackSnapshot(metadataData, data, ownerUID)
	if err != nil {
		return err
	}
	return restoreRollbackSnapshot(executable, binaryPath, data, metadata)
}

func resolveRollbackInstall() (string, bool, uint32, error) {
	elevated := updateProcessIsElevated()
	executable, err := os.Executable()
	if err != nil {
		return "", false, 0, fmt.Errorf("resolve running executable: %w", err)
	}
	if elevated {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return "", false, 0, fmt.Errorf("resolve running executable symlink: %w", err)
		}
		if err := requireProtectedInstallDirectory(executable); err != nil {
			return "", false, 0, err
		}
		return executable, true, 0, nil
	}
	ownerUID, err := requireUserOwnedInstallPath(executable)
	return executable, false, ownerUID, err
}

func readRollbackSnapshot(executable string, ownerUID uint32, elevated bool) (string, string, []byte, []byte, error) {
	binaryPath, metadataPath := updateRollbackPathsForInstall(executable)
	read := readUserRollbackFile
	if elevated {
		read = readProtectedRollbackFile
	}
	metadataData, err := read(metadataPath, ownerUID)
	if err != nil {
		return "", "", nil, nil, err
	}
	data, err := read(binaryPath, ownerUID)
	if err != nil {
		return "", "", nil, nil, err
	}
	return binaryPath, metadataPath, metadataData, data, nil
}

func validateRollbackSnapshot(metadataData, data []byte, ownerUID uint32) (updateRollbackMetadata, error) {
	var metadata updateRollbackMetadata
	if err := json.Unmarshal(metadataData, &metadata); err != nil {
		return metadata, fmt.Errorf("decode update rollback metadata: %w", err)
	}
	if metadata.GOOS != runtime.GOOS || metadata.GOARCH != runtime.GOARCH || metadata.OwnerUID != ownerUID || metadata.Mode == 0 || metadata.Mode > 0777 || len(metadata.SHA256) != sha256.Size*2 {
		return metadata, fmt.Errorf("update rollback metadata is incompatible")
	}
	digest := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(digest[:]), metadata.SHA256) {
		return metadata, fmt.Errorf("update rollback binary digest does not match metadata")
	}
	return metadata, nil
}

func restoreRollbackSnapshot(executable, binaryPath string, data []byte, metadata updateRollbackMetadata) error {
	if err := replaceRunningBinary(executable, binaryPath, data); err != nil {
		return fmt.Errorf("restore update rollback binary: %w", err)
	}
	if err := os.Chmod(executable, os.FileMode(metadata.Mode)); err != nil {
		return fmt.Errorf("restore update rollback permissions: %w", err)
	}
	if err := syncUpdateDirectory(filepath.Dir(executable)); err != nil {
		return fmt.Errorf("sync restored executable directory: %w", err)
	}
	return restartUpdatedExecutable(executable)
}

func writeUpdateFileAtomic(path string, data []byte, mode os.FileMode) (retErr error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".update-*.tmp")
	if err != nil {
		return fmt.Errorf("create staged update file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if err := os.Remove(tmpPath); err != nil && !os.IsNotExist(err) {
			retErr = errors.Join(retErr, fmt.Errorf("remove staged update temporary file: %w", err))
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return errors.Join(fmt.Errorf("set staged update permissions: %w", err), tmp.Close())
	}
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write staged update: %w", err), tmp.Close())
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync staged update: %w", err), tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close staged update: %w", err)
	}
	if err := atomicReplaceUpdateFile(tmpPath, path); err != nil {
		return fmt.Errorf("install staged update file: %w", err)
	}
	return nil
}

func (m *MaintenanceManager) applyUpdate(ctx context.Context, downloadURL string) error {
	info, err := m.checkUpdate(ctx, 0)
	if err != nil {
		return err
	}
	if info == nil || !info.UpdateAvailable {
		fmt.Println(terminal.StatusIcon(true) + " Already up to date")
		return nil
	}
	if info.DownloadURL == "" {
		return fmt.Errorf("no download available for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	if downloadURL != "" && downloadURL != info.DownloadURL {
		return fmt.Errorf("refusing update URL that does not match the selected official release")
	}
	if runtime.GOOS == "windows" {
		executable, err := os.Executable()
		if err != nil {
			return fmt.Errorf("resolve installed executable: %w", err)
		}
		serviceInstalled := system.NewServiceManager("vidveil", executable, m.paths.Config, m.paths.Data).SystemServiceInstalled()
		if serviceInstalled && !updateProcessIsElevated() {
			return fmt.Errorf("windows service updates require an elevated prompt")
		}
		if !serviceInstalled {
			if updateProcessIsElevated() {
				if _, userInstallErr := requireUserOwnedInstallPath(executable); userInstallErr == nil {
					return fmt.Errorf("per-user windows updates must run unelevated")
				}
			} else if _, err := requireUserOwnedInstallPath(executable); err != nil {
				return err
			}
		}
	}
	if err := m.StageUpdateContext(ctx, info.LatestVersion, info.DownloadURL); err != nil {
		return err
	}
	return m.ApplyStagedUpdateContext(ctx)
}

// SetMaintenanceMode enables or disables maintenance mode
func (m *MaintenanceManager) SetMaintenanceMode(enabled bool) error {
	modeFile := filepath.Join(m.paths.Data, "maintenance.flag")

	if enabled {
		file, err := os.Create(modeFile)
		if err != nil {
			return fmt.Errorf("failed to enable maintenance mode: %w", err)
		}
		if _, err := file.WriteString(time.Now().Format(time.RFC3339)); err != nil {
			_ = file.Close()
			return fmt.Errorf("failed to write maintenance flag: %w", err)
		}
		if err := file.Close(); err != nil {
			return fmt.Errorf("failed to close maintenance flag: %w", err)
		}
		fmt.Println(terminal.StatusIcon(true) + " Maintenance mode enabled")
		fmt.Println("   Server will reject writes and keep health and read-only requests available")
	} else {
		if err := os.Remove(modeFile); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to disable maintenance mode: %w", err)
		}
		if err := ClearMaintenanceStatus(m.paths.Data); err != nil {
			return fmt.Errorf("failed to clear maintenance status: %w", err)
		}
		fmt.Println(terminal.StatusIcon(true) + " Maintenance mode disabled")
	}

	return nil
}

// IsMaintenanceMode checks if maintenance mode is active
func (m *MaintenanceManager) IsMaintenanceMode() bool {
	modeFile := filepath.Join(m.paths.Data, "maintenance.flag")
	_, err := os.Stat(modeFile)
	return err == nil
}

// SetUpdateBranch sets the canonical update branch per AI.md PART 22.
// Writes update.branch to server.yml — the config is the single source of truth.
func (m *MaintenanceManager) SetUpdateBranch(branch string) error {
	canonical, valid := config.NormalizeUpdateChannel(branch)
	if !valid {
		return fmt.Errorf("invalid branch: %s (valid: stable, beta, devel)", branch)
	}

	// Load the current config, update branch, and save back to server.yml
	configPath := filepath.Join(m.paths.Config, "server.yml")
	cfg, _, err := config.LoadAppConfig(m.paths.Config, m.paths.Data)
	if err != nil {
		return fmt.Errorf("failed to load config to set update branch: %w", err)
	}
	cfg.Server.Update.Branch = canonical

	if err := config.SaveAppConfig(cfg, configPath); err != nil {
		return fmt.Errorf("failed to save config with new update branch: %w", err)
	}
	return nil
}

// GetUpdateBranch gets the current update branch from server.yml (defaults to stable)
func (m *MaintenanceManager) GetUpdateBranch() string {
	cfg, _, err := config.LoadAppConfig(m.paths.Config, m.paths.Data)
	if err != nil || cfg.Server.Update.Branch == "" {
		return "stable"
	}
	branch, valid := config.NormalizeUpdateChannel(cfg.Server.Update.Branch)
	if !valid {
		return "stable"
	}
	return branch
}

func backupManifestChecksum(files []BackupFile) string {
	sorted := append([]BackupFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	hasher := sha256.New()
	for _, file := range sorted {
		_, _ = fmt.Fprintf(hasher, "%s  %s\n", file.SHA256, file.Path)
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

func backupDeletedPaths(base map[string]BackupFile, current []BackupFile) []string {
	currentPaths := make(map[string]struct{}, len(current))
	for _, file := range current {
		currentPaths[file.Path] = struct{}{}
	}
	deleted := make([]string, 0)
	for path := range base {
		if _, exists := currentPaths[path]; !exists {
			deleted = append(deleted, path)
		}
	}
	sort.Strings(deleted)
	return deleted
}

func validateBackupManifest(manifest BackupManifest, actual []BackupFile) error {
	if manifest.Type != "full" && manifest.Type != "incremental" {
		return fmt.Errorf("invalid backup: manifest.json has invalid type")
	}
	if _, err := time.Parse(time.RFC3339, manifest.SnapshotAt); err != nil {
		return fmt.Errorf("invalid backup: manifest.json has invalid snapshot_at")
	}
	if manifest.SHA256 == "" {
		return fmt.Errorf("invalid backup: manifest.json missing sha256")
	}
	if backupManifestChecksum(manifest.Files) != manifest.SHA256 {
		return fmt.Errorf("backup manifest sha256 mismatch")
	}
	if manifest.Type == "incremental" && (manifest.BaseBackup == "" || manifest.BaseSHA256 == "") {
		return fmt.Errorf("invalid backup: incremental manifest is missing base metadata")
	}
	expected := make(map[string]BackupFile, len(manifest.Files))
	for _, file := range manifest.Files {
		if _, exists := expected[file.Path]; exists {
			return fmt.Errorf("invalid backup: duplicate manifest file %q", file.Path)
		}
		expected[file.Path] = file
	}
	if len(expected) != len(actual) {
		return fmt.Errorf("backup manifest file count mismatch: manifest has %d, archive has %d", len(expected), len(actual))
	}
	for _, file := range actual {
		want, exists := expected[file.Path]
		if !exists || want.Size != file.Size || want.MTime != file.MTime || want.SHA256 != file.SHA256 {
			return fmt.Errorf("backup manifest file metadata mismatch for %q: expected size=%d mtime=%d sha256=%s, got size=%d mtime=%d sha256=%s", file.Path, want.Size, want.MTime, want.SHA256, file.Size, file.MTime, file.SHA256)
		}
	}
	return nil
}

// addDirToTar archives a directory and returns metadata for each regular file.
type preparedBackupEntry struct {
	tarPath             string
	file                BackupFile
	sanitizedConfig     []byte
	sanitizedConfigFile bool
	unchanged           bool
}

func (m *MaintenanceManager) addDirToTar(tw *tar.Writer, srcDir, prefix string, contentHash hash.Hash, base map[string]BackupFile, excluded ...string) ([]BackupFile, []BackupFile, error) {
	var files []BackupFile
	var currentFiles []BackupFile
	err := filepath.Walk(srcDir, func(sourcePath string, info os.FileInfo, err error) error {
		if err != nil {
			if os.IsPermission(err) {
				return selectedInputPermissionError(sourcePath, err)
			}
			return err
		}
		if isExcludedBackupPath(sourcePath, excluded) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relPath, err := filepath.Rel(srcDir, sourcePath)
		if err != nil {
			return err
		}
		entry, err := prepareBackupEntry(sourcePath, filepath.ToSlash(filepath.Join(prefix, relPath)), prefix, relPath, info, base)
		if err != nil {
			if os.IsPermission(err) {
				return selectedInputPermissionError(sourcePath, err)
			}
			return err
		}
		if info.Mode().IsRegular() {
			currentFiles = append(currentFiles, entry.file)
		}
		archivedFile, written, err := writeBackupEntry(tw, sourcePath, info, entry, contentHash)
		if err != nil {
			if os.IsPermission(err) {
				return selectedInputPermissionError(sourcePath, err)
			}
			return err
		}
		if written && info.Mode().IsRegular() {
			files = append(files, archivedFile)
		}
		return nil
	})
	return files, currentFiles, err
}

func selectedInputPermissionError(path string, cause error) error {
	owner, mode := "unknown", "unknown"
	if info, err := os.Lstat(path); err == nil {
		mode = fmt.Sprintf("%#o", info.Mode().Perm())
		stat := reflect.ValueOf(info.Sys())
		if stat.IsValid() {
			if stat.Kind() == reflect.Pointer && !stat.IsNil() {
				stat = stat.Elem()
			}
			uid := stat.FieldByName("Uid")
			if uid.IsValid() && uid.CanUint() {
				owner = strconv.FormatUint(uid.Uint(), 10)
				if account, lookupErr := user.LookupId(owner); lookupErr == nil {
					owner = account.Username
				}
			}
		}
	}
	runningUID := "unknown"
	if current, err := user.Current(); err == nil {
		runningUID = current.Uid
	}
	return fmt.Errorf("selected backup input %q is not readable (owner=%s mode=%s running_uid=%s): %w", path, owner, mode, runningUID, cause)
}

func isExcludedBackupPath(sourcePath string, excluded []string) bool {
	for _, excludedPath := range excluded {
		if filepath.Clean(sourcePath) == filepath.Clean(excludedPath) {
			return true
		}
	}
	return false
}

func prepareBackupEntry(sourcePath, tarPath, prefix, relPath string, info os.FileInfo, base map[string]BackupFile) (preparedBackupEntry, error) {
	entry := preparedBackupEntry{tarPath: tarPath}
	if !info.Mode().IsRegular() {
		return entry, nil
	}
	if prefix == "config" && (strings.HasSuffix(strings.ToLower(relPath), ".yml") || strings.HasSuffix(strings.ToLower(relPath), ".yaml")) {
		original, err := os.ReadFile(sourcePath)
		if err != nil {
			if os.IsPermission(err) {
				return preparedBackupEntry{}, selectedInputPermissionError(sourcePath, err)
			}
			return preparedBackupEntry{}, err
		}
		entry.sanitizedConfig, err = sanitizeBackupConfigYAML(original)
		if err != nil {
			return preparedBackupEntry{}, fmt.Errorf("sanitize config file %s for backup: %w", relPath, err)
		}
		entry.sanitizedConfigFile = true
	}
	fileSHA, fileSize, err := backupEntryDigest(sourcePath, info, entry.sanitizedConfig, entry.sanitizedConfigFile)
	if err != nil {
		return preparedBackupEntry{}, err
	}
	entry.file = BackupFile{Path: tarPath, Size: fileSize, MTime: info.ModTime().Unix(), SHA256: fileSHA}
	if previous, exists := base[tarPath]; exists && previous.Size == entry.file.Size && previous.MTime == entry.file.MTime && previous.SHA256 == entry.file.SHA256 {
		entry.unchanged = true
	}
	return entry, nil
}

func backupEntryDigest(sourcePath string, info os.FileInfo, sanitized []byte, sanitizedConfigFile bool) (string, int64, error) {
	if sanitizedConfigFile {
		digest := sha256.Sum256(sanitized)
		return hex.EncodeToString(digest[:]), int64(len(sanitized)), nil
	}
	file, err := os.Open(sourcePath)
	if err != nil {
		return "", 0, err
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", 0, errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hasher.Sum(nil)), info.Size(), nil
}

func writeBackupEntry(tw *tar.Writer, sourcePath string, info os.FileInfo, entry preparedBackupEntry, contentHash hash.Hash) (BackupFile, bool, error) {
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return BackupFile{}, false, err
	}
	header.Name = entry.tarPath
	header.ModTime = time.Unix(info.ModTime().Unix(), 0).UTC()
	if entry.sanitizedConfigFile {
		header.Size = int64(len(entry.sanitizedConfig))
	}
	if entry.unchanged {
		return BackupFile{}, false, nil
	}
	if err := tw.WriteHeader(header); err != nil {
		return BackupFile{}, false, err
	}
	if !info.Mode().IsRegular() {
		return BackupFile{}, true, nil
	}
	entry.file.MTime = header.ModTime.Unix()
	if err := writeBackupEntryContent(tw, sourcePath, entry, contentHash); err != nil {
		return BackupFile{}, false, err
	}
	return entry.file, true, nil
}

func writeBackupEntryContent(tw *tar.Writer, sourcePath string, entry preparedBackupEntry, contentHash hash.Hash) error {
	var writer io.Writer = tw
	if contentHash != nil {
		_, _ = contentHash.Write([]byte(entry.tarPath))
		_, _ = contentHash.Write([]byte{0})
		writer = io.MultiWriter(tw, contentHash)
	}
	if entry.sanitizedConfigFile {
		if _, err := writer.Write(entry.sanitizedConfig); err != nil {
			return err
		}
	} else {
		file, err := os.Open(sourcePath)
		if err != nil {
			return err
		}
		if _, err := io.Copy(writer, file); err != nil {
			return errors.Join(err, file.Close())
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	if contentHash != nil {
		_, _ = contentHash.Write([]byte{0})
	}
	return nil
}

type configuredTLSFile struct {
	sourcePath  string
	archivePath string
}

func mergeConfiguredTLSFiles(groups ...[]configuredTLSFile) ([]configuredTLSFile, error) {
	merged := make([]configuredTLSFile, 0)
	byArchivePath := make(map[string]string)
	for _, files := range groups {
		for _, file := range files {
			if source, exists := byArchivePath[file.archivePath]; exists {
				if source != file.sourcePath {
					return nil, fmt.Errorf("multiple TLS sources map to archive path %q", file.archivePath)
				}
				continue
			}
			byArchivePath[file.archivePath] = file.sourcePath
			merged = append(merged, file)
		}
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].archivePath < merged[j].archivePath })
	return merged, nil
}

func hasTLSFileUnderSSL(files []configuredTLSFile) bool {
	for _, file := range files {
		if strings.HasPrefix(file.archivePath, "ssl/") {
			return true
		}
	}
	return false
}

func stringSliceContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (m *MaintenanceManager) configuredSyslogTLSFiles() ([]configuredTLSFile, error) {
	configPath := filepath.Join(m.paths.Config, "server.yml")
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("inspect server.yml: %w", err)
	}
	cfg, _, err := config.LoadAppConfig(m.paths.Config, m.paths.Data)
	if err != nil {
		return nil, fmt.Errorf("load merged configuration: %w", err)
	}
	configured := []string{cfg.Server.Logs.Remote.Syslog.TLS.CAFile, cfg.Server.Logs.Remote.Syslog.TLS.ClientCertFile, cfg.Server.Logs.Remote.Syslog.TLS.ClientKeyFile}
	if !hasConfiguredTLSValue(configured) {
		return nil, nil
	}
	configRoot, err := filepath.Abs(m.paths.Config)
	if err != nil {
		return nil, fmt.Errorf("resolve config directory: %w", err)
	}
	sslRoot, err := filepath.Abs(m.paths.SSL)
	if err != nil {
		return nil, fmt.Errorf("resolve SSL directory: %w", err)
	}
	if err := requireRealDirectory(configRoot, "config"); err != nil {
		return nil, err
	}
	files, err := resolveSyslogTLSFiles(configured, configRoot, sslRoot, m.paths.Config)
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].archivePath < files[j].archivePath })
	return files, nil
}

func hasConfiguredTLSValue(values []string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return true
		}
	}
	return false
}

func requireRealDirectory(path, label string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect %s directory: %w", label, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s directory %s must be a real directory", label, path)
	}
	return nil
}

func resolveSyslogTLSFiles(configured []string, configRoot, sslRoot, configPath string) ([]configuredTLSFile, error) {
	unique := make(map[string]struct{}, len(configured))
	files := make([]configuredTLSFile, 0, len(configured))
	for _, value := range configured {
		file, include, err := resolveSyslogTLSFile(value, configRoot, sslRoot, configPath)
		if err != nil {
			return nil, err
		}
		if !include {
			continue
		}
		if _, exists := unique[file.sourcePath]; exists {
			continue
		}
		unique[file.sourcePath] = struct{}{}
		files = append(files, file)
	}
	return files, nil
}

func resolveSyslogTLSFile(value, configRoot, sslRoot, configPath string) (configuredTLSFile, bool, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return configuredTLSFile{}, false, nil
	}
	value = strings.ReplaceAll(value, "{config_dir}", configPath)
	if !filepath.IsAbs(value) {
		value = filepath.Join(sslRoot, value)
	}
	sourcePath, err := filepath.Abs(filepath.Clean(value))
	if err != nil {
		return configuredTLSFile{}, false, fmt.Errorf("resolve configured TLS path: %w", err)
	}
	relative, err := filepath.Rel(configRoot, sourcePath)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return configuredTLSFile{}, false, fmt.Errorf("configured syslog TLS file must be inside %s", configRoot)
	}
	if err := ensureRestorePathHasNoSymlinks(configRoot, sourcePath); err != nil {
		return configuredTLSFile{}, false, fmt.Errorf("unsafe configured TLS path %q: %w", relative, err)
	}
	info, err := os.Lstat(sourcePath)
	if err != nil {
		return configuredTLSFile{}, false, fmt.Errorf("inspect configured TLS file %q: %w", relative, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return configuredTLSFile{}, false, fmt.Errorf("configured syslog TLS path %q must be a regular file", relative)
	}
	archivePath := filepath.ToSlash(filepath.Join("config", relative))
	if relativeSSL, relErr := filepath.Rel(sslRoot, sourcePath); relErr == nil && relativeSSL != "." && relativeSSL != ".." && !strings.HasPrefix(relativeSSL, ".."+string(filepath.Separator)) && !filepath.IsAbs(relativeSSL) {
		archivePath = filepath.ToSlash(filepath.Join("ssl", relativeSSL))
	}
	return configuredTLSFile{sourcePath: sourcePath, archivePath: archivePath}, true, nil
}

func (m *MaintenanceManager) configuredCacheTLSFiles() ([]configuredTLSFile, error) {
	configPath := filepath.Join(m.paths.Config, "server.yml")
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("inspect server.yml: %w", err)
	}
	cfg, _, err := config.LoadAppConfig(m.paths.Config, m.paths.Data)
	if err != nil {
		return nil, fmt.Errorf("load merged configuration: %w", err)
	}
	configured := []string{cfg.Server.Cache.TLSCA, cfg.Server.Cache.TLSCert, cfg.Server.Cache.TLSKey}
	if !hasConfiguredTLSValue(configured) {
		return nil, nil
	}
	sslRoot, err := filepath.Abs(m.paths.SSL)
	if err != nil {
		return nil, fmt.Errorf("resolve SSL directory: %w", err)
	}
	if err := requireRealDirectory(sslRoot, "SSL"); err != nil {
		return nil, err
	}
	files, err := resolveCacheTLSFiles(configured, sslRoot)
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].archivePath < files[j].archivePath })
	return files, nil
}

func resolveCacheTLSFiles(configured []string, sslRoot string) ([]configuredTLSFile, error) {
	files := make([]configuredTLSFile, 0, len(configured))
	seen := make(map[string]struct{}, len(configured))
	for _, value := range configured {
		file, include, err := resolveCacheTLSFile(value, sslRoot)
		if err != nil {
			return nil, err
		}
		if !include {
			continue
		}
		if _, exists := seen[file.sourcePath]; exists {
			continue
		}
		seen[file.sourcePath] = struct{}{}
		files = append(files, file)
	}
	return files, nil
}

func resolveCacheTLSFile(value, sslRoot string) (configuredTLSFile, bool, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return configuredTLSFile{}, false, nil
	}
	if strings.ContainsRune(value, '\x00') {
		return configuredTLSFile{}, false, fmt.Errorf("configured cache TLS path contains a null byte")
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(sslRoot, value)
	}
	sourcePath, err := filepath.Abs(filepath.Clean(value))
	if err != nil {
		return configuredTLSFile{}, false, fmt.Errorf("resolve configured cache TLS path: %w", err)
	}
	relative, err := filepath.Rel(sslRoot, sourcePath)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return configuredTLSFile{}, false, fmt.Errorf("configured cache TLS file must be inside %s", sslRoot)
	}
	if err := ensureRestorePathHasNoSymlinks(sslRoot, sourcePath); err != nil {
		return configuredTLSFile{}, false, fmt.Errorf("unsafe configured cache TLS path %q: %w", relative, err)
	}
	info, err := os.Lstat(sourcePath)
	if err != nil {
		return configuredTLSFile{}, false, fmt.Errorf("inspect configured cache TLS file %q: %w", relative, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return configuredTLSFile{}, false, fmt.Errorf("configured cache TLS path %q must be a regular file", relative)
	}
	return configuredTLSFile{sourcePath: sourcePath, archivePath: filepath.ToSlash(filepath.Join("ssl", relative))}, true, nil
}

func (m *MaintenanceManager) configuredExternalSSLFiles() ([]configuredTLSFile, error) {
	configPath := filepath.Join(m.paths.Config, "server.yml")
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("inspect server.yml: %w", err)
	}
	cfg, _, err := config.LoadAppConfig(m.paths.Config, m.paths.Data)
	if err != nil {
		return nil, fmt.Errorf("load merged configuration: %w", err)
	}
	sslRoot, err := filepath.Abs(m.paths.SSL)
	if err != nil {
		return nil, fmt.Errorf("resolve SSL directory: %w", err)
	}
	configured := []struct {
		value       string
		archivePath string
	}{
		{cfg.Server.SSL.Cert, "ssl-external/cert.pem"},
		{cfg.Server.SSL.Key, "ssl-external/key.pem"},
	}
	files := make([]configuredTLSFile, 0, len(configured))
	for _, item := range configured {
		value := strings.TrimSpace(item.value)
		if value == "" {
			continue
		}
		sourcePath, err := filepath.Abs(filepath.Clean(value))
		if err != nil {
			return nil, fmt.Errorf("resolve configured SSL path: %w", err)
		}
		relative, err := filepath.Rel(sslRoot, sourcePath)
		if err != nil {
			return nil, fmt.Errorf("compare configured SSL path with config directory: %w", err)
		}
		if relative == "." || relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
			continue
		}
		info, err := os.Lstat(sourcePath)
		if err != nil {
			return nil, fmt.Errorf("inspect configured SSL file %q: %w", item.archivePath, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("configured SSL file %q must be a regular non-symlink file", item.archivePath)
		}
		files = append(files, configuredTLSFile{sourcePath: sourcePath, archivePath: item.archivePath})
	}
	return files, nil
}

func restoreExternalSSLFiles(files []restoreFileEntry, sslDir string) ([]restoreFileEntry, error) {
	byName := restoreEntriesByName(files)
	cert, hasCert := byName["ssl-external/cert.pem"]
	key, hasKey := byName["ssl-external/key.pem"]
	if !hasCert && !hasKey {
		return files, nil
	}
	sslRoot, err := filepath.Abs(sslDir)
	if err != nil {
		return nil, fmt.Errorf("resolve restored SSL directory: %w", err)
	}
	certPath := filepath.Join(sslRoot, "external-cert.pem")
	keyPath := filepath.Join(sslRoot, "external-key.pem")
	updated, err := replaceExternalSSLEntries(files, cert, hasCert, key, hasKey)
	if err != nil {
		return nil, err
	}
	if err := rewriteRestoredExternalSSLConfig(updated, certPath, hasCert, keyPath, hasKey); err != nil {
		return nil, err
	}
	return updated, nil
}

func restoreEntriesByName(files []restoreFileEntry) map[string]restoreFileEntry {
	byName := make(map[string]restoreFileEntry, len(files))
	for _, file := range files {
		byName[file.name] = file
	}
	return byName
}

func replaceExternalSSLEntries(files []restoreFileEntry, cert restoreFileEntry, hasCert bool, key restoreFileEntry, hasKey bool) ([]restoreFileEntry, error) {
	updated := make([]restoreFileEntry, 0, len(files)+2)
	for _, file := range files {
		switch file.name {
		case "ssl-external/cert.pem", "ssl-external/key.pem":
			continue
		default:
			if (hasCert && file.name == "config/ssl/external-cert.pem") || (hasKey && file.name == "config/ssl/external-key.pem") {
				return nil, fmt.Errorf("archive already contains a configured external SSL restore path")
			}
			updated = append(updated, file)
		}
	}
	if hasCert {
		cert.name, cert.mode = "config/ssl/external-cert.pem", 0600
		updated = append(updated, cert)
	}
	if hasKey {
		key.name, key.mode = "config/ssl/external-key.pem", 0600
		updated = append(updated, key)
	}
	return updated, nil
}

func rewriteRestoredExternalSSLConfig(files []restoreFileEntry, certPath string, hasCert bool, keyPath string, hasKey bool) error {
	for i := range files {
		if files[i].name != "config/server.yml" {
			continue
		}
		content, err := restoreEntryBytes(files[i])
		if err != nil {
			return fmt.Errorf("read archived server.yml: %w", err)
		}
		rewritten, err := rewriteExternalSSLConfig(content, certPath, hasCert, keyPath, hasKey)
		if err != nil {
			return fmt.Errorf("rewrite archived server.yml: %w", err)
		}
		files[i].content = rewritten
		files[i].contentPath = ""
		return nil
	}
	return fmt.Errorf("archive is missing config/server.yml for external SSL path rewrite")
}

func rewriteExternalSSLConfig(data []byte, certPath string, hasCert bool, keyPath string, hasKey bool) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("server.yml root must be a mapping")
	}
	root := document.Content[0]
	ssl := yamlMappingValue(root, "ssl")
	if ssl == nil {
		ssl = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "ssl"}, ssl)
	}
	if ssl.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("ssl configuration must be a mapping")
	}
	if hasCert {
		setYAMLMappingScalar(ssl, "cert", certPath)
	}
	if hasKey {
		setYAMLMappingScalar(ssl, "key", keyPath)
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func setYAMLMappingScalar(mapping *yaml.Node, key, value string) {
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			node := mapping.Content[index+1]
			node.Kind, node.Tag, node.Value, node.Style = yaml.ScalarNode, "!!str", value, yaml.DoubleQuotedStyle
			return
		}
	}
	mapping.Content = append(mapping.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle},
	)
}

func sanitizeBackupConfigYAML(data []byte) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	if len(document.Content) == 0 {
		return data, nil
	}
	root := document.Content[0]
	server := yamlMappingValue(root, "server")
	if server == nil {
		return data, nil
	}
	if token := yamlMappingValue(server, "token"); token != nil && token.Kind == yaml.ScalarNode {
		token.Value, token.Tag = "", "!!str"
	}
	if backup := yamlMappingValue(server, "backup"); backup != nil {
		if password := yamlMappingValue(backup, "encryption_password"); password != nil && password.Kind == yaml.ScalarNode && password.Value != "" {
			password.Value, password.Tag, password.Style = "********", "!!str", yaml.DoubleQuotedStyle
		}
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func yamlMappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			return node.Content[index+1]
		}
	}
	return nil
}

func addSnapshotFileToTar(tw *tar.Writer, sourcePath, tarPath string, base map[string]BackupFile, contentHash hash.Hash) (*BackupFile, BackupFile, error) {
	info, err := os.Stat(sourcePath)
	if err != nil {
		return nil, BackupFile{}, err
	}
	record, err := snapshotFileRecord(sourcePath, tarPath, info)
	if err != nil {
		return nil, BackupFile{}, err
	}
	if previous, exists := base[tarPath]; exists && previous.Size == record.Size && previous.MTime == record.MTime && previous.SHA256 == record.SHA256 {
		return nil, record, nil
	}
	if err := writeSnapshotFileToTar(tw, sourcePath, tarPath, info, record, contentHash); err != nil {
		return nil, record, err
	}
	return &record, record, nil
}

func snapshotFileRecord(sourcePath, tarPath string, info os.FileInfo) (BackupFile, error) {
	file, err := os.Open(sourcePath)
	if err != nil {
		return BackupFile{}, err
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return BackupFile{}, errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return BackupFile{}, err
	}
	return BackupFile{Path: tarPath, Size: info.Size(), MTime: info.ModTime().Unix(), SHA256: hex.EncodeToString(hasher.Sum(nil))}, nil
}

func writeSnapshotFileToTar(tw *tar.Writer, sourcePath, tarPath string, info os.FileInfo, record BackupFile, contentHash hash.Hash) error {
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	header.Name = tarPath
	header.Mode = 0600
	header.ModTime = time.Unix(record.MTime, 0).UTC()
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	file, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	writer := io.Writer(tw)
	if contentHash != nil {
		_, _ = contentHash.Write([]byte(tarPath))
		_, _ = contentHash.Write([]byte{0})
		writer = io.MultiWriter(tw, contentHash)
	}
	if _, err := io.Copy(writer, file); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return err
	}
	if contentHash != nil {
		_, _ = contentHash.Write([]byte{0})
	}
	return nil
}

func addBytesToTar(tw *tar.Writer, tarPath string, data []byte, base map[string]BackupFile, contentHash hash.Hash) (*BackupFile, BackupFile, error) {
	sum := sha256.Sum256(data)
	record := BackupFile{Path: tarPath, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	if previous, exists := base[tarPath]; exists && previous.Size == record.Size && previous.SHA256 == record.SHA256 {
		return nil, record, nil
	}
	header := &tar.Header{Name: tarPath, Mode: 0600, Size: int64(len(data)), ModTime: time.Unix(0, 0).UTC(), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(header); err != nil {
		return nil, BackupFile{}, err
	}
	if contentHash != nil {
		_, _ = contentHash.Write([]byte(tarPath))
		_, _ = contentHash.Write([]byte{0})
		_, _ = contentHash.Write(data)
		_, _ = contentHash.Write([]byte{0})
	}
	if _, err := tw.Write(data); err != nil {
		return nil, record, err
	}
	return &record, record, nil
}

// UpdateInfo contains update information
type UpdateInfo struct {
	CurrentVersion  string
	LatestVersion   string
	UpdateAvailable bool
	ReleaseURL      string
	ReleaseNotes    string
	DownloadURL     string
	PublishedAt     time.Time
}

// UpdateCheckState is the last successful release-channel check consumed by --status.
type UpdateCheckState struct {
	Channel        string
	CurrentVersion string
	LatestVersion  string
	Available      bool
	CheckedAt      time.Time
}

// RecordUpdateCheck stores a successful manual or scheduled update check.
func (m *MaintenanceManager) RecordUpdateCheck(ctx context.Context, info *UpdateInfo, checkedAt time.Time) error {
	if m.appDB == nil {
		return fmt.Errorf("update check database is unavailable")
	}
	if info == nil {
		return fmt.Errorf("update check result is nil")
	}
	latestVersion := info.LatestVersion
	if latestVersion == "" {
		latestVersion = info.CurrentVersion
	}
	available := 0
	if info.UpdateAvailable {
		available = 1
	}
	return m.appDB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO update_check_state (id, channel, current_version, latest_version, available, checked_at) VALUES ('server', ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET channel = excluded.channel, current_version = excluded.current_version, latest_version = excluded.latest_version, available = excluded.available, checked_at = excluded.checked_at`, m.GetUpdateBranch(), info.CurrentVersion, latestVersion, available, checkedAt.UTC().Unix())
		if err != nil {
			return fmt.Errorf("persist update check result: %w", err)
		}
		return nil
	})
}

// ReadUpdateCheckState returns the last successful release-channel check.
func (m *MaintenanceManager) ReadUpdateCheckState(ctx context.Context) (*UpdateCheckState, error) {
	if m.appDB == nil {
		return nil, fmt.Errorf("update check database is unavailable")
	}
	var state UpdateCheckState
	var available int
	var checkedAt int64
	err := m.appDB.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		if err := reader.QueryRowContext(readCtx, `SELECT channel, current_version, latest_version, available, checked_at FROM update_check_state WHERE id = 'server'`).Scan(&state.Channel, &state.CurrentVersion, &state.LatestVersion, &available, &checkedAt); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	state.Available = available != 0
	state.CheckedAt = time.Unix(checkedAt, 0).UTC()
	return &state, nil
}

// ClaimUpdateAvailableNotification returns true once for each newly available
// release version and records the last version in persistent server state.
func (m *MaintenanceManager) ClaimUpdateAvailableNotification(ctx context.Context, releaseVersion string) (bool, error) {
	if m.appDB == nil {
		return false, fmt.Errorf("update notification state database is unavailable")
	}
	claimed := false
	err := m.appDB.Write(ctx, func(tx *sql.Tx) error {
		var prior string
		err := tx.QueryRowContext(ctx, `SELECT value FROM server_state WHERE key = 'update_notified_version'`).Scan(&prior)
		if err == nil && prior == releaseVersion {
			return nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO server_state (key, value, updated_at) VALUES ('update_notified_version', ?, CURRENT_TIMESTAMP) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP`, releaseVersion)
		if err == nil {
			claimed = true
		}
		return err
	})
	return claimed, err
}

// GitHubRelease represents a GitHub release
type GitHubRelease struct {
	TagName     string        `json:"tag_name"`
	HTMLURL     string        `json:"html_url"`
	Body        string        `json:"body"`
	Prerelease  bool          `json:"prerelease"`
	PublishedAt time.Time     `json:"published_at"`
	Assets      []GitHubAsset `json:"assets"`
}

// GitHubAsset represents a GitHub release asset
type GitHubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// compareVersions compares versions only when both inputs use the same strict format.
// Different formats and malformed versions are incomparable and return zero.
func compareVersions(a, b string) int {
	aBeta, bBeta := isBetaVersion(a), isBetaVersion(b)
	if aBeta && bBeta {
		aTimestamp, bTimestamp := isTimestampBetaVersion(a), isTimestampBetaVersion(b)
		if aTimestamp != bTimestamp {
			return 0
		}
		if aTimestamp {
			return compareTimestampBetaVersions(a, b)
		}
		return semver.Compare("v"+strings.TrimSuffix(a, "-beta"), "v"+strings.TrimSuffix(b, "-beta"))
	}
	if aBeta || bBeta {
		return 0
	}
	if !isStableVersion(a) || !isStableVersion(b) {
		return 0
	}
	return semver.Compare("v"+a, "v"+b)
}

func isBetaVersion(version string) bool {
	if isTimestampBetaVersion(version) {
		return true
	}
	if !strings.HasSuffix(version, "-beta") || strings.Contains(version, "+") {
		return false
	}
	base := strings.TrimSuffix(version, "-beta")
	return isStableVersion(base)
}

func isTimestampBetaVersion(version string) bool {
	if len(version) != len("20060102150405-beta") || !strings.HasSuffix(version, "-beta") {
		return false
	}
	parsed, err := time.Parse("20060102150405-beta", version)
	return err == nil && parsed.UTC().Format("20060102150405-beta") == version
}

func compareTimestampBetaVersions(a, b string) int {
	if a > b {
		return 1
	}
	if a < b {
		return -1
	}
	return 0
}

func isStableVersion(version string) bool {
	if strings.Contains(version, "+") {
		return false
	}
	parsed := "v" + version
	return semver.IsValid(parsed) && semver.Canonical(parsed) == parsed && semver.Prerelease(parsed) == "" && semver.Build(parsed) == ""
}

func isNewerRelease(latest, current string, publishedAt, currentPublishedAt time.Time, hasCurrentRelease bool, buildEpoch int64) bool {
	if latest == current {
		return false
	}
	latestIsBeta := isBetaVersion(latest)
	currentIsBeta := isBetaVersion(current)
	latestIsStable := isStableVersion(normalizeReleaseTag(latest))
	currentIsStable := isStableVersion(normalizeReleaseTag(current))
	if latestIsBeta && currentIsBeta && isTimestampBetaVersion(latest) == isTimestampBetaVersion(current) || latestIsStable && currentIsStable {
		return compareVersions(latest, current) > 0
	}
	baseline := int64(0)
	if hasCurrentRelease {
		baseline = currentPublishedAt.Unix()
	} else {
		baseline = buildEpoch
	}
	if latest == "devel" {
		return baseline > 0 && publishedAt.After(time.Unix(baseline, 0).Add(time.Hour))
	}
	return baseline > 0 && publishedAt.Unix() > baseline
}

// BackupInfo contains information about a backup file
type BackupInfo struct {
	Filename  string
	Path      string
	Size      int64
	Modified  time.Time
	SizeHuman string
}

// ListBackups lists all available backups in the backup directory
func (m *MaintenanceManager) ListBackups() ([]BackupInfo, error) {
	primary, fallback := m.resolvedPrimaryBackupDir(), m.fallbackBackupDir()
	directories := []string{primary}
	if !sameBackupDirectory(primary, fallback) {
		directories = append(directories, fallback)
	}
	byName := make(map[string]BackupInfo)
	var directoryErrors []error
	readableDirectories := 0
	for _, backupDir := range directories {
		files, err := os.ReadDir(backupDir)
		if os.IsNotExist(err) {
			readableDirectories++
			continue
		}
		if err != nil {
			directoryErrors = append(directoryErrors, fmt.Errorf("failed to read backup directory %q: %w", backupDir, err))
			continue
		}
		readableDirectories++
		for _, backup := range collectBackupInfo(backupDir, files) {
			current, exists := byName[backup.Filename]
			if !exists || backup.Modified.After(current.Modified) {
				byName[backup.Filename] = backup
			}
		}
	}
	if readableDirectories == 0 {
		return nil, errors.Join(directoryErrors...)
	}
	backups := make([]BackupInfo, 0, len(byName))
	for _, backup := range byName {
		backups = append(backups, backup)
	}
	sort.Slice(backups, func(i, j int) bool { return backupInfoNewer(backups[i], backups[j]) })
	return backups, nil
}

func collectBackupInfo(backupDir string, files []os.DirEntry) []BackupInfo {
	backups := make([]BackupInfo, 0, len(files))
	for _, file := range files {
		if file.IsDir() || !isManagedBackupArchive(file.Name()) {
			continue
		}
		info, err := file.Info()
		if err != nil {
			continue
		}
		backups = append(backups, BackupInfo{
			Filename: file.Name(), Path: filepath.Join(backupDir, file.Name()),
			Size: info.Size(), Modified: info.ModTime(), SizeHuman: formatBytes(info.Size()),
		})
	}
	return backups
}

// formatBytes formats bytes as human-readable size
func formatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
