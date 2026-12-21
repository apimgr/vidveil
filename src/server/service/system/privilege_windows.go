// SPDX-License-Identifier: MIT
// AI.md PART 23: Privilege Dropping (Windows)
//go:build windows

package system

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"syscall"

	"github.com/apimgr/vidveil/src/common/i18n"
	"golang.org/x/sys/windows"
)

var (
	interactiveDesktopProc = syscall.NewLazyDLL("user32.dll").NewProc("OpenInputDesktop")
	closeDesktopProc       = syscall.NewLazyDLL("user32.dll").NewProc("CloseDesktop")
)

func validateExistingServiceAccount(account *user.User, uid, gid int) error {
	return nil
}

// DropPrivileges is a no-op on Windows per AI.md PART 23
// Windows uses Virtual Service Account (NT SERVICE\vidveil) which is already minimal-privilege
func DropPrivileges(username string, configDirs ...string) error {
	// Windows: No privilege dropping needed
	// Virtual Service Account (VSA) is already a minimal-privilege isolated account
	return nil
}

// ShouldDropPrivileges returns false on Windows - VSA handles this
func ShouldDropPrivileges() bool {
	return false
}

// GetPrivilegeDropUser returns empty on Windows - uses VSA
func GetPrivilegeDropUser() string {
	return ""
}

// IsElevated returns true if running as Administrator per AI.md PART 23
func IsElevated() bool {
	return windows.Token(0).IsElevated()
}

// canEscalate checks if user can escalate via UAC per AI.md PART 23
func canEscalate() bool {
	return IsElevated() || hasInteractiveDesktop() || hasInteractiveConsole()
}

func DetectEscalation() string {
	if canEscalate() && !IsElevated() {
		return "runas"
	}
	return ""
}

func hasInteractiveDesktop() bool {
	const desktopReadObjects = 0x0001
	handle, _, _ := interactiveDesktopProc.Call(0, 0, desktopReadObjects)
	if handle == 0 {
		return false
	}
	closeDesktopProc.Call(handle)
	return true
}

func hasInteractiveConsole() bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(os.Stdin.Fd()), &mode) == nil
}

// HandleEscalation prompts user and re-executes with elevated privileges per AI.md PART 23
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
		return escalationDeniedError(strings.ReplaceAll(i18n.Translate(locale, "cli.privilege.unavailable"), "{action}", action))
	}

	desktopAvailable := hasInteractiveDesktop()
	if desktopAvailable {
		return execElevated(os.Args)
	}
	if !shouldUseConsoleRunAsFallback(desktopAvailable, hasInteractiveConsole()) {
		return escalationDeniedError("privilege elevation requires an interactive desktop or console")
	}

	// User CAN escalate - ask and re-exec with elevated privileges
	fmt.Print(strings.ReplaceAll(i18n.Translate(locale, "cli.privilege.prompt_windows"), "{action}", action))

	var response string
	if _, err := fmt.Scanln(&response); err != nil {
		return fmt.Errorf("read privilege confirmation: %w", err)
	}
	response = strings.TrimSpace(strings.ToLower(response))
	if response != "" && response != "y" && response != "yes" {
		return escalationDeniedError(i18n.Translate(locale, "cli.privilege.declined"))
	}

	// Re-execute with elevated privileges via UAC
	return execElevated(os.Args)
}

// execElevated re-executes the current process with elevated privileges via UAC
func execElevated(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable for elevation: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("resolve working directory for elevation: %w", err)
	}
	desktopAvailable := hasInteractiveDesktop()
	if desktopAvailable {
		return executeDesktopElevation(exe, cwd, args)
	}
	if !shouldUseConsoleRunAsFallback(desktopAvailable, hasInteractiveConsole()) {
		return escalationDeniedError("privilege elevation requires an interactive desktop or console")
	}
	return executeConsoleRunAs(exe, args)
}

func executeDesktopElevation(exe, cwd string, args []string) error {
	argStr := windows.ComposeCommandLine(args[1:])
	verbPtr, _ := syscall.UTF16PtrFromString("runas")
	exePtr, _ := syscall.UTF16PtrFromString(exe)
	argPtr, _ := syscall.UTF16PtrFromString(argStr)
	cwdPtr, _ := syscall.UTF16PtrFromString(cwd)
	if err := windows.ShellExecute(0, verbPtr, exePtr, argPtr, cwdPtr, windows.SW_NORMAL); err != nil {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return escalationDeniedError("UAC elevation was declined")
		}
		return fmt.Errorf("UAC elevation failed: %w", err)
	}
	os.Exit(0)
	return nil
}

func executeConsoleRunAs(exe string, args []string) error {
	fmt.Print("UAC is unavailable. Use the runas console fallback? [y/N]: ")
	var response string
	if _, err := fmt.Scanln(&response); err != nil {
		return fmt.Errorf("read runas fallback choice: %w", err)
	}
	if response = strings.ToLower(strings.TrimSpace(response)); response != "y" && response != "yes" {
		return escalationDeniedError("runas console fallback declined")
	}
	fmt.Print("Target account name: ")
	var account string
	if _, err := fmt.Scanln(&account); err != nil {
		return fmt.Errorf("read runas target account: %w", err)
	}
	account = strings.TrimSpace(account)
	if account == "" || strings.ContainsAny(account, "\x00\r\n\t ") {
		return errors.New("invalid runas target account")
	}
	runasArgs := append([]string{"/user:" + account, exe}, args[1:]...)
	cmd := exec.Command("runas", runasArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("runas console elevation failed: %w", err)
	}
	os.Exit(0)
	return nil
}
