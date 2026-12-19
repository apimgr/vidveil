// SPDX-License-Identifier: MIT
package paths

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

const (
	// ProjectOrg is the organization name
	ProjectOrg = "apimgr"
	// ProjectName is the project name
	ProjectName = "vidveil"
)

// AppPaths holds OS-appropriate directory paths per AI.md PART 4.
type AppPaths struct {
	Config   string
	Data     string
	Cache    string
	Log      string
	Backup   string
	PIDFile  string
	SSL      string
	Security string
}

func pathOverride(explicit, envName, fallback string) string {
	if explicit != "" {
		return explicit
	}

	if envValue := os.Getenv(envName); envValue != "" {
		return envValue
	}

	return fallback
}

// startupIsRoot is captured ONCE at package initialization — before main()
// ever runs and long before any privilege drop — per AI.md PART 4/23:
// "Directory mode is locked at process start. System vs user paths are
// decided ONCE from the EUID at startup, before any privilege drop, and
// cached for the process lifetime." Re-reading os.Geteuid() later (e.g.
// after DropPrivileges sets euid to the unprivileged service user) would
// incorrectly flip system-mode paths into user-mode paths nested under a
// stale $HOME (e.g. the invoking sudo user's /root), which is what
// produced the CLI/server directory-ownership collision this caches
// against.
var startupIsRoot = privilegedModeAtStartup()

var runtimeDirectoryDefaults struct {
	sync.RWMutex
	data, cache, log, backup string
}

// IsPrivilegedMode reports the process's cached startup privilege mode —
// whether system (privileged) or user paths apply — fixed for the process
// lifetime regardless of any later privilege drop.
func IsPrivilegedMode() bool {
	return startupIsRoot
}

// ProjectTempRoot returns the stable project-scoped temporary root.
func ProjectTempRoot() (string, error) {
	if root := os.Getenv("PROJECT_TMP_DIR"); root != "" {
		if err := os.MkdirAll(root, 0700); err != nil {
			return "", fmt.Errorf("create project temp root: %w", err)
		}
		return root, nil
	}
	base := os.Getenv("TMPDIR")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory for temp root: %w", err)
		}
		base = filepath.Join(home, ".local", "tmp")
	}
	root := filepath.Join(base, ProjectOrg, ProjectName)
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", fmt.Errorf("create project temp root: %w", err)
	}
	return root, nil
}

// NewProjectRunDir creates a private, uniquely named directory under runs.
func NewProjectRunDir(prefix string) (string, error) {
	root, err := ProjectTempRoot()
	if err != nil {
		return "", err
	}
	runs := filepath.Join(root, "runs")
	if err := os.MkdirAll(runs, 0700); err != nil {
		return "", fmt.Errorf("create project runs directory: %w", err)
	}
	dir, err := os.MkdirTemp(runs, prefix+"-")
	if err != nil {
		return "", fmt.Errorf("create project run directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".owner.pid"), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0600); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("write project run owner: %w", err)
	}
	return dir, nil
}

// GetAppPaths returns OS-appropriate paths per AI.md PART 4.
func GetAppPaths(configDir, dataDir string) *AppPaths {
	runtimeDirectoryDefaults.RLock()
	dataKey, cacheKey, logKey, backupKey := runtimeDirectoryDefaults.data, runtimeDirectoryDefaults.cache, runtimeDirectoryDefaults.log, runtimeDirectoryDefaults.backup
	runtimeDirectoryDefaults.RUnlock()
	return GetAppPathsWithKeys(configDir, dataDir, dataKey, cacheKey, logKey, backupKey, "")
}

// SetRuntimeDirectoryDefaults installs the directories resolved during
// startup for consumers that do not receive an AppConfig directly.
func SetRuntimeDirectoryDefaults(data, cache, log, backup string) {
	runtimeDirectoryDefaults.Lock()
	runtimeDirectoryDefaults.data = data
	runtimeDirectoryDefaults.cache = cache
	runtimeDirectoryDefaults.log = log
	runtimeDirectoryDefaults.backup = backup
	runtimeDirectoryDefaults.Unlock()
}

// GetAppPathsWithKeys resolves directory flags, environment variables, YAML
// key values, and platform defaults in that order. configKey is intentionally
// ignored because config.dir cannot locate the file that contains it.
func GetAppPathsWithKeys(configDir, dataDir, dataKey, cacheKey, logKey, backupKey, configKey string) *AppPaths {
	return GetAppPathsWithOverrides(configDir, dataDir, "", "", "", dataKey, cacheKey, logKey, backupKey, configKey)
}

// GetAppPathsWithOverrides resolves explicit startup overrides before
// environment values, YAML keys, and platform defaults.
func GetAppPathsWithOverrides(configDir, dataDir, cacheDir, logDir, backupDir, dataKey, cacheKey, logKey, backupKey, configKey string) *AppPaths {
	isRoot := startupIsRoot
	resolvedDataDir := pathOverride(dataDir, "DATA_DIR", dataKey)
	if resolvedDataDir == "" {
		resolvedDataDir = GetDefaultDataDir(isRoot)
	}
	resolvedCacheDir := pathOverride(cacheDir, "CACHE_DIR", cacheKey)
	if resolvedCacheDir == "" {
		resolvedCacheDir = GetDefaultCacheDir(isRoot)
	}
	resolvedLogDir := pathOverride(logDir, "LOG_DIR", logKey)
	if resolvedLogDir == "" {
		resolvedLogDir = GetDefaultLogDir(isRoot)
	}
	backupDir = pathOverride(backupDir, "BACKUP_DIR", backupKey)
	if backupDir == "" {
		backupDir = resolveBackupDir(isRoot, resolvedDataDir, canWritePath)
	}

	return &AppPaths{
		Config:   pathOverride(configDir, "CONFIG_DIR", GetDefaultConfigDir(isRoot)),
		Data:     resolvedDataDir,
		Cache:    resolvedCacheDir,
		Log:      resolvedLogDir,
		Backup:   backupDir,
		PIDFile:  pathOverride("", "PID_FILE", GetDefaultPIDFile(isRoot)),
		SSL:      pathOverride("", "SSL_DIR", GetDefaultSSLDir(isRoot)),
		Security: pathOverride("", "SECURITY_DIR", GetDefaultSecurityDir(isRoot)),
	}
}

func resolveBackupDir(isRoot bool, dataDir string, writable func(string) bool) string {
	systemBackupDir := GetDefaultBackupDir(true)
	if writable(systemBackupDir) {
		return systemBackupDir
	}
	if isRoot {
		return filepath.Join(dataDir, "backup")
	}
	return GetDefaultBackupDir(false)
}

func canWritePath(dir string) bool {
	probeDir := dir
	for {
		info, err := os.Stat(probeDir)
		if err == nil {
			if !info.IsDir() {
				return false
			}
			probe, err := os.CreateTemp(probeDir, ".vidveil-write-test-*")
			if err != nil {
				return false
			}
			name := probe.Name()
			closeErr := probe.Close()
			removeErr := os.Remove(name)
			return closeErr == nil && removeErr == nil
		}
		if !os.IsNotExist(err) {
			return false
		}
		parent := filepath.Dir(probeDir)
		if parent == probeDir {
			return false
		}
		probeDir = parent
	}
}

// GetDatabaseDir returns the SQLite database directory.
func GetDatabaseDir(dataDir string) string {
	if envValue := os.Getenv("DATABASE_DIR"); envValue != "" {
		return envValue
	}

	return filepath.Join(dataDir, "db")
}

// GetMaintenanceLockDir returns a stable project-scoped directory adjacent to
// the data root, so restore root replacement cannot remove an active lock.
func GetMaintenanceLockDir(dataDir string) string {
	return filepath.Join(filepath.Dir(dataDir), ".vidveil-maintenance")
}

// GetDefaultConfigDir returns OS-appropriate config directory
func GetDefaultConfigDir(isRoot bool) string {
	switch runtime.GOOS {
	case "linux":
		if isRoot {
			return fmt.Sprintf("/etc/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".config", ProjectOrg, ProjectName)
	case "darwin":
		if isRoot {
			return fmt.Sprintf("/Library/Application Support/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", ProjectOrg, ProjectName)
	case "windows":
		return defaultWindowsConfigDir(isRoot, os.Getenv("ProgramData"), os.Getenv("APPDATA"))
	// BSD and other Unix-like systems
	default:
		if isRoot {
			return fmt.Sprintf("/usr/local/etc/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".config", ProjectOrg, ProjectName)
	}
}

func defaultWindowsConfigDir(isSystemMode bool, programData, appData string) string {
	if isSystemMode {
		return filepath.Join(programData, ProjectOrg, ProjectName, "config")
	}
	return filepath.Join(appData, ProjectOrg, ProjectName)
}

// GetDefaultDataDir returns OS-appropriate data directory
func GetDefaultDataDir(isRoot bool) string {
	switch runtime.GOOS {
	case "linux":
		if isRoot {
			return fmt.Sprintf("/var/lib/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", ProjectOrg, ProjectName)
	case "darwin":
		if isRoot {
			return fmt.Sprintf("/Library/Application Support/%s/%s/data", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", ProjectOrg, ProjectName)
	case "windows":
		if isRoot {
			return filepath.Join(os.Getenv("ProgramData"), ProjectOrg, ProjectName, "data")
		}
		return filepath.Join(os.Getenv("LocalAppData"), ProjectOrg, ProjectName)
	// BSD and other Unix-like systems
	default:
		if isRoot {
			return fmt.Sprintf("/var/db/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", ProjectOrg, ProjectName)
	}
}

// GetDefaultCacheDir returns OS-appropriate cache directory per AI.md PART 4
func GetDefaultCacheDir(isRoot bool) string {
	switch runtime.GOOS {
	case "linux":
		if isRoot {
			return fmt.Sprintf("/var/cache/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".cache", ProjectOrg, ProjectName)
	case "darwin":
		if isRoot {
			return fmt.Sprintf("/Library/Caches/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Caches", ProjectOrg, ProjectName)
	case "windows":
		if isRoot {
			return filepath.Join(os.Getenv("ProgramData"), ProjectOrg, ProjectName, "cache")
		}
		return filepath.Join(os.Getenv("LocalAppData"), ProjectOrg, ProjectName, "cache")
	// BSD and other Unix-like systems
	default:
		if isRoot {
			return fmt.Sprintf("/var/cache/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".cache", ProjectOrg, ProjectName)
	}
}

// GetDefaultLogDir returns OS-appropriate log directory per AI.md PART 4
func GetDefaultLogDir(isRoot bool) string {
	switch runtime.GOOS {
	case "linux":
		if isRoot {
			return fmt.Sprintf("/var/log/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		// User log path: ~/.local/log/apimgr/vidveil/ per spec
		return filepath.Join(home, ".local", "log", ProjectOrg, ProjectName)
	case "darwin":
		if isRoot {
			return fmt.Sprintf("/Library/Logs/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Logs", ProjectOrg, ProjectName)
	case "windows":
		if isRoot {
			return filepath.Join(os.Getenv("ProgramData"), ProjectOrg, ProjectName, "logs")
		}
		return filepath.Join(os.Getenv("LocalAppData"), ProjectOrg, ProjectName, "logs")
	// BSD and other Unix-like systems
	default:
		if isRoot {
			return fmt.Sprintf("/var/log/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "log", ProjectOrg, ProjectName)
	}
}

// GetDefaultPIDFile returns the OS-appropriate PID file path per AI.md PART 4.
func GetDefaultPIDFile(isRoot bool) string {
	switch runtime.GOOS {
	case "linux":
		if isRoot {
			return fmt.Sprintf("/var/run/%s/%s/%s.pid", ProjectOrg, ProjectName, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", ProjectOrg, ProjectName, ProjectName+".pid")
	case "darwin":
		if isRoot {
			return fmt.Sprintf("/var/run/%s/%s/%s.pid", ProjectOrg, ProjectName, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", ProjectOrg, ProjectName, ProjectName+".pid")
	case "windows":
		// Windows uses the Service Manager; no PID file
		return ""
	default:
		// BSD
		if isRoot {
			return fmt.Sprintf("/var/run/%s/%s/%s.pid", ProjectOrg, ProjectName, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", ProjectOrg, ProjectName, ProjectName+".pid")
	}
}

// GetDefaultSSLDir returns the OS-appropriate SSL directory per AI.md PART 4.
// Sub-directories letsencrypt/ and local/ live inside this path.
func GetDefaultSSLDir(isRoot bool) string {
	switch runtime.GOOS {
	case "linux":
		if isRoot {
			return fmt.Sprintf("/etc/%s/%s/ssl", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".config", ProjectOrg, ProjectName, "ssl")
	case "darwin":
		if isRoot {
			return fmt.Sprintf("/Library/Application Support/%s/%s/ssl", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", ProjectOrg, ProjectName, "ssl")
	case "windows":
		if isRoot {
			return filepath.Join(os.Getenv("ProgramData"), ProjectOrg, ProjectName, "ssl")
		}
		return filepath.Join(os.Getenv("APPDATA"), ProjectOrg, ProjectName, "ssl")
	default:
		// BSD
		if isRoot {
			return fmt.Sprintf("/usr/local/etc/%s/%s/ssl", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".config", ProjectOrg, ProjectName, "ssl")
	}
}

// GetDefaultSecurityDir returns the OS-appropriate security directory per AI.md PART 4.
// Sub-directories geoip/, blocklists/, cve/, trivy/ live inside this path.
func GetDefaultSecurityDir(isRoot bool) string {
	switch runtime.GOOS {
	case "linux":
		if isRoot {
			return fmt.Sprintf("/var/lib/%s/%s/security", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", ProjectOrg, ProjectName, "security")
	case "darwin":
		if isRoot {
			return fmt.Sprintf("/Library/Application Support/%s/%s/data/security", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Application Support", ProjectOrg, ProjectName, "data", "security")
	case "windows":
		if isRoot {
			return filepath.Join(os.Getenv("ProgramData"), ProjectOrg, ProjectName, "data", "security")
		}
		return filepath.Join(os.Getenv("LocalAppData"), ProjectOrg, ProjectName, "security")
	default:
		// BSD
		if isRoot {
			return fmt.Sprintf("/var/db/%s/%s/security", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", ProjectOrg, ProjectName, "security")
	}
}

// GetDefaultBackupDir returns OS-appropriate backup directory per AI.md PART 8
// systemBackupDir (root) / userBackupDir (non-root).
func GetDefaultBackupDir(isRoot bool) string {
	switch runtime.GOOS {
	case "linux":
		if isRoot {
			return fmt.Sprintf("/mnt/Backups/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", "Backups", ProjectOrg, ProjectName)
	case "darwin":
		if isRoot {
			// macOS system backup: /Library/Backups/{org}/{name} per AI.md PART 8 systemBackupDir
			return filepath.Join("/Library/Backups", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		// macOS user backup: ~/Library/Backups/{org}/{name} per AI.md PART 8 userBackupDir
		return filepath.Join(home, "Library", "Backups", ProjectOrg, ProjectName)
	case "windows":
		if isRoot {
			// Windows system backup: %ProgramData%\Backups\{org}\{name} per AI.md PART 8 systemBackupDir
			return filepath.Join(os.Getenv("ProgramData"), "Backups", ProjectOrg, ProjectName)
		}
		// Windows user backup: %LocalAppData%\Backups\{org}\{name} per AI.md PART 8 userBackupDir
		return filepath.Join(os.Getenv("LocalAppData"), "Backups", ProjectOrg, ProjectName)
	// BSD and other Unix-like systems
	default:
		if isRoot {
			return fmt.Sprintf("/var/backups/%s/%s", ProjectOrg, ProjectName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", "Backups", ProjectOrg, ProjectName)
	}
}
