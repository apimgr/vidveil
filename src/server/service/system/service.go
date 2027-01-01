// SPDX-License-Identifier: MIT
// AI.md PART 23 & 24: Service Management and User Creation
package system

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	appPath "github.com/apimgr/vidveil/src/paths"
)

// frozenInternalName is {internal_name} per AI.md PART 2 — frozen forever and
// used for every on-disk service identity, never the renamed binary name.
const frozenInternalName = "vidveil"

var legacyServiceAccountWarning sync.Once

// ServiceUserName returns the frozen system-account identity used by the server.
func ServiceUserName() string {
	return frozenInternalName
}

// ServiceManager handles system service installation per AI.md PART 23
type ServiceManager struct {
	appName      string
	internalName string
	projectOrg   string
	plistName    string
	binaryPath   string
	configDir    string
	dataDir      string
	user         string
	group        string
	description  string
}

// NewServiceManager creates a new service manager
// Per AI.md PART 24: Uses {project_org} and {internal_name} for paths
func NewServiceManager(appName, binaryPath, configDir, dataDir string) *ServiceManager {
	// Default to apimgr org and appName as internal name
	return newServiceManagerWithOrg(appName, "apimgr", frozenInternalName, binaryPath, configDir, dataDir)
}

// SystemServiceInstalled reports whether this service has a system-wide
// installation that requires administrator privileges to manage.
func (sm *ServiceManager) SystemServiceInstalled() bool {
	switch runtime.GOOS {
	case "linux":
		switch {
		case sm.hasSystemd():
			for _, dir := range []string{"/etc/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"} {
				if pathExists(filepath.Join(dir, sm.internalName+".service")) {
					return true
				}
			}
		case sm.hasOpenRC(), sm.hasSysVInit():
			return pathExists(filepath.Join("/etc/init.d", sm.internalName))
		case sm.hasRunit():
			return pathExists(filepath.Join("/etc/sv", sm.internalName))
		case sm.hasS6():
			return pathExists(filepath.Join("/etc/s6/sv", sm.internalName))
		}
	case "darwin":
		return pathExists(filepath.Join("/Library/LaunchDaemons", sm.plistName+".plist"))
	case "freebsd", "openbsd", "netbsd":
		return pathExists(filepath.Join("/usr/local/etc/rc.d", sm.internalName))
	case "windows":
		return exec.Command("sc", "query", sm.internalName).Run() == nil
	}
	return false
}

// RefreshInstalledServiceDefinition repairs only an app-owned definition that
// is already installed. It never enables, starts, stops, or restarts a service.
func (sm *ServiceManager) RefreshInstalledServiceDefinition() error {
	if !IsRunningAsRoot() || IsRunningInContainer() {
		return nil
	}
	switch runtime.GOOS {
	case "linux":
		return sm.refreshLinuxServiceDefinition()
	case "darwin":
		return sm.refreshDarwinServiceDefinition()
	case "freebsd", "openbsd", "netbsd":
		return sm.refreshBSDServiceDefinition()
	default:
		return nil
	}
}

func (sm *ServiceManager) refreshLinuxServiceDefinition() error {
	manager := sm.linuxServiceManager()
	switch manager {
	case "runit":
		return sm.refreshRunitDefinition()
	case "s6":
		return sm.refreshS6Definition()
	default:
		return sm.refreshSimpleLinuxDefinition(manager)
	}
}

func (sm *ServiceManager) refreshSimpleLinuxDefinition(manager string) error {
	path, body, mode := sm.simpleLinuxDefinition(manager)
	if path == "" || !pathExists(path) {
		return nil
	}
	changed, err := writeServiceDefinitionIfChanged(path, []byte(body), mode)
	if err != nil {
		return fmt.Errorf("refresh %s service definition: %w", manager, err)
	}
	if changed && manager == "systemd" {
		if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
			return fmt.Errorf("reload systemd service definitions: %w", err)
		}
	}
	return nil
}

func (sm *ServiceManager) simpleLinuxDefinition(manager string) (string, string, os.FileMode) {
	mode := os.FileMode(0755)
	switch manager {
	case "systemd":
		return filepath.Join("/etc/systemd/system", sm.internalName+".service"), sm.systemdUnit(), 0644
	case "openrc":
		return filepath.Join("/etc/init.d", sm.internalName), sm.openRCServiceScript(), mode
	case "sysv":
		return filepath.Join("/etc/init.d", sm.internalName), sm.sysVInitScript(), mode
	default:
		return "", "", mode
	}
}

func (sm *ServiceManager) refreshRunitDefinition() error {
	serviceDir := filepath.Join("/etc/sv", sm.internalName)
	path := filepath.Join(serviceDir, "run")
	if !pathExists(path) {
		return nil
	}
	body := fmt.Sprintf("#!/bin/sh\nexec %s 2>&1\n", sm.binaryPath)
	if _, err := writeServiceDefinitionIfChanged(path, []byte(body), 0755); err != nil {
		return fmt.Errorf("refresh runit service definition: %w", err)
	}
	logRun := filepath.Join(serviceDir, "log", "run")
	if pathExists(logRun) {
		logBody := fmt.Sprintf("#!/bin/sh\nexec svlogd -tt /var/log/%s/%s\n", sm.projectOrg, sm.internalName)
		if _, err := writeServiceDefinitionIfChanged(logRun, []byte(logBody), 0755); err != nil {
			return fmt.Errorf("refresh runit log definition: %w", err)
		}
	}
	return nil
}

func (sm *ServiceManager) refreshS6Definition() error {
	serviceDir := filepath.Join("/etc/s6/sv", sm.internalName)
	path := filepath.Join(serviceDir, "run")
	if !pathExists(path) {
		return nil
	}
	body := fmt.Sprintf("#!/bin/sh\nexec %s 2>&1\n", sm.binaryPath)
	changed, err := writeServiceDefinitionIfChanged(path, []byte(body), 0755)
	if err != nil {
		return fmt.Errorf("refresh s6 service definition: %w", err)
	}
	changed, err = sm.refreshS6LogDefinition(serviceDir, changed)
	if err != nil || !changed {
		return err
	}
	_, scanDir, err := sm.s6ServicePath()
	if err != nil {
		return fmt.Errorf("locate s6 service scan directory: %w", err)
	}
	if err := exec.Command("s6-svscanctl", "-a", scanDir).Run(); err != nil {
		return fmt.Errorf("reload s6 service definitions: %w", err)
	}
	return nil
}

func (sm *ServiceManager) refreshS6LogDefinition(serviceDir string, changed bool) (bool, error) {
	logRun := filepath.Join(serviceDir, "log", "run")
	if !pathExists(logRun) {
		return changed, nil
	}
	logBody := fmt.Sprintf("#!/bin/sh\nexec s6-log n10 s1000000 /var/log/%s/%s\n", sm.projectOrg, sm.internalName)
	logChanged, err := writeServiceDefinitionIfChanged(logRun, []byte(logBody), 0755)
	if err != nil {
		return false, fmt.Errorf("refresh s6 log definition: %w", err)
	}
	return changed || logChanged, nil
}

func (sm *ServiceManager) refreshDarwinServiceDefinition() error {
	path := filepath.Join("/Library/LaunchDaemons", sm.plistName+".plist")
	if !pathExists(path) {
		return nil
	}
	_, err := writeServiceDefinitionIfChanged(path, []byte(sm.launchdSystemPlist()), 0644)
	if err != nil {
		return fmt.Errorf("refresh launchd service definition: %w", err)
	}
	return nil
}

func (sm *ServiceManager) refreshBSDServiceDefinition() error {
	path := filepath.Join("/usr/local/etc/rc.d", sm.internalName)
	if !pathExists(path) {
		return nil
	}
	if _, err := writeServiceDefinitionIfChanged(path, []byte(sm.bsdServiceScript()), 0755); err != nil {
		return fmt.Errorf("refresh BSD service definition: %w", err)
	}
	return nil
}

func writeServiceDefinitionIfChanged(path string, contents []byte, mode os.FileMode) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, fmt.Errorf("inspect service definition %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("service definition %q is not a regular file", path)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read service definition %q: %w", path, err)
	}
	changed := string(current) != string(contents)
	if changed {
		if err := os.WriteFile(path, contents, mode); err != nil {
			return false, fmt.Errorf("write service definition %q: %w", path, err)
		}
	}
	if info.Mode().Perm() != mode.Perm() {
		if err := os.Chmod(path, mode); err != nil {
			return false, fmt.Errorf("set service definition permissions %q: %w", path, err)
		}
	}
	return changed, nil
}

func writeServiceDefinition(path string, contents []byte, mode os.FileMode) error {
	if _, err := os.Lstat(path); err == nil {
		if _, err := writeServiceDefinitionIfChanged(path, contents, mode); err != nil {
			return err
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect service definition %q: %w", path, err)
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("create service definition %q: %w", path, err)
	}
	if _, err := file.Write(contents); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return fmt.Errorf("write service definition %q: %w", path, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close service definition %q: %w", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("set service definition permissions %q: %w", path, err)
	}
	return nil
}

func ensureServiceSymlink(source, destination string) error {
	info, err := os.Lstat(destination)
	if err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("service scan entry %q already exists and is not a symlink", destination)
		}
		linkTarget, err := os.Readlink(destination)
		if err != nil {
			return fmt.Errorf("read service scan symlink %q: %w", destination, err)
		}
		if !filepath.IsAbs(linkTarget) {
			linkTarget = filepath.Join(filepath.Dir(destination), linkTarget)
		}
		sourcePath, sourceErr := filepath.Abs(source)
		targetPath, targetErr := filepath.Abs(linkTarget)
		if sourceErr != nil || targetErr != nil {
			return fmt.Errorf("resolve service scan symlink paths")
		}
		if filepath.Clean(sourcePath) != filepath.Clean(targetPath) {
			return fmt.Errorf("service scan entry %q points to %q, not %q", destination, linkTarget, source)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return fmt.Errorf("inspect service scan entry %q: %w", destination, err)
	}
	if err := os.Symlink(source, destination); err != nil {
		return fmt.Errorf("enable service at %q: %w", destination, err)
	}
	return nil
}

// UserServiceInstalled reports whether this service has a per-user installation.
func (sm *ServiceManager) UserServiceInstalled() bool {
	switch runtime.GOOS {
	case "linux":
		return sm.userSystemdServiceInstalled()
	case "darwin":
		plist, err := sm.launchdPlistPath()
		return err == nil && pathExists(plist)
	default:
		return false
	}
}

// SupportsUpdateRestart reports whether this installed service is supervised
// so exit 75 causes the required automatic restart.
func (sm *ServiceManager) SupportsUpdateRestart() bool {
	manager := ""
	installed := false
	switch runtime.GOOS {
	case "linux":
		if sm.hasSystemd() {
			manager = "systemd"
			for _, dir := range []string{"/etc/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"} {
				installed = installed || pathExists(filepath.Join(dir, sm.internalName+".service"))
			}
			if home, err := os.UserHomeDir(); err == nil {
				installed = installed || pathExists(filepath.Join(home, ".config", "systemd", "user", sm.internalName+".service"))
			}
		} else if sm.hasRunit() {
			manager = "runit"
			servicePath, _, err := sm.runitServicePath()
			installed = err == nil && (pathExists(filepath.Join("/etc/sv", sm.internalName)) || pathExists(servicePath))
		} else if sm.hasS6() {
			manager = "s6"
			_, _, err := sm.s6ServicePath()
			installed = err == nil
		} else if sm.hasOpenRC() {
			manager = "openrc"
			installed = pathExists(filepath.Join("/etc/init.d", sm.internalName))
		} else if sm.hasSysVInit() {
			manager = "sysv"
			installed = pathExists(filepath.Join("/etc/init.d", sm.internalName))
		}
	case "darwin":
		manager = "launchd"
		plist, err := sm.launchdPlistPath()
		installed = err == nil && pathExists(plist)
	case "freebsd", "openbsd", "netbsd":
		manager = "rc.d"
		installed = pathExists(filepath.Join("/usr/local/etc/rc.d", sm.internalName))
	case "windows":
		manager = "windows_service"
		installed = exec.Command("sc", "query", sm.internalName).Run() == nil
	}
	return updateRestartPolicySupported(runtime.GOOS, manager, installed)
}

func updateRestartPolicySupported(goos, manager string, installed bool) bool {
	if !installed {
		return false
	}
	switch goos {
	case "linux":
		return manager == "systemd" || manager == "runit" || manager == "s6"
	case "darwin":
		return manager == "launchd"
	case "freebsd":
		return manager == "rc.d"
	default:
		return false
	}
}

// SuggestedStartCommand detects the installed service backend and returns the
// corresponding start command without executing it.
func (sm *ServiceManager) SuggestedStartCommand() (string, bool) {
	switch runtime.GOOS {
	case "linux":
		if sm.hasSystemd() {
			if !IsRunningAsRoot() {
				if homeDir, err := os.UserHomeDir(); err == nil && pathExists(filepath.Join(homeDir, ".config", "systemd", "user", sm.internalName+".service")) {
					return "systemctl --user start " + sm.internalName, true
				}
			}
			for _, dir := range []string{"/etc/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"} {
				if pathExists(filepath.Join(dir, sm.internalName+".service")) {
					return "systemctl start " + sm.internalName, true
				}
			}
		}
		if sm.hasOpenRC() && pathExists(filepath.Join("/etc/init.d", sm.internalName)) {
			return "rc-service " + sm.internalName + " start", true
		}
		if sm.hasRunit() && pathExists(filepath.Join("/etc/sv", sm.internalName)) {
			return "sv start " + sm.internalName, true
		}
		if sm.hasS6() {
			if servicePath, _, err := sm.s6ServicePath(); err == nil && pathExists(servicePath) {
				return "s6-svc -u " + shellQuote(servicePath), true
			}
		}
		if sm.hasSysVInit() && pathExists(filepath.Join("/etc/init.d", sm.internalName)) {
			return "service " + sm.internalName + " start", true
		}
	case "darwin":
		if plistPath, err := sm.launchdPlistPath(); err == nil && pathExists(plistPath) {
			prefix := ""
			if IsRunningAsRoot() {
				prefix = "sudo "
			}
			return prefix + "launchctl load " + shellQuote(plistPath), true
		}
	case "freebsd", "openbsd", "netbsd":
		if pathExists(filepath.Join("/usr/local/etc/rc.d", sm.internalName)) {
			return "service " + sm.internalName + " start", true
		}
	case "windows":
		if exec.Command("sc", "query", sm.internalName).Run() == nil {
			return "sc start " + sm.internalName, true
		}
	}
	return "", false
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

// newServiceManagerWithOrg creates a service manager with explicit org/internal names
// Per AI.md PART 24: plist_name = io.github.{project_org}.{internal_name}
func newServiceManagerWithOrg(appName, projectOrg, internalName, binaryPath, configDir, dataDir string) *ServiceManager {
	return &ServiceManager{
		appName:      appName,
		internalName: internalName,
		projectOrg:   projectOrg,
		plistName:    fmt.Sprintf("io.github.%s.%s", projectOrg, internalName),
		binaryPath:   binaryPath,
		configDir:    configDir,
		dataDir:      dataDir,
		user:         internalName,
		group:        internalName,
		description:  fmt.Sprintf("%s service", appName),
	}
}

// Install installs the service per AI.md PART 23
func (sm *ServiceManager) Install() error {
	if !IsRunningAsRoot() {
		switch runtime.GOOS {
		case "linux":
			return sm.installUserSystemd()
		case "darwin":
			return sm.installUserLaunchAgent()
		default:
			return fmt.Errorf("user service installation is unsupported on %s", runtime.GOOS)
		}
	}
	switch runtime.GOOS {
	case "linux":
		return sm.installLinux()
	case "darwin":
		return sm.installDarwin()
	case "freebsd":
		return sm.installBSD()
	case "windows":
		return sm.installWindows()
	default:
		return fmt.Errorf("unsupported operating system: %s", runtime.GOOS)
	}
}

func (sm *ServiceManager) installUserSystemd() error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve user home directory: %w", err)
	}
	unitDir := filepath.Join(homeDir, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0755); err != nil {
		return fmt.Errorf("create user systemd directory: %w", err)
	}
	unitPath := filepath.Join(unitDir, sm.internalName+".service")
	unit := fmt.Sprintf(`[Unit]
Description=%s service
After=network-online.target

[Service]
Type=simple
ExecStart=%s
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`, sm.appName, sm.binaryPath)
	if err := os.WriteFile(unitPath, []byte(unit), 0644); err != nil {
		return fmt.Errorf("write user systemd unit: %w", err)
	}
	if err := exec.Command("systemctl", "--user", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("reload user systemd units: %w", err)
	}
	if err := exec.Command("systemctl", "--user", "enable", "--now", sm.internalName).Run(); err != nil {
		return fmt.Errorf("enable and start user systemd service: %w", err)
	}
	return nil
}

func (sm *ServiceManager) installUserLaunchAgent() error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve user home directory: %w", err)
	}
	agentDir := filepath.Join(homeDir, "Library", "LaunchAgents")
	if err := os.MkdirAll(agentDir, 0755); err != nil {
		return fmt.Errorf("create user LaunchAgents directory: %w", err)
	}
	plistPath := filepath.Join(agentDir, sm.plistName+".plist")
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
</dict></plist>
`, sm.plistName, sm.binaryPath)
	if err := os.WriteFile(plistPath, []byte(plist), 0644); err != nil {
		return fmt.Errorf("write user launch agent: %w", err)
	}
	if err := exec.Command("launchctl", "load", plistPath).Run(); err != nil {
		return fmt.Errorf("load user launch agent: %w", err)
	}
	return nil
}

// Uninstall removes the service
func (sm *ServiceManager) Uninstall() error {
	return sm.uninstall(false)
}

// UninstallConfirmed completes an uninstall after the caller has obtained
// explicit confirmation from the operator.
func (sm *ServiceManager) UninstallConfirmed() error {
	return sm.uninstall(true)
}

func (sm *ServiceManager) uninstall(confirmed bool) error {
	if !IsRunningAsRoot() {
		return sm.uninstallUserService(confirmed)
	}
	switch runtime.GOOS {
	case "linux":
		return sm.uninstallLinux(confirmed)
	case "darwin":
		return sm.uninstallDarwin(confirmed)
	case "freebsd", "openbsd", "netbsd":
		return sm.uninstallBSD(confirmed)
	case "windows":
		return sm.uninstallWindows(confirmed)
	default:
		return fmt.Errorf("unsupported operating system: %s", runtime.GOOS)
	}
}

func (sm *ServiceManager) uninstallUserService(confirmed bool) error {
	if !confirmed {
		if err := confirmUninstall(); err != nil {
			return err
		}
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve user home directory: %w", err)
	}
	switch runtime.GOOS {
	case "linux":
		unitPath := filepath.Join(homeDir, ".config", "systemd", "user", sm.internalName+".service")
		if err := exec.Command("systemctl", "--user", "disable", "--now", sm.internalName).Run(); err != nil {
			return fmt.Errorf("stop and disable user service: %w", err)
		}
		if err := removeIfExists(unitPath); err != nil {
			return err
		}
		if err := exec.Command("systemctl", "--user", "daemon-reload").Run(); err != nil {
			return fmt.Errorf("reload user systemd units: %w", err)
		}
	case "darwin":
		plistPath := filepath.Join(homeDir, "Library", "LaunchAgents", sm.plistName+".plist")
		if err := exec.Command("launchctl", "unload", plistPath).Run(); err != nil {
			return fmt.Errorf("unload user launch agent: %w", err)
		}
		if err := removeIfExists(plistPath); err != nil {
			return err
		}
	default:
		return fmt.Errorf("user service uninstall is unsupported on %s", runtime.GOOS)
	}
	return sm.removeProjectDataAndAccount(false)
}

func (sm *ServiceManager) removeProjectDataAndAccount(removeAccount bool) error {
	paths := appPath.GetAppPaths(sm.configDir, sm.dataDir)
	accountCreated, err := sm.readServiceAccountMarker(paths.Config, removeAccount)
	if err != nil {
		return err
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory for safe cleanup: %w", err)
	}
	dirs, pidPath, err := validatedServiceRemovalPaths(paths, homeDir)
	if err != nil {
		return err
	}
	if err := removeServicePaths(dirs, pidPath); err != nil {
		return err
	}
	return sm.removeOwnedServiceAccount(removeAccount, accountCreated)
}

func (sm *ServiceManager) readServiceAccountMarker(configDir string, removeAccount bool) (bool, error) {
	if !removeAccount {
		return false, nil
	}
	marker := filepath.Join(configDir, ".service-account-created")
	contents, err := os.ReadFile(marker)
	if err == nil {
		return strings.TrimSpace(string(contents)) == sm.user, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("read service-account ownership marker: %w", err)
}

func validatedServiceRemovalPaths(paths *appPath.AppPaths, homeDir string) ([]string, string, error) {
	dirs := []string{paths.Config, paths.Data, paths.Cache, paths.Log, paths.Backup}
	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		absolute, err := filepath.Abs(filepath.Clean(dir))
		if err != nil {
			return nil, "", fmt.Errorf("resolve cleanup path %q: %w", dir, err)
		}
		if err := validateProjectRemovalPath(absolute, homeDir); err != nil {
			return nil, "", err
		}
		if _, exists := seen[absolute]; exists {
			continue
		}
		seen[absolute] = struct{}{}
	}
	var pidPath string
	if paths.PIDFile != "" {
		resolvedPIDPath, err := filepath.Abs(filepath.Clean(paths.PIDFile))
		if err != nil {
			return nil, "", fmt.Errorf("resolve PID-file cleanup path: %w", err)
		}
		pidPath = resolvedPIDPath
		if err := validateProjectRemovalPath(pidPath, homeDir); err != nil {
			return nil, "", err
		}
		if info, err := os.Lstat(pidPath); err == nil && info.IsDir() {
			return nil, "", fmt.Errorf("refusing to remove PID path that is a directory: %s", pidPath)
		} else if err != nil && !os.IsNotExist(err) {
			return nil, "", fmt.Errorf("inspect PID file %q: %w", pidPath, err)
		}
	}
	validatedDirs := make([]string, 0, len(seen))
	for dir := range seen {
		validatedDirs = append(validatedDirs, dir)
	}
	return validatedDirs, pidPath, nil
}

func removeServicePaths(dirs []string, pidPath string) error {
	for _, dir := range dirs {
		if err := removeIfExists(dir); err != nil {
			return err
		}
	}
	if pidPath != "" {
		if err := removeIfExists(pidPath); err != nil {
			return err
		}
	}
	return nil
}

func (sm *ServiceManager) removeOwnedServiceAccount(removeAccount, accountCreated bool) error {
	if !removeAccount || !accountCreated || runtime.GOOS == "windows" {
		return nil
	}
	if _, err := user.Lookup(sm.user); err != nil {
		if _, unknown := err.(user.UnknownUserError); unknown {
			return nil
		}
		return fmt.Errorf("look up service user %q before removal: %w", sm.user, err)
	}
	return sm.removePlatformServiceAccount()
}

func (sm *ServiceManager) removePlatformServiceAccount() error {
	switch runtime.GOOS {
	case "linux":
		return sm.removeLinuxServiceAccount()
	case "darwin":
		if err := exec.Command("dscl", ".", "-delete", "/Users/"+sm.user).Run(); err != nil {
			return fmt.Errorf("remove service user %q: %w", sm.user, err)
		}
		if err := exec.Command("dscl", ".", "-delete", "/Groups/"+sm.group).Run(); err != nil {
			return fmt.Errorf("remove service group %q: %w", sm.group, err)
		}
	case "freebsd":
		if err := exec.Command("pw", "userdel", "-n", sm.user).Run(); err != nil {
			return fmt.Errorf("remove service user %q: %w", sm.user, err)
		}
		if err := exec.Command("pw", "groupdel", "-n", sm.group).Run(); err != nil {
			return fmt.Errorf("remove service group %q: %w", sm.group, err)
		}
	}
	return nil
}

func (sm *ServiceManager) removeLinuxServiceAccount() error {
	userCommand := "userdel"
	groupCommand := "groupdel"
	if _, err := exec.LookPath(userCommand); err != nil {
		userCommand = "deluser"
		groupCommand = "delgroup"
	}
	if err := exec.Command(userCommand, sm.user).Run(); err != nil {
		return fmt.Errorf("remove service user %q: %w", sm.user, err)
	}
	return removeLinuxServiceGroup(sm.group, groupCommand)
}

func removeLinuxServiceGroup(groupName, commandName string) error {
	if _, err := user.LookupGroup(groupName); err != nil {
		if _, unknown := err.(user.UnknownGroupError); unknown {
			return nil
		}
		return fmt.Errorf("look up service group %q before removal: %w", groupName, err)
	}
	if err := exec.Command(commandName, groupName).Run(); err != nil {
		return fmt.Errorf("remove service group %q: %w", groupName, err)
	}
	return nil
}

func markServiceUserCreated(configDir, username string) error {
	if configDir == "" {
		return fmt.Errorf("cannot record service-account ownership without a config directory")
	}
	marker := filepath.Join(configDir, ".service-account-created")
	file, err := os.OpenFile(marker, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("record service-account ownership: %w", err)
	}
	if _, err := file.WriteString(username + "\n"); err != nil {
		_ = file.Close()
		return fmt.Errorf("write service-account ownership marker: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync service-account ownership marker: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close service-account ownership marker: %w", err)
	}
	if IsRunningAsRoot() {
		if err := os.Chown(marker, 0, 0); err != nil {
			return fmt.Errorf("protect service-account ownership marker: %w", err)
		}
		if err := os.Chmod(marker, 0400); err != nil {
			return fmt.Errorf("set service-account ownership marker permissions: %w", err)
		}
	}
	return nil
}

func validateProjectRemovalPath(target, homeDir string) error {
	target = filepath.Clean(target)
	volumeRoot := filepath.VolumeName(target) + string(os.PathSeparator)
	if target == volumeRoot {
		return fmt.Errorf("refusing to remove filesystem root: %s", target)
	}
	probe := target
	for {
		resolved, err := filepath.EvalSymlinks(probe)
		if err == nil {
			resolved, err = filepath.Abs(resolved)
			if err != nil {
				return fmt.Errorf("resolve cleanup path %q: %w", probe, err)
			}
			isRuntimeDirectoryAlias := isVarRunAlias(probe, resolved)
			if filepath.Clean(resolved) != filepath.Clean(probe) && !isRuntimeDirectoryAlias {
				return fmt.Errorf("refusing cleanup through symlinked path %q", probe)
			}
			break
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("inspect cleanup path %q: %w", probe, err)
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	if homeDir != "" {
		home, err := filepath.Abs(filepath.Clean(homeDir))
		if err == nil {
			if target == home {
				return fmt.Errorf("refusing to remove home directory: %s", target)
			}
			rel, err := filepath.Rel(target, home)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				return fmt.Errorf("refusing to remove a parent of the home directory: %s", target)
			}
		}
	}
	return nil
}

func isVarRunAlias(probe, resolved string) bool {
	probe = filepath.Clean(probe)
	resolved = filepath.Clean(resolved)
	if probe == "/var/run" {
		return resolved == "/run"
	}
	if strings.HasPrefix(probe, "/var/run/") {
		return resolved == filepath.Join("/run", strings.TrimPrefix(probe, "/var/run/"))
	}
	return false
}

func removeIfExists(path string) error {
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove %q: %w", path, err)
	}
	return nil
}

// Start starts the service
func (sm *ServiceManager) Start() error {
	return sm.runServiceCommand("start")
}

// Stop stops the service
func (sm *ServiceManager) Stop() error {
	return sm.runServiceCommand("stop")
}

// Restart restarts the service
func (sm *ServiceManager) Restart() error {
	return sm.runServiceCommand("restart")
}

// Reload asks the service manager to reread an installed service definition.
func (sm *ServiceManager) Reload() error {
	_, err := sm.ReloadWithResult()
	return err
}

// ReloadWithResult reloads the manager definition and returns a localized
// message key describing what happened.
func (sm *ServiceManager) ReloadWithResult() (string, error) {
	systemInstalled := sm.SystemServiceInstalled()
	userInstalled := sm.userSystemdServiceInstalled()
	manager := "other"
	if runtime.GOOS == "linux" && sm.hasSystemd() {
		manager = "systemd"
	}
	command, args, resultKey, err := serviceReloadPlan(runtime.GOOS, manager, IsRunningInContainer(), systemInstalled, userInstalled)
	if err != nil {
		return "", err
	}
	if command != "" {
		if err := exec.Command(command, args...).Run(); err != nil {
			return "", err
		}
	}
	return resultKey, nil
}

func serviceReloadPlan(goos, manager string, inContainer, systemInstalled, userInstalled bool) (string, []string, string, error) {
	if inContainer || (!systemInstalled && !userInstalled) {
		return "", nil, "", fmt.Errorf("no service is installed")
	}
	if goos == "linux" && manager == "systemd" {
		if systemInstalled {
			return "systemctl", []string{"daemon-reload"}, "cli.service.definition_reload_systemd", nil
		}
		return "systemctl", []string{"--user", "daemon-reload"}, "cli.service.definition_reload_systemd", nil
	}
	switch goos {
	case "darwin":
		return "", nil, "cli.service.definition_reload_launchd", nil
	case "windows":
		return "", nil, "cli.service.definition_reload_windows", nil
	default:
		return "", nil, "cli.service.definition_reload_noop", nil
	}
}

func (sm *ServiceManager) userSystemdServiceInstalled() bool {
	if runtime.GOOS != "linux" || !sm.hasSystemd() || IsRunningAsRoot() {
		return false
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	return pathExists(filepath.Join(homeDir, ".config", "systemd", "user", sm.internalName+".service"))
}

// Disable disables the service from starting at boot per AI.md PART 23
func (sm *ServiceManager) Disable() error {
	switch runtime.GOOS {
	case "linux":
		return sm.disableLinuxService()
	case "darwin":
		return sm.disableLaunchdService()
	case "freebsd", "openbsd", "netbsd":
		return sm.disableBSDService()
	case "windows":
		return sm.disableWindowsService()
	default:
		return fmt.Errorf("unsupported operating system: %s", runtime.GOOS)
	}
}

func (sm *ServiceManager) disableLinuxService() error {
	if sm.hasSystemd() {
		args := systemdCommandArgs(!IsRunningAsRoot(), "disable", "--now", sm.internalName)
		return exec.Command("systemctl", args...).Run()
	}
	if sm.hasOpenRC() {
		return sm.disableOpenRCService()
	}
	if sm.hasSysVInit() {
		if handled, err := sm.disableSysVService(); handled || err != nil {
			return err
		}
	}
	if sm.hasRunit() {
		return sm.disableRunitService()
	}
	if sm.hasS6() {
		return sm.disableS6Service()
	}
	return fmt.Errorf("no supported init system found")
}

func (sm *ServiceManager) disableOpenRCService() error {
	if err := exec.Command("rc-service", sm.internalName, "stop").Run(); err != nil {
		return fmt.Errorf("stop OpenRC service: %w", err)
	}
	return exec.Command("rc-update", "del", sm.internalName, "default").Run()
}

func (sm *ServiceManager) disableSysVService() (bool, error) {
	if err := exec.Command(fmt.Sprintf("/etc/init.d/%s", sm.internalName), "stop").Run(); err != nil {
		return true, fmt.Errorf("stop SysVinit service: %w", err)
	}
	if _, err := exec.LookPath("update-rc.d"); err == nil {
		return true, exec.Command("update-rc.d", sm.internalName, "disable").Run()
	}
	if _, err := exec.LookPath("chkconfig"); err == nil {
		return true, exec.Command("chkconfig", sm.internalName, "off").Run()
	}
	return false, nil
}

func (sm *ServiceManager) disableRunitService() error {
	servicePath, _, err := sm.runitServicePath()
	if err != nil {
		return err
	}
	if err := exec.Command("sv", "down", servicePath).Run(); err != nil {
		return fmt.Errorf("stop runit service: %w", err)
	}
	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("disable runit service: %w", err)
	}
	return nil
}

func (sm *ServiceManager) disableS6Service() error {
	servicePath, scanDir, err := sm.s6ServicePath()
	if err != nil {
		return err
	}
	if err := exec.Command("s6-svc", "-d", servicePath).Run(); err != nil {
		return fmt.Errorf("stop s6 service: %w", err)
	}
	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("disable s6 service: %w", err)
	}
	return exec.Command("s6-svscanctl", "-a", scanDir).Run()
}

func (sm *ServiceManager) disableLaunchdService() error {
	plistPath, err := sm.launchdPlistPath()
	if err != nil {
		return err
	}
	return exec.Command("launchctl", "unload", "-w", plistPath).Run()
}

func (sm *ServiceManager) disableBSDService() error {
	if err := sm.Stop(); err != nil {
		return fmt.Errorf("stop BSD service: %w", err)
	}
	return exec.Command("sysrc", fmt.Sprintf("%s_enable=NO", sm.internalName)).Run()
}

func (sm *ServiceManager) disableWindowsService() error {
	if err := sm.Stop(); err != nil {
		return fmt.Errorf("stop Windows service: %w", err)
	}
	return exec.Command("sc", "config", sm.internalName, "start=", "disabled").Run()
}

// ServiceStatusDetails contains the installed state and runtime details shown
// by the service-management help output.
type ServiceStatusDetails struct {
	Installed bool
	State     string
	Autostart string
	PID       string
}

// GetServiceStatusDetails reports whether the service is installed, its state,
// whether it starts automatically, and the application PID when available.
func (sm *ServiceManager) GetServiceStatusDetails() (ServiceStatusDetails, error) {
	details := ServiceStatusDetails{State: "unknown", Autostart: "unknown"}
	state, err := sm.GetServiceStatus()
	if err != nil {
		return details, err
	}
	details.State = state
	details.PID = readApplicationServicePID(sm.configDir, sm.dataDir)
	switch runtime.GOOS {
	case "linux":
		sm.populateLinuxServiceDetails(&details)
	case "darwin":
		sm.populateLaunchdServiceDetails(&details)
	case "freebsd", "openbsd", "netbsd":
		sm.populateBSDServiceDetails(&details)
	case "windows":
		sm.populateWindowsServiceDetails(&details)
	}
	if details.PID != "" && details.State != "running" {
		details.PID = ""
	}
	return details, nil
}

func readApplicationServicePID(configDir, dataDir string) string {
	pidPath := appPath.GetAppPaths(configDir, dataDir).PIDFile
	if pidPath == "" {
		return ""
	}
	pidData, err := os.ReadFile(pidPath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(pidData))
}

func (sm *ServiceManager) populateLinuxServiceDetails(details *ServiceStatusDetails) {
	switch {
	case sm.hasSystemd():
		sm.populateSystemdServiceDetails(details)
	case sm.hasOpenRC():
		details.Installed = pathExists(filepath.Join("/etc/init.d", sm.internalName))
		details.Autostart = enabledByPath(filepath.Join("/etc/runlevels/default", sm.internalName), details.Installed)
	case sm.hasRunit():
		details.Installed = pathExists(filepath.Join("/etc/sv", sm.internalName))
		servicePath, _, err := sm.runitServicePath()
		details.Autostart = enabledByPath(servicePath, details.Installed && err == nil)
	case sm.hasS6():
		details.Installed = pathExists(filepath.Join("/etc/s6/sv", sm.internalName))
		servicePath, _, pathErr := sm.s6ServicePath()
		details.Autostart = enabledByPath(servicePath, details.Installed && pathErr == nil)
	case sm.hasSysVInit():
		details.Installed = pathExists(filepath.Join("/etc/init.d", sm.internalName))
		details.Autostart = enabledByGlob(filepath.Join("/etc/rc[2345].d", "S*"+sm.internalName), details.Installed)
	}
}

func (sm *ServiceManager) populateSystemdServiceDetails(details *ServiceStatusDetails) {
	unitPath, userService := sm.systemdStatusUnitPath()
	details.Installed = pathExists(unitPath)
	if !details.Installed {
		details.Autostart = "disabled"
		return
	}
	out, err := exec.Command("systemctl", systemdCommandArgs(userService, "is-enabled", sm.internalName)...).CombinedOutput()
	details.Autostart = enabledState(string(out), err)
}

func (sm *ServiceManager) systemdStatusUnitPath() (string, bool) {
	unitPath := filepath.Join("/etc/systemd/system", sm.internalName+".service")
	if IsRunningAsRoot() {
		return unitPath, false
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return unitPath, false
	}
	userUnitPath := filepath.Join(homeDir, ".config", "systemd", "user", sm.internalName+".service")
	if pathExists(userUnitPath) {
		return userUnitPath, true
	}
	return unitPath, false
}

func (sm *ServiceManager) populateLaunchdServiceDetails(details *ServiceStatusDetails) {
	plistPath, err := sm.launchdPlistPath()
	if err != nil {
		return
	}
	details.Installed = pathExists(plistPath)
	details.Autostart = enabledByPath(plistPath, details.Installed)
	if !details.Installed {
		return
	}
	domain := launchdServiceDomain()
	out, err := exec.Command("launchctl", "print-disabled", domain).CombinedOutput()
	if err != nil {
		details.Autostart = "unknown"
	} else if strings.Contains(string(out), "\""+sm.plistName+"\" => disabled") {
		details.Autostart = "disabled"
	} else {
		details.Autostart = "enabled"
	}
}

func launchdServiceDomain() string {
	if IsRunningAsRoot() {
		return "system"
	}
	currentUser, err := user.Current()
	if err != nil {
		return "system"
	}
	return "gui/" + currentUser.Uid
}

func (sm *ServiceManager) populateBSDServiceDetails(details *ServiceStatusDetails) {
	details.Installed = pathExists(filepath.Join("/usr/local/etc/rc.d", sm.internalName))
	if !details.Installed {
		details.Autostart = "disabled"
		return
	}
	out, err := exec.Command("sysrc", "-n", sm.internalName+"_enable").CombinedOutput()
	if err == nil && strings.EqualFold(strings.TrimSpace(string(out)), "YES") {
		details.Autostart = "enabled"
		return
	}
	details.Autostart = "disabled"
}

func (sm *ServiceManager) populateWindowsServiceDetails(details *ServiceStatusDetails) {
	_, err := exec.Command("sc", "query", sm.internalName).CombinedOutput()
	details.Installed = err == nil
	if !details.Installed {
		details.Autostart = "disabled"
		return
	}
	configOutput, err := exec.Command("sc", "qc", sm.internalName).CombinedOutput()
	if err == nil && strings.Contains(string(configOutput), "AUTO_START") {
		details.Autostart = "enabled"
		return
	}
	details.Autostart = "disabled"
}

func pathExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func enabledByPath(path string, installed bool) string {
	if !installed {
		return "disabled"
	}
	if pathExists(path) {
		return "enabled"
	}
	return "disabled"
}

func enabledByGlob(pattern string, installed bool) string {
	if !installed {
		return "disabled"
	}
	matches, err := filepath.Glob(pattern)
	if err == nil && len(matches) > 0 {
		return "enabled"
	}
	return "disabled"
}

func enabledState(output string, err error) string {
	if err == nil && (strings.TrimSpace(output) == "enabled" || strings.TrimSpace(output) == "enabled-runtime") {
		return "enabled"
	}
	if strings.TrimSpace(output) != "" {
		return "disabled"
	}
	return "unknown"
}

// GetServiceStatus returns the service status
func (sm *ServiceManager) GetServiceStatus() (string, error) {
	switch runtime.GOOS {
	case "linux":
		return sm.linuxServiceStatus()
	case "darwin":
		return sm.launchdServiceStatus()
	case "freebsd", "openbsd", "netbsd":
		return sm.bsdServiceStatus()
	case "windows":
		return sm.windowsServiceStatus()
	}
	return "unknown", nil
}

func (sm *ServiceManager) linuxServiceStatus() (string, error) {
	switch {
	case sm.hasSystemd():
		return sm.systemdServiceStatus()
	case sm.hasOpenRC():
		return sm.openRCServiceStatus()
	case sm.hasRunit():
		return sm.runitServiceStatus()
	case sm.hasS6():
		return sm.s6ServiceStatus()
	case sm.hasSysVInit():
		return sm.sysVServiceStatus()
	default:
		return "unknown", nil
	}
}

func (sm *ServiceManager) systemdServiceStatus() (string, error) {
	_, userService := sm.systemdStatusUnitPath()
	output, err := exec.Command("systemctl", systemdCommandArgs(userService, "status", sm.internalName)...).CombinedOutput()
	return systemdServiceStatusFromOutput(string(output), err)
}

func systemdServiceStatusFromOutput(output string, err error) (string, error) {
	if err != nil {
		if strings.Contains(output, "inactive") {
			return "stopped", nil
		}
		if strings.Contains(output, "could not be found") || strings.Contains(output, "not loaded") {
			return "unknown", nil
		}
		return "unknown", err
	}
	if strings.Contains(output, "active (running)") {
		return "running", nil
	}
	return "stopped", nil
}

func (sm *ServiceManager) openRCServiceStatus() (string, error) {
	output, err := exec.Command("rc-service", sm.internalName, "status").CombinedOutput()
	return openRCServiceStatusFromOutput(string(output), err)
}

func openRCServiceStatusFromOutput(output string, err error) (string, error) {
	if err == nil {
		return "running", nil
	}
	outputText := strings.ToLower(output)
	if strings.Contains(outputText, "stopped") || strings.Contains(outputText, "crashed") {
		return "stopped", nil
	}
	return "unknown", err
}

func (sm *ServiceManager) runitServiceStatus() (string, error) {
	output, err := exec.Command("sv", "status", sm.internalName).CombinedOutput()
	return runitServiceStatusFromOutput(string(output), err)
}

func runitServiceStatusFromOutput(output string, err error) (string, error) {
	if err != nil && !strings.Contains(output, "down") {
		return "unknown", err
	}
	if strings.Contains(output, "run:") {
		return "running", nil
	}
	return "stopped", nil
}

func (sm *ServiceManager) s6ServiceStatus() (string, error) {
	servicePath, _, err := sm.s6ServicePath()
	if err != nil {
		return "unknown", err
	}
	output, err := exec.Command("s6-svstat", servicePath).CombinedOutput()
	return s6ServiceStatusFromOutput(string(output), err)
}

func s6ServiceStatusFromOutput(output string, err error) (string, error) {
	if err != nil {
		return "unknown", err
	}
	if strings.HasPrefix(output, "up ") {
		return "running", nil
	}
	return "stopped", nil
}

func (sm *ServiceManager) sysVServiceStatus() (string, error) {
	_, err := exec.Command(fmt.Sprintf("/etc/init.d/%s", sm.internalName), "status").CombinedOutput()
	return sysVServiceStatusFromError(err)
}

func sysVServiceStatusFromError(err error) (string, error) {
	if err == nil {
		return "running", nil
	}
	if errExit, ok := err.(*exec.ExitError); ok && errExit.ExitCode() == 3 {
		return "stopped", nil
	}
	return "unknown", err
}

func (sm *ServiceManager) launchdServiceStatus() (string, error) {
	output, err := exec.Command("launchctl", "list", sm.plistName).CombinedOutput()
	return launchdServiceStatusFromOutput(string(output), err)
}

func launchdServiceStatusFromOutput(output string, err error) (string, error) {
	if err != nil {
		return "stopped", nil
	}
	if len(output) > 0 {
		return "running", nil
	}
	return "unknown", nil
}

func (sm *ServiceManager) bsdServiceStatus() (string, error) {
	output, err := exec.Command("service", sm.internalName, "status").CombinedOutput()
	return bsdServiceStatusFromOutput(string(output), err)
}

func bsdServiceStatusFromOutput(output string, err error) (string, error) {
	if err == nil {
		return "running", nil
	}
	outputText := strings.ToLower(output)
	if strings.Contains(outputText, "not running") || strings.Contains(outputText, "is stopped") {
		return "stopped", nil
	}
	return "unknown", err
}

func (sm *ServiceManager) windowsServiceStatus() (string, error) {
	output, err := exec.Command("sc", "query", sm.internalName).CombinedOutput()
	return windowsServiceStatusFromOutput(string(output), err)
}

func windowsServiceStatusFromOutput(output string, err error) (string, error) {
	if err != nil {
		return "unknown", nil
	}
	if strings.Contains(output, "RUNNING") {
		return "running", nil
	}
	if strings.Contains(output, "STOPPED") {
		return "stopped", nil
	}
	return "unknown", nil
}

// runServiceCommand runs a service management command
func (sm *ServiceManager) runServiceCommand(action string) error {
	switch runtime.GOOS {
	case "linux":
		return sm.runLinuxServiceCommand(action)
	case "darwin":
		return sm.runLaunchdServiceCommand(action)
	case "freebsd", "openbsd", "netbsd":
		return exec.Command("service", sm.internalName, action).Run()
	case "windows":
		return sm.runWindowsServiceCommand(action)
	}
	return fmt.Errorf("unsupported action: %s", action)
}

func (sm *ServiceManager) runLinuxServiceCommand(action string) error {
	switch {
	case sm.hasSystemd():
		return exec.Command("systemctl", systemdCommandArgs(!IsRunningAsRoot(), action, sm.internalName)...).Run()
	case sm.hasOpenRC():
		return exec.Command("rc-service", sm.internalName, action).Run()
	case sm.hasRunit():
		return sm.runRunitServiceCommand(action)
	case sm.hasS6():
		return sm.runS6ServiceCommand(action)
	case sm.hasSysVInit():
		return exec.Command(fmt.Sprintf("/etc/init.d/%s", sm.internalName), action).Run()
	default:
		return fmt.Errorf("no supported init system found")
	}
}

func (sm *ServiceManager) runS6ServiceCommand(action string) error {
	servicePath, _, err := sm.s6ServicePath()
	if err != nil {
		return err
	}
	command, err := s6ServiceCommand(action)
	if err != nil {
		return err
	}
	return exec.Command("s6-svc", command, servicePath).Run()
}

func (sm *ServiceManager) runRunitServiceCommand(action string) error {
	servicePath, _, err := sm.runitServicePath()
	if err != nil {
		return err
	}
	command, err := runitServiceCommand(action)
	if err != nil {
		return err
	}
	return exec.Command("sv", command, servicePath).Run()
}

func runitServiceCommand(action string) (string, error) {
	switch action {
	case "start":
		return "up", nil
	case "stop":
		return "down", nil
	case "restart":
		return "restart", nil
	default:
		return "", fmt.Errorf("unsupported runit action: %s", action)
	}
}

func s6ServiceCommand(action string) (string, error) {
	switch action {
	case "start":
		return "-u", nil
	case "stop":
		return "-d", nil
	case "restart":
		return "-r", nil
	default:
		return "", fmt.Errorf("unsupported s6 action: %s", action)
	}
}

func (sm *ServiceManager) runLaunchdServiceCommand(action string) error {
	plistPath, err := sm.launchdPlistPath()
	if err != nil {
		return err
	}
	switch action {
	case "start":
		return exec.Command("launchctl", "load", plistPath).Run()
	case "stop":
		return exec.Command("launchctl", "unload", plistPath).Run()
	case "restart":
		if err := exec.Command("launchctl", "unload", plistPath).Run(); err != nil {
			return fmt.Errorf("unload service before restart: %w", err)
		}
		return exec.Command("launchctl", "load", plistPath).Run()
	default:
		return fmt.Errorf("unsupported action: %s", action)
	}
}

func (sm *ServiceManager) runWindowsServiceCommand(action string) error {
	switch action {
	case "start":
		return exec.Command("sc", "start", sm.internalName).Run()
	case "stop":
		return exec.Command("sc", "stop", sm.internalName).Run()
	case "restart":
		if err := exec.Command("sc", "stop", sm.internalName).Run(); err != nil {
			return fmt.Errorf("stop service before restart: %w", err)
		}
		return exec.Command("sc", "start", sm.internalName).Run()
	default:
		return fmt.Errorf("unsupported action: %s", action)
	}
}

func systemdCommandArgs(userService bool, args ...string) []string {
	if userService {
		return append([]string{"--user"}, args...)
	}
	return args
}

func (sm *ServiceManager) launchdPlistPath() (string, error) {
	if IsRunningAsRoot() {
		return launchdPlistPath("", true, sm.plistName)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for user launch agent: %w", err)
	}
	return launchdPlistPath(homeDir, false, sm.plistName)
}

func launchdPlistPath(homeDir string, systemService bool, plistName string) (string, error) {
	if systemService {
		return filepath.Join("/Library/LaunchDaemons", plistName+".plist"), nil
	}
	if homeDir == "" {
		return "", fmt.Errorf("home directory is required for a user launch agent")
	}
	return filepath.Join(homeDir, "Library", "LaunchAgents", plistName+".plist"), nil
}

// hasSystemd checks if systemd is available
func (sm *ServiceManager) hasSystemd() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

// hasRunit checks if runit is available
func (sm *ServiceManager) hasRunit() bool {
	if _, err := os.Stat("/etc/runit"); err == nil {
		return true
	}
	_, err := exec.LookPath("sv")
	return err == nil
}

func runitScanDirectory() (string, error) {
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return "", fmt.Errorf("inspect runsvdir process: %w", err)
	}
	for _, process := range processes {
		if _, err := strconv.Atoi(process.Name()); err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", process.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
		if len(args) == 0 || filepath.Base(args[0]) != "runsvdir" {
			continue
		}
		for _, arg := range args[1:] {
			if arg != "" && !strings.HasPrefix(arg, "-") {
				return arg, nil
			}
		}
	}
	for _, candidate := range []string{"/var/service", "/etc/service", "/service"} {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not determine the running runsvdir scan directory")
}

func (sm *ServiceManager) runitServicePath() (string, string, error) {
	scanDir, err := runitScanDirectory()
	if err != nil {
		return "", "", err
	}
	return filepath.Join(scanDir, sm.internalName), scanDir, nil
}

// hasS6 reports whether s6-svscan is running and s6-svc is available.
func (sm *ServiceManager) hasS6() bool {
	if _, err := exec.LookPath("s6-svc"); err != nil {
		return false
	}
	_, running := s6ScanDirectory()
	return running
}

// s6ServicePath returns the service definition path and active scan directory.
func (sm *ServiceManager) s6ServicePath() (string, string, error) {
	scanDir, running := s6ScanDirectory()
	if !running {
		return "", "", fmt.Errorf("s6-svscan is not running")
	}
	return filepath.Join(scanDir, sm.internalName), scanDir, nil
}

// s6ScanDirectory finds the active s6-svscan directory from /proc and uses
// /run/service only when process arguments cannot be read.
func s6ScanDirectory() (string, bool) {
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return "", false
	}
	for _, process := range processes {
		if _, err := strconv.Atoi(process.Name()); err != nil {
			continue
		}
		procDir := filepath.Join("/proc", process.Name())
		data, readErr := os.ReadFile(filepath.Join(procDir, "cmdline"))
		if readErr == nil {
			args := strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
			if len(args) == 0 || filepath.Base(args[0]) != "s6-svscan" {
				continue
			}
			for index := len(args) - 1; index > 0; index-- {
				if args[index] != "" && !strings.HasPrefix(args[index], "-") {
					return args[index], true
				}
			}
			return "/run/service", true
		}
		comm, commErr := os.ReadFile(filepath.Join(procDir, "comm"))
		if commErr == nil && strings.TrimSpace(string(comm)) == "s6-svscan" {
			return "/run/service", true
		}
	}
	return "", false
}

// hasOpenRC reports whether OpenRC is the active init system per AI.md PART 24.
// OpenRC ships with /sbin/openrc-run and the rc-service / rc-update tools on
// Alpine, Gentoo, and Devuan. The presence of openrc-run is the canonical
// detection signal — /etc/init.d alone matches both OpenRC and SysVinit.
func (sm *ServiceManager) hasOpenRC() bool {
	if _, err := os.Stat("/run/openrc"); err != nil {
		return false
	}
	_, err := os.Stat("/sbin/openrc-run")
	return err == nil
}

// hasSysVInit reports whether the host is using SysVinit-style init.d scripts
// per AI.md PART 24. Per spec: SysVinit is selected only when systemd is
// absent, OpenRC is absent, and /etc/init.d exists with a working
// update-rc.d or chkconfig.
func (sm *ServiceManager) hasSysVInit() bool {
	if sm.hasSystemd() || sm.hasOpenRC() || sm.hasRunit() || sm.hasS6() {
		return false
	}
	if _, err := os.Stat("/etc/init.d"); err != nil {
		return false
	}
	if _, err := exec.LookPath("update-rc.d"); err == nil {
		return true
	}
	if _, err := exec.LookPath("chkconfig"); err == nil {
		return true
	}
	return false
}

// installLinux installs service on Linux per AI.md PART 24.
// Detection order matches the spec: systemd → OpenRC → runit → s6 → SysVinit.
func (sm *ServiceManager) installLinux() error {
	manager := sm.linuxServiceManager()
	if manager == "" {
		return fmt.Errorf("no supported init system found (systemd, OpenRC, runit, s6, or SysVinit)")
	}

	// Create system user per AI.md PART 23
	if err := sm.createLinuxUser(); err != nil {
		return fmt.Errorf("failed to create user: %w", err)
	}

	switch manager {
	case "systemd":
		return sm.installSystemd()
	case "openrc":
		return sm.installOpenRC()
	case "runit":
		return sm.installRunit()
	case "s6":
		return sm.installS6()
	case "sysv":
		return sm.installSysVInit()
	}
	return fmt.Errorf("no supported init system found (systemd, OpenRC, runit, s6, or SysVinit)")
}

func (sm *ServiceManager) linuxServiceManager() string {
	return firstLinuxServiceManager(sm.hasSystemd(), sm.hasOpenRC(), sm.hasRunit(), sm.hasS6(), sm.hasSysVInit())
}

func firstLinuxServiceManager(systemd, openrc, runit, s6, sysv bool) string {
	switch {
	case systemd:
		return "systemd"
	case openrc:
		return "openrc"
	case runit:
		return "runit"
	case s6:
		return "s6"
	case sysv:
		return "sysv"
	default:
		return ""
	}
}

// createLinuxUser creates system user per AI.md PART 23
func (sm *ServiceManager) createLinuxUser() error {
	return sm.ensureServiceAccountAndDirectories()
}

func (sm *ServiceManager) ensureServiceAccountAndDirectories() error {
	paths := appPath.GetAppPaths(sm.configDir, sm.dataDir)
	dirs := []string{
		paths.Config,
		paths.Data,
		paths.Cache,
		paths.Log,
		paths.Backup,
		filepath.Join(paths.Data, "update"),
		appPath.GetMaintenanceLockDir(paths.Data),
		filepath.Join(paths.Data, "tor"),
		filepath.Join(paths.Data, "tor", "site"),
	}
	if runtime.GOOS == "linux" && paths.PIDFile != "" {
		dirs = append(dirs, filepath.Dir(paths.PIDFile))
	}
	if _, _, err := EnsureSystemUserWithBackupDir(sm.internalName, dirs, paths.Backup); err != nil {
		return fmt.Errorf("prepare service account and directories: %w", err)
	}
	return nil
}

// findAvailableUID returns an available system UID/GID per AI.md PART 23.
// Delegates to the package-level findAvailableSystemID.
func (sm *ServiceManager) findAvailableUID(min, max int) int {
	id, err := findAvailableSystemID()
	if err != nil {
		return min
	}
	return id
}

// installSystemd installs systemd service unit per AI.md PART 24
// Service starts as root, binary drops privileges after port binding
func (sm *ServiceManager) installSystemd() error {
	// Per PART 24: unit file uses {internal_name}.service
	unitPath := fmt.Sprintf("/etc/systemd/system/%s.service", sm.internalName)

	// Per PART 23: NO User/Group - binary drops privileges after port binding
	// Per PART 24: paths use {project_org}/{internal_name}
	unit := sm.systemdUnit()

	if err := os.WriteFile(unitPath, []byte(unit), 0644); err != nil {
		return fmt.Errorf("failed to write systemd unit: %w", err)
	}

	// Reload systemd and enable service
	if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("reload systemd units: %w", err)
	}
	if err := exec.Command("systemctl", "enable", sm.internalName).Run(); err != nil {
		return fmt.Errorf("enable systemd service: %w", err)
	}
	if err := exec.Command("systemctl", "start", sm.internalName).Run(); err != nil {
		return fmt.Errorf("start systemd service: %w", err)
	}

	fmt.Printf("Systemd service installed: %s\n", unitPath)
	fmt.Printf("Start with: systemctl start %s\n", sm.internalName)
	return nil
}

func (sm *ServiceManager) systemdUnit() string {
	paths := appPath.GetAppPaths(sm.configDir, sm.dataDir)
	readWritePaths, installArgs := systemdWritablePaths(paths)
	execStartPre := strings.Join(installArgs, " ")

	return fmt.Sprintf(`[Unit]
Description=%s service
Documentation=https://vidveil.readthedocs.io/
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s
Restart=on-failure
RestartSec=5
StandardOutput=journal
StandardError=journal
ExecStartPre=+%s

# Security hardening (binary drops privileges after port binding)
ProtectSystem=true
ProtectHome=yes
PrivateTmp=yes
%s
ReadWritePaths=-/usr/local/bin

[Install]
WantedBy=multi-user.target

	`, sm.appName, sm.binaryPath,
		execStartPre,
		strings.Join(readWritePaths, "\n"))
}

func systemdWritablePaths(paths *appPath.AppPaths) ([]string, []string) {
	writeDirs := []string{
		paths.Config,
		paths.Data,
		paths.Cache,
		paths.Log,
		paths.Backup,
		filepath.Dir(paths.PIDFile),
		appPath.GetMaintenanceLockDir(paths.Data),
	}
	readWritePaths := make([]string, 0, 7)
	installArgs := []string{"/usr/bin/install", "-d", "-m", "0755"}
	seenDirs := make(map[string]struct{}, len(writeDirs))
	for _, dir := range writeDirs {
		if dir != "" {
			if _, seen := seenDirs[dir]; !seen {
				seenDirs[dir] = struct{}{}
				installArgs = append(installArgs, escapeSystemdPath(dir))
			}
			readWritePaths = append(readWritePaths, "ReadWritePaths=-"+escapeSystemdPath(dir))
		}
	}
	return readWritePaths, installArgs
}

func escapeSystemdPath(path string) string {
	var escaped strings.Builder
	for _, char := range path {
		switch char {
		case '%':
			escaped.WriteString("%%")
		case '\\':
			escaped.WriteString("\\\\")
		case ' ':
			escaped.WriteString("\\x20")
		case '\t':
			escaped.WriteString("\\x09")
		case '\n':
			escaped.WriteString("\\x0a")
		case '\r':
			escaped.WriteString("\\x0d")
		default:
			escaped.WriteRune(char)
		}
	}
	return escaped.String()
}

// installRunit installs runit service per AI.md PART 24
// Binary drops privileges after port binding - no chpst needed
func (sm *ServiceManager) installRunit() error {
	// Per PART 24: service name uses {internal_name}
	serviceDir := fmt.Sprintf("/etc/sv/%s", sm.internalName)
	if err := os.MkdirAll(serviceDir, 0755); err != nil {
		return fmt.Errorf("create runit service directory: %w", err)
	}

	// Per PART 23: binary handles privilege dropping; PART 24: simple run script
	runScript := sm.runitRunScript()

	runPath := filepath.Join(serviceDir, "run")
	if err := writeServiceDefinition(runPath, []byte(runScript), 0755); err != nil {
		return fmt.Errorf("failed to write run script: %w", err)
	}

	// Create log directory and script per PART 24
	// Per PART 24: log path uses {project_org}/{internal_name}
	logDir := filepath.Join(serviceDir, "log")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("create runit log directory: %w", err)
	}

	logScript := sm.runitLogScript()
	if err := writeServiceDefinition(filepath.Join(logDir, "run"), []byte(logScript), 0755); err != nil {
		return fmt.Errorf("write runit log script: %w", err)
	}

	// Enable the service in the active runsvdir scan directory.
	servicePath, _, err := sm.runitServicePath()
	if err != nil {
		return err
	}
	if err := ensureServiceSymlink(serviceDir, servicePath); err != nil {
		return err
	}
	if err := waitForRunitSupervise(servicePath, 10*time.Second); err != nil {
		return fmt.Errorf("wait for runit service supervisor: %w", err)
	}

	fmt.Printf("Runit service installed: %s\n", serviceDir)
	fmt.Printf("Start with: sv up %s\n", servicePath)
	return nil
}

func (sm *ServiceManager) runitRunScript() string {
	return fmt.Sprintf("#!/bin/sh\nexec %s 2>&1\n", sm.binaryPath)
}

func waitForRunitSupervise(servicePath string, timeout time.Duration) error {
	readyPath := filepath.Join(servicePath, "supervise", "ok")
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		if _, err := os.Stat(readyPath); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect runit supervisor readiness %q: %w", readyPath, err)
		}
		select {
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for %q", readyPath)
		case <-poll.C:
		}
	}
}

func (sm *ServiceManager) runitLogScript() string {
	return fmt.Sprintf("#!/bin/sh\nexec svlogd -tt /var/log/%s/%s\n", sm.projectOrg, sm.internalName)
}

// installS6 installs and enables an s6 service per AI.md PART 24.
func (sm *ServiceManager) installS6() error {
	scanDir, running := s6ScanDirectory()
	if !running {
		return fmt.Errorf("s6-svscan is not running")
	}
	serviceDir := filepath.Join("/etc/s6/sv", sm.internalName)
	logDir := filepath.Join(serviceDir, "log")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("create s6 service directory: %w", err)
	}
	runScript := sm.s6RunScript()
	if err := os.WriteFile(filepath.Join(serviceDir, "run"), []byte(runScript), 0755); err != nil {
		return fmt.Errorf("write s6 run script: %w", err)
	}
	logScript := sm.s6LogScript()
	if err := os.WriteFile(filepath.Join(logDir, "run"), []byte(logScript), 0755); err != nil {
		return fmt.Errorf("write s6 log script: %w", err)
	}
	servicePath := filepath.Join(scanDir, sm.internalName)
	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("replace existing s6 service link: %w", err)
	}
	if err := os.Symlink(serviceDir, servicePath); err != nil {
		return fmt.Errorf("enable s6 service: %w", err)
	}
	if err := exec.Command("s6-svscanctl", "-a", scanDir).Run(); err != nil {
		return fmt.Errorf("reload s6 service scan directory: %w", err)
	}
	if err := exec.Command("s6-svc", "-u", servicePath).Run(); err != nil {
		return fmt.Errorf("start s6 service: %w", err)
	}
	return nil
}

func (sm *ServiceManager) s6RunScript() string {
	return fmt.Sprintf("#!/bin/sh\nexec %s 2>&1\n", sm.binaryPath)
}

func (sm *ServiceManager) s6LogScript() string {
	return fmt.Sprintf("#!/bin/sh\nexec s6-log n10 s1000000 /var/log/%s/%s\n", sm.projectOrg, sm.internalName)
}

// installOpenRC installs an OpenRC service script per AI.md PART 24.
// The script lives at /etc/init.d/{internal_name} (executable). The service
// starts as root so the binary can bind privileged ports before dropping
// privileges itself.
func (sm *ServiceManager) installOpenRC() error {
	scriptPath := fmt.Sprintf("/etc/init.d/%s", sm.internalName)
	if err := os.WriteFile(scriptPath, []byte(sm.openRCServiceScript()), 0755); err != nil {
		return fmt.Errorf("failed to write OpenRC script: %w", err)
	}
	if err := sm.enableAndStartOpenRC(); err != nil {
		return err
	}
	fmt.Printf("OpenRC service installed: %s\n", scriptPath)
	fmt.Printf("Start with: rc-service %s start\n", sm.internalName)
	return nil
}

const openRCServiceTemplate = `#!/sbin/openrc-run
# OpenRC service for %s per AI.md PART 24.
# Service identity uses the internal name so config/data/log paths stay
# stable across binary renames.

name="%s"
description="%s"
command="%s"
command_args=""
pidfile="/var/run/%s-%s.pid"
command_background=true
retry="SIGTERM/60/SIGKILL/5"
output_log="/var/log/%s/%s/server.log"
error_log="/var/log/%s/%s/error.log"

depend() {
    need net
    after firewall
    use dns logger
}

start_pre() {
    checkpath -d -m 0755 /var/run/%s
    checkpath -d -m 0755 /var/log/%s
    checkpath -d -m 0755 -o %s:%s /var/run/%s/%s
    checkpath -d -m 0755 -o %s:%s /var/log/%s/%s
}
`

func (sm *ServiceManager) openRCServiceScript() string {
	return fmt.Sprintf(openRCServiceTemplate,
		sm.appName,
		sm.internalName,
		sm.description,
		sm.binaryPath,
		sm.projectOrg, sm.internalName,
		sm.projectOrg, sm.internalName, sm.projectOrg, sm.internalName,
		sm.projectOrg,
		sm.projectOrg,
		sm.user, sm.group, sm.projectOrg, sm.internalName,
		sm.user, sm.group, sm.projectOrg, sm.internalName,
	)
}

func (sm *ServiceManager) enableAndStartOpenRC() error {
	if err := exec.Command("rc-update", "add", sm.internalName, "default").Run(); err != nil {
		return fmt.Errorf("enable OpenRC service: %w", err)
	}
	if err := exec.Command("rc-service", sm.internalName, "start").Run(); err != nil {
		return fmt.Errorf("start OpenRC service: %w", err)
	}
	return nil
}

// installSysVInit installs a SysVinit-style init script per AI.md PART 24.
// Same path as OpenRC (/etc/init.d/{internal_name}); detection picks one or the
// other. Uses start-stop-daemon (Debian-style) so it works on legacy
// Debian/Ubuntu and any distro that ships start-stop-daemon as part of
// dpkg or sysvinit-utils.
func (sm *ServiceManager) installSysVInit() error {
	scriptPath := fmt.Sprintf("/etc/init.d/%s", sm.internalName)
	if err := os.WriteFile(scriptPath, []byte(sm.sysVInitScript()), 0755); err != nil {
		return fmt.Errorf("failed to write SysVinit script: %w", err)
	}
	if err := sm.enableSysVInit(); err != nil {
		return err
	}
	if err := exec.Command(scriptPath, "start").Run(); err != nil {
		return fmt.Errorf("start SysVinit service: %w", err)
	}
	fmt.Printf("SysVinit service installed: %s\n", scriptPath)
	fmt.Printf("Start with: service %s start (or /etc/init.d/%s start)\n", sm.internalName, sm.internalName)
	return nil
}

const sysVInitTemplate = `#!/bin/sh
### BEGIN INIT INFO
# Provides:          %s
# Required-Start:    $network $remote_fs $syslog
# Required-Stop:     $network $remote_fs $syslog
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: %s
# Description:       %s daemon
### END INIT INFO

NAME=%s
DAEMON=%s
DAEMON_USER=%s
PIDFILE=/var/run/%s-%s.pid
LOGFILE=/var/log/%s/%s/server.log

case "$1" in
    start)
        echo "Starting $NAME..."
        # The supervisor pid file lives in the shared /var/run and is written and removed by root: it is never chowned.
        # Only the app's own log directory is created and handed to the service user.
        mkdir -p $(dirname $LOGFILE)
        chown -R $DAEMON_USER:$DAEMON_USER $(dirname $LOGFILE)
        # No --chuid: the binary drops privileges itself after binding its ports (PART 8).
        start-stop-daemon --start --quiet --background --make-pidfile \
            --pidfile $PIDFILE --exec $DAEMON \
            --no-close >> $LOGFILE 2>&1
        ;;
    stop)
        echo "Stopping $NAME..."
        start-stop-daemon --stop --quiet --pidfile $PIDFILE --retry 30
        if [ -f "$PIDFILE" ]; then rm -f "$PIDFILE"; fi
        ;;
    restart)
        $0 stop
        sleep 1
        $0 start
        ;;
    status)
        if [ -f $PIDFILE ] && kill -0 $(cat $PIDFILE) 2>/dev/null; then
            echo "$NAME is running (pid $(cat $PIDFILE))"
            exit 0
        else
            echo "$NAME is stopped"
            exit 3
        fi
        ;;
    *)
        echo "Usage: $0 {start|stop|restart|status}" >&2
        exit 2
        ;;
esac
exit 0
`

func (sm *ServiceManager) sysVInitScript() string {
	return fmt.Sprintf(sysVInitTemplate,
		sm.internalName,
		sm.description,
		sm.description,
		sm.internalName,
		sm.binaryPath,
		sm.user,
		sm.projectOrg, sm.internalName,
		sm.projectOrg, sm.internalName,
	)
}

func (sm *ServiceManager) enableSysVInit() error {
	if _, err := exec.LookPath("update-rc.d"); err == nil {
		if err := exec.Command("update-rc.d", sm.internalName, "defaults").Run(); err != nil {
			return fmt.Errorf("enable SysVinit service: %w", err)
		}
	} else if _, err := exec.LookPath("chkconfig"); err == nil {
		if err := exec.Command("chkconfig", "--add", sm.internalName).Run(); err != nil {
			return fmt.Errorf("register SysVinit service: %w", err)
		}
		if err := exec.Command("chkconfig", sm.internalName, "on").Run(); err != nil {
			return fmt.Errorf("enable SysVinit service: %w", err)
		}
	} else {
		return fmt.Errorf("no supported SysVinit enable command found")
	}
	return nil
}

// installDarwin installs launchd service on macOS per AI.md PART 24
// Binary drops privileges after port binding - no UserName/GroupName needed
func (sm *ServiceManager) installDarwin() error {
	if err := sm.createDarwinUser(); err != nil {
		return fmt.Errorf("prepare macOS service account: %w", err)
	}
	// Per PART 24: Path is /Library/LaunchDaemons/{plist_name}.plist
	// plist_name = io.github.{project_org}.{internal_name}
	plistPath := fmt.Sprintf("/Library/LaunchDaemons/%s.plist", sm.plistName)

	// Per PART 23: No UserName/GroupName - binary handles privilege dropping
	// Per PART 24: Label uses {plist_name}, paths use {project_org}/{internal_name}
	plist := sm.launchdSystemPlist()

	if err := os.WriteFile(plistPath, []byte(plist), 0644); err != nil {
		return fmt.Errorf("failed to write plist: %w", err)
	}
	if err := exec.Command("launchctl", "load", plistPath).Run(); err != nil {
		return fmt.Errorf("load launchd service: %w", err)
	}

	fmt.Printf("LaunchDaemon installed: %s\n", plistPath)
	fmt.Printf("Start with: sudo launchctl load %s\n", plistPath)
	return nil
}

func (sm *ServiceManager) launchdSystemPlist() string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
        <string>%s</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>/var/log/%s/%s/stdout.log</string>
    <key>StandardErrorPath</key>
    <string>/var/log/%s/%s/stderr.log</string>
</dict>
</plist>
`, sm.plistName, sm.binaryPath, sm.projectOrg, sm.internalName, sm.projectOrg, sm.internalName)
}

// createDarwinUser creates the hidden system user/group on macOS using dscl
// per AI.md PART 23. The ID comes from the macOS safe range (200-399).
func (sm *ServiceManager) createDarwinUser() error {
	return sm.ensureServiceAccountAndDirectories()
}

// findAvailableMacOSSystemID returns a free UID/GID from the macOS safe range
// per AI.md PART 23: start at 399, work down to 200, skip reserved IDs and any
// ID already taken by an existing user or group.
func findAvailableMacOSSystemID() (int, error) {
	for id := 399; id >= 200; id-- {
		if reservedSystemIDs[id] {
			continue
		}

		if _, err := user.LookupId(strconv.Itoa(id)); err == nil {
			continue
		} else if _, unknown := err.(user.UnknownUserIdError); !unknown {
			return 0, fmt.Errorf("check macOS UID %d availability: %w", id, err)
		}

		if _, err := user.LookupGroupId(strconv.Itoa(id)); err == nil {
			continue
		} else if _, unknown := err.(user.UnknownGroupIdError); !unknown {
			return 0, fmt.Errorf("check macOS GID %d availability: %w", id, err)
		}

		return id, nil
	}

	return 0, fmt.Errorf("no available UID/GID in macOS safe range 200-399")
}

// createMacOSServiceUser creates the group and the hidden, shell-less service
// user with matching UID/GID per AI.md PART 23.
func createMacOSServiceUser(name string, id int, homeDir string) error {
	groupPath := "/Groups/" + name
	userPath := "/Users/" + name

	commands := [][]string{
		{"dscl", ".", "-create", groupPath},
		{"dscl", ".", "-create", groupPath, "PrimaryGroupID", strconv.Itoa(id)},
		{"dscl", ".", "-create", groupPath, "Password", "*"},
		{"dscl", ".", "-create", userPath},
		{"dscl", ".", "-create", userPath, "UniqueID", strconv.Itoa(id)},
		{"dscl", ".", "-create", userPath, "PrimaryGroupID", strconv.Itoa(id)},
		{"dscl", ".", "-create", userPath, "UserShell", "/usr/bin/false"},
		{"dscl", ".", "-create", userPath, "RealName", name + " service account"},
		{"dscl", ".", "-create", userPath, "NFSHomeDirectory", homeDir},
		{"dscl", ".", "-create", userPath, "Password", "*"},
		{"dscl", ".", "-create", userPath, "IsHidden", "1"},
	}

	for _, cmd := range commands {
		if err := exec.Command(cmd[0], cmd[1:]...).Run(); err != nil {
			return fmt.Errorf("failed to execute %v: %w", cmd, err)
		}
	}

	return nil
}

// installBSD installs rc.d service on BSD per AI.md PART 24
// Binary drops privileges after port binding
func (sm *ServiceManager) installBSD() error {
	if err := sm.createBSDUser(); err != nil {
		return fmt.Errorf("prepare BSD service account: %w", err)
	}
	// Per PART 24: service name uses {internal_name}
	rcPath := fmt.Sprintf("/usr/local/etc/rc.d/%s", sm.internalName)

	// Per PART 23: binary handles privilege dropping; PART 24: simple rc.d script
	rcScript := sm.bsdServiceScript()

	if err := os.WriteFile(rcPath, []byte(rcScript), 0755); err != nil {
		return fmt.Errorf("failed to write rc script: %w", err)
	}
	if err := exec.Command("sysrc", sm.internalName+"_enable=YES").Run(); err != nil {
		return fmt.Errorf("enable rc.d service: %w", err)
	}
	if err := exec.Command("service", sm.internalName, "start").Run(); err != nil {
		return fmt.Errorf("start rc.d service: %w", err)
	}

	fmt.Printf("RC script installed: %s\n", rcPath)
	fmt.Printf("Enable with: sysrc %s_enable=YES\n", sm.internalName)
	fmt.Printf("Start with: service %s start\n", sm.internalName)
	return nil
}

func (sm *ServiceManager) bsdServiceScript() string {
	return fmt.Sprintf(`#!/bin/sh

# PROVIDE: %s
# REQUIRE: NETWORKING
# KEYWORD: shutdown

. /etc/rc.subr

name="%s"
rcvar="${name}_enable"
pidfile="/var/run/%s-%s.pid"
command="/usr/sbin/daemon"
command_args="-P ${pidfile} -r -f %s"
start_precmd="%s_prestart"

%s_prestart()
{
    install -d -m 0755 /var/run/%s /var/log/%s/%s
}

load_rc_config $name
run_rc_command "$1"
`, sm.internalName, sm.internalName,
		sm.projectOrg, sm.internalName, sm.binaryPath, sm.internalName,
		sm.internalName, sm.projectOrg, sm.projectOrg, sm.internalName)
}

// createBSDUser creates system user on BSD using pw per AI.md PART 23
func (sm *ServiceManager) createBSDUser() error {
	return sm.ensureServiceAccountAndDirectories()
}

// installWindows installs Windows service per AI.md PART 23
func (sm *ServiceManager) installWindows() error {
	// Create Windows Virtual Service Account per AI.md PART 23
	account := fmt.Sprintf("NT SERVICE\\%s", sm.internalName)

	// Install service using sc.exe
	cmd := exec.Command("sc", "create", sm.internalName,
		"binPath=", fmt.Sprintf("\"%s\" --config \"%s\" --data \"%s\"", sm.binaryPath, sm.configDir, sm.dataDir),
		"start=", "auto",
		"DisplayName=", sm.description,
		"obj=", account,
	)

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to create Windows service: %w", err)
	}
	appPaths := appPath.GetAppPaths(sm.configDir, sm.dataDir)
	for _, dir := range []string{appPaths.Config, appPaths.Data, appPaths.Cache, appPaths.Log, appPaths.Backup} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create Windows service directory %q: %w", dir, err)
		}
		grant := account + ":(OI)(CI)F"
		if err := exec.Command("icacls", dir, "/grant", grant, "/T", "/C").Run(); err != nil {
			return fmt.Errorf("grant Windows service directory access to %q: %w", account, err)
		}
	}

	// Set description
	if err := exec.Command("sc", "description", sm.internalName, sm.description).Run(); err != nil {
		return fmt.Errorf("set Windows service description: %w", err)
	}

	// Set failure recovery
	if err := exec.Command("sc", "failure", sm.internalName, "reset=", "86400", "actions=", "restart/5000/restart/10000/restart/30000").Run(); err != nil {
		return fmt.Errorf("configure Windows service recovery: %w", err)
	}
	if err := exec.Command("sc", "start", sm.internalName).Run(); err != nil {
		return fmt.Errorf("start Windows service: %w", err)
	}

	fmt.Printf("Windows service installed: %s\n", sm.internalName)
	fmt.Printf("Start with: sc start %s\n", sm.internalName)
	return nil
}

// confirmUninstall prints the required prompt and returns nil only if the
// user types "y" or "Y". Per AI.md PART 23: required before any destructive
// uninstall that removes data, config, and the system user.
func confirmUninstall() error {
	fmt.Print("This will delete ALL data, configs, and the system user. Continue? [y/N]: ")
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("read uninstall confirmation: %w", err)
		}
		return fmt.Errorf("uninstall aborted: no confirmation provided")
	}
	resp := strings.TrimSpace(scanner.Text())
	if strings.ToLower(resp) != "y" {
		return fmt.Errorf("uninstall aborted")
	}
	return nil
}

// uninstallLinux removes Linux service
func (sm *ServiceManager) uninstallLinux(confirmed bool) error {
	if !confirmed {
		if err := confirmUninstall(); err != nil {
			return err
		}
	}
	manager := sm.linuxServiceManager()
	if manager == "" {
		return fmt.Errorf("no supported init system found")
	}
	if err := sm.Stop(); err != nil {
		return fmt.Errorf("stop service before uninstall: %w", err)
	}
	var err error
	switch manager {
	case "systemd":
		err = sm.uninstallSystemd()
	case "openrc":
		err = sm.uninstallOpenRC()
	case "runit":
		err = sm.uninstallRunit()
	case "s6":
		err = sm.uninstallS6()
	case "sysv":
		err = sm.uninstallSysV()
	}
	if err != nil {
		return err
	}
	return sm.removeProjectDataAndAccount(true)
}

func (sm *ServiceManager) uninstallSystemd() error {
	if err := exec.Command("systemctl", "disable", sm.internalName).Run(); err != nil {
		return fmt.Errorf("disable systemd service: %w", err)
	}
	if err := removeIfExists(fmt.Sprintf("/etc/systemd/system/%s.service", sm.internalName)); err != nil {
		return err
	}
	if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("reload systemd after uninstall: %w", err)
	}
	return nil
}

func (sm *ServiceManager) uninstallOpenRC() error {
	if err := exec.Command("rc-update", "del", sm.internalName, "default").Run(); err != nil {
		return fmt.Errorf("disable OpenRC service: %w", err)
	}
	return removeIfExists(fmt.Sprintf("/etc/init.d/%s", sm.internalName))
}

func (sm *ServiceManager) uninstallRunit() error {
	servicePath, _, err := sm.runitServicePath()
	if err != nil {
		return err
	}
	if err := removeIfExists(servicePath); err != nil {
		return err
	}
	return removeIfExists(fmt.Sprintf("/etc/sv/%s", sm.internalName))
}

func (sm *ServiceManager) uninstallS6() error {
	servicePath, scanDir, err := sm.s6ServicePath()
	if err != nil {
		return err
	}
	if err := removeIfExists(servicePath); err != nil {
		return err
	}
	if err := exec.Command("s6-svscanctl", "-a", scanDir).Run(); err != nil {
		return fmt.Errorf("reload s6 after uninstall: %w", err)
	}
	return removeIfExists(filepath.Join("/etc/s6/sv", sm.internalName))
}

func (sm *ServiceManager) uninstallSysV() error {
	if _, err := exec.LookPath("update-rc.d"); err == nil {
		if err := exec.Command("update-rc.d", "-f", sm.internalName, "remove").Run(); err != nil {
			return fmt.Errorf("disable SysVinit service: %w", err)
		}
	} else if _, err := exec.LookPath("chkconfig"); err == nil {
		if err := exec.Command("chkconfig", "--del", sm.internalName).Run(); err != nil {
			return fmt.Errorf("disable SysVinit service: %w", err)
		}
	} else {
		return fmt.Errorf("no supported SysVinit disable command found")
	}
	return removeIfExists(fmt.Sprintf("/etc/init.d/%s", sm.internalName))
}

// uninstallDarwin removes macOS service
func (sm *ServiceManager) uninstallDarwin(confirmed bool) error {
	if !confirmed {
		if err := confirmUninstall(); err != nil {
			return err
		}
	}
	// Per PART 24: Path is /Library/LaunchDaemons/{plist_name}.plist
	plistPath := fmt.Sprintf("/Library/LaunchDaemons/%s.plist", sm.plistName)
	if err := exec.Command("launchctl", "unload", plistPath).Run(); err != nil {
		return fmt.Errorf("unload launchd service: %w", err)
	}
	if err := removeIfExists(plistPath); err != nil {
		return err
	}
	return sm.removeProjectDataAndAccount(true)
}

// uninstallBSD removes BSD service
func (sm *ServiceManager) uninstallBSD(confirmed bool) error {
	if !confirmed {
		if err := confirmUninstall(); err != nil {
			return err
		}
	}
	if err := sm.Stop(); err != nil {
		return fmt.Errorf("stop service before uninstall: %w", err)
	}
	// Per PART 24: service name uses {internal_name}
	if err := removeIfExists(fmt.Sprintf("/usr/local/etc/rc.d/%s", sm.internalName)); err != nil {
		return err
	}
	return sm.removeProjectDataAndAccount(true)
}

// uninstallWindows removes Windows service
func (sm *ServiceManager) uninstallWindows(confirmed bool) error {
	if !confirmed {
		if err := confirmUninstall(); err != nil {
			return err
		}
	}
	if err := sm.Stop(); err != nil {
		return fmt.Errorf("stop service before uninstall: %w", err)
	}
	if err := exec.Command("sc", "delete", sm.internalName).Run(); err != nil {
		return fmt.Errorf("delete Windows service: %w", err)
	}
	return sm.removeProjectDataAndAccount(true)
}

// IsRunningAsRoot checks if running as root/administrator
func IsRunningAsRoot() bool {
	return IsElevated()
}

// IsRunningInContainer checks if running in a container environment per AI.md PART 23
func IsRunningInContainer() bool {
	// File-based detection per AI.md PART 8 7732-7740
	// Docker, Podman, LXC/LXD/Incus marker files
	containerFiles := []string{
		"/.dockerenv",
		"/run/.containerenv",
		"/dev/lxc",
	}
	for _, f := range containerFiles {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}

	// Environment variable detection per AI.md PART 8 7743-7748
	if os.Getenv("container") != "" {
		// Generic (systemd-nspawn, lxc, etc.)
		return true
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		// Kubernetes
		return true
	}

	// Check parent process name for container init systems per AI.md PART 8 7752-7758
	parentName := getParentProcessName()
	switch parentName {
	case "tini", "dumb-init", "s6-svscan", "runsv", "runsvdir", "catatonit":
		return true
	}
	if parentName == ownExecutableName() {
		return true
	}

	// Check cgroup for container indicators per AI.md PART 8 7762-7768
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		content := string(data)
		if strings.Contains(content, "docker") ||
			strings.Contains(content, "kubepods") ||
			strings.Contains(content, "lxc") {
			return true
		}
	}

	return false
}

// IsApplicationContainer distinguishes supervised application containers from
// system containers such as Incus, which may share a host I2P router.
func IsApplicationContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	containerType := strings.ToLower(strings.TrimSpace(os.Getenv("container")))
	if containerType != "" && containerType != "lxc" && containerType != "lxd" && containerType != "systemd-nspawn" {
		return true
	}
	parentName := getParentProcessName()
	switch parentName {
	case "tini", "dumb-init", "s6-svscan", "runsv", "runsvdir", "catatonit":
		return true
	}
	if parentName == ownExecutableName() {
		return true
	}
	if data, err := os.ReadFile("/proc/1/cgroup"); err == nil {
		content := string(data)
		return strings.Contains(content, "docker") || strings.Contains(content, "kubepods")
	}
	return false
}

// getParentProcessName returns the name of the parent process per AI.md PART 8 7827-7843
func getParentProcessName() string {
	ppid := os.Getppid()

	// Linux: read /proc/{ppid}/comm
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", ppid)); err == nil {
		return strings.TrimSpace(string(data))
	}

	// macOS/BSD: use ps command
	cmd := exec.Command("ps", "-p", strconv.Itoa(ppid), "-o", "comm=")
	if output, err := cmd.Output(); err == nil {
		return strings.TrimSpace(string(output))
	}

	return ""
}

func ownExecutableName() string {
	if len(os.Args) == 0 {
		return ""
	}
	return filepath.Base(os.Args[0])
}

// DetectServiceManager returns the active service manager per AI.md PART 23
func DetectServiceManager() string {
	parentPID := os.Getppid()
	if manager := detectPrimaryServiceManager(parentPID); manager != "" {
		return manager
	}
	if manager := detectSupervisedServiceManager(); manager != "" {
		return manager
	}

	if IsRunningInContainer() {
		return "container"
	}
	if manager := detectFallbackServiceManager(parentPID); manager != "" {
		return manager
	}
	return "manual"
}

func detectPrimaryServiceManager(parentPID int) string {
	if os.Getenv("INVOCATION_ID") != "" {
		return "systemd"
	}
	if os.Getenv("RC_SVCNAME") != "" {
		return "openrc"
	}
	if manager := hostInitFromPID1(getPID1ProcessName(), pathExists("/run/openrc")); manager != "" {
		return manager
	}
	if parentPID == 1 && pathExists("/run/systemd/system") {
		return "systemd"
	}
	if parentPID == 1 && pathExists("/run/openrc") {
		return "openrc"
	}
	return ""
}

func getPID1ProcessName() string {
	data, err := os.ReadFile("/proc/1/comm")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func hostInitFromPID1(pid1Name string, openRCActive bool) string {
	switch pid1Name {
	case "systemd":
		return "systemd"
	case "openrc-init":
		return "openrc"
	case "init":
		if openRCActive {
			return "openrc"
		}
	}
	return ""
}

func detectSupervisedServiceManager() string {
	if os.Getenv("SVDIR") != "" {
		return "runit"
	}
	if os.Getenv("S6_LOGGING") != "" {
		return "s6"
	}
	return ""
}

func detectFallbackServiceManager(parentPID int) string {
	if runtime.GOOS == "darwin" && parentPID == 1 {
		return "launchd"
	}

	// SysV init: /etc/init.d script, no systemd
	if parentPID == 1 {
		if _, err := os.Stat("/etc/init.d"); err == nil {
			if _, systemdErr := os.Stat("/run/systemd/system"); os.IsNotExist(systemdErr) {
				return "sysv"
			}
		}
	}

	// rc.d runs the server under daemon(8); rc.subr alone only identifies a BSD host.
	if pathExists("/etc/rc.subr") && getParentProcessName() == "daemon" {
		return "rcd"
	}
	return ""
}

// ShouldDaemonize determines if we should daemonize based on context per AI.md PART 8 7845-7867
func ShouldDaemonize(isServiceStart, daemonFlag, daemonFlagSet, configDaemonize bool) bool {
	if isServiceStart {
		return false
	}

	// An explicitly provided flag overrides the config in either direction.
	if daemonFlagSet {
		return daemonFlag
	}

	// Manual start - respect a true flag and then the config.
	if daemonFlag {
		return true
	}
	return configDaemonize
}

// EnsureSystemUser creates system user/group on startup per AI.md PART 23
// "Binary handles EVERYTHING else: directories, permissions, user/group, Tor, etc."
// Returns uid, gid for chown operations. Returns 0, 0 if not running as root.
func EnsureSystemUser(appName string, dirs []string) (uid, gid int, err error) {
	return EnsureSystemUserWithBackupDir(appName, dirs, "")
}

// EnsureSystemUserWithBackupDir keeps backup archives outside recursive ownership repair.
func EnsureSystemUserWithBackupDir(appName string, dirs []string, backupDir string) (uid, gid int, err error) {
	if !IsRunningAsRoot() {
		return os.Getuid(), os.Getgid(), nil
	}
	if runtime.GOOS == "windows" {
		return 0, 0, nil
	}

	uid, gid, createdAccount, err := ensureServiceAccount(appName, dirs)
	if err != nil {
		return 0, 0, err
	}
	if err := ensureServiceDirectories(dirs, backupDir, uid, gid); err != nil {
		return 0, 0, err
	}
	if runtime.GOOS == "darwin" {
		if err := warnForLegacyMacOSServiceAccount(appName); err != nil {
			return 0, 0, err
		}
	}
	if createdAccount && len(dirs) > 0 {
		if err := markServiceUserCreated(dirs[0], appName); err != nil {
			return 0, 0, err
		}
	}
	return uid, gid, nil
}

func ensureServiceAccount(appName string, dirs []string) (int, int, bool, error) {
	account, lookupErr := user.Lookup(appName)
	if lookupErr == nil {
		uid, err := strconv.Atoi(account.Uid)
		if err != nil {
			return 0, 0, false, fmt.Errorf("invalid UID for service user %q: %w", appName, err)
		}
		gid, err := strconv.Atoi(account.Gid)
		if err != nil {
			return 0, 0, false, fmt.Errorf("invalid GID for service user %q: %w", appName, err)
		}
		if err := validateExistingServiceAccount(account, uid, gid); err != nil {
			return 0, 0, false, fmt.Errorf("service account %q conflict: %w", appName, err)
		}
		return uid, gid, false, nil
	}
	if _, unknown := lookupErr.(user.UnknownUserError); !unknown {
		return 0, 0, false, fmt.Errorf("look up service user %q: %w", appName, lookupErr)
	}
	uid, err := createStartupSystemUser(appName, dirs)
	return uid, uid, true, err
}

func ensureServiceDirectories(dirs []string, backupDir string, uid, gid int) error {
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if err := ensureServicePathParents(dir); err != nil {
			if isSamePath(dir, backupDir) {
				fmt.Fprintf(os.Stderr, "WARN: unable to prepare backup directory parent for %q: %v\n", dir, err)
				continue
			}
			return fmt.Errorf("prepare parent for service directory %q: %w", dir, err)
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			if isSamePath(dir, backupDir) {
				fmt.Fprintf(os.Stderr, "WARN: unable to create backup directory %q: %v\n", dir, err)
				continue
			}
			return fmt.Errorf("create service directory %q: %w", dir, err)
		}
		if err := setServiceDirectoryOwnership(dir, backupDir, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func ensureServicePathParents(path string) error {
	return appPath.EnsureParents(path, 0755)
}

func setServiceDirectoryOwnership(dir, backupDir string, uid, gid int) error {
	if isSamePath(dir, backupDir) {
		if err := os.Chown(dir, uid, gid); err != nil {
			fmt.Fprintf(os.Stderr, "WARN: unable to set ownership of backup directory %q: %v\n", dir, err)
		}
		return nil
	}
	if isPathAncestor(dir, backupDir) {
		return chownServiceTreeExcept(dir, backupDir, uid, gid)
	}
	return chownServiceTree(dir, uid, gid)
}

func warnForLegacyMacOSServiceAccount(appName string) error {
	if _, err := user.Lookup("_" + appName); err == nil {
		legacyServiceAccountWarning.Do(func() {
			fmt.Fprintf(os.Stderr, "WARN: legacy service account _%s remains; application directories now belong to %s, remove the legacy account manually when it is no longer needed\n", appName, appName)
		})
	} else if _, unknown := err.(user.UnknownUserError); !unknown {
		return fmt.Errorf("look up legacy service account %q: %w", "_"+appName, err)
	}
	return nil
}

func createStartupSystemUser(appName string, dirs []string) (int, error) {
	if runtime.GOOS == "windows" {
		return 0, nil
	}
	id, err := findAvailableSystemID()
	if runtime.GOOS == "darwin" {
		id, err = findAvailableMacOSSystemID()
	}
	if err != nil {
		return 0, err
	}
	homeDir := startupServiceHomeDir(appName, dirs)
	if err := createStartupServiceDirectories(dirs); err != nil {
		return 0, err
	}
	switch runtime.GOOS {
	case "linux":
		err = createStartupLinuxUser(appName, id, homeDir)
	case "darwin":
		err = createMacOSServiceUser(appName, id, homeDir)
	case "freebsd":
		err = createStartupFreeBSDUser(appName, id, homeDir)
	default:
		return 0, fmt.Errorf("automatic service user creation is unsupported on %s", runtime.GOOS)
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

func createStartupServiceDirectories(dirs []string) error {
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if err := ensureServicePathParents(dir); err != nil {
			return fmt.Errorf("prepare parent for service directory %q: %w", dir, err)
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create service directory %q: %w", dir, err)
		}
	}
	return nil
}

func createStartupLinuxUser(appName string, id int, homeDir string) error {
	if _, err := exec.LookPath("groupadd"); err == nil {
		if err := exec.Command("groupadd", "--system", "--gid", strconv.Itoa(id), appName).Run(); err != nil {
			return fmt.Errorf("create service group %q: %w", appName, err)
		}
		cmd := exec.Command("useradd", "--system", "--uid", strconv.Itoa(id), "--gid", strconv.Itoa(id), "--home-dir", homeDir, "--no-create-home", "--shell", "/sbin/nologin", "--comment", appName+" service account", appName)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("create service user %q: %w", appName, err)
		}
		return nil
	}
	if err := exec.Command("addgroup", "-g", strconv.Itoa(id), "-S", appName).Run(); err != nil {
		return fmt.Errorf("create service group %q: %w", appName, err)
	}
	cmd := exec.Command("adduser", "-D", "-S", "-H", "-u", strconv.Itoa(id), "-G", appName, "-h", homeDir, "-s", "/sbin/nologin", "-g", appName+" service account", appName)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("create service user %q: %w", appName, err)
	}
	return nil
}

func createStartupFreeBSDUser(appName string, id int, homeDir string) error {
	if err := exec.Command("pw", "groupadd", "-n", appName, "-g", strconv.Itoa(id)).Run(); err != nil {
		return fmt.Errorf("create service group %q: %w", appName, err)
	}
	cmd := exec.Command("pw", "useradd", "-n", appName, "-u", strconv.Itoa(id), "-g", strconv.Itoa(id), "-d", homeDir, "-s", "/usr/sbin/nologin", "-c", appName+" service account")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("create service user %q: %w", appName, err)
	}
	return nil
}

func startupServiceHomeDir(appName string, dirs []string) string {
	if len(dirs) > 1 && dirs[1] != "" {
		return dirs[1]
	}
	if len(dirs) == 1 && dirs[0] != "" {
		return dirs[0]
	}
	return "/var/lib/apimgr/" + appName
}

func chownServiceTree(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("inspect service path %q: %w", path, walkErr)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if err := os.Chown(path, uid, gid); err != nil {
			return fmt.Errorf("set ownership of service path %q: %w", path, err)
		}
		return nil
	})
}

func chownServiceTreeExcept(root, excluded string, uid, gid int) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("inspect service path %q: %w", path, walkErr)
		}
		if isSamePath(path, excluded) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if err := os.Chown(path, uid, gid); err != nil {
			return fmt.Errorf("set ownership of service path %q: %w", path, err)
		}
		return nil
	})
}

func isSamePath(path, target string) bool {
	return target != "" && filepath.Clean(path) == filepath.Clean(target)
}

func isPathAncestor(path, target string) bool {
	if path == "" || target == "" {
		return false
	}
	relative, err := filepath.Rel(filepath.Clean(path), filepath.Clean(target))
	return err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// reservedSystemIDs is the set of IDs never to assign, per AI.md PART 23.
// Covers common service UIDs (999-980), well-known daemon IDs (101-110,
// 170-179), and the nobody/nfsnobody sentinel (65534).
var reservedSystemIDs = map[int]bool{
	65534: true,
	999:   true, 998: true, 997: true, 996: true, 995: true,
	994: true, 993: true, 992: true, 991: true, 990: true,
	989: true, 988: true, 987: true, 986: true, 985: true,
	984: true, 983: true, 982: true, 981: true, 980: true,
	101: true, 102: true, 103: true, 104: true, 105: true,
	106: true, 107: true, 108: true, 109: true, 110: true,
	170: true, 171: true, 172: true, 173: true, 174: true,
	175: true, 176: true, 177: true, 178: true, 179: true,
}

// findAvailableSystemID finds an available UID/GID per AI.md PART 23.
// Starts at 899 and works DOWN to 200, skipping reserved IDs.
// Uses os/user package (not getent) for portable, subprocess-free lookup.
func findAvailableSystemID() (int, error) {
	for id := 899; id >= 200; id-- {
		if reservedSystemIDs[id] {
			continue
		}
		if _, err := user.LookupId(strconv.Itoa(id)); err == nil {
			continue
		} else if _, unknown := err.(user.UnknownUserIdError); !unknown {
			return 0, fmt.Errorf("check UID %d availability: %w", id, err)
		}
		if _, err := user.LookupGroupId(strconv.Itoa(id)); err == nil {
			continue
		} else if _, unknown := err.(user.UnknownGroupIdError); !unknown {
			return 0, fmt.Errorf("check GID %d availability: %w", id, err)
		}
		return id, nil
	}
	return 0, fmt.Errorf("no available UID/GID in safe range 200-899")
}

// findAvailableID is a backward-compatible wrapper around findAvailableSystemID.
func findAvailableID(min, max int) int {
	id, err := findAvailableSystemID()
	if err != nil {
		return min
	}
	return id
}
