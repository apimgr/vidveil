// SPDX-License-Identifier: MIT
//go:build !windows

package maintenance

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func openUpdateDirectory(dataDir string) (int, error) {
	fd, err := unix.Open(dataDir+"/update", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("open update directory without following links: %w", err)
	}
	return fd, nil
}

func writeUpdateAttemptMarker(dataDir, version string, ownerUID uint32) error {
	dirFD, err := openUpdateDirectory(dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dirFD) }()
	fd, err := unix.Openat(dirFD, version+".attempt", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return fmt.Errorf("create update-attempt marker exclusively: %w", err)
	}
	file := os.NewFile(uintptr(fd), version+".attempt")
	complete := false
	defer func() {
		if !complete {
			_ = unix.Unlinkat(dirFD, version+".attempt", 0)
		}
	}()
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(version); err != nil {
		return fmt.Errorf("write update-attempt marker: %w", err)
	}
	if _, err := file.Write([]byte("\n")); err != nil {
		return fmt.Errorf("finish update-attempt marker: %w", err)
	}
	if err := file.Chmod(0600); err != nil {
		return fmt.Errorf("secure update-attempt marker: %w", err)
	}
	if err := file.Chown(int(ownerUID), -1); err != nil {
		return fmt.Errorf("set update-attempt marker owner: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync update-attempt marker: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close update-attempt marker: %w", err)
	}
	if err := unix.Fsync(dirFD); err != nil {
		return fmt.Errorf("sync update directory: %w", err)
	}
	complete = true
	return nil
}

func consumeUpdateAttemptSecure(dataDir, version string, expectedUID uint32) (bool, error) {
	dirFD, err := openUpdateDirectory(dataDir)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirFD) }()
	var consumed unix.Stat_t
	if err := unix.Fstatat(dirFD, version+".attempt.consumed", &consumed, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		return false, nil
	} else if !errors.Is(err, unix.ENOENT) {
		return false, fmt.Errorf("inspect consumed update-attempt marker: %w", err)
	}
	fd, err := unix.Openat(dirFD, version+".attempt", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open update-attempt marker without following links: %w", err)
	}
	file := os.NewFile(uintptr(fd), version+".attempt")
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return false, fmt.Errorf("inspect update-attempt marker: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != expectedUID {
		return false, fmt.Errorf("update-attempt marker must be a regular file owned by the service account")
	}
	data, err := io.ReadAll(io.LimitReader(file, 65))
	if err != nil {
		return false, fmt.Errorf("read update-attempt marker: %w", err)
	}
	if len(data) > 64 || strings.TrimSuffix(string(data), "\n") != version {
		return false, fmt.Errorf("update-attempt marker does not match the pending candidate")
	}
	if err := unix.Renameat(dirFD, version+".attempt", dirFD, version+".attempt.consumed"); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false, nil
		}
		return false, fmt.Errorf("consume update-attempt marker: %w", err)
	}
	return true, nil
}
