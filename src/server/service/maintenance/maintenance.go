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
	logger *logging.AppLogger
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

// SetLogger attaches the audit logger used to emit the PART 21 backup audit
// events (backup.created, backup.retention_cleanup, backup.verification_failed,
// backup.daily_updated, backup.skipped_disk_full). Safe to call with nil.
func (m *MaintenanceManager) SetLogger(logger *logging.AppLogger) {
	m.logger = logger
}

// audit emits a PART 21 backup audit event via the attached logger, if any.
// actorType is always "system" per AI.md PART 11 (scheduler/CLI-triggered, no
// end-user actor); actorIP is empty since backup operations are not HTTP requests.
func (m *MaintenanceManager) audit(event, result string, details map[string]interface{}) {
	if m.logger == nil {
		return
	}
	m.logger.Audit(event, "system", "system", "", result, details)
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
	secrets := make(map[string]string)
	ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutSimpleSelect)
	defer cancel()
	err := db.Read(ctx, func(readCtx context.Context, reader dbstore.Reader) error {
		rows, err := reader.QueryContext(readCtx, "SELECT key, value FROM app_secrets ORDER BY key")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var key, value string
			if err := rows.Scan(&key, &value); err != nil {
				return err
			}
			secrets[key] = value
		}
		return rows.Err()
	})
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
		return m.backupIncremental(backupFile, password)
	})
}

func (m *MaintenanceManager) backupIncremental(backupFile, password string) error {
	defaultFilename := backupFile == ""
	if backupFile == "" {
		// Fixed filename per PART 21: only the newest hourly incremental is kept.
		ext := ".tar.gz"
		if password != "" {
			ext += ".enc"
		}
		backupFile = filepath.Join(m.paths.Backup, "vidveil-hourly"+ext)
	}
	options := BackupOptions{
		Filename:    backupFile,
		Password:    password,
		IncludeData: true,
		MaxBackups:  1,
		Type:        "incremental",
		SnapshotAt:  time.Now().UTC(),
	}
	baseInfo, baseManifest, err := m.latestFullManifest(password)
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
	temporary, err := projectpath.NewProjectRunDir("backup")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(temporary, 0700); err != nil {
		_ = os.RemoveAll(temporary)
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
	ext := ".tar.gz"
	if opts.Password != "" {
		ext = ".tar.gz.enc"
	}

	// Step 3-4: write changes against the previous full before creating today's full.
	fullOpts := opts
	fullOpts.Type = "full"
	fullOpts.SnapshotAt = snapshot
	if fullOpts.Filename == "" {
		dateStr := snapshot.Format("2006-01-02")
		dateName := filepath.Join(m.paths.Backup, fmt.Sprintf("vidveil_backup_%s%s", dateStr, ext))
		fullOpts.Filename = dateName
		if _, err := os.Stat(dateName); err == nil {
			stamp := snapshot.Format("2006-01-02_150405")
			fullOpts.Filename = filepath.Join(m.paths.Backup, fmt.Sprintf("vidveil_backup_%s%s", stamp, ext))
			for suffix := 2; ; suffix++ {
				if _, err := os.Stat(fullOpts.Filename); os.IsNotExist(err) {
					break
				}
				fullOpts.Filename = filepath.Join(m.paths.Backup, fmt.Sprintf("vidveil_backup_%s_%d%s", stamp, suffix, ext))
			}
		}
	}
	baseInfo, baseManifest, baseErr := m.latestFullManifest(opts.Password)
	if baseErr == nil {
		// Daily incremental is cumulative against the previous full, never chained.
		dailyOpts := opts
		dailyOpts.Type = "incremental"
		dailyOpts.SnapshotAt = snapshot
		dailyOpts.BaseBackup = baseInfo.Filename
		dailyOpts.BaseSHA256 = baseManifest.SHA256
		dailyOpts.BaseFiles = make(map[string]BackupFile, len(baseManifest.Files))
		for _, file := range baseManifest.Files {
			dailyOpts.BaseFiles[file.Path] = file
		}
		dailyOpts.Filename = filepath.Join(m.paths.Backup, fmt.Sprintf("vidveil-daily%s", ext))
		dailyOpts.MaxBackups = 1
		dailyOpts.KeepWeekly = 0
		dailyOpts.KeepMonthly = 0
		dailyOpts.KeepYearly = 0
		dailyOpts.MaxTotalSize = ""
		if err := m.backupWithDatabaseSnapshot(dailyOpts, false, dbSnapshot); err != nil {
			return fmt.Errorf("daily incremental backup failed: %w", err)
		}
		if err := removeStaleIncrementalExtension(dailyOpts.Filename, dailyOpts.Password); err != nil {
			return err
		}
	} else if !errors.Is(baseErr, os.ErrNotExist) {
		passwordChanged, keyErr := m.latestFullPasswordChanged(opts.Password)
		if keyErr == nil && passwordChanged {
			fmt.Println("Info: backup password changed; skipping daily incremental and creating a new full backup")
		} else {
			fmt.Printf("Warning: skipping daily incremental because the previous full is corrupt or unavailable: %v\n", errors.Join(baseErr, keyErr))
		}
	}
	if err := m.backupWithDatabaseSnapshot(fullOpts, false, dbSnapshot); err != nil {
		return fmt.Errorf("daily full backup failed: %w", err)
	}

	// Retention applies after the new full and any incremental both verify.
	if err := m.applyRetentionWithOptions(opts.MaxBackups, opts.KeepWeekly, opts.KeepMonthly, opts.KeepYearly, opts.MaxTotalSize); err != nil {
		fmt.Printf("Warning: failed to apply retention policy after verified backup pair: %v\n", err)
	}

	// Report the updated cumulative incremental when one was produced.
	dailyOpts := opts
	dailyOpts.Filename = filepath.Join(m.paths.Backup, fmt.Sprintf("vidveil-daily%s", ext))
	dailySize := int64(0)
	if baseErr == nil {
		if info, err := os.Stat(dailyOpts.Filename); err == nil {
			dailySize = info.Size()
		}
	}
	m.audit("backup.daily_updated", "success", map[string]interface{}{
		"filename": filepath.Base(dailyOpts.Filename),
		"size":     dailySize,
	})

	return nil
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

func (m *MaintenanceManager) latestFullManifest(password string) (BackupInfo, *BackupManifest, error) {
	backups, err := m.ListBackups()
	if err != nil {
		return BackupInfo{}, nil, err
	}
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
	baseName := incremental.manifest.BaseBackup
	if baseName == "" || filepath.Base(baseName) != baseName || baseName == "." || baseName == ".." || strings.ContainsAny(baseName, `/\\`) {
		return fmt.Errorf("ERR_BASE_CORRUPT: invalid base backup filename")
	}
	basePath := filepath.Join(filepath.Dir(backupFile), baseName)
	baseData, err := readBackupArchiveLimited(basePath, m.limits.MaxArchiveBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("ERR_BASE_MISSING: cannot read base backup %q: %w", baseName, err)
		}
		return fmt.Errorf("ERR_BASE_CORRUPT: cannot read base backup %q: %w", baseName, err)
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
	base, err := loadRestoreArchiveToTemp(baseData, tempDir, m.limits)
	if err != nil {
		return fmt.Errorf("ERR_BASE_CORRUPT: cannot read base archive: %w", err)
	}
	if base.manifest.Type != "full" || validateBackupManifest(base.manifest, base.records) != nil || base.manifest.SHA256 != incremental.manifest.BaseSHA256 {
		return fmt.Errorf("ERR_BASE_CORRUPT: base manifest checksum does not match incremental")
	}
	merged := make(map[string]restoreFileEntry, len(base.files)+len(incremental.files))
	for _, file := range base.files {
		merged[file.name] = file
	}
	for _, file := range incremental.files {
		merged[file.name] = file
	}
	for _, deleted := range incremental.manifest.Deleted {
		if err := validateArchiveEntryName(deleted); err != nil {
			return fmt.Errorf("ERR_BASE_CORRUPT: invalid deleted path %q", deleted)
		}
		delete(merged, deleted)
	}
	combined := make([]restoreFileEntry, 0, len(merged))
	for _, file := range merged {
		combined = append(combined, file)
	}
	sort.Slice(combined, func(i, j int) bool { return combined[i].name < combined[j].name })
	incremental.files = combined
	return nil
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

func (m *MaintenanceManager) backupWithDatabaseSnapshot(opts BackupOptions, applyRetention bool, dbSnapshot *backupSnapshot) (retErr error) {
	if opts.Password != strings.TrimSpace(opts.Password) {
		return ErrBackupPasswordWhitespace
	}
	// Per AI.md PART 21 "Compliance Mode Enforcement": when compliance mode is
	// active (server.compliance.enabled), backup.encryption.enabled MUST be true -
	// reject unencrypted backups before touching disk.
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

	// Generate filename per PART 21: vidveil_backup_YYYY-MM-DD_HHMMSS.tar.gz
	backupFile := opts.Filename
	if backupFile == "" {
		timestamp := time.Now().UTC().Format("2006-01-02_150405")
		ext := ".tar.gz"
		if opts.Password != "" {
			ext = ".tar.gz.enc"
		}
		backupFile = filepath.Join(m.paths.Backup, fmt.Sprintf("vidveil_backup_%s%s", timestamp, ext))
	}
	if opts.Type != "incremental" {
		if _, err := os.Stat(backupFile); err == nil {
			return fmt.Errorf("backup file already exists: %s", backupFile)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect backup target: %w", err)
		}
	}

	// Ensure backup directory exists
	backupDir := filepath.Dir(backupFile)
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return fmt.Errorf("failed to create backup directory: %w", err)
	}

	// Disk-space precheck per AI.md PART 21: abort (do NOT create the backup) if
	// free space is insufficient or configured disk usage threshold is exceeded.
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

	// Create archive in memory for encryption support
	var archiveBuf bytes.Buffer
	gzWriter := gzip.NewWriter(&archiveBuf)
	tarWriter := tar.NewWriter(gzWriter)

	// Track contents for manifest, and a content-addressable hash (name+content per
	// regular file) so the manifest checksum is independent of tar/gzip metadata.
	var contents []string
	var manifestFiles []BackupFile
	contentHash := sha256.New()
	syslogTLSFiles, err := m.configuredSyslogTLSFiles()
	if err != nil {
		return fmt.Errorf("resolve configured remote syslog TLS files: %w", err)
	}
	cacheTLSFiles, err := m.configuredCacheTLSFiles()
	if err != nil {
		return fmt.Errorf("resolve configured cache TLS files: %w", err)
	}
	referencedTLSFiles, err := mergeConfiguredTLSFiles(syslogTLSFiles, cacheTLSFiles)
	if err != nil {
		return fmt.Errorf("merge configured TLS files: %w", err)
	}

	// Always include config directory (server.yml, server.db)
	var currentFiles []BackupFile
	configExcludes := []string{m.paths.SSL, m.databaseCachePath}
	for _, file := range syslogTLSFiles {
		if strings.HasPrefix(file.archivePath, "config/") {
			configExcludes = append(configExcludes, file.sourcePath)
		}
	}
	files, current, err := m.addDirToTar(tarWriter, m.paths.Config, "config", contentHash, opts.BaseFiles, configExcludes...)
	if err != nil {
		return fmt.Errorf("failed to backup config: %w", err)
	}
	manifestFiles = append(manifestFiles, files...)
	currentFiles = append(currentFiles, current...)
	contents = append(contents, "config/")
	secretFile, secretRecord, err := addBytesToTar(tarWriter, "app_secrets.json", secretData, opts.BaseFiles, contentHash)
	if err != nil {
		return fmt.Errorf("backup application secrets: %w", err)
	}
	if secretFile != nil {
		manifestFiles = append(manifestFiles, *secretFile)
	}
	currentFiles = append(currentFiles, secretRecord)
	contents = append(contents, "app_secrets.json")

	// Include data directory if requested
	if opts.IncludeData {
		databaseSource := filepath.Join(m.paths.Data, "db", "server.db")
		files, current, err := m.addDirToTar(tarWriter, m.paths.Data, "data", contentHash, opts.BaseFiles, databaseSource, m.databaseCachePath)
		if err != nil {
			return fmt.Errorf("failed to backup data: %w", err)
		}
		manifestFiles = append(manifestFiles, files...)
		currentFiles = append(currentFiles, current...)
		contents = append(contents, "data/")
	}
	if dbSnapshot != nil && dbSnapshot.database != "" {
		archived, databaseRecord, err := addSnapshotFileToTar(tarWriter, dbSnapshot.database, "data/db/server.db", opts.BaseFiles, contentHash)
		if err != nil {
			return fmt.Errorf("failed to backup SQLite database: %w", err)
		}
		if archived != nil {
			manifestFiles = append(manifestFiles, *archived)
		}
		currentFiles = append(currentFiles, databaseRecord)
		contents = append(contents, "data/db/server.db")
	}

	// Include SSL certificates if requested
	if opts.IncludeSSL {
		sslDir := m.paths.SSL
		if _, err := os.Stat(sslDir); err == nil {
			excluded := make([]string, 0, len(referencedTLSFiles))
			for _, file := range referencedTLSFiles {
				excluded = append(excluded, file.sourcePath)
			}
			files, current, err := m.addDirToTar(tarWriter, sslDir, "ssl", contentHash, opts.BaseFiles, excluded...)
			if err != nil {
				return fmt.Errorf("failed to backup ssl: %w", err)
			}
			manifestFiles = append(manifestFiles, files...)
			currentFiles = append(currentFiles, current...)
			contents = append(contents, "ssl/")
		}
	}
	for _, file := range referencedTLSFiles {
		archived, current, err := addSnapshotFileToTar(tarWriter, file.sourcePath, file.archivePath, opts.BaseFiles, contentHash)
		if err != nil {
			return fmt.Errorf("backup configured TLS file %s: %w", file.archivePath, err)
		}
		if archived != nil {
			manifestFiles = append(manifestFiles, *archived)
		}
		currentFiles = append(currentFiles, current)
	}
	if hasTLSFileUnderSSL(referencedTLSFiles) && !stringSliceContains(contents, "ssl/") {
		contents = append(contents, "ssl/")
	}

	// Create manifest
	manifestChecksum := backupManifestChecksum(manifestFiles)
	snapshot := opts.SnapshotAt
	if snapshot.IsZero() {
		snapshot = time.Now().UTC()
	}
	snapshotAt := snapshot.UTC().Format(time.RFC3339)
	backupType := opts.Type
	if backupType == "" {
		backupType = "full"
	}
	deleted := backupDeletedPaths(opts.BaseFiles, currentFiles)
	manifest := BackupManifest{
		Version:      "1.0.0",
		SourceDriver: m.sourceDriverName(),
		CreatedAt:    time.Now().Format(time.RFC3339),
		CreatedBy:    "system",
		AppVersion:   m.version,
		Contents:     contents,
		Encrypted:    opts.Password != "",
		Type:         backupType,
		SnapshotAt:   snapshotAt,
		Files:        manifestFiles,
		SHA256:       manifestChecksum,
		BaseBackup:   opts.BaseBackup,
		BaseSHA256:   opts.BaseSHA256,
		Deleted:      deleted,
	}
	if opts.Password != "" {
		manifest.EncryptionMethod = "AES-256-GCM"
	}

	// Add manifest to archive
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode backup manifest: %w", err)
	}
	manifestHeader := &tar.Header{
		Name:    "manifest.json",
		Mode:    0644,
		Size:    int64(len(manifestData)),
		ModTime: time.Now(),
	}
	if err := tarWriter.WriteHeader(manifestHeader); err != nil {
		return fmt.Errorf("failed to write manifest header: %w", err)
	}
	if _, err := tarWriter.Write(manifestData); err != nil {
		return fmt.Errorf("failed to write manifest: %w", err)
	}

	// Close both archive layers before treating the in-memory bytes as complete.
	if err := tarWriter.Close(); err != nil {
		return fmt.Errorf("close backup tar archive: %w", err)
	}
	if err := gzWriter.Close(); err != nil {
		return fmt.Errorf("close backup gzip archive: %w", err)
	}

	// Calculate checksum
	archiveData := archiveBuf.Bytes()
	checksum := sha256.Sum256(archiveData)
	checksumStr := "sha256:" + hex.EncodeToString(checksum[:])

	// Write final archive (encrypted or plain)
	var finalData []byte
	if opts.Password != "" {
		// Encrypt with AES-256-GCM using Argon2id key derivation
		encrypted, err := m.encryptBackupWithBase(archiveData, opts.Password, opts.BaseBackup)
		if err != nil {
			return fmt.Errorf("failed to encrypt backup: %w", err)
		}
		finalData = encrypted
	} else {
		finalData = archiveData
	}

	// Verify a private temporary archive before replacing any existing good
	// backup at the target filename.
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
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set temporary backup permissions: %w", err)
	}
	if _, err := tmp.Write(finalData); err != nil {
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
	if err := m.verifyBackup(tmpBackup, checksumStr, opts.Password); err != nil {
		if removeErr := os.Remove(tmpBackup); removeErr != nil && !os.IsNotExist(removeErr) {
			return fmt.Errorf("backup verification failed: %w (remove failed archive: %v)", err, removeErr)
		}
		m.audit("backup.verification_failed", "failure", map[string]interface{}{
			"filename": filepath.Base(backupFile),
			"check":    err.Error(),
		})
		return fmt.Errorf("backup verification failed: %w", err)
	}
	if err := replaceBackupFile(tmpBackup, backupFile); err != nil {
		return fmt.Errorf("install verified backup: %w", err)
	}

	fmt.Printf("Backup created: %s\n", backupFile)
	fmt.Printf("Checksum: %s\n", checksumStr)
	m.audit("backup.created", "success", map[string]interface{}{
		"filename":  filepath.Base(backupFile),
		"size":      len(finalData),
		"encrypted": opts.Password != "",
		"verified":  true,
	})
	if applyRetention && sameBackupDirectory(backupDir, m.paths.Backup) {
		maxBackups := opts.MaxBackups
		if maxBackups == 0 {
			maxBackups = 1
		}
		if err := m.applyRetentionWithOptions(maxBackups, opts.KeepWeekly, opts.KeepMonthly, opts.KeepYearly, opts.MaxTotalSize); err != nil {
			fmt.Printf("Warning: failed to apply retention policy after verified backup: %v\n", err)
		}
	}
	return nil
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

		backupBytesBefore, _ := directoryRegularFileBytes(m.paths.Backup)
		maxBackups := retention.MaxBackups
		if maxBackups < 1 {
			maxBackups = 1
		}
		if err := m.applyRetentionWithOptions(maxBackups, retention.KeepWeekly, retention.KeepMonthly, retention.KeepYearly, retention.MaxTotalSize); err != nil {
			failures = append(failures, fmt.Errorf("apply backup retention during disk cleanup: %w", err))
		} else {
			backupBytesAfter, _ := directoryRegularFileBytes(m.paths.Backup)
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
		sort.Slice(backups, func(i, j int) bool {
			return backups[i].Modified.After(backups[j].Modified)
		})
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
	if len(baseName) > 255 || strings.ContainsAny(baseName, `/\\`) || strings.ContainsRune(baseName, 0) || !utf8.ValidString(baseName) || baseName == "." || baseName == ".." {
		return nil, fmt.Errorf("invalid backup base filename")
	}
	// Generate salt
	salt := make([]byte, 16)
	if _, err := io.ReadFull(cryptoRand.Reader, salt); err != nil {
		return nil, err
	}

	// Derive key using Argon2id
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

	// Generate nonce
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(cryptoRand.Reader, nonce); err != nil {
		return nil, err
	}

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
	ciphertext := gcm.Seal(nil, nonce, data, header)
	result := append(header, ciphertext...)

	return result, nil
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
func (m *MaintenanceManager) verifyBackup(backupFile, expectedChecksum, password string) (retErr error) {
	// Check 1: File exists
	info, err := os.Stat(backupFile)
	if err != nil {
		return fmt.Errorf("backup file missing: %w", err)
	}

	// Check 2: Size > 0
	if info.Size() == 0 {
		return fmt.Errorf("backup file is empty")
	}

	data, err := os.ReadFile(backupFile)
	if err != nil {
		return fmt.Errorf("failed to read backup: %w", err)
	}

	// Check 4: Decrypt test (if encrypted)
	headerBase := ""
	if password != "" {
		headerBase, err = backupHeaderBaseName(data)
		if err != nil {
			return fmt.Errorf("decrypt test failed: %w", err)
		}
		data, err = m.decryptBackup(data, password)
		if err != nil {
			return fmt.Errorf("decrypt test failed: %w", err)
		}
	}

	// Check 3: Checksum valid — SHA-256 of (decrypted) archive must match manifest
	checksum := sha256.Sum256(data)
	actualChecksum := "sha256:" + hex.EncodeToString(checksum[:])
	if actualChecksum != expectedChecksum {
		return fmt.Errorf("checksum mismatch: expected %s, got %s", expectedChecksum, actualChecksum)
	}

	// Checks 5, 6, 7: extract to temp dir, parse manifest, verify database
	tmpDir, err := projectpath.NewProjectRunDir("backup-verify")
	if err != nil {
		return fmt.Errorf("failed to create temp dir: %w", err)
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

	tarReader := tar.NewReader(gzReader)
	var manifestData []byte
	var dbData []byte
	var manifestFiles []BackupFile

	// Check 6: Content extraction — test-extract every entry to temp dir
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid tar: %w", err)
		}

		// Sanitize path to prevent path traversal
		cleanName := filepath.Clean(header.Name)
		destPath := filepath.Join(tmpDir, cleanName)

		if header.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(destPath, 0700); err != nil {
				return fmt.Errorf("failed to extract directory %s: %w", header.Name, err)
			}
			continue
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

		if cleanName == "manifest.json" {
			manifestData = contents
		} else if header.Typeflag == tar.TypeReg {
			digest := sha256.Sum256(contents)
			manifestFiles = append(manifestFiles, BackupFile{
				Path: header.Name, Size: int64(len(contents)), MTime: header.ModTime.Unix(), SHA256: hex.EncodeToString(digest[:]),
			})
		}
		if filepath.Base(cleanName) == "server.db" {
			dbData = contents
		}
	}

	// Check 5: Manifest readable — must be present and JSON-parseable
	if manifestData == nil {
		return fmt.Errorf("missing manifest.json")
	}
	var manifest BackupManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return fmt.Errorf("manifest.json not parseable: %w", err)
	}
	if manifest.Version == "" {
		return fmt.Errorf("manifest.json missing version field")
	}
	if err := validateBackupManifest(manifest, manifestFiles); err != nil {
		return err
	}
	if manifest.Type == "incremental" {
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
	}

	// Check 7: Database integrity — verify SQLite magic header
	if dbData != nil {
		if err := verifySQLiteIntegrity(dbData); err != nil {
			return fmt.Errorf("database integrity check failed: %w", err)
		}
	}

	return nil
}

// TestBackup validates an archive without writing to live configuration or data.
func (m *MaintenanceManager) TestBackup(backupFile, password string) (result BackupTestResult, retErr error) {
	result.Filename = backupFile
	if password != strings.TrimSpace(password) {
		return result, ErrBackupPasswordWhitespace
	}
	if backupFile == "" {
		var err error
		backupFile, err = m.latestSnapshotBackup()
		if err != nil {
			return result, err
		}
		result.Filename = backupFile
	}
	if strings.HasSuffix(backupFile, ".enc") && password == "" {
		return result, fmt.Errorf("backup password required to test encrypted backup")
	}
	archiveData, err := os.ReadFile(backupFile)
	if err != nil {
		return result, fmt.Errorf("read backup: %w", err)
	}
	if strings.HasSuffix(backupFile, ".enc") || password != "" {
		archiveData, err = m.decryptBackup(archiveData, password)
		if err != nil {
			return result, fmt.Errorf("password_mismatch: decrypt backup: %w", err)
		}
	}
	tempDir, err := projectpath.NewProjectRunDir("backup-test")
	if err != nil {
		return result, fmt.Errorf("create backup test temporary directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(tempDir); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("remove backup test temporary directory: %w", err))
		}
	}()
	entry, err := loadRestoreArchiveToTemp(archiveData, tempDir, m.limits)
	if err != nil {
		return result, err
	}
	if err := validateBackupManifest(entry.manifest, entry.records); err != nil {
		return result, err
	}
	result.ChecksumVerified = true
	result.ManifestVerified = true
	if entry.manifest.Type == "incremental" {
		if err := m.combineIncrementalRestore(backupFile, password, tempDir, entry); err != nil {
			return result, err
		}
	}

	var databasePath, publicKeyPath, encryptedPrivateKeyPath, appSecretsPath string
	for _, file := range entry.files {
		switch file.name {
		case "data/db/server.db", "config/server.db":
			databasePath = file.contentPath
		case "app_secrets.json":
			appSecretsPath = file.contentPath
		case "config/security/pgp.pub.asc":
			publicKeyPath = file.contentPath
		case "config/security/pgp.priv.asc.enc":
			encryptedPrivateKeyPath = file.contentPath
		}
	}
	if appSecretsPath == "" {
		return result, fmt.Errorf("backup is missing app_secrets.json")
	}
	secretBytes, err := os.ReadFile(appSecretsPath)
	if err != nil {
		return result, fmt.Errorf("read backed up app_secrets.json: %w", err)
	}
	var appSecrets map[string]string
	if err := json.Unmarshal(secretBytes, &appSecrets); err != nil {
		return result, fmt.Errorf("decode backed up app_secrets.json: %w", err)
	}
	if databasePath != "" {
		databaseBytes, err := os.ReadFile(databasePath)
		if err != nil {
			return result, fmt.Errorf("read backed up database: %w", err)
		}
		if err := verifySQLiteIntegrity(databaseBytes); err != nil {
			return result, fmt.Errorf("verify backed up database: %w", err)
		}
		db, err := database.OpenReadOnlySQLite(databasePath)
		if err != nil {
			return result, fmt.Errorf("open backed up database: %w", err)
		}
		defer func() {
			if err := db.Close(); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("close verified backup database: %w", err))
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), database.TimeoutSimpleSelect)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			return result, fmt.Errorf("verify backed up database: %w", err)
		}
		result.DatabaseVerified = true
	}
	if publicKeyPath == "" || encryptedPrivateKeyPath == "" {
		return result, fmt.Errorf("backup is missing the PGP keypair")
	}
	encodedSecret := appSecrets["installation_secret"]
	if encodedSecret == "" {
		return result, fmt.Errorf("backed up app_secrets.json is missing installation_secret")
	}
	installationSecret, err := base64.StdEncoding.DecodeString(encodedSecret)
	if err != nil {
		return result, fmt.Errorf("decode backed up installation_secret: %w", err)
	}
	encryptedPrivateKey, err := os.ReadFile(encryptedPrivateKeyPath)
	if err != nil {
		return result, fmt.Errorf("read backed up encrypted PGP private key: %w", err)
	}
	privateKey, err := pgp.DecryptPrivateKey(encryptedPrivateKey, installationSecret)
	if err != nil {
		return result, fmt.Errorf("decrypt backed up PGP private key: %w", err)
	}
	keypair, _, _, err := pgp.ParsePrivateKey(privateKey)
	if err != nil {
		return result, fmt.Errorf("parse backed up PGP private key: %w", err)
	}
	publicKey, err := os.ReadFile(publicKeyPath)
	if err != nil {
		return result, fmt.Errorf("read backed up PGP public key: %w", err)
	}
	verificationConfig := filepath.Join(tempDir, "verify-config")
	securityDir := filepath.Join(verificationConfig, "security")
	if err := os.MkdirAll(securityDir, 0700); err != nil {
		return result, fmt.Errorf("prepare PGP fingerprint verification: %w", err)
	}
	if err := os.WriteFile(filepath.Join(securityDir, pgp.StagedPublicKeyFile), publicKey, 0600); err != nil {
		return result, fmt.Errorf("stage backed up PGP public key: %w", err)
	}
	publicFingerprint, err := pgp.StagedFingerprint(verificationConfig)
	if err != nil {
		return result, fmt.Errorf("read backed up PGP public fingerprint: %w", err)
	}
	if keypair.Fingerprint != publicFingerprint {
		return result, fmt.Errorf("backed up PGP public and private key fingerprints do not match")
	}
	result.PGPKeypairVerified = true
	return result, nil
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
	if maxBackups <= 0 {
		// Default per PART 21
		maxBackups = 1
	}

	backups, err := m.ListBackups()
	if err != nil {
		return err
	}
	allBackups := backups
	countBackups := make([]BackupInfo, 0, len(backups))
	for _, backup := range backups {
		if !isRollingIncremental(backup.Filename) {
			countBackups = append(countBackups, backup)
		}
	}
	backups = countBackups

	// Sort by modified time, newest first
	sort.Slice(backups, func(i, j int) bool {
		return backups[i].Modified.After(backups[j].Modified)
	})

	// Track which backups to keep (index -> reason)
	keep := make(map[int]string)

	// Count trackers
	yearlyKept := 0
	monthlyKept := 0
	weeklyKept := 0
	dailyKept := 0

	// Pass 1: Mark yearly backups (Jan 1st) - highest priority
	for i, b := range backups {
		if keepYearly > 0 && yearlyKept < keepYearly {
			// Check if this is a Jan 1st backup
			if b.Modified.Month() == time.January && b.Modified.Day() == 1 {
				keep[i] = "yearly"
				yearlyKept++
			}
		}
	}

	// Pass 2: Mark monthly backups (1st of month)
	for i, b := range backups {
		// Already kept
		if _, ok := keep[i]; ok {
			continue
		}
		if keepMonthly > 0 && monthlyKept < keepMonthly {
			// Check if this is a 1st of month backup
			if b.Modified.Day() == 1 {
				keep[i] = "monthly"
				monthlyKept++
			}
		}
	}

	// Pass 3: Mark weekly backups (Sunday)
	for i, b := range backups {
		// Already kept
		if _, ok := keep[i]; ok {
			continue
		}
		if keepWeekly > 0 && weeklyKept < keepWeekly {
			// Check if this is a Sunday backup
			if b.Modified.Weekday() == time.Sunday {
				keep[i] = "weekly"
				weeklyKept++
			}
		}
	}

	// Pass 4: Mark daily backups (max_backups) - lowest priority
	for i := range backups {
		// Already kept
		if _, ok := keep[i]; ok {
			continue
		}
		if dailyKept < maxBackups {
			keep[i] = "daily"
			dailyKept++
		}
	}

	// Delete backups not marked for keeping
	protectedBases := protectedBackupBases(allBackups)
	var deleted []string
	for i, b := range backups {
		if _, ok := keep[i]; !ok {
			// Skip incremental files (vidveil-daily.tar.gz, vidveil-hourly.tar.gz)
			if isRollingIncremental(b.Filename) {
				continue
			}
			if protectedBases[b.Filename] {
				continue
			}
			if err := os.Remove(b.Path); err != nil {
				fmt.Printf("Warning: failed to delete old backup %s: %v\n", b.Filename, err)
			} else {
				fmt.Printf("Deleted old backup: %s\n", b.Filename)
				deleted = append(deleted, b.Filename)
			}
		}
	}
	if len(deleted) > 0 {
		m.audit("backup.retention_cleanup", "success", map[string]interface{}{
			"deleted_files": deleted,
			"reason":        "retention_policy",
			"remaining":     len(keep),
		})
	}

	// Prune unprotected full/manual archives toward the max_total_size target.
	if err := m.enforceMaxTotalSize(maxTotalSize, protectedBases); err != nil {
		fmt.Printf("Warning: failed to enforce max_total_size: %v\n", err)
	}

	return nil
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
func (m *MaintenanceManager) enforceMaxTotalSize(maxTotalSize string, protectedArgs ...map[string]bool) error {
	protected := map[string]bool{}
	if len(protectedArgs) > 0 && protectedArgs[0] != nil {
		protected = protectedArgs[0]
	}
	limit, enabled, err := m.parseSizeString(maxTotalSize, m.paths.Backup)
	if err != nil {
		return err
	}
	if !enabled || limit == 0 {
		return nil
	}

	backups, err := m.ListBackups()
	if err != nil {
		return err
	}

	var total int64
	for _, b := range backups {
		total += b.Size
	}
	if uint64(total) <= limit {
		return nil
	}

	// Oldest first
	sort.Slice(backups, func(i, j int) bool {
		return backups[i].Modified.Before(backups[j].Modified)
	})

	var deleted []string
	for _, b := range backups {
		if uint64(total) <= limit {
			break
		}
		if isRollingIncremental(b.Filename) {
			continue
		}
		if protected[b.Filename] {
			continue
		}
		if err := os.Remove(b.Path); err != nil {
			fmt.Printf("Warning: failed to delete old backup %s: %v\n", b.Filename, err)
			continue
		}
		fmt.Printf("Deleted old backup (max_total_size target): %s\n", b.Filename)
		deleted = append(deleted, b.Filename)
		total -= b.Size
	}
	if len(deleted) > 0 {
		m.audit("backup.retention_cleanup", "success", map[string]interface{}{
			"deleted_files": deleted,
			"reason":        "max_total_size_target",
			"remaining":     len(backups) - len(deleted),
		})
	}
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
	if uint64(protectedSize) > limit {
		fields := map[string]interface{}{"protected_bytes": protectedSize, "target_bytes": limit}
		if m.logger != nil {
			m.logger.Warn("backup.cap_exceeded_protected_restore_set", fields)
		} else {
			fmt.Printf("WARN backup.cap_exceeded_protected_restore_set: protected_bytes=%d target_bytes=%d\n", protectedSize, limit)
		}
	}

	return nil
}

// Restore restores from a backup file (simple version)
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

	// Check compressed archive size before allocating memory or decrypting it.
	if m.limits.MaxArchiveBytes == 0 {
		m.limits = DefaultRestoreLimits()
	}
	archiveFile, err := os.Open(backupFile)
	if err != nil {
		return fmt.Errorf("failed to read backup file: %w", err)
	}
	info, err := archiveFile.Stat()
	if err != nil {
		return errors.Join(fmt.Errorf("inspect backup file: %w", err), archiveFile.Close())
	}
	if info.Size() < 0 || uint64(info.Size()) > m.limits.MaxArchiveBytes {
		return errors.Join(fmt.Errorf("backup archive exceeds configured maximum of %d bytes", m.limits.MaxArchiveBytes), archiveFile.Close())
	}
	data, err := io.ReadAll(io.LimitReader(archiveFile, int64(m.limits.MaxArchiveBytes)+1))
	if err != nil {
		return errors.Join(fmt.Errorf("failed to read backup file: %w", err), archiveFile.Close())
	}
	if err := archiveFile.Close(); err != nil {
		return fmt.Errorf("close backup file: %w", err)
	}
	if uint64(len(data)) > m.limits.MaxArchiveBytes {
		return fmt.Errorf("backup archive exceeds configured maximum of %d bytes", m.limits.MaxArchiveBytes)
	}

	// Decrypt if .enc extension or password provided
	headerBase := ""
	if strings.HasSuffix(backupFile, ".enc") || password != "" {
		if password == "" {
			return fmt.Errorf("backup is encrypted, password required")
		}
		headerBase, err = backupHeaderBaseName(data)
		if err != nil {
			return fmt.Errorf("failed to decrypt backup: %w", err)
		}
		data, err = m.decryptBackup(data, password)
		if err != nil {
			return fmt.Errorf("failed to decrypt backup: %w", err)
		}
	}
	if uint64(len(data)) > m.limits.MaxArchiveBytes {
		return fmt.Errorf("decrypted backup archive exceeds configured maximum of %d bytes", m.limits.MaxArchiveBytes)
	}

	// Keep expanded archive entries in a private project-scoped temp directory
	// while validating so large restores do not buffer every file in memory.
	tempDir, err := projectpath.NewProjectRunDir("restore-expanded")
	if err != nil {
		return fmt.Errorf("create restore temporary directory: %w", err)
	}
	if err := os.Chmod(tempDir, 0700); err != nil {
		return errors.Join(fmt.Errorf("protect restore temporary directory: %w", err), os.RemoveAll(tempDir))
	}
	defer func() {
		if err := os.RemoveAll(tempDir); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("remove expanded restore temporary directory: %w", err))
		}
	}()

	// Phase 1 streams expanded entries to private temporary files, validating
	// the complete archive and checksum before touching the restore roots.
	entry, err := loadRestoreArchiveToTemp(data, tempDir, m.limits)
	if err != nil {
		return err
	}

	if entry.manifest.Version == "" {
		return fmt.Errorf("invalid backup: manifest.json missing or has empty version")
	}
	if err := validateBackupManifest(entry.manifest, entry.records); err != nil {
		return err
	}
	if entry.manifest.Type == "incremental" {
		if headerBase != "" && headerBase != entry.manifest.BaseBackup {
			return fmt.Errorf("ERR_BASE_CORRUPT: encrypted header and manifest name different base backups")
		}
		if err := m.combineIncrementalRestore(backupFile, password, tempDir, entry); err != nil {
			return err
		}
	}

	if entry.manifest.AppVersion != "" && entry.manifest.AppVersion != m.version {
		fmt.Printf("Warning: backup was created by app version %s, current version is %s\n", entry.manifest.AppVersion, m.version)
	}
	restoreFiles, applySecrets, err := m.prepareRestoredSecrets(entry.files, tempDir, entry.manifest)
	if err != nil {
		return fmt.Errorf("prepare application secrets for restore: %w", err)
	}

	// Phase 2: stage all affected roots, then swap them into place. Verification
	// and all staged writes finish before any current config/data is replaced.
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
	if limits.MaxArchiveBytes == 0 || limits.MaxExpandedBytes == 0 || limits.MaxFiles < 1 || limits.MaxPathLength < 1 {
		return nil, fmt.Errorf("restore limits must all be positive")
	}
	if uint64(len(data)) > limits.MaxArchiveBytes {
		return nil, fmt.Errorf("restore archive exceeds max_archive_size of %d bytes", limits.MaxArchiveBytes)
	}
	expandedLimit := limits.MaxExpandedBytes
	if expandedLimit >= uint64(^uint64(0)>>1) {
		return nil, fmt.Errorf("configured restore expanded limit is too large")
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
	tarReader := tar.NewReader(limitedReader)
	archive := &restoreArchive{contentHash: sha256.New()}
	manifestSeen := false
	fileCount := 0
	advertisedExpanded := uint64(0)

	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read tar: %w", err)
		}
		if err := validateArchiveEntryName(header.Name); err != nil {
			return nil, fmt.Errorf("invalid backup entry %q: %w", header.Name, err)
		}
		if len(header.Name) > limits.MaxPathLength {
			return nil, fmt.Errorf("restore entry path exceeds max_path_length of %d bytes", limits.MaxPathLength)
		}
		if header.Mode&0o6000 != 0 {
			return nil, fmt.Errorf("backup entry %q has setuid or setgid permission bits", header.Name)
		}
		if header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("backup entry %q uses an unsupported special file type", header.Name)
		}
		fileCount++
		if fileCount > limits.MaxFiles {
			return nil, fmt.Errorf("restore archive exceeds max_files of %d", limits.MaxFiles)
		}
		if header.Typeflag == tar.TypeReg {
			if header.Size < 0 {
				return nil, fmt.Errorf("restore entry %q has a negative size", header.Name)
			}
			entrySize := uint64(header.Size)
			if entrySize > limits.MaxExpandedBytes-advertisedExpanded {
				return nil, fmt.Errorf("restore archive exceeds max_expanded_size")
			}
			advertisedExpanded += entrySize
		}

		if header.Name == "manifest.json" {
			if manifestSeen {
				return nil, fmt.Errorf("backup contains multiple manifest.json entries")
			}
			manifestSeen = true
			manifestData, err := io.ReadAll(tarReader)
			if err != nil {
				return nil, fmt.Errorf("failed to read manifest: %w", err)
			}
			if err := json.Unmarshal(manifestData, &archive.manifest); err != nil {
				return nil, fmt.Errorf("failed to parse manifest: %w", err)
			}
			continue
		}

		// Only these prefixes are ever extracted; others are ignored per Phase 2.
		relevant := header.Name == "app_secrets.json" ||
			strings.HasPrefix(header.Name, "config/") ||
			strings.HasPrefix(header.Name, "data/") ||
			strings.HasPrefix(header.Name, "ssl/")
		if !relevant {
			continue
		}

		if header.Typeflag == tar.TypeDir {
			archive.files = append(archive.files, restoreFileEntry{name: header.Name, isDir: true, mode: header.Mode})
			continue
		}

		archive.contentHash.Write([]byte(header.Name))
		archive.contentHash.Write([]byte{0})
		fileHasher := sha256.New()
		entry, err := store(header, io.TeeReader(tarReader, io.MultiWriter(archive.contentHash, fileHasher)))
		if err != nil {
			return nil, fmt.Errorf("read file %s: %w", header.Name, err)
		}
		archive.contentHash.Write([]byte{0})
		archive.records = append(archive.records, BackupFile{
			Path: header.Name, Size: header.Size, MTime: header.ModTime.Unix(), SHA256: hex.EncodeToString(fileHasher.Sum(nil)),
		})
		archive.files = append(archive.files, entry)
	}
	if limitedReader.exceeded {
		return nil, fmt.Errorf("restore archive exceeds max_expanded_size")
	}

	return archive, nil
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
	currentVersion := strings.TrimPrefix(m.version, "v")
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
	latestVersion := strings.TrimPrefix(release.TagName, "v")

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
	if !r.Prerelease {
		if !strings.HasPrefix(r.TagName, "v") {
			return false
		}
		version := "v" + strings.TrimPrefix(r.TagName, "v")
		return semver.IsValid(version) && semver.Prerelease(version) == ""
	}
	isBeta := isBetaVersion(strings.TrimPrefix(r.TagName, "v"))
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
		var stable, beta *GitHubRelease
		for i := range releases {
			release := &releases[i]
			switch {
			case matchesBranch(*release, "stable"):
				if stable == nil || compareVersions(strings.TrimPrefix(release.TagName, "v"), strings.TrimPrefix(stable.TagName, "v")) > 0 {
					stable = release
				}
			case isBetaVersion(strings.TrimPrefix(release.TagName, "v")) && release.Prerelease:
				if beta == nil || compareVersions(strings.TrimPrefix(release.TagName, "v"), strings.TrimPrefix(beta.TagName, "v")) > 0 {
					beta = release
				}
			}
		}
		if stable == nil {
			return beta
		}
		if beta == nil || !beta.PublishedAt.After(stable.PublishedAt) {
			return stable
		}
		return beta
	case "devel":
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
	default:
		var latest *GitHubRelease
		for i := range releases {
			release := &releases[i]
			if !matchesBranch(*release, "stable") {
				continue
			}
			if latest == nil || compareVersions(strings.TrimPrefix(release.TagName, "v"), strings.TrimPrefix(latest.TagName, "v")) > 0 {
				latest = release
			}
		}
		return latest
	}
}

func releaseTiePriority(release GitHubRelease) int {
	if matchesBranch(release, "stable") {
		return 2
	}
	if isBetaVersion(strings.TrimPrefix(release.TagName, "v")) {
		return 1
	}
	return 0
}

func findReleaseByTag(releases []GitHubRelease, tag string) (*GitHubRelease, bool) {
	tag = strings.TrimPrefix(tag, "v")
	for i := range releases {
		if strings.TrimPrefix(releases[i].TagName, "v") == tag {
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

// verifyUpdateChecksum fetches the release's checksums.txt asset (a sibling of
// the binary asset in the same release directory) and verifies that data
// matches the entry for this binary. Per AI.md PART 22 the source of truth is
// the checksums.txt asset, NOT a per-file .sha256 sidecar. Each line is
// "{sha256}  {filename}". A missing checksums.txt (404) is a hard failure — we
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

	// checksums.txt is a sibling asset: same release directory, last path
	// segment replaced. The final path segment is this binary's asset name.
	slash := strings.LastIndex(downloadURL, "/")
	if slash < 0 {
		return fmt.Errorf("malformed download URL: %q", downloadURL)
	}
	assetName := downloadURL[slash+1:]
	checksumsURL := downloadURL[:slash+1] + "checksums.txt"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return fmt.Errorf("create checksum request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("checksum fetch failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("checksums.txt not published at %s; refusing to install unverified binary", checksumsURL)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("checksum endpoint returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read checksums.txt: %w", err)
	}

	// Find the "{sha256}  {filename}" line matching this asset
	var expectedHex string
	for _, line := range strings.Split(string(body), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == assetName {
			expectedHex = fields[0]
			break
		}
	}
	if expectedHex == "" {
		return fmt.Errorf("no checksum entry for %s in checksums.txt", assetName)
	}

	actualSum := sha256.Sum256(data)
	actualHex := hex.EncodeToString(actualSum[:])
	if !strings.EqualFold(actualHex, expectedHex) {
		return fmt.Errorf("checksum mismatch: expected %s, got %s", expectedHex, actualHex)
	}
	return nil
}

// ApplyUpdate downloads and applies an update per AI.md PART 22.
// Update flow: download → verify SHA-256 checksum → replace binary.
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

type stagedUpdateMetadata struct {
	Version string `json:"version"`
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
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable before staging update: %w", err)
	}
	if pending, err := PendingUpdateArtifactPresent(executable); err != nil {
		return err
	} else if pending {
		return fmt.Errorf("an update is pending readiness or rollback; refusing to stage another version")
	}
	version = strings.TrimSpace(strings.TrimPrefix(version, "v"))
	if !validStagedUpdateVersion(version) || downloadURL == "" || !strings.HasPrefix(downloadURL, "https://") {
		return fmt.Errorf("invalid staged update release metadata")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return fmt.Errorf("create staged update request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download staged update: %w", err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		return errors.Join(fmt.Errorf("read staged update: %w", readErr), closeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close staged update response: %w", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("staged update download returned status %d", resp.StatusCode)
	}
	if len(data) == 0 {
		return fmt.Errorf("staged update binary is empty")
	}
	if err := verifyUpdateChecksumContext(ctx, downloadURL, data); err != nil {
		return fmt.Errorf("staged update checksum verification failed: %w", err)
	}
	updateDir := filepath.Join(m.paths.Data, "update")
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
	metadata, err := json.Marshal(stagedUpdateMetadata{Version: version})
	if err != nil {
		return fmt.Errorf("encode staged update metadata: %w", err)
	}
	if err := writeUpdateFileAtomic(filepath.Join(updateDir, "version.json"), metadata, 0600); err != nil {
		return err
	}
	m.audit("update.staged", "success", map[string]interface{}{"version": version})
	return nil
}

// RecordUpdateSkipped stores only the version and reason, as required for an
// auto-update that cannot run with the process's original privileges.
func (m *MaintenanceManager) RecordUpdateSkipped(version, reason string) {
	m.audit("update.install_skipped", "success", map[string]interface{}{"version": version, "reason": reason})
}

func validStagedUpdateVersion(version string) bool {
	if version == "" || strings.ContainsAny(version, `/\\`) || strings.ContainsRune(version, 0) {
		return false
	}
	if version != "devel" && !isBetaVersion(version) {
		stableVersion := "v" + strings.TrimPrefix(version, "v")
		if !semver.IsValid(stableVersion) || semver.Prerelease(stableVersion) != "" {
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
	metadata, readErr := os.ReadFile(filepath.Join(updateDir, "version.json"))
	var staged stagedUpdateMetadata
	if readErr == nil {
		if err := json.Unmarshal(metadata, &staged); err != nil {
			readErr = fmt.Errorf("decode failed staged update metadata: %w", err)
		}
	}
	var removeErr error
	for _, name := range []string{"vidveil.new", "vidveil.new.sha256", "version.json"} {
		if err := os.Remove(filepath.Join(updateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			removeErr = errors.Join(removeErr, err)
		}
	}
	if cause != nil {
		m.audit("update.failed", "failure", map[string]interface{}{"version": staged.Version})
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

// ApplyStagedUpdateContext runs only during startup of a process that was
// originally elevated. It resolves the recorded release from GitHub again and
// verifies the staged binary against that release's official checksum asset.
func (m *MaintenanceManager) ApplyStagedUpdateContext(parent context.Context) error {
	updateDir := filepath.Join(m.paths.Data, "update")
	metadataPath := filepath.Join(updateDir, "version.json")
	elevated := updateProcessIsElevated()
	var expectedUID uint32
	if elevated {
		if runtime.GOOS == "windows" {
			expectedUID = 0
		} else {
			serviceUser, lookupErr := user.Lookup(system.ServiceUserName())
			if lookupErr != nil {
				return fmt.Errorf("resolve service account for staged update: %w", lookupErr)
			}
			uid, parseErr := strconv.ParseUint(serviceUser.Uid, 10, 32)
			if parseErr != nil {
				return fmt.Errorf("parse service account UID: %w", parseErr)
			}
			expectedUID = uint32(uid)
		}
	} else {
		expectedUID = uint32(os.Geteuid())
	}
	metadataData, err := validateStagedMetadataOwnedBy(metadataPath, expectedUID)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read staged update metadata: %w", err)
	}
	var metadata stagedUpdateMetadata
	if err := json.Unmarshal(metadataData, &metadata); err != nil || !validStagedUpdateVersion(metadata.Version) {
		return fmt.Errorf("staged update metadata is invalid")
	}
	ctx, cancel := updateContext(parent)
	defer cancel()
	releases, err := m.fetchAllReleasesContext(ctx)
	if err != nil {
		return fmt.Errorf("re-fetch staged release metadata: %w", err)
	}
	var release *GitHubRelease
	for i := range releases {
		if strings.TrimPrefix(releases[i].TagName, "v") == metadata.Version {
			release = &releases[i]
			break
		}
	}
	if release == nil {
		return fmt.Errorf("staged release %q is no longer available", metadata.Version)
	}
	currentVersion := strings.TrimPrefix(m.version, "v")
	currentRelease, hasCurrentRelease := findReleaseByTag(releases, currentVersion)
	var currentPublishedAt time.Time
	if hasCurrentRelease {
		currentPublishedAt = currentRelease.PublishedAt
	}
	if !isNewerRelease(metadata.Version, currentVersion, release.PublishedAt, currentPublishedAt, hasCurrentRelease, m.buildEpoch) {
		return fmt.Errorf("staged release %q is not newer than running version %q", metadata.Version, m.version)
	}
	assetName := fmt.Sprintf("vidveil_%s_%s", runtime.GOOS, runtime.GOARCH)
	var downloadURL string
	for _, asset := range release.Assets {
		if asset.Name == assetName || asset.Name == assetName+".exe" {
			downloadURL = asset.BrowserDownloadURL
			break
		}
	}
	if downloadURL == "" {
		return fmt.Errorf("official release has no binary for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	stagedPath := filepath.Join(updateDir, "vidveil.new")
	data, err := readStagedUpdateOwnedBy(stagedPath, expectedUID)
	if err != nil {
		return fmt.Errorf("read staged update binary: %w", err)
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve running executable: %w", err)
	}
	if elevated {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return fmt.Errorf("resolve running executable symlink: %w", err)
		}
		if err := requireProtectedInstallDirectory(executable); err != nil {
			return err
		}
	} else {
		if _, err := requireUserOwnedInstallPath(executable); err != nil {
			return err
		}
	}
	if runtime.GOOS != "windows" {
		pending, err := PendingUpdateArtifactPresent(executable)
		if err != nil {
			return err
		}
		if pending {
			return fmt.Errorf("an update is pending readiness or rollback; refusing to apply another version")
		}
	}
	candidatePath, err := protectedUpdateCandidate(filepath.Dir(executable), data)
	if err != nil {
		return err
	}
	defer func() { _ = removeUpdateCandidate(candidatePath) }()
	candidateData, err := os.ReadFile(candidatePath)
	if err != nil {
		return fmt.Errorf("read protected update candidate: %w", err)
	}
	if err := verifyUpdateChecksumContext(ctx, downloadURL, candidateData); err != nil {
		return fmt.Errorf("protected update candidate checksum verification failed: %w", err)
	}
	rollbackBinaryPath, rollbackMetadataPath := updateRollbackPaths(executable, m.paths.Config, elevated)
	priorRollback, err := readUpdateRollbackSlot(rollbackBinaryPath, rollbackMetadataPath, expectedUID, elevated)
	if err != nil {
		return fmt.Errorf("preserve previous update rollback snapshot: %w", err)
	}
	if runtime.GOOS != "windows" && priorRollback.exists {
		return fmt.Errorf("a previous update snapshot exists without a pending update record; refusing replacement")
	}
	if runtime.GOOS != "windows" {
		readyPath := updateReadyPath(m.paths.Data, metadata.Version)
		if err := os.Remove(readyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clear stale update readiness marker: %w", err)
		}
	}
	if elevated {
		err = saveUpdateRollbackSnapshot(executable, m.version)
	} else {
		err = m.saveUserUpdateRollbackSnapshot(executable, m.version)
	}
	if err != nil {
		return fmt.Errorf("snapshot installed binary before update: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := writePendingUpdate(pendingUpdatePath(executable), pendingUpdateMetadata{
			PreviousVersion: m.version, AttemptedVersion: metadata.Version, InstallPath: executable,
		}); err != nil {
			return errors.Join(err, restoreUpdateRollbackSlot(rollbackBinaryPath, rollbackMetadataPath, priorRollback))
		}
	}
	if err := replaceRunningBinary(executable, candidatePath, candidateData); err != nil {
		rollbackErr := restoreUpdateRollbackSlot(rollbackBinaryPath, rollbackMetadataPath, priorRollback)
		if runtime.GOOS != "windows" {
			rollbackErr = errors.Join(rollbackErr, removeUpdateFileIfExists(pendingUpdatePath(executable)))
		}
		return errors.Join(fmt.Errorf("replace executable with staged update: %w", err), rollbackErr)
	}
	if runtime.GOOS == "windows" {
		if err := os.RemoveAll(updateDir); err != nil {
			return fmt.Errorf("remove applied staged update: %w", err)
		}
		return restartUpdatedExecutable(executable)
	}
	for _, name := range []string{"vidveil.new", "vidveil.new.sha256", "version.json"} {
		if err := os.Remove(filepath.Join(updateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove applied staged update artifact %s: %w", name, err)
		}
	}
	if err := os.Setenv(updateAttemptEnvName(), metadata.Version); err != nil {
		return fmt.Errorf("set update attempt marker: %w", err)
	}
	return restartUpdatedExecutable(executable)
}

type updateRollbackSlot struct {
	binary   []byte
	metadata []byte
	exists   bool
}

func updateRollbackPaths(executable, configDir string, elevated bool) (string, string) {
	return updateRollbackPathsForInstall(executable)
}

func readUpdateRollbackSlot(binaryPath, metadataPath string, ownerUID uint32, elevated bool) (updateRollbackSlot, error) {
	read := readUserRollbackFile
	if elevated {
		read = readProtectedRollbackFile
	}
	binary, binaryErr := read(binaryPath, ownerUID)
	metadata, metadataErr := read(metadataPath, ownerUID)
	if errors.Is(binaryErr, os.ErrNotExist) && errors.Is(metadataErr, os.ErrNotExist) {
		return updateRollbackSlot{}, nil
	}
	if binaryErr != nil || metadataErr != nil {
		return updateRollbackSlot{}, errors.Join(binaryErr, metadataErr)
	}
	return updateRollbackSlot{binary: binary, metadata: metadata, exists: true}, nil
}

func restoreUpdateRollbackSlot(binaryPath, metadataPath string, prior updateRollbackSlot) error {
	if prior.exists {
		return writeUpdateRollbackPair(binaryPath, prior.binary, metadataPath, prior.metadata)
	}
	var err error
	for _, path := range []string{binaryPath, metadataPath} {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove new rollback snapshot: %w", removeErr))
		}
	}
	if err == nil {
		err = syncUpdateDirectory(filepath.Dir(binaryPath))
	}
	return err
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

func writeUpdateRollbackPairWith(binaryPath string, binary []byte, metadataPath string, metadata []byte, rename func(string, string) error) (retErr error) {
	type stagedFile struct {
		target string
		data   []byte
		temp   string
		backup string
		moved  bool
		added  bool
	}
	files := []stagedFile{{target: binaryPath, data: binary}, {target: metadataPath, data: metadata}}
	dir := filepath.Dir(binaryPath)
	if filepath.Dir(metadataPath) != dir {
		return fmt.Errorf("rollback files must share a directory")
	}
	cleanup := func() {
		for i := range files {
			if files[i].temp != "" {
				_ = os.Remove(files[i].temp)
			}
		}
	}
	defer cleanup()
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
	for i := range files {
		f, err := os.CreateTemp(dir, ".rollback-prior-*")
		if err != nil {
			retErr = fmt.Errorf("reserve rollback backup path: %w", err)
			break
		}
		files[i].backup = f.Name()
		if err := f.Close(); err != nil {
			retErr = fmt.Errorf("close rollback backup path: %w", err)
			break
		}
		if err := os.Remove(files[i].backup); err != nil {
			retErr = fmt.Errorf("prepare rollback backup path: %w", err)
			break
		}
		if err := rename(files[i].target, files[i].backup); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				retErr = fmt.Errorf("preserve previous rollback file: %w", err)
				break
			}
			files[i].backup = ""
		} else {
			files[i].moved = true
		}
	}
	if retErr == nil {
		for i := range files {
			if err := rename(files[i].temp, files[i].target); err != nil {
				retErr = fmt.Errorf("install rollback file: %w", err)
				break
			}
			files[i].temp = ""
			files[i].added = true
		}
	}
	if retErr != nil {
		for i := len(files) - 1; i >= 0; i-- {
			if files[i].added {
				if err := os.Remove(files[i].target); err != nil && !errors.Is(err, os.ErrNotExist) {
					retErr = errors.Join(retErr, fmt.Errorf("remove incomplete rollback file: %w", err))
				}
			}
			if files[i].moved {
				if err := rename(files[i].backup, files[i].target); err != nil {
					retErr = errors.Join(retErr, fmt.Errorf("restore previous rollback file: %w", err))
				} else {
					files[i].backup = ""
				}
			}
		}
		return retErr
	}
	if err := syncUpdateDirectory(dir); err != nil {
		retErr = fmt.Errorf("sync update rollback directory: %w", err)
		for i := len(files) - 1; i >= 0; i-- {
			if files[i].added {
				if removeErr := os.Remove(files[i].target); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					retErr = errors.Join(retErr, fmt.Errorf("remove uncommitted rollback file: %w", removeErr))
				}
			}
			if files[i].moved {
				if restoreErr := rename(files[i].backup, files[i].target); restoreErr != nil {
					retErr = errors.Join(retErr, fmt.Errorf("restore prior rollback file after sync failure: %w", restoreErr))
				} else {
					files[i].backup = ""
				}
			}
		}
		return retErr
	}
	for i := range files {
		if files[i].backup != "" {
			if err := os.Remove(files[i].backup); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Printf("maintenance: could not remove retired update rollback file: %v", err)
			}
		}
	}
	return nil
}

func (m *MaintenanceManager) saveUserUpdateRollbackSnapshot(executable, version string) error {
	binaryPath, metadataPath := updateRollbackPathsForInstall(executable)
	return saveUpdateRollbackSnapshotPaths(executable, version, binaryPath, metadataPath, uint32(os.Geteuid()))
}

// RollbackUpdateContext restores the last binary snapshot for this install mode.
func (m *MaintenanceManager) RollbackUpdateContext(_ context.Context) error {
	elevated := updateProcessIsElevated()
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve running executable: %w", err)
	}
	var binaryPath, metadataPath string
	var metadataData, data []byte
	var ownerUID uint32
	if elevated {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return fmt.Errorf("resolve running executable symlink: %w", err)
		}
		if err := requireProtectedInstallDirectory(executable); err != nil {
			return err
		}
		binaryPath, metadataPath = updateRollbackPathsForInstall(executable)
		metadataData, err = readProtectedRollbackFile(metadataPath, 0)
		if err == nil {
			data, err = readProtectedRollbackFile(binaryPath, 0)
		}
	} else {
		ownerUID, err = requireUserOwnedInstallPath(executable)
		if err != nil {
			return err
		}
		binaryPath, metadataPath = updateRollbackPathsForInstall(executable)
		metadataData, err = readUserRollbackFile(metadataPath, ownerUID)
		if err == nil {
			data, err = readUserRollbackFile(binaryPath, ownerUID)
		}
	}
	if err != nil {
		return fmt.Errorf("read update rollback metadata: %w", err)
	}
	var metadata updateRollbackMetadata
	if err := json.Unmarshal(metadataData, &metadata); err != nil {
		return fmt.Errorf("decode update rollback metadata: %w", err)
	}
	if metadata.GOOS != runtime.GOOS || metadata.GOARCH != runtime.GOARCH || metadata.OwnerUID != ownerUID || metadata.Mode == 0 || metadata.Mode > 0777 || len(metadata.SHA256) != sha256.Size*2 {
		return fmt.Errorf("update rollback metadata is incompatible")
	}
	digest := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(digest[:]), metadata.SHA256) {
		return fmt.Errorf("update rollback binary digest does not match metadata")
	}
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
	if runtime.GOOS == "windows" && !updateProcessIsElevated() {
		return fmt.Errorf("windows updates must be run from an elevated prompt")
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
func (m *MaintenanceManager) addDirToTar(tw *tar.Writer, srcDir, prefix string, contentHash hash.Hash, base map[string]BackupFile, excluded ...string) ([]BackupFile, []BackupFile, error) {
	var files []BackupFile
	var currentFiles []BackupFile
	err := filepath.Walk(srcDir, func(sourcePath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		for _, excludedPath := range excluded {
			if filepath.Clean(sourcePath) == filepath.Clean(excludedPath) {
				if info.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}

		// Create tar header
		relPath, err := filepath.Rel(srcDir, sourcePath)
		if err != nil {
			return err
		}
		tarPath := filepath.ToSlash(filepath.Join(prefix, relPath))
		var fileSHA string
		var fileEntry BackupFile
		unchanged := false
		var sanitizedConfig []byte
		sanitizedConfigFile := false
		if info.Mode().IsRegular() {
			if prefix == "config" && (strings.HasSuffix(strings.ToLower(relPath), ".yml") || strings.HasSuffix(strings.ToLower(relPath), ".yaml")) {
				original, readErr := os.ReadFile(sourcePath)
				if readErr != nil {
					return readErr
				}
				sanitizedConfig, err = sanitizeBackupConfigYAML(original)
				if err != nil {
					return fmt.Errorf("sanitize config file %s for backup: %w", relPath, err)
				}
				sanitizedConfigFile = true
				hash := sha256.Sum256(sanitizedConfig)
				fileSHA = hex.EncodeToString(hash[:])
			} else {
				file, openErr := os.Open(sourcePath)
				if openErr != nil {
					return openErr
				}
				hasher := sha256.New()
				if _, err := io.Copy(hasher, file); err != nil {
					return errors.Join(err, file.Close())
				}
				if err := file.Close(); err != nil {
					return err
				}
				fileSHA = hex.EncodeToString(hasher.Sum(nil))
			}
			fileSize := info.Size()
			if sanitizedConfigFile {
				fileSize = int64(len(sanitizedConfig))
			}
			fileEntry = BackupFile{Path: tarPath, Size: fileSize, MTime: info.ModTime().Unix(), SHA256: fileSHA}
			currentFiles = append(currentFiles, fileEntry)
			if previous, exists := base[tarPath]; exists && previous.Size == fileEntry.Size && previous.MTime == fileEntry.MTime && previous.SHA256 == fileEntry.SHA256 {
				unchanged = true
			}
		}

		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = tarPath
		header.ModTime = time.Unix(info.ModTime().Unix(), 0).UTC()
		if sanitizedConfigFile {
			header.Size = int64(len(sanitizedConfig))
		}
		if unchanged {
			return nil
		}

		if err := tw.WriteHeader(header); err != nil {
			return err
		}

		// Write file content
		if info.Mode().IsRegular() {
			fileEntry.MTime = header.ModTime.Unix()
			files = append(files, fileEntry)
			var writer io.Writer = tw
			if contentHash != nil {
				_, _ = contentHash.Write([]byte(tarPath))
				_, _ = contentHash.Write([]byte{0})
				writer = io.MultiWriter(tw, contentHash)
			}
			if sanitizedConfigFile {
				if _, err := writer.Write(sanitizedConfig); err != nil {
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
		}
		_ = fileSHA

		return nil
	})
	return files, currentFiles, err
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
	configured := []string{
		cfg.Server.Logs.Remote.Syslog.TLS.CAFile,
		cfg.Server.Logs.Remote.Syslog.TLS.ClientCertFile,
		cfg.Server.Logs.Remote.Syslog.TLS.ClientKeyFile,
	}
	hasConfiguredFile := false
	for _, value := range configured {
		if strings.TrimSpace(value) != "" {
			hasConfiguredFile = true
			break
		}
	}
	if !hasConfiguredFile {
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
	configInfo, err := os.Lstat(configRoot)
	if err != nil {
		return nil, fmt.Errorf("inspect config directory: %w", err)
	}
	if configInfo.Mode()&os.ModeSymlink != 0 || !configInfo.IsDir() {
		return nil, fmt.Errorf("config directory %s must be a real directory", configRoot)
	}
	unique := make(map[string]struct{}, len(configured))
	files := make([]configuredTLSFile, 0, len(configured))
	for _, value := range configured {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		value = strings.ReplaceAll(value, "{config_dir}", m.paths.Config)
		if !filepath.IsAbs(value) {
			value = filepath.Join(sslRoot, value)
		}
		sourcePath, err := filepath.Abs(filepath.Clean(value))
		if err != nil {
			return nil, fmt.Errorf("resolve configured TLS path: %w", err)
		}
		relativeConfig, err := filepath.Rel(configRoot, sourcePath)
		if err != nil || relativeConfig == "." || relativeConfig == ".." || strings.HasPrefix(relativeConfig, ".."+string(filepath.Separator)) || filepath.IsAbs(relativeConfig) {
			return nil, fmt.Errorf("configured syslog TLS file must be inside %s", configRoot)
		}
		if _, exists := unique[sourcePath]; exists {
			continue
		}
		if err := ensureRestorePathHasNoSymlinks(configRoot, sourcePath); err != nil {
			return nil, fmt.Errorf("unsafe configured TLS path %q: %w", relativeConfig, err)
		}
		info, err := os.Lstat(sourcePath)
		if err != nil {
			return nil, fmt.Errorf("inspect configured TLS file %q: %w", relativeConfig, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("configured syslog TLS path %q must be a regular file", relativeConfig)
		}
		archivePath := filepath.ToSlash(filepath.Join("config", relativeConfig))
		if relativeSSL, relErr := filepath.Rel(sslRoot, sourcePath); relErr == nil && relativeSSL != "." && relativeSSL != ".." && !strings.HasPrefix(relativeSSL, ".."+string(filepath.Separator)) && !filepath.IsAbs(relativeSSL) {
			archivePath = filepath.ToSlash(filepath.Join("ssl", relativeSSL))
		}
		unique[sourcePath] = struct{}{}
		files = append(files, configuredTLSFile{sourcePath: sourcePath, archivePath: archivePath})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].archivePath < files[j].archivePath })
	return files, nil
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
	hasConfiguredFile := false
	for _, value := range configured {
		if strings.TrimSpace(value) != "" {
			hasConfiguredFile = true
			break
		}
	}
	if !hasConfiguredFile {
		return nil, nil
	}
	sslRoot, err := filepath.Abs(m.paths.SSL)
	if err != nil {
		return nil, fmt.Errorf("resolve SSL directory: %w", err)
	}
	sslInfo, err := os.Lstat(sslRoot)
	if err != nil {
		return nil, fmt.Errorf("inspect SSL directory: %w", err)
	}
	if sslInfo.Mode()&os.ModeSymlink != 0 || !sslInfo.IsDir() {
		return nil, fmt.Errorf("SSL directory %s must be a real directory", sslRoot)
	}
	files := make([]configuredTLSFile, 0, len(configured))
	seen := make(map[string]struct{}, len(configured))
	for _, value := range configured {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.ContainsRune(value, '\x00') {
			return nil, fmt.Errorf("configured cache TLS path contains a null byte")
		}
		sourcePath := value
		if !filepath.IsAbs(sourcePath) {
			sourcePath = filepath.Join(sslRoot, sourcePath)
		}
		sourcePath, err = filepath.Abs(filepath.Clean(sourcePath))
		if err != nil {
			return nil, fmt.Errorf("resolve configured cache TLS path: %w", err)
		}
		relative, err := filepath.Rel(sslRoot, sourcePath)
		if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
			return nil, fmt.Errorf("configured cache TLS file must be inside %s", sslRoot)
		}
		if _, exists := seen[sourcePath]; exists {
			continue
		}
		if err := ensureRestorePathHasNoSymlinks(sslRoot, sourcePath); err != nil {
			return nil, fmt.Errorf("unsafe configured cache TLS path %q: %w", relative, err)
		}
		info, err := os.Lstat(sourcePath)
		if err != nil {
			return nil, fmt.Errorf("inspect configured cache TLS file %q: %w", relative, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("configured cache TLS path %q must be a regular file", relative)
		}
		seen[sourcePath] = struct{}{}
		files = append(files, configuredTLSFile{sourcePath: sourcePath, archivePath: filepath.ToSlash(filepath.Join("ssl", relative))})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].archivePath < files[j].archivePath })
	return files, nil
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
	file, err := os.Open(sourcePath)
	if err != nil {
		return nil, BackupFile{}, err
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return nil, BackupFile{}, errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return nil, BackupFile{}, err
	}
	record := BackupFile{Path: tarPath, Size: info.Size(), MTime: info.ModTime().Unix(), SHA256: hex.EncodeToString(hasher.Sum(nil))}
	if previous, exists := base[tarPath]; exists && previous.Size == record.Size && previous.MTime == record.MTime && previous.SHA256 == record.SHA256 {
		return nil, record, nil
	}
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return nil, BackupFile{}, err
	}
	header.Name = tarPath
	header.Mode = 0600
	header.ModTime = time.Unix(record.MTime, 0).UTC()
	if err := tw.WriteHeader(header); err != nil {
		return nil, BackupFile{}, err
	}
	file, err = os.Open(sourcePath)
	if err != nil {
		return nil, BackupFile{}, err
	}
	var writer io.Writer = tw
	if contentHash != nil {
		_, _ = contentHash.Write([]byte(tarPath))
		_, _ = contentHash.Write([]byte{0})
		writer = io.MultiWriter(tw, contentHash)
	}
	if _, err := io.Copy(writer, file); err != nil {
		return nil, record, errors.Join(err, file.Close())
	}
	if err := file.Close(); err != nil {
		return nil, record, err
	}
	if contentHash != nil {
		_, _ = contentHash.Write([]byte{0})
	}
	return &record, record, nil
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

// compareVersions compares valid stable SemVer or timestamp beta versions.
// Different formats and malformed versions are incomparable and return zero.
func compareVersions(a, b string) int {
	aBeta, bBeta := isBetaVersion(a), isBetaVersion(b)
	if aBeta && bBeta {
		aTime, _ := time.Parse("20060102150405-beta", a)
		bTime, _ := time.Parse("20060102150405-beta", b)
		if aTime.After(bTime) {
			return 1
		}
		if aTime.Before(bTime) {
			return -1
		}
		return 0
	}
	if aBeta || bBeta {
		return 0
	}
	if !semver.IsValid("v"+a) || !semver.IsValid("v"+b) {
		return 0
	}
	return semver.Compare("v"+a, "v"+b)
}

func isBetaVersion(version string) bool {
	if len(version) != len("20060102150405-beta") || !strings.HasSuffix(version, "-beta") {
		return false
	}
	_, err := time.Parse("20060102150405-beta", version)
	return err == nil
}

func isNewerRelease(latest, current string, publishedAt, currentPublishedAt time.Time, hasCurrentRelease bool, buildEpoch int64) bool {
	if latest == current {
		return false
	}
	latestIsBeta := isBetaVersion(latest)
	currentIsBeta := isBetaVersion(current)
	latestIsStable := semver.IsValid("v"+latest) && semver.Prerelease("v"+latest) == ""
	currentIsStable := semver.IsValid("v"+current) && semver.Prerelease("v"+current) == ""
	if latestIsBeta && currentIsBeta || latestIsStable && currentIsStable {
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
	backupDir := m.paths.Backup

	// Ensure backup directory exists
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create backup directory: %w", err)
	}

	files, err := os.ReadDir(backupDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read backup directory: %w", err)
	}

	var backups []BackupInfo
	for _, file := range files {
		if file.IsDir() {
			continue
		}

		// Retention and default selection manage only archives created under the
		// application's PART 21 naming patterns.
		if !isManagedBackupArchive(file.Name()) {
			continue
		}

		info, err := file.Info()
		if err != nil {
			continue
		}

		// Format size as human-readable
		sizeHuman := formatBytes(info.Size())

		backups = append(backups, BackupInfo{
			Filename:  file.Name(),
			Path:      filepath.Join(backupDir, file.Name()),
			Size:      info.Size(),
			Modified:  info.ModTime(),
			SizeHuman: sizeHuman,
		})
	}

	// Sort by modification time, newest first
	for i := 0; i < len(backups); i++ {
		for j := i + 1; j < len(backups); j++ {
			if backups[j].Modified.After(backups[i].Modified) {
				backups[i], backups[j] = backups[j], backups[i]
			}
		}
	}

	return backups, nil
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
