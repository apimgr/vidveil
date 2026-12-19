//go:build !windows

package cmd

import (
	"fmt"
	"os"
	"syscall"
)

func replaceCLIBinary(execPath, newBinaryPath string) error {
	info, err := os.Stat(execPath)
	if err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.stat_current"), err)
	}
	if err := os.Chmod(newBinaryPath, info.Mode().Perm()); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.permissions"), err)
	}
	if err := os.Rename(newBinaryPath, execPath); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.unix"), err)
	}
	return nil
}

func restartCLI(execPath string) error {
	environment := append(os.Environ(), cliUpdateRestartedEnv+"=1")
	if err := syscall.Exec(execPath, os.Args, environment); err != nil {
		return fmt.Errorf("%s: %w", translateCLIMessage("update.replace.restart_start"), err)
	}
	return nil
}
