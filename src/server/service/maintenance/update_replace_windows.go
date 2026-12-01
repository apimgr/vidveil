// SPDX-License-Identifier: MIT
//go:build windows

package maintenance

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func readStagedUpdateOwnedBy(path string, expectedUID uint32) ([]byte, error) {
	file, err := openWindowsRegularFile(path)
	if err != nil {
		return nil, fmt.Errorf("open staged update without following reparse points: %w", err)
	}
	defer file.Close()
	if err := requireWindowsHandleOwner(file, expectedUID); err != nil {
		return nil, fmt.Errorf("validate staged update owner: %w", err)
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

func validateStagedMetadataOwnedBy(path string, uid uint32) ([]byte, error) {
	return readStagedUpdateOwnedBy(path, uid)
}

func requireProtectedInstallDirectory(path string) error {
	if !updateProcessIsElevated() {
		return fmt.Errorf("windows system updates require an elevated prompt")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect installed executable: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("installed executable must be a regular non-link file")
	}
	if err := requireProtectedWindowsObject(filepath.Dir(path)); err != nil {
		return fmt.Errorf("protect installed binary directory: %w", err)
	}
	if err := requireProtectedWindowsObject(path); err != nil {
		return fmt.Errorf("protect installed executable: %w", err)
	}
	return nil
}

func requireUserOwnedInstallPath(string) (uint32, error) {
	return 0, fmt.Errorf("windows updates must be run from an elevated prompt")
}

func protectedUpdateCandidate(directory string, data []byte) (string, error) {
	file, err := os.CreateTemp(directory, ".vidveil-candidate-*")
	if err != nil {
		return "", fmt.Errorf("create protected update candidate: %w", err)
	}
	path := file.Name()
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(path)
	}
	if err := file.Chmod(0600); err != nil {
		cleanup()
		return "", fmt.Errorf("secure protected update candidate: %w", err)
	}
	if err := secureWindowsFile(path); err != nil {
		cleanup()
		return "", fmt.Errorf("secure protected update candidate ACL: %w", err)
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
	return path, nil
}

func replaceRunningBinary(currentPath, _ string, data []byte) error {
	if !updateProcessIsElevated() {
		return fmt.Errorf("windows updates must be run from an elevated prompt")
	}
	installCandidate, err := protectedUpdateCandidate(filepath.Dir(currentPath), data)
	if err != nil {
		return err
	}
	defer func() { _ = removeUpdateCandidate(installCandidate) }()
	oldPath := fmt.Sprintf("%s.old.%d", currentPath, time.Now().UTC().UnixNano())
	if err := os.Rename(currentPath, oldPath); err != nil {
		return fmt.Errorf("rename running executable to rollback path: %w", err)
	}
	if err := os.Rename(installCandidate, currentPath); err != nil {
		if restoreErr := os.Rename(oldPath, currentPath); restoreErr != nil {
			return errors.Join(fmt.Errorf("install verified executable: %w", err), fmt.Errorf("restore running executable: %w", restoreErr))
		}
		return fmt.Errorf("install verified executable: %w", err)
	}
	oldPointer, err := windows.UTF16PtrFromString(oldPath)
	if err == nil {
		err = windows.MoveFileEx(oldPointer, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
	}
	if err != nil {
		log.Printf("maintenance: could not schedule retired Windows executable cleanup: %v", err)
	}
	return nil
}

func restartUpdatedExecutable(path string) error {
	command := exec.Command(path, os.Args[1:]...)
	command.Env = os.Environ()
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	command.Stdin = os.Stdin
	if err := command.Start(); err != nil {
		return fmt.Errorf("start updated executable: %w", err)
	}
	return nil
}

func removeUpdateCandidate(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func syncUpdateDirectory(string) error { return nil }

func atomicReplaceUpdateFile(source, target string) error {
	sourcePointer, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	targetPointer, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(sourcePointer, targetPointer, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func updateFileOwnerUID(path string, info os.FileInfo) (uint32, error) {
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("protected update file must be regular")
	}
	if err := requireProtectedWindowsObject(path); err != nil {
		return 0, err
	}
	return 0, nil
}

func readProtectedRollbackFile(path string, _ uint32) ([]byte, error) {
	if !updateProcessIsElevated() {
		return nil, fmt.Errorf("windows rollback requires an elevated prompt")
	}
	if err := requireProtectedWindowsObject(path); err != nil {
		return nil, fmt.Errorf("validate rollback file protection: %w", err)
	}
	return readWindowsRegularFile(path)
}

func secureUpdateFile(path string) error { return secureWindowsFile(path) }

func readUserRollbackFile(string, uint32) ([]byte, error) {
	return nil, fmt.Errorf("Windows rollback requires an elevated prompt")
}

func readWindowsRollbackFile(path string) ([]byte, error) {
	if !updateProcessIsElevated() {
		return nil, fmt.Errorf("windows rollback requires an elevated prompt")
	}
	if err := requireProtectedWindowsObject(path); err != nil {
		return nil, fmt.Errorf("validate rollback file protection: %w", err)
	}
	return readWindowsRegularFile(path)
}

func updateProcessIsElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

func readWindowsRegularFile(path string) ([]byte, error) {
	file, err := openWindowsRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 256<<20+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > 256<<20 {
		return nil, fmt.Errorf("file is empty or exceeds 256 MiB")
	}
	return data, nil
}

func openWindowsRegularFile(path string) (*os.File, error) {
	pathPointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(pathPointer, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_SEQUENTIAL_SCAN, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("path is a reparse point or directory")
	}
	return os.NewFile(uintptr(handle), path), nil
}

func requireWindowsHandleOwner(file *os.File, expectedUID uint32) error {
	if expectedUID != 0 {
		return fmt.Errorf("Windows update owner identity is unavailable for UID %d", expectedUID)
	}
	sd, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("read staged file owner")
	}
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !owner.Equals(tokenUser.User.Sid) {
		return fmt.Errorf("staged file is not owned by the current service identity")
	}
	return nil
}

func secureWindowsFile(path string) error {
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sddl := fmt.Sprintf("D:P(A;;FA;;;%s)(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464)", tokenUser.User.Sid.String())
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func requireProtectedWindowsObject(path string) error {
	if !updateProcessIsElevated() {
		return fmt.Errorf("protected update access requires an elevated prompt")
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read Windows security descriptor: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("read Windows object owner")
	}
	if !trustedUpdateOwner(owner) {
		return fmt.Errorf("update object owner is not a trusted administrator")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("update object has no restrictive access control list")
	}
	for index := uint32(0); index < uint32(dacl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, index, &ace); err != nil {
			return fmt.Errorf("read Windows access control entry: %w", err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE && ace.Header.AceType != 5 && ace.Header.AceType != 9 && ace.Header.AceType != 11 {
			continue
		}
		if ace.Mask&updateAccessMask == 0 {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return fmt.Errorf("update object has an unverified write access entry")
		}
		sidAddress := uintptr(unsafe.Pointer(ace)) + unsafe.Offsetof(ace.SidStart)
		sid := (*windows.SID)(unsafe.Pointer(sidAddress))
		if !trustedUpdateOwner(sid) {
			return fmt.Errorf("update object is readable or writable by a non-administrator")
		}
	}
	return nil
}

const updateAccessMask = windows.GENERIC_READ | windows.GENERIC_WRITE | windows.GENERIC_ALL | windows.READ_CONTROL | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER |
	windows.FILE_READ_DATA | windows.FILE_EXECUTE | windows.FILE_READ_EA | windows.FILE_READ_ATTRIBUTES | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
	windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | 0x40

func trustedUpdateOwner(sid *windows.SID) bool {
	if sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.IsWellKnown(windows.WinLocalSystemSid) {
		return true
	}
	if trustedInstaller, err := windows.StringToSid("S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"); err == nil && sid.Equals(trustedInstaller) {
		return true
	}
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && sid.Equals(tokenUser.User.Sid)
}
