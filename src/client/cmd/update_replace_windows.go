//go:build windows

package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

	"golang.org/x/sys/windows"
)

func replaceCLIBinary(execPath, newBinaryPath string) error {
	info, err := os.Stat(execPath)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.stat_current"), err)
	}
	if err := os.Chmod(newBinaryPath, info.Mode().Perm()); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.permissions"), err)
	}
	oldPath := execPath + ".old"
	if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.remove_backup"), err)
	}
	if err := os.Rename(execPath, oldPath); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.rename_current"), err)
	}
	if err := os.Rename(newBinaryPath, execPath); err != nil {
		restoreErr := os.Rename(oldPath, execPath)
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.move_new"), errors.Join(err, restoreErr))
	}
	oldPathPtr, err := windows.UTF16PtrFromString(oldPath)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.backup_path"), err)
	}
	if err := windows.MoveFileEx(oldPathPtr, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.schedule_cleanup"), err)
	}
	return nil
}

func restartCLI(execPath string) error {
	process := exec.Command(execPath, os.Args[1:]...)
	process.Stdin = os.Stdin
	process.Stdout = os.Stdout
	process.Stderr = os.Stderr
	process.Env = append(os.Environ(), cliUpdateRestartedEnv+"=1")
	if err := process.Start(); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.restart_start"), err)
	}
	if err := process.Process.Release(); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.restart_release"), err)
	}
	return nil
}
