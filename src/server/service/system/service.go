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
			installed = pathExists(filepath.Join("/etc/sv", sm.internalName)) || pathExists(filepath.Join("/var/service", sm.internalName))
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
	accountCreated := false
	if removeAccount {
		marker := filepath.Join(paths.Config, ".service-account-created")
		contents, err := os.ReadFile(marker)
		if err == nil {
			accountCreated = strings.TrimSpace(string(contents)) == sm.user
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("read service-account ownership marker: %w", err)
		}
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve home directory for safe cleanup: %w", err)
	}
	dirs := []string{paths.Config, paths.Data, paths.Cache, paths.Log, paths.Backup}
	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		absolute, err := filepath.Abs(filepath.Clean(dir))
		if err != nil {
			return fmt.Errorf("resolve cleanup path %q: %w", dir, err)
		}
		if err := validateProjectRemovalPath(absolute, homeDir); err != nil {
			return err
		}
		if _, exists := seen[absolute]; exists {
			continue
		}
		seen[absolute] = struct{}{}
	}
	var pidPath string
	if paths.PIDFile != "" {
		pidPath, err = filepath.Abs(filepath.Clean(paths.PIDFile))
		if err != nil {
			return fmt.Errorf("resolve PID-file cleanup path: %w", err)
		}
		if err := validateProjectRemovalPath(pidPath, homeDir); err != nil {
			return err
		}
		if info, err := os.Lstat(pidPath); err == nil && info.IsDir() {
			return fmt.Errorf("refusing to remove PID path that is a directory: %s", pidPath)
		} else if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("inspect PID file %q: %w", pidPath, err)
		}
	}
	for dir := range seen {
		if err := removeIfExists(dir); err != nil {
			return err
		}
	}
	if pidPath != "" {
		if err := removeIfExists(pidPath); err != nil {
			return err
		}
	}
	if !removeAccount || !accountCreated || runtime.GOOS == "windows" {
		return nil
	}
	if _, err := user.Lookup(sm.user); err != nil {
		if _, unknown := err.(user.UnknownUserError); unknown {
			return nil
		}
		return fmt.Errorf("look up service user %q before removal: %w", sm.user, err)
	}
	switch runtime.GOOS {
	case "linux":
		if _, err := exec.LookPath("userdel"); err == nil {
			if err := exec.Command("userdel", sm.user).Run(); err != nil {
				return fmt.Errorf("remove service user %q: %w", sm.user, err)
			}
			if err := removeLinuxServiceGroup(sm.group, "groupdel"); err != nil {
				return err
			}
		} else {
			if err := exec.Command("deluser", sm.user).Run(); err != nil {
				return fmt.Errorf("remove service user %q: %w", sm.user, err)
			}
			if err := removeLinuxServiceGroup(sm.group, "delgroup"); err != nil {
				return err
			}
		}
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

// Reload reloads the service configuration
func (sm *ServiceManager) Reload() error {
	return sm.runServiceCommand("reload")
}

// Disable disables the service from starting at boot per AI.md PART 23
func (sm *ServiceManager) Disable() error {
	switch runtime.GOOS {
	case "linux":
		if sm.hasSystemd() {
			args := systemdCommandArgs(!IsRunningAsRoot(), "disable", "--now", sm.internalName)
			return exec.Command("systemctl", args...).Run()
		}
		// OpenRC: remove the service from the default runlevel
		if sm.hasOpenRC() {
			if err := exec.Command("rc-service", sm.internalName, "stop").Run(); err != nil {
				return fmt.Errorf("stop OpenRC service: %w", err)
			}
			return exec.Command("rc-update", "del", sm.internalName, "default").Run()
		}
		// SysVinit: turn off the runlevel links via the host's runlevel manager
		if sm.hasSysVInit() {
			if err := exec.Command(fmt.Sprintf("/etc/init.d/%s", sm.internalName), "stop").Run(); err != nil {
				return fmt.Errorf("stop SysVinit service: %w", err)
			}
			if _, err := exec.LookPath("update-rc.d"); err == nil {
				return exec.Command("update-rc.d", sm.internalName, "disable").Run()
			}
			if _, err := exec.LookPath("chkconfig"); err == nil {
				return exec.Command("chkconfig", sm.internalName, "off").Run()
			}
		}
		if sm.hasRunit() {
			// Runit: remove symlink from /var/service
			if err := exec.Command("sv", "down", sm.internalName).Run(); err != nil {
				return fmt.Errorf("stop runit service: %w", err)
			}
			return os.Remove(fmt.Sprintf("/var/service/%s", sm.internalName))
		}
		if sm.hasS6() {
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
		return fmt.Errorf("no supported init system found")
	case "darwin":
		// macOS: unload the plist (stops and prevents autostart)
		// Per AI.md PART 24: plist path uses {plist_name}
		plistPath, err := sm.launchdPlistPath()
		if err != nil {
			return err
		}
		return exec.Command("launchctl", "unload", "-w", plistPath).Run()
	case "freebsd", "openbsd", "netbsd":
		// BSD: set enable=NO in rc.conf
		if err := sm.Stop(); err != nil {
			return fmt.Errorf("stop BSD service: %w", err)
		}
		return exec.Command("sysrc", fmt.Sprintf("%s_enable=NO", sm.internalName)).Run()
	case "windows":
		// Windows: set service start type to disabled
		if err := sm.Stop(); err != nil {
			return fmt.Errorf("stop Windows service: %w", err)
		}
		return exec.Command("sc", "config", sm.internalName, "start=", "disabled").Run()
	default:
		return fmt.Errorf("unsupported operating system: %s", runtime.GOOS)
	}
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
	appPaths := appPath.GetAppPaths(sm.configDir, sm.dataDir)
	if appPaths.PIDFile != "" {
		if pidData, readErr := os.ReadFile(appPaths.PIDFile); readErr == nil {
			if pid := strings.TrimSpace(string(pidData)); pid != "" {
				details.PID = pid
			}
		}
	}
	switch runtime.GOOS {
	case "linux":
		switch {
		case sm.hasSystemd():
			unitPath := filepath.Join("/etc/systemd/system", sm.internalName+".service")
			userService := false
			if !IsRunningAsRoot() {
				if homeDir, homeErr := os.UserHomeDir(); homeErr == nil {
					userUnitPath := filepath.Join(homeDir, ".config", "systemd", "user", sm.internalName+".service")
					if pathExists(userUnitPath) {
						unitPath = userUnitPath
						userService = true
					}
				}
			}
			details.Installed = pathExists(unitPath)
			if details.Installed {
				out, enableErr := exec.Command("systemctl", systemdCommandArgs(userService, "is-enabled", sm.internalName)...).CombinedOutput()
				details.Autostart = enabledState(string(out), enableErr)
			} else {
				details.Autostart = "disabled"
			}
		case sm.hasOpenRC():
			details.Installed = pathExists(filepath.Join("/etc/init.d", sm.internalName))
			details.Autostart = enabledByPath(filepath.Join("/etc/runlevels/default", sm.internalName), details.Installed)
		case sm.hasRunit():
			details.Installed = pathExists(filepath.Join("/etc/sv", sm.internalName))
			details.Autostart = enabledByPath(filepath.Join("/var/service", sm.internalName), details.Installed)
		case sm.hasS6():
			details.Installed = pathExists(filepath.Join("/etc/s6/sv", sm.internalName))
			servicePath, _, pathErr := sm.s6ServicePath()
			details.Autostart = enabledByPath(servicePath, details.Installed && pathErr == nil)
		case sm.hasSysVInit():
			details.Installed = pathExists(filepath.Join("/etc/init.d", sm.internalName))
			details.Autostart = enabledByGlob(filepath.Join("/etc/rc[2345].d", "S*"+sm.internalName), details.Installed)
		}
	case "darwin":
		if plistPath, pathErr := sm.launchdPlistPath(); pathErr == nil {
			details.Installed = pathExists(plistPath)
			details.Autostart = enabledByPath(plistPath, details.Installed)
			if details.Installed {
				domain := "system"
				if !IsRunningAsRoot() {
					if currentUser, userErr := user.Current(); userErr == nil {
						domain = "gui/" + currentUser.Uid
					}
				}
				out, disabledErr := exec.Command("launchctl", "print-disabled", domain).CombinedOutput()
				if disabledErr != nil {
					details.Autostart = "unknown"
				} else if strings.Contains(string(out), "\""+sm.plistName+"\" => disabled") {
					details.Autostart = "disabled"
				} else {
					details.Autostart = "enabled"
				}
			}
		}
	case "freebsd", "openbsd", "netbsd":
		details.Installed = pathExists(filepath.Join("/usr/local/etc/rc.d", sm.internalName))
		if details.Installed {
			out, sysrcErr := exec.Command("sysrc", "-n", sm.internalName+"_enable").CombinedOutput()
			if sysrcErr == nil && strings.EqualFold(strings.TrimSpace(string(out)), "YES") {
				details.Autostart = "enabled"
			} else {
				details.Autostart = "disabled"
			}
		} else {
			details.Autostart = "disabled"
		}
	case "windows":
		_, queryErr := exec.Command("sc", "query", sm.internalName).CombinedOutput()
		details.Installed = queryErr == nil
		if details.Installed {
			configOut, configErr := exec.Command("sc", "qc", sm.internalName).CombinedOutput()
			if configErr == nil && strings.Contains(string(configOut), "AUTO_START") {
				details.Autostart = "enabled"
			} else {
				details.Autostart = "disabled"
			}
		} else {
			details.Autostart = "disabled"
		}
	}
	if details.PID != "" && details.State != "running" {
		details.PID = ""
	}
	return details, nil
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
		if sm.hasSystemd() {
			userService := false
			if !IsRunningAsRoot() {
				if homeDir, homeErr := os.UserHomeDir(); homeErr == nil {
					userService = pathExists(filepath.Join(homeDir, ".config", "systemd", "user", sm.internalName+".service"))
				}
			}
			out, err := exec.Command("systemctl", systemdCommandArgs(userService, "status", sm.internalName)...).CombinedOutput()
			if err != nil {
				if strings.Contains(string(out), "inactive") {
					return "stopped", nil
				}
				if strings.Contains(string(out), "could not be found") || strings.Contains(string(out), "not loaded") {
					return "unknown", nil
				}
				return "unknown", err
			}
			if strings.Contains(string(out), "active (running)") {
				return "running", nil
			}
			return "stopped", nil
		}
		if sm.hasOpenRC() {
			out, err := exec.Command("rc-service", sm.internalName, "status").CombinedOutput()
			if err == nil {
				return "running", nil
			}
			if strings.Contains(strings.ToLower(string(out)), "stopped") || strings.Contains(strings.ToLower(string(out)), "crashed") {
				return "stopped", nil
			}
			return "unknown", err
		}
		if sm.hasRunit() {
			out, err := exec.Command("sv", "status", sm.internalName).CombinedOutput()
			if err != nil && !strings.Contains(string(out), "down") {
				return "unknown", err
			}
			if strings.Contains(string(out), "run:") {
				return "running", nil
			}
			return "stopped", nil
		}
		if sm.hasS6() {
			servicePath, _, err := sm.s6ServicePath()
			if err != nil {
				return "unknown", err
			}
			out, err := exec.Command("s6-svstat", servicePath).CombinedOutput()
			if err != nil {
				return "unknown", err
			}
			if strings.HasPrefix(string(out), "up ") {
				return "running", nil
			}
			return "stopped", nil
		}
		if sm.hasSysVInit() {
			_, err := exec.Command(fmt.Sprintf("/etc/init.d/%s", sm.internalName), "status").CombinedOutput()
			if err == nil {
				return "running", nil
			}
			if errExit, ok := err.(*exec.ExitError); ok && errExit.ExitCode() == 3 {
				return "stopped", nil
			}
			return "unknown", err
		}
	case "darwin":
		// Per AI.md PART 24: list using {plist_name}
		out, err := exec.Command("launchctl", "list", sm.plistName).CombinedOutput()
		if err != nil {
			return "stopped", nil
		}
		if len(out) > 0 {
			return "running", nil
		}
	case "freebsd", "openbsd", "netbsd":
		out, err := exec.Command("service", sm.internalName, "status").CombinedOutput()
		if err == nil {
			return "running", nil
		}
		if strings.Contains(strings.ToLower(string(out)), "not running") || strings.Contains(strings.ToLower(string(out)), "is stopped") {
			return "stopped", nil
		}
		return "unknown", err
	case "windows":
		out, err := exec.Command("sc", "query", sm.internalName).CombinedOutput()
		if err != nil {
			return "unknown", nil
		}
		if strings.Contains(string(out), "RUNNING") {
			return "running", nil
		}
		if strings.Contains(string(out), "STOPPED") {
			return "stopped", nil
		}
		return "unknown", nil
	}
	return "unknown", nil
}

// runServiceCommand runs a service management command
func (sm *ServiceManager) runServiceCommand(action string) error {
	switch runtime.GOOS {
	case "linux":
		if sm.hasSystemd() {
			return exec.Command("systemctl", systemdCommandArgs(!IsRunningAsRoot(), action, sm.internalName)...).Run()
		}
		if sm.hasOpenRC() {
			return exec.Command("rc-service", sm.internalName, action).Run()
		}
		if sm.hasRunit() {
			return exec.Command("sv", action, sm.internalName).Run()
		}
		if sm.hasS6() {
			servicePath, _, err := sm.s6ServicePath()
			if err != nil {
				return err
			}
			var command string
			switch action {
			case "start":
				command = "-u"
			case "stop":
				command = "-d"
			case "restart":
				command = "-r"
			default:
				return fmt.Errorf("unsupported s6 action: %s", action)
			}
			return exec.Command("s6-svc", command, servicePath).Run()
		}
		if sm.hasSysVInit() {
			return exec.Command(fmt.Sprintf("/etc/init.d/%s", sm.internalName), action).Run()
		}
		return fmt.Errorf("no supported init system found")
	case "darwin":
		// Per AI.md PART 24: plist path uses {plist_name}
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
		}
	case "freebsd", "openbsd", "netbsd":
		return exec.Command("service", sm.internalName, action).Run()
	case "windows":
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
		}
	}
	return fmt.Errorf("unsupported action: %s", action)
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

	// Create system user per AI.md PART 23
	if err := sm.createLinuxUser(); err != nil {
		return fmt.Errorf("failed to create user: %w", err)
	}

	// Install based on init system
	if sm.hasSystemd() {
		return sm.installSystemd()
	}
	if sm.hasOpenRC() {
		return sm.installOpenRC()
	}
	if sm.hasRunit() {
		return sm.installRunit()
	}
	if sm.hasS6() {
		return sm.installS6()
	}
	if sm.hasSysVInit() {
		return sm.installSysVInit()
	}
	return fmt.Errorf("no supported init system found (systemd, OpenRC, runit, s6, or SysVinit)")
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
	if _, _, err := EnsureSystemUser(sm.internalName, dirs); err != nil {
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
	execStartPre := strings.Join(installArgs, " ")

	return fmt.Sprintf(`[Unit]
Description=%s service
Documentation=https://%s.github.io/%s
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

	`, sm.appName, sm.projectOrg, sm.appName, sm.binaryPath,
		execStartPre,
		strings.Join(readWritePaths, "\n"))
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
	runScript := fmt.Sprintf(`#!/bin/sh
exec %s 2>&1
`, sm.binaryPath)

	runPath := filepath.Join(serviceDir, "run")
	if err := os.WriteFile(runPath, []byte(runScript), 0755); err != nil {
		return fmt.Errorf("failed to write run script: %w", err)
	}

	// Create log directory and script per PART 24
	// Per PART 24: log path uses {project_org}/{internal_name}
	logDir := filepath.Join(serviceDir, "log")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return fmt.Errorf("create runit log directory: %w", err)
	}

	logScript := fmt.Sprintf(`#!/bin/sh
exec svlogd -tt /var/log/%s/%s
`, sm.projectOrg, sm.internalName)
	if err := os.WriteFile(filepath.Join(logDir, "run"), []byte(logScript), 0755); err != nil {
		return err
	}

	// Enable service
	if err := exec.Command("ln", "-sf", serviceDir, fmt.Sprintf("/var/service/%s", sm.internalName)).Run(); err != nil {
		return fmt.Errorf("enable runit service: %w", err)
	}
	if err := exec.Command("sv", "start", sm.internalName).Run(); err != nil {
		return fmt.Errorf("start runit service: %w", err)
	}

	fmt.Printf("Runit service installed: %s\n", serviceDir)
	fmt.Printf("Start with: sv start %s\n", sm.internalName)
	return nil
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
	runScript := fmt.Sprintf("#!/bin/sh\nexec %s 2>&1\n", sm.binaryPath)
	if err := os.WriteFile(filepath.Join(serviceDir, "run"), []byte(runScript), 0755); err != nil {
		return fmt.Errorf("write s6 run script: %w", err)
	}
	logScript := fmt.Sprintf("#!/bin/sh\nexec s6-log n10 s1000000 /var/log/%s/%s\n", sm.projectOrg, sm.internalName)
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

// installOpenRC installs an OpenRC service script per AI.md PART 24.
// The script lives at /etc/init.d/{internal_name} (executable). The service
// starts as root so the binary can bind privileged ports before dropping
// privileges itself.
func (sm *ServiceManager) installOpenRC() error {
	// Per PART 24: service name uses {internal_name}
	scriptPath := fmt.Sprintf("/etc/init.d/%s", sm.internalName)

	// Per PART 24: paths use {project_org}/{internal_name}
	script := fmt.Sprintf(`#!/sbin/openrc-run
# OpenRC service for %s per AI.md PART 24.
# Service identity uses the internal name so config/data/log paths stay
# stable across binary renames.

name="%s"
description="%s"
command="%s"
command_args=""
pidfile="/var/run/%s-%s.pid"
command_background=true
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
`,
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

	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		return fmt.Errorf("failed to write OpenRC script: %w", err)
	}

	// Enable at default runlevel (idempotent — rc-update is fine on re-run).
	if err := exec.Command("rc-update", "add", sm.internalName, "default").Run(); err != nil {
		return fmt.Errorf("enable OpenRC service: %w", err)
	}
	if err := exec.Command("rc-service", sm.internalName, "start").Run(); err != nil {
		return fmt.Errorf("start OpenRC service: %w", err)
	}

	fmt.Printf("OpenRC service installed: %s\n", scriptPath)
	fmt.Printf("Start with: rc-service %s start\n", sm.internalName)
	return nil
}

// installSysVInit installs a SysVinit-style init script per AI.md PART 24.
// Same path as OpenRC (/etc/init.d/{internal_name}); detection picks one or the
// other. Uses start-stop-daemon (Debian-style) so it works on legacy
// Debian/Ubuntu and any distro that ships start-stop-daemon as part of
// dpkg or sysvinit-utils.
func (sm *ServiceManager) installSysVInit() error {
	// Per PART 24: service name uses {internal_name}
	scriptPath := fmt.Sprintf("/etc/init.d/%s", sm.internalName)

	// Per PART 24: paths use {project_org}/{internal_name}
	script := fmt.Sprintf(`#!/bin/sh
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
PIDFILE=/var/run/%s-%s.pid
LOGFILE=/var/log/%s/%s/server.log

case "$1" in
    start)
        echo "Starting $NAME..."
        mkdir -p $(dirname $LOGFILE)
        chown -R %s:%s $(dirname $LOGFILE)
        start-stop-daemon --start --quiet --background --make-pidfile \
            --pidfile $PIDFILE --exec $DAEMON \
            --no-close >> $LOGFILE 2>&1
        ;;
    stop)
        echo "Stopping $NAME..."
        start-stop-daemon --stop --quiet --pidfile $PIDFILE --retry 30
        if [ -f "$PIDFILE" ]; then rm -- "$PIDFILE"; fi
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
        echo "Usage: $0 {start|stop|restart|status}"
        exit 1
        ;;
esac
exit 0
`,
		sm.internalName,
		sm.description,
		sm.description,
		sm.internalName,
		sm.binaryPath,
		sm.projectOrg, sm.internalName,
		sm.projectOrg, sm.internalName,
		sm.user, sm.group,
	)

	if err := os.WriteFile(scriptPath, []byte(script), 0755); err != nil {
		return fmt.Errorf("failed to write SysVinit script: %w", err)
	}

	// Register with the host's runlevel manager. Try Debian's update-rc.d
	// first, fall back to RHEL's chkconfig if present.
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
	if err := exec.Command(scriptPath, "start").Run(); err != nil {
		return fmt.Errorf("start SysVinit service: %w", err)
	}

	fmt.Printf("SysVinit service installed: %s\n", scriptPath)
	fmt.Printf("Start with: service %s start (or /etc/init.d/%s start)\n", sm.internalName, sm.internalName)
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
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
        <string>/usr/local/bin/%s</string>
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
`, sm.plistName, sm.appName, sm.projectOrg, sm.internalName, sm.projectOrg, sm.internalName)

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
	rcScript := fmt.Sprintf(`#!/bin/sh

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
	if err := sm.Stop(); err != nil {
		return fmt.Errorf("stop service before uninstall: %w", err)
	}

	// Per PART 24: service name uses {internal_name}
	if sm.hasSystemd() {
		if err := exec.Command("systemctl", "disable", sm.internalName).Run(); err != nil {
			return fmt.Errorf("disable systemd service: %w", err)
		}
		if err := removeIfExists(fmt.Sprintf("/etc/systemd/system/%s.service", sm.internalName)); err != nil {
			return err
		}
		if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
			return fmt.Errorf("reload systemd after uninstall: %w", err)
		}
	}
	if sm.hasOpenRC() {
		if err := exec.Command("rc-update", "del", sm.internalName, "default").Run(); err != nil {
			return fmt.Errorf("disable OpenRC service: %w", err)
		}
		if err := removeIfExists(fmt.Sprintf("/etc/init.d/%s", sm.internalName)); err != nil {
			return err
		}
	}
	if sm.hasRunit() {
		if err := removeIfExists(fmt.Sprintf("/var/service/%s", sm.internalName)); err != nil {
			return err
		}
		if err := removeIfExists(fmt.Sprintf("/etc/sv/%s", sm.internalName)); err != nil {
			return err
		}
	}
	if sm.hasS6() {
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
		if err := removeIfExists(filepath.Join("/etc/s6/sv", sm.internalName)); err != nil {
			return err
		}
	}
	if sm.hasSysVInit() {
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
		if err := removeIfExists(fmt.Sprintf("/etc/init.d/%s", sm.internalName)); err != nil {
			return err
		}
	}
	return sm.removeProjectDataAndAccount(true)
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
	switch runtime.GOOS {
	case "windows":
		// Check if running with admin privileges
		f, err := os.Open("\\\\.\\PHYSICALDRIVE0")
		if err != nil {
			return false
		}
		if err := f.Close(); err != nil {
			return false
		}
		return true
	default:
		return os.Getuid() == 0
	}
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
	case "vidveil":
		// Parent is our own binary - likely container entrypoint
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
	switch getParentProcessName() {
	case "tini", "dumb-init", "s6-svscan", "runsv", "runsvdir", "catatonit", "vidveil":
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

// DetectServiceManager returns the active service manager per AI.md PART 23
func DetectServiceManager() string {
	// Check parent process / init system
	ppid := os.Getppid()

	// systemd: parent is systemd or PPID=1 with systemd running
	if ppid == 1 {
		if _, err := os.Stat("/run/systemd/system"); err == nil {
			return "systemd"
		}
	}
	// Also check INVOCATION_ID (set by systemd)
	if os.Getenv("INVOCATION_ID") != "" {
		return "systemd"
	}
	if os.Getenv("RC_SVCNAME") != "" {
		return "openrc"
	}
	if ppid == 1 {
		if _, err := os.Stat("/run/openrc"); err == nil {
			return "openrc"
		}
	}

	// A system container with a working init uses that init system. Only
	// application containers without systemd/OpenRC are treated as containers.
	if IsRunningInContainer() {
		return "container"
	}

	// launchd: macOS with PPID=1
	if runtime.GOOS == "darwin" && ppid == 1 {
		return "launchd"
	}

	// runit: check for SVDIR
	if os.Getenv("SVDIR") != "" {
		return "runit"
	}

	// s6: check for S6_* vars
	if os.Getenv("S6_LOGGING") != "" {
		return "s6"
	}

	// SysV init: /etc/init.d script, no systemd
	if ppid == 1 {
		if _, err := os.Stat("/etc/init.d"); err == nil {
			if _, err := os.Stat("/run/systemd/system"); os.IsNotExist(err) {
				return "sysv"
			}
		}
	}

	// rc.d (BSD): check for rc.subr
	if _, err := os.Stat("/etc/rc.subr"); err == nil {
		return "rcd"
	}

	return "manual"
}

// ShouldDaemonize determines if we should daemonize based on context per AI.md PART 8 7845-7867
func ShouldDaemonize(isServiceStart bool, daemonFlag bool, configDaemonize bool) bool {
	if isServiceStart {
		// Service start - detect manager and ignore config
		switch DetectServiceManager() {
		case "systemd", "openrc", "launchd", "runit", "s6", "docker", "container":
			// Always foreground
			return false
		case "sysv", "rcd":
			// Always daemonize
			return true
		default:
			// Unknown, default to foreground
			return false
		}
	}

	// Manual start - respect flag and config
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
	// Only create user if running as root
	if !IsRunningAsRoot() {
		// Running as non-root user, use current user
		return os.Getuid(), os.Getgid(), nil
	}

	// On Windows, skip user creation (use Virtual Service Account)
	if runtime.GOOS == "windows" {
		return 0, 0, nil
	}

	account, lookupErr := user.Lookup(appName)
	createdAccount := false
	if lookupErr == nil {
		uid, err = strconv.Atoi(account.Uid)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid UID for service user %q: %w", appName, err)
		}
		gid, err = strconv.Atoi(account.Gid)
		if err != nil {
			return 0, 0, fmt.Errorf("invalid GID for service user %q: %w", appName, err)
		}
		if err := validateExistingServiceAccount(account, uid, gid); err != nil {
			return 0, 0, fmt.Errorf("service account %q conflict: %w", appName, err)
		}
	} else {
		if _, ok := lookupErr.(user.UnknownUserError); !ok {
			return 0, 0, fmt.Errorf("look up service user %q: %w", appName, lookupErr)
		}
		uid, err = createStartupSystemUser(appName, dirs)
		if err != nil {
			return 0, 0, err
		}
		gid = uid
		createdAccount = true
	}

	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			if isSamePath(dir, backupDir) {
				fmt.Fprintf(os.Stderr, "WARN: unable to create backup directory %q: %v\n", dir, err)
				continue
			}
			return 0, 0, fmt.Errorf("create service directory %q: %w", dir, err)
		}
		var ownershipErr error
		switch {
		case isSamePath(dir, backupDir):
			ownershipErr = os.Chown(dir, uid, gid)
			if ownershipErr != nil {
				fmt.Fprintf(os.Stderr, "WARN: unable to set ownership of backup directory %q: %v\n", dir, ownershipErr)
			}
		case isPathAncestor(dir, backupDir):
			ownershipErr = chownServiceTreeExcept(dir, backupDir, uid, gid)
		default:
			ownershipErr = chownServiceTree(dir, uid, gid)
		}
		if ownershipErr != nil {
			return 0, 0, ownershipErr
		}
	}
	if runtime.GOOS == "darwin" {
		if _, err := user.Lookup("_" + appName); err == nil {
			legacyServiceAccountWarning.Do(func() {
				fmt.Fprintf(os.Stderr, "WARN: legacy service account _%s remains; application directories now belong to %s, remove the legacy account manually when it is no longer needed\n", appName, appName)
			})
		} else if _, unknown := err.(user.UnknownUserError); !unknown {
			return 0, 0, fmt.Errorf("look up legacy service account %q: %w", "_"+appName, err)
		}
	}
	if createdAccount && len(dirs) > 0 {
		if err := markServiceUserCreated(dirs[0], appName); err != nil {
			return 0, 0, err
		}
	}
	return uid, gid, nil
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
	for _, dir := range dirs {
		if dir != "" {
			if err := os.MkdirAll(dir, 0755); err != nil {
				return 0, fmt.Errorf("create service directory %q: %w", dir, err)
			}
		}
	}

	switch runtime.GOOS {
	case "linux":
		if _, err := exec.LookPath("groupadd"); err == nil {
			if err := exec.Command("groupadd", "--system", "--gid", strconv.Itoa(id), appName).Run(); err != nil {
				return 0, fmt.Errorf("create service group %q: %w", appName, err)
			}
			cmd := exec.Command("useradd", "--system", "--uid", strconv.Itoa(id), "--gid", strconv.Itoa(id), "--home-dir", homeDir, "--no-create-home", "--shell", "/sbin/nologin", "--comment", appName+" service account", appName)
			if err := cmd.Run(); err != nil {
				return 0, fmt.Errorf("create service user %q: %w", appName, err)
			}
		} else {
			if err := exec.Command("addgroup", "-g", strconv.Itoa(id), "-S", appName).Run(); err != nil {
				return 0, fmt.Errorf("create service group %q: %w", appName, err)
			}
			cmd := exec.Command("adduser", "-D", "-S", "-H", "-u", strconv.Itoa(id), "-G", appName, "-h", homeDir, "-s", "/sbin/nologin", "-g", appName+" service account", appName)
			if err := cmd.Run(); err != nil {
				return 0, fmt.Errorf("create service user %q: %w", appName, err)
			}
		}
	case "darwin":
		if err := createMacOSServiceUser(appName, id, homeDir); err != nil {
			return 0, err
		}
	case "freebsd":
		if err := exec.Command("pw", "groupadd", "-n", appName, "-g", strconv.Itoa(id)).Run(); err != nil {
			return 0, fmt.Errorf("create service group %q: %w", appName, err)
		}
		cmd := exec.Command("pw", "useradd", "-n", appName, "-u", strconv.Itoa(id), "-g", strconv.Itoa(id), "-d", homeDir, "-s", "/usr/sbin/nologin", "-c", appName+" service account")
		if err := cmd.Run(); err != nil {
			return 0, fmt.Errorf("create service user %q: %w", appName, err)
		}
	default:
		return 0, fmt.Errorf("automatic service user creation is unsupported on %s", runtime.GOOS)
	}
	return id, nil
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
