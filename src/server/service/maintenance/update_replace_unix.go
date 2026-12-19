// SPDX-License-Identifier: MIT
//go:build !windows

package maintenance

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func readStagedUpdateOwnedBy(path string, expectedUID uint32) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open staged update without following links: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect staged update: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != expectedUID {
		return nil, fmt.Errorf("staged update must be a regular file owned by the expected account")
	}
	data, err := io.ReadAll(io.LimitReader(file, 256<<20+1))
	if err != nil {
		return nil, fmt.Errorf("read staged update: %w", err)
	}
	if len(data) == 0 || len(data) > 256<<20 {
		return nil, fmt.Errorf("staged update is empty or exceeds 256 MiB")
	}
	return data, nil
}

func requireProtectedInstallDirectory(path string) error {
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("inspect installed binary directory: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || info.Mode().Perm()&0022 != 0 || info.Mode().Perm()&0200 == 0 {
		return fmt.Errorf("system install directory must be root-owned and not writable by group or others")
	}
	return nil
}

func requireUserOwnedInstallPath(path string) (uint32, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, fmt.Errorf("inspect user-installed executable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("user-installed executable must be a regular non-symlink file")
	}
	ownerUID, err := updateFileOwnerUID(path, info)
	if err != nil {
		return 0, err
	}
	uid := uint32(os.Geteuid())
	if ownerUID != uid {
		return 0, fmt.Errorf("user-installed executable must be owned by the effective user")
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return 0, fmt.Errorf("inspect user install directory: %w", err)
	}
	dirUID, err := updateFileOwnerUID(filepath.Dir(path), dirInfo)
	if err != nil || dirUID != uid || dirInfo.Mode().Perm()&0200 == 0 || dirInfo.Mode().Perm()&0022 != 0 {
		return 0, fmt.Errorf("user install directory must be owned and writable only by the effective user")
	}
	return uid, nil
}

func validateStagedMetadataOwnedBy(path string, uid uint32) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open staged metadata without following links: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect staged metadata: %w", err)
	}
	ownerUID, ownerErr := updateFileOwnerUID(path, info)
	if ownerErr != nil || ownerUID != uid || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("staged metadata must be a regular file owned by the expected account")
	}
	data, err := io.ReadAll(io.LimitReader(file, 1<<20+1))
	if err != nil {
		return nil, fmt.Errorf("read staged metadata: %w", err)
	}
	if len(data) == 0 || len(data) > 1<<20 {
		return nil, fmt.Errorf("staged metadata is empty or exceeds 1 MiB")
	}
	return data, nil
}

func protectedUpdateCandidate(directory string, data []byte) (string, error) {
	file, err := os.CreateTemp(directory, ".vidveil-candidate-*")
	if err != nil {
		return "", fmt.Errorf("create protected update candidate: %w", err)
	}
	path := file.Name()
	cleanup := func() { _ = file.Close(); _ = os.Remove(path) }
	if err := file.Chmod(0600); err != nil {
		cleanup()
		return "", fmt.Errorf("secure protected update candidate: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		cleanup()
		return "", fmt.Errorf("write protected update candidate: %w", err)
	}
	if err := file.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("sync protected update candidate: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close protected update candidate: %w", err)
	}
	if err := syncUpdateDirectory(directory); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("sync protected update directory: %w", err)
	}
	return path, nil
}

func removeUpdateCandidate(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (m *MaintenanceManager) applyWindowsServiceUpdate(string, string, []byte, string) error {
	return fmt.Errorf("windows service update orchestration is unavailable on this platform")
}

func (m *MaintenanceManager) applyWindowsUserUpdate(string, string, []byte, string) error {
	return fmt.Errorf("windows per-user update orchestration is unavailable on this platform")
}

func renameUpdateAttempt(source, target string) error {
	return os.Rename(source, target)
}

func syncUpdateDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func updateFileOwnerUID(_ string, info os.FileInfo) (uint32, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("read update file owner")
	}
	return stat.Uid, nil
}

func readProtectedRollbackFile(path string, _ uint32) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open rollback file without following links: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect rollback file: %w", err)
	}
	uid, ownerErr := updateFileOwnerUID(path, info)
	if ownerErr != nil || uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("rollback file must be a regular root-owned mode 0600 file")
	}
	return io.ReadAll(io.LimitReader(file, 256<<20+1))
}

func readUserRollbackFile(path string, expectedUID uint32) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open user rollback file without following links: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect user rollback file: %w", err)
	}
	uid, ownerErr := updateFileOwnerUID(path, info)
	if ownerErr != nil || uid != expectedUID || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("user rollback file must be a regular owner-only file")
	}
	return io.ReadAll(io.LimitReader(file, 256<<20+1))
}

func updateProcessIsElevated() bool { return os.Geteuid() == 0 }

func secureUpdateFile(string) error { return nil }

func atomicReplaceUpdateFile(source, target string) error {
	return os.Rename(source, target)
}

func replaceRunningBinary(currentPath, stagedPath string, data []byte) (retErr error) {
	info, err := os.Stat(currentPath)
	if err != nil {
		return fmt.Errorf("inspect installed executable: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(currentPath), ".vidveil-update-*")
	if err != nil {
		return fmt.Errorf("create executable replacement: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("remove executable replacement temporary file: %w", err))
		}
	}()
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		return fmt.Errorf("set replacement executable permissions: %w", errors.Join(err, tmp.Close()))
	}
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("write replacement executable: %w", errors.Join(err, tmp.Close()))
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync replacement executable: %w", errors.Join(err, tmp.Close()))
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close replacement executable: %w", err)
	}
	if err := os.Rename(tmpPath, currentPath); err != nil {
		return fmt.Errorf("atomically replace executable: %w", err)
	}
	return nil
}

func restartUpdatedExecutable(path string) error {
	return syscall.Exec(path, os.Args, os.Environ())
}
