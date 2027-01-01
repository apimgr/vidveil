// SPDX-License-Identifier: MIT
//go:build !windows

package app

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func acquireStartupGate(file *os.File, path string) (func() error, bool, error) {
	local := startupGateMutex(path)
	if !local.TryLock() {
		_ = file.Close()
		return nil, false, nil
	}
	gate := &unix.Flock_t{Type: unix.F_WRLCK, Whence: int16(io.SeekStart), Start: 1, Len: 1}
	if err := unix.FcntlFlock(file.Fd(), unix.F_SETLK, gate); err != nil {
		local.Unlock()
		_ = file.Close()
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() error {
		unlock := &unix.Flock_t{Type: unix.F_UNLCK, Whence: int16(io.SeekStart), Start: 1, Len: 1}
		unlockErr := unix.FcntlFlock(file.Fd(), unix.F_SETLK, unlock)
		closeErr := file.Close()
		local.Unlock()
		return errors.Join(unlockErr, closeErr)
	}, true, nil
}
