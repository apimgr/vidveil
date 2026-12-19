// SPDX-License-Identifier: MIT
// AI.md PART 23: Privilege Dropping (Unix)
//go:build !windows

package system

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/apimgr/vidveil/src/common/i18n"
)

// DropPrivileges drops from root to the specified user after port binding
// Per AI.md PART 23: "Unix: Service starts as root, binary drops to user after port binding"
// This should be called AFTER binding to privileged ports but BEFORE serving requests
func DropPrivileges(username string, configDirs ...string) error {
	if os.Getuid() != 0 {
		return nil
	}

	if username == "" {
		username = "vidveil"
	}
	u, err := lookupOrCreateServiceUser(username, configDirs)
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return fmt.Errorf("invalid uid for user %s: %w", username, err)
	}

	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return fmt.Errorf("invalid gid for user %s: %w", username, err)
	}
	if err := validateExistingServiceAccount(u, uid, gid); err != nil {
		return fmt.Errorf("service account %s conflict: %w", username, err)
	}

	if err := syscall.Setgroups([]int{gid}); err != nil {
		return fmt.Errorf("setgroups failed: %w", err)
	}

	if err := syscall.Setgid(gid); err != nil {
		return fmt.Errorf("setgid(%d) failed: %w", gid, err)
	}

	if err := syscall.Setuid(uid); err != nil {
		return fmt.Errorf("setuid(%d) failed: %w", uid, err)
	}

	// Verify we're no longer root
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		return fmt.Errorf("failed to drop privileges: still running as root")
	}

	return nil
}

func lookupOrCreateServiceUser(username string, configDirs []string) (*user.User, error) {
	account, err := user.Lookup(username)
	if err == nil {
		return account, nil
	}
	configDir, dataDir := "", ""
	if len(configDirs) > 0 {
		configDir = configDirs[0]
	}
	if len(configDirs) > 1 {
		dataDir = configDirs[1]
	}
	if err := createSystemUser(username, configDir, dataDir); err != nil {
		return nil, fmt.Errorf("failed to create user %s: %w", username, err)
	}
	account, err = user.Lookup(username)
	if err != nil {
		return nil, fmt.Errorf("failed to lookup user %s after creation: %w", username, err)
	}
	return account, nil
}

func validateExistingServiceAccount(account *user.User, uid, gid int) error {
	if uid < 1 || uid > 999 {
		return fmt.Errorf("uid %d is outside the system account range 1-999", uid)
	}
	if gid < 1 || gid > 999 {
		return fmt.Errorf("primary gid %d is outside the system account range 1-999", gid)
	}
	shell, err := serviceAccountShell(account.Username)
	if err != nil {
		return fmt.Errorf("cannot verify account shell: %w", err)
	}
	if isNonLoginShell(shell) {
		return nil
	}
	return fmt.Errorf("login shell %q is not nologin or false", shell)
}

func isNonLoginShell(shell string) bool {
	switch filepath.Base(shell) {
	case "nologin", "false":
		return true
	default:
		return false
	}
}

func serviceAccountShell(username string) (string, error) {
	passwdPath := "/etc/passwd"
	if runtime.GOOS == "freebsd" {
		passwdPath = "/etc/master.passwd"
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "freebsd" {
		data, err := os.ReadFile(passwdPath)
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(string(data), "\n") {
			fields := strings.Split(line, ":")
			if len(fields) == 0 || fields[0] != username {
				continue
			}
			if runtime.GOOS == "freebsd" && len(fields) >= 10 {
				return fields[9], nil
			}
			if runtime.GOOS == "linux" && len(fields) >= 7 {
				return fields[6], nil
			}
			return "", errors.New("account record is malformed")
		}
		return "", errors.New("account record was not found")
	}
	if runtime.GOOS == "darwin" {
		output, err := exec.Command("dscl", ".", "-read", "/Users/"+username, "UserShell").Output()
		if err != nil {
			return "", err
		}
		fields := strings.Fields(string(output))
		if len(fields) != 2 || fields[0] != "UserShell:" {
			return "", errors.New("directory service returned a malformed shell record")
		}
		return fields[1], nil
	}
	return "", fmt.Errorf("account shell lookup is unsupported on %s", runtime.GOOS)
}

// createSystemUser creates a system user for the service
func createSystemUser(username, configDir, dataDir string) error {
	uid, err := findAvailableSystemID()
	if runtime.GOOS == "darwin" {
		uid, err = findAvailableMacOSSystemID()
	}
	if err != nil {
		return err
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "freebsd" {
		return fmt.Errorf("automatic service user creation is unsupported on %s", runtime.GOOS)
	}
	configDir, homeDir, err := prepareSystemUserDirectories(username, configDir, dataDir)
	if err != nil {
		return err
	}
	if runtime.GOOS == "darwin" {
		return createDarwinSystemUser(username, uid, configDir, homeDir)
	}
	if runtime.GOOS == "freebsd" {
		return createFreeBSDSystemUser(username, uid, configDir, homeDir)
	}
	return createLinuxSystemUser(username, uid, configDir, homeDir)
}

func prepareSystemUserDirectories(username, configDir, dataDir string) (string, string, error) {
	if dataDir == "" {
		dataDir = filepath.Join("/var/lib/apimgr", username)
	}
	if configDir == "" {
		switch runtime.GOOS {
		case "darwin":
			configDir = filepath.Join("/Library/Application Support", "apimgr", username)
		case "freebsd":
			configDir = filepath.Join("/usr/local/etc", "apimgr", username)
		default:
			configDir = filepath.Join("/etc", "apimgr", username)
		}
	}
	if err := os.MkdirAll(configDir, 0755); err != nil {
		return "", "", fmt.Errorf("create config directory for service user: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return "", "", fmt.Errorf("create home directory for service user: %w", err)
	}
	return configDir, dataDir, nil
}

func createDarwinSystemUser(username string, uid int, configDir, homeDir string) error {
	if err := createMacOSServiceUser(username, uid, homeDir); err != nil {
		return err
	}
	return ownSystemUserDirectories(username, uid, configDir, homeDir)
}

func createFreeBSDSystemUser(username string, uid int, configDir, homeDir string) error {
	if err := exec.Command("pw", "groupadd", "-n", username, "-g", strconv.Itoa(uid)).Run(); err != nil {
		return fmt.Errorf("create service group: %w", err)
	}
	if err := exec.Command("pw", "useradd", "-n", username, "-u", strconv.Itoa(uid), "-g", strconv.Itoa(uid), "-d", homeDir, "-s", "/usr/sbin/nologin", "-c", username+" service account").Run(); err != nil {
		return fmt.Errorf("create service user: %w", err)
	}
	return ownSystemUserDirectories(username, uid, configDir, homeDir)
}

func createLinuxSystemUser(username string, uid int, configDir, homeDir string) error {
	if _, err := exec.LookPath("groupadd"); err == nil {
		if err := createLinuxUserWithUseradd(username, uid, homeDir); err != nil {
			return err
		}
	} else if err := createLinuxUserWithBusybox(username, uid); err != nil {
		return err
	}
	return ownSystemUserDirectories(username, uid, configDir, homeDir)
}

func createLinuxUserWithUseradd(username string, uid int, homeDir string) error {
	if err := exec.Command("groupadd", "--system", "--gid", strconv.Itoa(uid), username).Run(); err != nil {
		return fmt.Errorf("create service group: %w", err)
	}
	cmd := exec.Command("useradd", "--system", "--uid", strconv.Itoa(uid), "--gid", strconv.Itoa(uid), "--home-dir", homeDir, "--no-create-home", "--shell", "/sbin/nologin", "--comment", username+" service account", username)
	if err := cmd.Run(); err != nil {
		return err
	}
	return nil
}

func createLinuxUserWithBusybox(username string, uid int) error {
	if err := exec.Command("addgroup", "-g", strconv.Itoa(uid), "-S", username).Run(); err != nil {
		return fmt.Errorf("create service group: %w", err)
	}
	if err := exec.Command("adduser", "-D", "-S", "-H", "-u", strconv.Itoa(uid), "-G", username, "-s", "/sbin/nologin", "-g", username+" service account", username).Run(); err != nil {
		return err
	}
	return nil
}

func ownSystemUserDirectories(username string, uid int, configDir, homeDir string) error {
	if err := chownServiceTree(homeDir, uid, uid); err != nil {
		return err
	}
	if err := chownServiceTree(configDir, uid, uid); err != nil {
		return err
	}
	return markServiceUserCreated(configDir, username)
}

// ShouldDropPrivileges returns true if running as root and should drop
func ShouldDropPrivileges() bool {
	return os.Getuid() == 0
}

// GetPrivilegeDropUser returns the user to drop privileges to
func GetPrivilegeDropUser() string {
	return "vidveil"
}

// IsElevated returns true if running as root per AI.md PART 23
func IsElevated() bool {
	return os.Geteuid() == 0
}

// canEscalate checks if user can escalate privileges per AI.md PART 23
// Returns true if user has sudo access (passwordless or with password)
func canEscalate() bool {
	return IsElevated() || DetectEscalation() != ""
}

func DetectEscalation() string {
	commands := detectedElevationCommands()
	if len(commands) > 0 {
		return commands[0]
	}
	return ""
}

func detectedElevationCommands() []string {
	available := make(map[string]bool, 3)
	switch runtime.GOOS {
	case "linux":
		available["sudo"] = sudoAvailableOrGroupMember(true)
		available["doas"] = doasPermitted()
		available["pkexec"] = hasGraphicalSession() && commandAvailable("pkexec")
	case "darwin":
		available["sudo"] = userInAdminGroup() && commandAvailable("sudo")
		available["osascript"] = hasGraphicalSession() && commandAvailable("osascript")
	case "freebsd", "openbsd", "netbsd":
		available["doas"] = doasPermitted()
		available["sudo"] = sudoAvailableOrGroupMember(false)
	}
	return orderedElevationCommands(runtime.GOOS, available)
}

func orderedElevationCommands(goos string, available map[string]bool) []string {
	var order []string
	switch goos {
	case "linux":
		order = []string{"sudo", "doas", "pkexec"}
	case "darwin":
		order = []string{"sudo", "osascript"}
	case "freebsd", "openbsd", "netbsd":
		order = []string{"doas", "sudo"}
	}
	commands := make([]string, 0, len(order))
	for _, method := range order {
		if available[method] {
			commands = append(commands, method)
		}
	}
	return commands
}

func sudoAvailableOrGroupMember(checkGroup bool) bool {
	if !commandAvailable("sudo") {
		return false
	}
	if exec.Command("sudo", "-n", "true").Run() == nil {
		return true
	}
	return checkGroup && userInAdminGroup()
}

func commandAvailable(command string) bool {
	_, err := exec.LookPath(command)
	return err == nil
}

func doasPermitted() bool {
	if _, err := exec.LookPath("doas"); err != nil {
		return false
	}
	if exec.Command("doas", "-n", "true").Run() == nil {
		return true
	}
	return exec.Command("doas", "-C", "/etc/doas.conf", "true").Run() == nil
}

func hasGraphicalSession() bool {
	if runtime.GOOS == "darwin" {
		output, err := exec.Command("launchctl", "managername").Output()
		return err == nil && strings.TrimSpace(string(output)) == "Aqua"
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// HandleEscalation prompts user and re-executes with elevated privileges per AI.md PART 23
// Returns nil if already elevated or if escalation succeeded
// Returns error if user cannot escalate or declined
func HandleEscalation(action string, locales ...string) error {
	locale := "en"
	if len(locales) > 0 && strings.TrimSpace(locales[0]) != "" {
		locale = locales[0]
	}
	if IsElevated() {
		// Already elevated
		return nil
	}

	if !canEscalate() {
		// User CANNOT escalate - don't ask, just inform
		return errors.New(strings.ReplaceAll(i18n.Translate(locale, "cli.privilege.unavailable"), "{action}", action))
	}

	// User CAN escalate - ask and re-exec with elevated privileges
	fmt.Print(strings.ReplaceAll(i18n.Translate(locale, "cli.privilege.prompt_unix"), "{action}", action))

	var response string
	if _, err := fmt.Scanln(&response); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New(i18n.Translate(locale, "cli.privilege.declined"))
		}
		return fmt.Errorf("read privilege confirmation: %w", err)
	}
	response = strings.TrimSpace(strings.ToLower(response))
	if response != "" && response != "y" && response != "yes" {
		return errors.New(i18n.Translate(locale, "cli.privilege.declined"))
	}

	// Re-execute with sudo
	return execElevated(os.Args)
}

// execElevated re-executes the current process with elevated privileges
func execElevated(args []string) error {
	var lastErr error
	for _, command := range detectedElevationCommands() {
		if command == "osascript" {
			if err := runWithOSAScript(args); err != nil {
				lastErr = fmt.Errorf("macOS administrator prompt failed: %w", err)
				continue
			}
			os.Exit(0)
		}
		if err := execWithElevationCommand(command, args); err != nil {
			lastErr = err
		}
	}
	if hasInteractiveTerminal() {
		return execWithSu(args)
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("no permitted privilege escalation method is available")
}

func execWithSu(args []string) error {
	if !hasInteractiveTerminal() {
		return fmt.Errorf("no permitted privilege escalation method is available")
	}
	commandLine := make([]string, 0, len(args))
	for _, arg := range args {
		commandLine = append(commandLine, shellQuote(arg))
	}
	cmd := exec.Command("su", "-c", strings.Join(commandLine, " "))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("su escalation failed: %w", err)
	}
	os.Exit(0)
	return nil
}

func execWithElevationCommand(elevateCmd string, args []string) error {
	cmdArgs := append([]string{args[0]}, args[1:]...)
	cmd := exec.Command(elevateCmd, cmdArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("escalation failed: %w", err)
	}

	os.Exit(0)
	return nil
}

func runWithOSAScript(args []string) error {
	script := `on run argv
set commandText to ""
repeat with itemValue in argv
set commandText to commandText & quoted form of (contents of itemValue) & " "
end repeat
do shell script commandText with administrator privileges
end run`
	commandArgs := append([]string{"-e", script, "--"}, args...)
	cmd := exec.Command("osascript", commandArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func hasInteractiveTerminal() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func userInAdminGroup() bool {
	u, err := user.Current()
	if err != nil {
		return false
	}
	groups, err := u.GroupIds()
	if err != nil {
		return false
	}
	for _, gid := range groups {
		group, err := user.LookupGroupId(gid)
		if err == nil && (group.Name == "sudo" || group.Name == "wheel" || group.Name == "admin") {
			return true
		}
	}
	return false
}
