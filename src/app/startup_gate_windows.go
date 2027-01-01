// SPDX-License-Identifier: MIT
//go:build windows

package app

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func acquireStartupGate(file *os.File, path string) (func() error, bool, error) {
	local := startupGateMutex(path)
	if !local.TryLock() {
		_ = file.Close()
		return nil, false, nil
	}
	overlapped := &windows.Overlapped{Offset: 1}
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped)
	if err != nil {
		local.Unlock()
		_ = file.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() error {
		unlockErr := windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, overlapped)
		closeErr := file.Close()
		local.Unlock()
		return errors.Join(unlockErr, closeErr)
	}, true, nil
}
