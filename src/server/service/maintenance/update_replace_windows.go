// SPDX-License-Identifier: MIT
//go:build windows

package maintenance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"github.com/apimgr/vidveil/src/server/service/system"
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
	file, err := openWindowsRegularFile(path)
	if err != nil {
		return nil, fmt.Errorf("open staged metadata without following reparse points: %w", err)
	}
	defer file.Close()
	if err := requireWindowsHandleOwner(file, uid); err != nil {
		return nil, fmt.Errorf("validate staged metadata owner: %w", err)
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

func requireUserOwnedInstallPath(path string) (uint32, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, fmt.Errorf("inspect user-installed executable: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("user-installed executable must be a regular non-link file")
	}
	if err := requireCurrentWindowsOwner(path); err != nil {
		return 0, fmt.Errorf("user-installed executable must be owned by the current user: %w", err)
	}
	directory := filepath.Dir(path)
	if _, err := os.Stat(directory); err != nil {
		return 0, fmt.Errorf("inspect user install directory: %w", err)
	}
	if err := requireCurrentWindowsOwner(directory); err != nil {
		return 0, fmt.Errorf("user install directory must be owned by the current user: %w", err)
	}
	probe, err := os.CreateTemp(directory, ".vidveil-write-check-*")
	if err != nil {
		return 0, fmt.Errorf("user install directory must be writable by the current user: %w", err)
	}
	probePath := probe.Name()
	closeErr := probe.Close()
	removeErr := os.Remove(probePath)
	if closeErr != nil || removeErr != nil {
		return 0, errors.Join(fmt.Errorf("verify user install directory write access"), closeErr, removeErr)
	}
	return 0, nil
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
		if _, err := requireUserOwnedInstallPath(currentPath); err != nil {
			return err
		}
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
	command := exec.Command(path, updateRestartArguments(os.Args[1:])...)
	command.Env = os.Environ()
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	command.Stdin = os.Stdin
	if err := command.Start(); err != nil {
		return fmt.Errorf("start updated executable: %w", err)
	}
	return nil
}

func updateRestartArguments(arguments []string) []string {
	filtered := make([]string, 0, len(arguments))
	for i := 0; i < len(arguments); i++ {
		switch {
		case arguments[i] == "--update":
			if i+1 < len(arguments) && isUpdateRestartSubcommand(arguments[i+1]) {
				if arguments[i+1] == "branch" && i+2 < len(arguments) {
					i++
				}
				i++
			}
		case arguments[i] == "--maintenance" && i+1 < len(arguments) && arguments[i+1] == "update":
			i++
			if i+1 < len(arguments) && isUpdateRestartSubcommand(arguments[i+1]) {
				if arguments[i+1] == "branch" && i+2 < len(arguments) {
					i++
				}
				i++
			}
		default:
			filtered = append(filtered, arguments[i])
		}
	}
	return filtered
}

func isUpdateRestartSubcommand(value string) bool {
	switch value {
	case "", "yes", "check", "branch", "help", "--help", "-h":
		return value != ""
	default:
		return false
	}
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

func renameUpdateAttempt(source, target string) error {
	sourcePointer, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	targetPointer, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(sourcePointer, targetPointer, windows.MOVEFILE_WRITE_THROUGH)
}

func updateFileOwnerUID(path string, info os.FileInfo) (uint32, error) {
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("update file must be regular")
	}
	if updateProcessIsElevated() {
		if err := requireProtectedWindowsObject(path); err != nil {
			return 0, err
		}
	} else if err := requireCurrentWindowsOwner(path); err != nil {
		return 0, err
	}
	return 0, nil
}

func requireCurrentWindowsOwner(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("read Windows file owner")
	}
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !owner.Equals(tokenUser.User.Sid) {
		return fmt.Errorf("Windows object is not owned by the current user")
	}
	return nil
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

func readUserRollbackFile(path string, _ uint32) ([]byte, error) {
	if system.IsWindowsService() {
		return readWindowsRegularFile(path)
	}
	file, err := openWindowsRegularFile(path)
	if err != nil {
		return nil, fmt.Errorf("open user rollback file without following reparse points: %w", err)
	}
	defer file.Close()
	if err := requireWindowsHandleOwner(file, 0); err != nil {
		return nil, fmt.Errorf("validate user rollback file owner: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(file, 256<<20+1))
	if err != nil {
		return nil, fmt.Errorf("read user rollback file: %w", err)
	}
	if len(data) == 0 || len(data) > 256<<20 {
		return nil, fmt.Errorf("user rollback file is empty or exceeds 256 MiB")
	}
	return data, nil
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

type windowsServiceUpdateState struct {
	manager          *system.ServiceManager
	rollbackBinary   string
	rollbackMetadata string
	pendingPath      string
	readyPath        string
	prior            updateRollbackSlot
}

func (m *MaintenanceManager) prepareWindowsServiceUpdate(executable, version string) (*windowsServiceUpdateState, error) {
	if !updateProcessIsElevated() {
		return nil, fmt.Errorf("Windows service updates require an elevated prompt")
	}
	state := &windowsServiceUpdateState{
		manager:     system.NewServiceManager("vidveil", executable, m.paths.Config, m.paths.Data),
		readyPath:   updateReadyPath(m.paths.Data, version),
		pendingPath: pendingUpdatePath(executable),
	}
	state.rollbackBinary, state.rollbackMetadata = updateRollbackPathsForInstall(executable)
	pendingExists, err := PendingUpdateArtifactPresent(executable)
	if err != nil {
		return nil, err
	}
	if pendingExists {
		return nil, fmt.Errorf("an update is pending readiness or rollback; refusing to apply another version")
	}
	state.prior, err = readUpdateRollbackSlot(state.rollbackBinary, state.rollbackMetadata, 0, true)
	if err != nil {
		return nil, fmt.Errorf("inspect previous Windows rollback snapshot: %w", err)
	}
	if state.prior.exists {
		return nil, fmt.Errorf("a previous update snapshot exists without a pending update record; refusing replacement")
	}
	for _, marker := range []string{state.readyPath, updateAttemptPath(m.paths.Data, version), updateAttemptConsumedPath(m.paths.Data, version), filepath.Join(filepath.Dir(state.readyPath), version+".rolled_back")} {
		if err := removeUpdateFileIfExists(marker); err != nil {
			return nil, fmt.Errorf("clear stale Windows update marker: %w", err)
		}
	}
	if err := saveUpdateRollbackSnapshot(executable, m.version); err != nil {
		return nil, fmt.Errorf("snapshot installed binary before update: %w", err)
	}
	return state, nil
}

func (m *MaintenanceManager) writeWindowsServiceUpdateAttempt(executable, version string, state *windowsServiceUpdateState) error {
	pending := pendingUpdateMetadata{PreviousVersion: m.version, AttemptedVersion: version, InstallPath: executable, Attempt: version}
	if err := writePendingUpdate(state.pendingPath, pending); err != nil {
		return errors.Join(err, restoreUpdateRollbackSlot(state.rollbackBinary, state.rollbackMetadata, state.prior))
	}
	if err := writeWindowsServiceOwnedFile(updateAttemptPath(m.paths.Data, version), []byte(version+"\n"), 0600); err != nil {
		return errors.Join(fmt.Errorf("write Windows service update-attempt marker: %w", err), removeUpdateFileIfExists(state.pendingPath), restoreUpdateRollbackSlot(state.rollbackBinary, state.rollbackMetadata, state.prior))
	}
	if err := stopWindowsService(state.manager); err != nil {
		return errors.Join(err, removeUpdateFileIfExists(updateAttemptPath(m.paths.Data, version)), removeUpdateFileIfExists(state.pendingPath), restoreUpdateRollbackSlot(state.rollbackBinary, state.rollbackMetadata, state.prior))
	}
	return nil
}

func (m *MaintenanceManager) applyWindowsServiceUpdate(executable, candidatePath string, candidateData []byte, version string) error {
	state, err := m.prepareWindowsServiceUpdate(executable, version)
	if err != nil {
		return err
	}
	if err := m.writeWindowsServiceUpdateAttempt(executable, version, state); err != nil {
		return err
	}
	if err := replaceRunningBinary(executable, candidatePath, candidateData); err != nil {
		m.audit("update.failed", "failure", map[string]interface{}{"version": version, "failure_stage": "replacement", "reason": "verified executable replacement failed"})
		cleanupErr := errors.Join(removeUpdateFileIfExists(updateAttemptPath(m.paths.Data, version)), removeUpdateFileIfExists(state.pendingPath), restoreUpdateRollbackSlot(state.rollbackBinary, state.rollbackMetadata, state.prior), removeStagedUpdateFiles(filepath.Join(m.paths.Data, "update")))
		startErr := state.manager.Start()
		return errors.Join(fmt.Errorf("replace executable with staged update: %w", err), cleanupErr, startErr)
	}
	if err := removeStagedUpdateFiles(filepath.Join(m.paths.Data, "update")); err != nil {
		return m.rollbackWindowsServiceUpdate(state.manager, executable, state.pendingPath, state.readyPath, version, fmt.Errorf("remove applied staged update files: %w", err))
	}
	if err := state.manager.Start(); err != nil {
		return m.rollbackWindowsServiceUpdate(state.manager, executable, state.pendingPath, state.readyPath, version, fmt.Errorf("start updated Windows service: %w", err))
	}
	if err := waitWindowsReadyMarker(state.readyPath, version, 90*time.Second); err == nil {
		if err := finalizePendingUpdate(executable, state.pendingPath, state.readyPath); err != nil {
			return err
		}
		m.audit("update.installed", "success", map[string]interface{}{"previous_version": m.version, "new_version": version})
		return nil
	}
	return m.rollbackWindowsServiceUpdate(state.manager, executable, state.pendingPath, state.readyPath, version, err)
}

func (m *MaintenanceManager) applyWindowsUserUpdate(executable, candidatePath string, candidateData []byte, version string) error {
	if updateProcessIsElevated() || system.IsWindowsService() {
		return fmt.Errorf("per-user Windows updates must run unelevated outside a service")
	}
	if _, err := requireUserOwnedInstallPath(executable); err != nil {
		return err
	}
	pendingExists, err := PendingUpdateArtifactPresent(executable)
	if err != nil {
		return err
	}
	if pendingExists {
		return fmt.Errorf("an update is pending readiness or rollback; refusing to apply another version")
	}
	rollbackBinary, rollbackMetadata := updateRollbackPathsForInstall(executable)
	prior, err := readUpdateRollbackSlot(rollbackBinary, rollbackMetadata, 0, false)
	if err != nil {
		return fmt.Errorf("inspect previous per-user rollback snapshot: %w", err)
	}
	if prior.exists {
		return fmt.Errorf("a previous update snapshot exists without a pending update record; refusing replacement")
	}
	readyPath := updateReadyPath(m.paths.Data, version)
	for _, marker := range []string{readyPath, updateAttemptPath(m.paths.Data, version), updateAttemptConsumedPath(m.paths.Data, version)} {
		if err := removeUpdateFileIfExists(marker); err != nil {
			return fmt.Errorf("clear stale per-user update marker: %w", err)
		}
	}
	if err := m.saveUserUpdateRollbackSnapshot(executable, m.version); err != nil {
		return fmt.Errorf("snapshot user-installed binary before update: %w", err)
	}
	if err := writePendingUpdate(pendingUpdatePath(executable), pendingUpdateMetadata{PreviousVersion: m.version, AttemptedVersion: version, InstallPath: executable, Attempt: version}); err != nil {
		return errors.Join(err, restoreUpdateRollbackSlot(rollbackBinary, rollbackMetadata, prior))
	}
	if err := writeUpdateFileAtomic(updateAttemptPath(m.paths.Data, version), []byte(version+"\n"), 0600); err != nil {
		return errors.Join(fmt.Errorf("write per-user update-attempt marker: %w", err), removeUpdateFileIfExists(pendingUpdatePath(executable)), restoreUpdateRollbackSlot(rollbackBinary, rollbackMetadata, prior))
	}
	if err := replaceRunningBinary(executable, candidatePath, candidateData); err != nil {
		cleanupErr := errors.Join(removeUpdateFileIfExists(updateAttemptPath(m.paths.Data, version)), removeUpdateFileIfExists(pendingUpdatePath(executable)), restoreUpdateRollbackSlot(rollbackBinary, rollbackMetadata, prior), removeStagedUpdateFiles(filepath.Join(m.paths.Data, "update")))
		return errors.Join(fmt.Errorf("replace user-installed executable: %w", err), cleanupErr)
	}
	if err := removeStagedUpdateFiles(filepath.Join(m.paths.Data, "update")); err != nil {
		return fmt.Errorf("remove applied staged update files: %w", err)
	}
	return nil
}

func waitWindowsServiceState(manager *system.ServiceManager, want string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		state, err := manager.GetServiceStatus()
		if err == nil && state == want {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("Windows service did not reach %s state within %s", want, timeout)
}

func stopWindowsService(manager *system.ServiceManager) error {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		state, err := manager.GetServiceStatus()
		if err != nil {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		if state == "stopped" {
			return nil
		}
		if state == "running" {
			if err := manager.Stop(); err != nil {
				return fmt.Errorf("stop Windows service: %w", err)
			}
			return waitWindowsServiceState(manager, "stopped", 30*time.Second)
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("Windows service did not reach a known stopped or running state")
}

func waitWindowsReadyMarker(path, version string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		data, err := readWindowsRegularFile(path)
		if err == nil {
			if string(bytes.TrimSpace(data)) == version {
				return nil
			}
			lastErr = fmt.Errorf("readiness marker does not match the attempted version")
		} else if !errors.Is(err, os.ErrNotExist) {
			lastErr = err
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.Join(fmt.Errorf("Windows service did not become ready within %s", timeout), lastErr)
}

func restoreWindowsRollbackBinary(executable, rollbackBinary, rollbackMetadata string, ownerUID uint32, expectedVersion string) error {
	metadataData, err := readProtectedRollbackFile(rollbackMetadata, ownerUID)
	if err != nil {
		return fmt.Errorf("read previous binary metadata: %w", err)
	}
	binaryData, err := readProtectedRollbackFile(rollbackBinary, ownerUID)
	if err != nil {
		return fmt.Errorf("read previous binary: %w", err)
	}
	var metadata updateRollbackMetadata
	if err := json.Unmarshal(metadataData, &metadata); err != nil {
		return fmt.Errorf("decode previous binary metadata: %w", err)
	}
	digest := sha256.Sum256(binaryData)
	if metadata.Version != expectedVersion || metadata.GOOS != runtime.GOOS || metadata.GOARCH != runtime.GOARCH || metadata.OwnerUID != ownerUID || metadata.Mode == 0 || metadata.Mode > 0777 || !strings.EqualFold(hex.EncodeToString(digest[:]), metadata.SHA256) {
		return fmt.Errorf("previous binary does not match the pending update record")
	}
	if err := replaceRunningBinary(executable, rollbackBinary, binaryData); err != nil {
		return fmt.Errorf("restore previous Windows binary: %w", err)
	}
	if err := os.Chmod(executable, os.FileMode(metadata.Mode)); err != nil {
		return fmt.Errorf("restore previous Windows binary mode: %w", err)
	}
	if err := secureWindowsFile(executable); err != nil {
		return fmt.Errorf("restore previous Windows binary ACL: %w", err)
	}
	if err := syncUpdateDirectory(filepath.Dir(executable)); err != nil {
		return fmt.Errorf("sync restored Windows binary directory: %w", err)
	}
	return nil
}

func (m *MaintenanceManager) rollbackWindowsServiceUpdate(manager *system.ServiceManager, executable, pendingPath, readyPath, version string, cause error) error {
	rollbackBinary, rollbackMetadata := updateRollbackPathsForInstall(executable)
	ownerUID := uint32(0)
	failure := &PendingUpdateResult{PreviousVersion: m.version, AttemptedVersion: version, FailureStage: "readiness", Reason: "candidate did not reach readiness before the deadline"}
	if err := stopWindowsService(manager); err != nil {
		return m.recordWindowsRollbackFailure(manager, version, "stop", "service could not be stopped before rollback", errors.Join(cause, err))
	}
	m.auditUpdateRollbackStarted(m.version, version, failure.FailureStage, failure.Reason)
	if err := restoreWindowsRollbackBinary(executable, rollbackBinary, rollbackMetadata, ownerUID, m.version); err != nil {
		return m.recordWindowsRollbackFailure(manager, version, "restore", "previous binary could not be restored", errors.Join(cause, err))
	}
	if err := removeUpdateFileIfExists(pendingPath); err != nil {
		return m.recordWindowsRollbackFailure(manager, version, "cleanup", "pending update record could not be removed after rollback", errors.Join(cause, fmt.Errorf("remove pending update record: %w", err)))
	}
	for _, path := range []string{rollbackBinary, rollbackMetadata, readyPath, updateAttemptPath(m.paths.Data, version), updateAttemptConsumedPath(m.paths.Data, version)} {
		if err := removeUpdateFileIfExists(path); err != nil {
			return m.recordWindowsRollbackFailure(manager, version, "cleanup", "rollback artifacts could not be removed after rollback", errors.Join(cause, fmt.Errorf("remove rollback artifact: %w", err)))
		}
	}
	if err := removeStagedUpdateFiles(filepath.Join(m.paths.Data, "update")); err != nil {
		return m.recordWindowsRollbackFailure(manager, version, "cleanup", "staged update files could not be removed after rollback", errors.Join(cause, fmt.Errorf("remove failed staged update: %w", err)))
	}
	m.auditUpdateRolledBack(m.version, version, failure.FailureStage, failure.Reason)
	notice := WindowsRollbackNotice{PreviousVersion: m.version, AttemptedVersion: version, FailureStage: failure.FailureStage, Reason: failure.Reason}
	noticeData, err := json.Marshal(notice)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("encode Windows rollback notification marker: %w", err))
	}
	if err := writeWindowsServiceOwnedFile(windowsRollbackNoticePath(m.paths.Data, version), noticeData, 0600); err != nil {
		return errors.Join(cause, fmt.Errorf("write Windows rollback notification marker: %w", err))
	}
	if err := manager.Start(); err != nil {
		return errors.Join(cause, fmt.Errorf("start restored Windows service: %w", err))
	}
	return cause
}

func (m *MaintenanceManager) recordWindowsRollbackFailure(manager *system.ServiceManager, version, failureStage, reason string, cause error) error {
	m.auditUpdateRollbackFailed(m.version, version, failureStage, reason)
	notice := WindowsRollbackNotice{PreviousVersion: m.version, AttemptedVersion: version, FailureStage: failureStage, Reason: reason}
	data, err := json.Marshal(notice)
	if err == nil {
		err = writeWindowsServiceOwnedFile(windowsRollbackNoticePath(m.paths.Data, version), data, 0600)
	}
	if err != nil {
		return errors.Join(cause, fmt.Errorf("write Windows rollback notification marker: %w", err))
	}
	startErr := startWindowsServiceForRollbackNotice(manager)
	return errors.Join(cause, startErr)
}

func startWindowsServiceForRollbackNotice(manager *system.ServiceManager) error {
	state, err := manager.GetServiceStatus()
	if err != nil {
		return fmt.Errorf("check restored Windows service status: %w", err)
	}
	if state == "running" {
		return nil
	}
	if state != "stopped" {
		return fmt.Errorf("restored Windows service is in unknown state %q", state)
	}
	if err := manager.Start(); err != nil {
		return fmt.Errorf("start Windows service after rollback failure: %w", err)
	}
	return waitWindowsServiceState(manager, "running", 30*time.Second)
}

func writeWindowsServiceOwnedFile(path string, data []byte, mode os.FileMode) (retErr error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".service-update-*.tmp")
	if err != nil {
		return fmt.Errorf("create service-owned update marker: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, err)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	owner, _, _, err := windows.LookupSID("", "NT SERVICE\\vidveil")
	if err != nil {
		return fmt.Errorf("resolve Windows service account: %w", err)
	}
	if err := windows.SetNamedSecurityInfo(tmpPath, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil); err != nil {
		return fmt.Errorf("assign update marker to Windows service account: %w", err)
	}
	if err := atomicReplaceUpdateFile(tmpPath, path); err != nil {
		return fmt.Errorf("install service-owned update marker: %w", err)
	}
	return nil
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
