// SPDX-License-Identifier: MIT
// AI.md PART 22: update readiness and rollback state.
package maintenance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	projectpath "github.com/apimgr/vidveil/src/paths"
	"github.com/apimgr/vidveil/src/server/service/system"
)

// UpdateReadinessTimeout is the maximum time a replacement has to become ready.
const UpdateReadinessTimeout = 60 * time.Second

type pendingUpdateMetadata struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	InstallPath      string `json:"install_path"`
	Attempt          string `json:"attempt,omitempty"`
}

// WindowsRollbackNotice is the service-readable notification left by an
// elevated Windows updater after restoring the prior executable.
type WindowsRollbackNotice struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	FailureStage     string `json:"failure_stage"`
	Reason           string `json:"reason"`
}

func windowsRollbackNoticePath(dataDir, version string) string {
	return filepath.Join(dataDir, "update", version+".rolled_back")
}

// ReadWindowsRollbackNotice reads the single valid rollback notice, if any.
func ReadWindowsRollbackNotice(dataDir string) (*WindowsRollbackNotice, error) {
	entries, err := os.ReadDir(filepath.Join(dataDir, "update"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".rolled_back") {
			continue
		}
		version := strings.TrimSuffix(name, ".rolled_back")
		if !validStagedUpdateVersion(version) {
			return nil, fmt.Errorf("windows rollback notice filename is invalid")
		}
		path := windowsRollbackNoticePath(dataDir, version)
		ownerUID := uint32(os.Geteuid())
		if runtime.GOOS == "windows" {
			ownerUID = 0
		}
		data, err := readStagedUpdateOwnedBy(path, ownerUID)
		if err != nil {
			return nil, fmt.Errorf("read Windows rollback notice: %w", err)
		}
		var notice WindowsRollbackNotice
		if err := json.Unmarshal(data, &notice); err != nil || notice.AttemptedVersion != version || !validStagedUpdateVersion(notice.PreviousVersion) || !validWindowsRollbackNotice(&notice) {
			return nil, fmt.Errorf("windows rollback notice is invalid")
		}
		return &notice, nil
	}
	return nil, nil
}

// WriteStartupRollbackNotice leaves a service-readable notice before startup
// re-executes after restoring an unhealthy update candidate.
func WriteStartupRollbackNotice(dataDir string, notice WindowsRollbackNotice, ownerUID uint32) error {
	if !validStagedUpdateVersion(notice.AttemptedVersion) || !validStagedUpdateVersion(notice.PreviousVersion) || !validWindowsRollbackNotice(&notice) {
		return fmt.Errorf("startup rollback notice is invalid")
	}
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode startup rollback notice: %w", err)
	}
	path := windowsRollbackNoticePath(dataDir, notice.AttemptedVersion)
	if err := writeUpdateFileAtomic(path, data, 0600); err != nil {
		return fmt.Errorf("write startup rollback notice: %w", err)
	}
	if runtime.GOOS != "windows" && os.Geteuid() == 0 && ownerUID != 0 {
		if err := os.Chown(path, int(ownerUID), -1); err != nil {
			return fmt.Errorf("set startup rollback notice owner: %w", err)
		}
	}
	return nil
}

func validWindowsRollbackNotice(notice *WindowsRollbackNotice) bool {
	if notice == nil {
		return false
	}
	switch notice.FailureStage {
	case "readiness":
		return notice.Reason == "candidate did not reach readiness before the deadline"
	case "rollback":
		return notice.Reason == "the previous binary could not be restored"
	default:
		return false
	}
}

// RemoveWindowsRollbackNotice removes the notice after its notification is
// delivered by the service process.
func RemoveWindowsRollbackNotice(dataDir, version string) error {
	if !validStagedUpdateVersion(version) {
		return fmt.Errorf("windows rollback notice version is invalid")
	}
	return removeUpdateFileIfExists(windowsRollbackNoticePath(dataDir, version))
}

// UpdateReadinessWatchdog tracks a verified candidate until its local health
// endpoint passes and the required ready marker is written.
type UpdateReadinessWatchdog struct {
	dataDir string
	version string
	timer   *time.Timer
}

// AttemptVersion reports the candidate currently guarded by this watchdog.
func (w *UpdateReadinessWatchdog) AttemptVersion() string {
	if w == nil {
		return ""
	}
	return w.version
}

func updateAttemptEnvName() string {
	return strings.ToUpper(projectpath.ProjectName) + "_UPDATE_ATTEMPT"
}

func updateReadyPath(dataDir, version string) string {
	return filepath.Join(dataDir, "update", version+".ready")
}

func updateAttemptPath(dataDir, version string) string {
	return filepath.Join(dataDir, "update", version+".attempt")
}

func updateAttemptConsumedPath(dataDir, version string) string {
	return updateAttemptPath(dataDir, version) + ".consumed"
}

func consumeUpdateAttempt(dataDir, version string, readFile func(string) ([]byte, error), rename func(string, string) error) (bool, error) {
	attemptPath := updateAttemptPath(dataDir, version)
	consumedPath := updateAttemptConsumedPath(dataDir, version)
	if _, err := os.Lstat(consumedPath); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect consumed update-attempt marker: %w", err)
	}
	info, err := os.Lstat(attemptPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect update-attempt marker: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("update-attempt marker is not a regular file")
	}
	data, err := readFile(attemptPath)
	if err != nil {
		return false, fmt.Errorf("read update-attempt marker: %w", err)
	}
	if strings.TrimSpace(string(data)) != version {
		return false, fmt.Errorf("update-attempt marker does not match the pending candidate")
	}
	if err := rename(attemptPath, consumedPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("consume update-attempt marker: %w", err)
	}
	return true, nil
}

func pendingUpdatePath(executable string) string {
	return executable + ".update-pending.json"
}

// PendingUpdateArtifactPresent reports whether an install has an active
// readiness/rollback record.
func PendingUpdateArtifactPresent(executable string) (bool, error) {
	info, err := os.Lstat(pendingUpdatePath(executable))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("pending update record is not a regular file")
	}
	return true, nil
}

func removeUpdateFileIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func updateRollbackPathsForInstall(executable string) (string, string) {
	return executable + ".previous", executable + ".previous.json"
}

func removeStagedUpdateFiles(updateDir string) error {
	for _, name := range []string{"vidveil.new", "vidveil.new.sha256", "version.json"} {
		if err := removeUpdateFileIfExists(filepath.Join(updateDir, name)); err != nil {
			return fmt.Errorf("remove %s: %w", name, err)
		}
	}
	return nil
}

type updateRollbackSlot struct {
	binary   []byte
	metadata []byte
	exists   bool
}

func readUpdateRollbackSlot(binaryPath, metadataPath string, ownerUID uint32, elevated bool) (updateRollbackSlot, error) {
	read := readUserRollbackFile
	if elevated {
		read = readProtectedRollbackFile
	}
	binary, binaryErr := read(binaryPath, ownerUID)
	metadata, metadataErr := read(metadataPath, ownerUID)
	if errors.Is(binaryErr, os.ErrNotExist) && errors.Is(metadataErr, os.ErrNotExist) {
		return updateRollbackSlot{}, nil
	}
	if binaryErr != nil || metadataErr != nil {
		return updateRollbackSlot{}, errors.Join(binaryErr, metadataErr)
	}
	return updateRollbackSlot{binary: binary, metadata: metadata, exists: true}, nil
}

func restoreUpdateRollbackSlot(binaryPath, metadataPath string, prior updateRollbackSlot) error {
	if prior.exists {
		return writeUpdateRollbackPair(binaryPath, prior.binary, metadataPath, prior.metadata)
	}
	var err error
	for _, path := range []string{binaryPath, metadataPath} {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("remove new rollback snapshot: %w", removeErr))
		}
	}
	if err == nil {
		err = syncUpdateDirectory(filepath.Dir(binaryPath))
	}
	return err
}

// BeginUpdateReadiness starts a watchdog only for the exact candidate recorded
// by the protected pending-update record. A caller-provided environment value
// alone never authorizes skipping recovery.
func (m *MaintenanceManager) BeginUpdateReadiness(attempt string) (*UpdateReadinessWatchdog, error) {
	if attempt == "" {
		attempt = PendingUpdateAttemptFromEnvironment()
	}
	var proceed bool
	var err error
	attempt, proceed, err = m.consumePendingCandidateAttempt(attempt)
	if err != nil {
		return nil, err
	}
	if !proceed {
		return nil, nil
	}
	if attempt == "" {
		return nil, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve candidate executable: %w", err)
	}
	if updateProcessIsElevated() {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return nil, fmt.Errorf("resolve candidate executable symlink: %w", err)
		}
	}
	if err := validateUpdateCandidateAttempt(executable, attempt); err != nil {
		return nil, err
	}
	watchdog := &UpdateReadinessWatchdog{dataDir: m.paths.Data, version: attempt}
	watchdog.timer = time.AfterFunc(UpdateReadinessTimeout, func() { os.Exit(1) })
	return watchdog, nil
}

func (m *MaintenanceManager) consumePendingCandidateAttempt(attempt string) (string, bool, error) {
	if runtime.GOOS != "windows" && attempt != "" {
		return attempt, true, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return "", false, fmt.Errorf("resolve candidate executable: %w", err)
	}
	elevated := updateProcessIsElevated()
	ownerUID := uint32(os.Geteuid())
	if elevated || runtime.GOOS == "windows" {
		ownerUID = 0
	}
	pending, err := readPendingUpdate(pendingUpdatePath(executable), ownerUID, elevated)
	if err != nil {
		return "", false, err
	}
	if pending == nil {
		return "", false, nil
	}
	if pending.AttemptedVersion != m.version || filepath.Clean(pending.InstallPath) != filepath.Clean(executable) {
		if runtime.GOOS == "windows" && pending.Attempt != "" {
			return "", false, fmt.Errorf("pending update record does not match the Windows service candidate")
		}
		return "", false, nil
	}
	if pending.Attempt == "" {
		return "", false, nil
	}
	consumed, err := consumeUpdateAttempt(m.paths.Data, m.version, func(path string) ([]byte, error) {
		return readStagedUpdateOwnedBy(path, ownerUID)
	}, renameUpdateAttempt)
	if err != nil {
		return "", false, err
	}
	if !consumed {
		return "", false, nil
	}
	attempt = pending.AttemptedVersion
	if err := os.Setenv(updateAttemptEnvName(), attempt); err != nil {
		return "", false, fmt.Errorf("set consumed update-attempt marker: %w", err)
	}
	return attempt, true, nil
}

func validateUpdateCandidateAttempt(executable, attempt string) error {
	pending, err := readPendingUpdate(pendingUpdatePath(executable), uint32(os.Geteuid()), updateProcessIsElevated())
	if err != nil {
		return err
	}
	if pending == nil || pending.AttemptedVersion != attempt || filepath.Clean(pending.InstallPath) != filepath.Clean(executable) {
		return fmt.Errorf("update attempt marker does not match the pending candidate")
	}
	return nil
}

// MarkReady records local readiness after all configured listeners and the
// health endpoint have passed their startup checks.
func (w *UpdateReadinessWatchdog) MarkReady() error {
	if w == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(w.dataDir, "update"), 0700); err != nil {
		return fmt.Errorf("create update readiness directory: %w", err)
	}
	if err := writeUpdateFileAtomic(updateReadyPath(w.dataDir, w.version), []byte(w.version+"\n"), 0600); err != nil {
		return fmt.Errorf("write update readiness marker: %w", err)
	}
	if w.timer != nil {
		w.timer.Stop()
	}
	return nil
}

func (w *UpdateReadinessWatchdog) Stop() {
	if w != nil && w.timer != nil {
		w.timer.Stop()
	}
}

func readPendingUpdate(path string, ownerUID uint32, elevated bool) (*pendingUpdateMetadata, error) {
	read := readUserRollbackFile
	if elevated {
		read = readProtectedRollbackFile
	}
	data, err := read(path, ownerUID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read pending update record: %w", err)
	}
	var pending pendingUpdateMetadata
	if err := json.Unmarshal(data, &pending); err != nil {
		return nil, fmt.Errorf("decode pending update record: %w", err)
	}
	if !validStagedUpdateVersion(pending.PreviousVersion) || !validStagedUpdateVersion(pending.AttemptedVersion) || !filepath.IsAbs(pending.InstallPath) || (pending.Attempt != "" && pending.Attempt != pending.AttemptedVersion) {
		return nil, fmt.Errorf("pending update record is invalid")
	}
	return &pending, nil
}

func writePendingUpdate(path string, pending pendingUpdateMetadata) error {
	if pending.Attempt != "" && pending.Attempt != pending.AttemptedVersion {
		return fmt.Errorf("pending update attempt does not match the candidate version")
	}
	data, err := json.Marshal(pending)
	if err != nil {
		return fmt.Errorf("encode pending update record: %w", err)
	}
	if err := writeUpdateFileAtomic(path, data, 0600); err != nil {
		return fmt.Errorf("write pending update record: %w", err)
	}
	return nil
}

type PendingUpdateResult struct {
	PreviousVersion  string
	AttemptedVersion string
	FailureStage     string
	Reason           string
	Installed        bool
	RolledBack       bool
	RestartRequired  bool
}

// RecoverPendingUpdate finalizes a ready candidate or restores the previous
// binary when the candidate failed before writing its ready marker.
func (m *MaintenanceManager) RecoverPendingUpdate(attempt string) (*PendingUpdateResult, error) {
	recovery, err := m.preparePendingUpdateRecovery(attempt, PendingUpdateAttemptFromEnvironment())
	if err != nil || recovery == nil {
		return nil, err
	}
	if updateReadinessReached(recovery.readyPath, recovery.pending.AttemptedVersion, recovery.ownerUID) {
		if err := finalizePendingUpdate(recovery.executable, recovery.pendingPath, recovery.readyPath); err != nil {
			return nil, err
		}
		m.audit("update.installed", "success", map[string]interface{}{
			"previous_version": recovery.pending.PreviousVersion,
			"new_version":      recovery.pending.AttemptedVersion,
		})
		return &PendingUpdateResult{PreviousVersion: recovery.pending.PreviousVersion, AttemptedVersion: recovery.pending.AttemptedVersion, Installed: true}, nil
	}
	return m.rollbackPendingUpdate(recovery)
}

// RecoverPendingUpdateForStartup also leaves a notice for the service process
// when recovery restores the prior binary and startup must re-execute it.
func (m *MaintenanceManager) RecoverPendingUpdateForStartup(attempt string) (*PendingUpdateResult, error) {
	result, err := m.RecoverPendingUpdate(attempt)
	if err != nil || result == nil || !result.RolledBack {
		return result, err
	}
	ownerUID, err := stagedUpdateOwnerUID(updateProcessIsElevated())
	if err != nil {
		return result, err
	}
	notice := WindowsRollbackNotice{
		PreviousVersion: result.PreviousVersion, AttemptedVersion: result.AttemptedVersion,
		FailureStage: result.FailureStage, Reason: result.Reason,
	}
	if err := WriteStartupRollbackNotice(m.paths.Data, notice, ownerUID); err != nil {
		return result, err
	}
	return result, nil
}

type pendingUpdateRecovery struct {
	executable, pendingPath, readyPath string
	ownerUID                           uint32
	elevated                           bool
	pending                            *pendingUpdateMetadata
}

func (m *MaintenanceManager) preparePendingUpdateRecovery(attempt, environment string) (*pendingUpdateRecovery, error) {
	if runtime.GOOS == "windows" && system.IsWindowsService() {
		return nil, fmt.Errorf("windows update readiness handoff is handled by the elevated updater")
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve installed executable: %w", err)
	}
	elevated := updateProcessIsElevated()
	if runtime.GOOS == "windows" && elevated {
		return nil, fmt.Errorf("windows service update recovery belongs to the elevated updater")
	}
	attempt = effectiveUpdateAttempt(attempt, environment)
	if elevated {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return nil, fmt.Errorf("resolve installed executable symlink: %w", err)
		}
	}
	pendingPath := pendingUpdatePath(executable)
	ownerUID := uint32(os.Geteuid())
	if elevated || runtime.GOOS == "windows" {
		ownerUID = 0
	}
	pending, err := readPendingUpdate(pendingPath, ownerUID, elevated)
	if err != nil || pending == nil {
		return nil, err
	}
	if filepath.Clean(pending.InstallPath) != filepath.Clean(executable) {
		return nil, fmt.Errorf("pending update install path does not match the running executable")
	}
	if attempt == pending.AttemptedVersion {
		return nil, nil
	}
	readyPath := updateReadyPath(m.paths.Data, pending.AttemptedVersion)
	return &pendingUpdateRecovery{executable: executable, pendingPath: pendingPath, readyPath: readyPath, ownerUID: ownerUID, elevated: elevated, pending: pending}, nil
}

func updateReadinessReached(readyPath, version string, ownerUID uint32) bool {
	readyInfo, readyErr := os.Lstat(readyPath)
	if readyErr == nil && (!readyInfo.Mode().IsRegular() || readyInfo.Mode()&os.ModeSymlink != 0) {
		readyErr = fmt.Errorf("readiness marker is not a regular file")
	}
	var readyBytes []byte
	if readyErr == nil {
		readyBytes, readyErr = readStagedUpdateOwnedBy(readyPath, ownerUID)
	}
	return readyErr == nil && strings.TrimSpace(string(readyBytes)) == version
}

func (m *MaintenanceManager) rollbackPendingUpdate(recovery *pendingUpdateRecovery) (*PendingUpdateResult, error) {
	pending := recovery.pending
	result := &PendingUpdateResult{
		PreviousVersion:  pending.PreviousVersion,
		AttemptedVersion: pending.AttemptedVersion,
		FailureStage:     "readiness",
		Reason:           "candidate did not reach readiness before the deadline",
		RolledBack:       true,
		RestartRequired:  true,
	}
	rollbackBinary, rollbackMetadata := updateRollbackPathsForInstall(recovery.executable)
	readRollback := readUserRollbackFile
	if recovery.elevated {
		readRollback = readProtectedRollbackFile
	}
	metadata, data, err := readPendingRollback(readRollback, rollbackBinary, rollbackMetadata, pending, recovery.ownerUID)
	if err != nil {
		return result, err
	}
	m.audit("update.rollback_started", "failure", map[string]interface{}{
		"previous_version":  pending.PreviousVersion,
		"attempted_version": pending.AttemptedVersion,
		"failure_stage":     result.FailureStage,
		"reason":            result.Reason,
	})
	if err := restorePendingBinary(recovery.executable, rollbackBinary, data, metadata.Mode); err != nil {
		return result, err
	}
	if err := os.Remove(recovery.pendingPath); err != nil {
		return result, fmt.Errorf("remove pending update after rollback: %w", err)
	}
	if err := removePendingUpdateArtifacts(m.paths.Data, pending, rollbackBinary, rollbackMetadata, recovery.readyPath); err != nil {
		return result, err
	}
	m.audit("update.rolled_back", "failure", map[string]interface{}{
		"previous_version":  pending.PreviousVersion,
		"attempted_version": pending.AttemptedVersion,
		"failure_stage":     result.FailureStage,
		"reason":            result.Reason,
	})
	return result, nil
}

func readPendingRollback(read func(string, uint32) ([]byte, error), binaryPath, metadataPath string, pending *pendingUpdateMetadata, ownerUID uint32) (updateRollbackMetadata, []byte, error) {
	metadataData, err := read(metadataPath, ownerUID)
	if err != nil {
		return updateRollbackMetadata{}, nil, fmt.Errorf("read previous binary metadata: %w", err)
	}
	data, err := read(binaryPath, ownerUID)
	if err != nil {
		return updateRollbackMetadata{}, nil, fmt.Errorf("read previous binary: %w", err)
	}
	var metadata updateRollbackMetadata
	if err := json.Unmarshal(metadataData, &metadata); err != nil {
		return updateRollbackMetadata{}, nil, fmt.Errorf("decode previous binary metadata: %w", err)
	}
	digest := sha256.Sum256(data)
	valid := metadata.Version == pending.PreviousVersion && metadata.GOOS == runtime.GOOS && metadata.GOARCH == runtime.GOARCH && metadata.OwnerUID == ownerUID && metadata.Mode != 0 && metadata.Mode <= 0777 && strings.EqualFold(hex.EncodeToString(digest[:]), metadata.SHA256)
	if !valid {
		return updateRollbackMetadata{}, nil, fmt.Errorf("previous binary does not match the pending update record")
	}
	return metadata, data, nil
}

func restorePendingBinary(executable, rollbackBinary string, data []byte, mode uint32) error {
	if err := replaceRunningBinary(executable, rollbackBinary, data); err != nil {
		return fmt.Errorf("restore previous binary: %w", err)
	}
	if err := os.Chmod(executable, os.FileMode(mode)); err != nil {
		return fmt.Errorf("restore previous binary mode: %w", err)
	}
	if err := syncUpdateDirectory(filepath.Dir(executable)); err != nil {
		return fmt.Errorf("sync restored binary directory: %w", err)
	}
	return nil
}

func removePendingUpdateArtifacts(dataDir string, pending *pendingUpdateMetadata, rollbackBinary, rollbackMetadata, readyPath string) error {
	for _, path := range []string{rollbackBinary, rollbackMetadata, readyPath, updateAttemptPath(dataDir, pending.AttemptedVersion), updateAttemptConsumedPath(dataDir, pending.AttemptedVersion)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove finalized update artifact: %w", err)
		}
	}
	return nil
}

func effectiveUpdateAttempt(argument, environment string) string {
	if argument != "" {
		return argument
	}
	return environment
}

func (m *MaintenanceManager) supervisePerUserUpdate(manager *system.ServiceManager, executable, version string) error {
	if manager == nil || !manager.SupportsUpdateRestart() {
		return nil
	}
	if err := manager.Restart(); err != nil {
		return fmt.Errorf("restart user service for update readiness: %w", err)
	}
	ownerUID := uint32(os.Geteuid())
	if err := waitUpdateReadyMarker(m.paths.Data, version, ownerUID, 90*time.Second); err != nil {
		recovery, recoveryErr := m.RecoverPendingUpdate("")
		if recoveryErr != nil {
			m.notifyUpdateFailure("unknown", version, "recovery", "pending update recovery failed; the backup was retained for manual recovery")
			return errors.Join(err, fmt.Errorf("recover user update after readiness failure: %w", recoveryErr))
		}
		if recovery != nil && recovery.Installed {
			return nil
		}
		if recovery == nil || !recovery.RolledBack {
			return errors.Join(err, fmt.Errorf("user update readiness failed without a completed rollback"))
		}
		m.notifyUpdateFailure(recovery.PreviousVersion, recovery.AttemptedVersion, recovery.FailureStage, recovery.Reason)
		restartErr := manager.Restart()
		return errors.Join(err, restartErr)
	}
	if err := finalizePendingUpdate(executable, pendingUpdatePath(executable), updateReadyPath(m.paths.Data, version)); err != nil {
		return fmt.Errorf("finalize ready user update: %w", err)
	}
	m.audit("update.installed", "success", map[string]interface{}{"previous_version": m.version, "new_version": version})
	return nil
}

func (m *MaintenanceManager) applyPerUserStagedCandidate(executable, candidatePath string, candidateData []byte, version string, expectedUID uint32) error {
	ownerUID, err := requireUserOwnedInstallPath(executable)
	if err != nil {
		return err
	}
	if ownerUID != expectedUID {
		return fmt.Errorf("installed binary owner does not match the staged update owner")
	}
	pending, err := PendingUpdateArtifactPresent(executable)
	if err != nil {
		return err
	}
	if pending {
		return fmt.Errorf("an update is pending readiness or rollback; refusing to apply another version")
	}
	rollbackBinary, rollbackMetadata := updateRollbackPathsForInstall(executable)
	prior, err := readUpdateRollbackSlot(rollbackBinary, rollbackMetadata, ownerUID, false)
	if err != nil {
		return fmt.Errorf("inspect previous per-user rollback snapshot: %w", err)
	}
	if prior.exists {
		return fmt.Errorf("a previous update snapshot exists without a pending update record; refusing replacement")
	}
	if err := clearStagedUpdateMarkers(m.paths.Data, version); err != nil {
		return err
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
	manager := system.NewServiceManager(projectpath.ProjectName, executable, m.paths.Config, m.paths.Data)
	if manager.UserServiceInstalled() && manager.SupportsUpdateRestart() {
		return m.supervisePerUserUpdate(manager, executable, version)
	}
	fmt.Println("Update applied. Restart the server to complete readiness checks.")
	return nil
}

func waitUpdateReadyMarker(dataDir, version string, ownerUID uint32, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("update readiness timeout must be positive")
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ready, err := updateReadyMarkerMatches(dataDir, version, ownerUID)
		if err == nil && ready {
			return nil
		}
		if err != nil {
			lastErr = err
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.Join(fmt.Errorf("updated server did not become ready within %s", timeout), lastErr)
}

func updateReadyMarkerMatches(dataDir, version string, ownerUID uint32) (bool, error) {
	readyPath := updateReadyPath(dataDir, version)
	info, err := os.Lstat(readyPath)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("readiness marker is not a regular file")
	}
	data, err := readStagedUpdateOwnedBy(readyPath, ownerUID)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(string(data)) != version {
		return false, fmt.Errorf("readiness marker does not match the attempted version")
	}
	return true, nil
}

func finalizePendingUpdate(executable, pendingPath, readyPath string) error {
	rollbackBinary, rollbackMetadata := updateRollbackPathsForInstall(executable)
	version := strings.TrimSuffix(filepath.Base(readyPath), ".ready")
	attemptPath := filepath.Join(filepath.Dir(readyPath), version+".attempt")
	consumedPath := attemptPath + ".consumed"
	if err := os.Remove(pendingPath); err != nil {
		return fmt.Errorf("remove pending update record: %w", err)
	}
	for _, path := range []string{readyPath, attemptPath, consumedPath, rollbackBinary, rollbackMetadata} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove finalized rollback artifact: %w", err)
		}
	}
	return nil
}

// RestartAfterUpdate re-executes the installed executable after clearing the
// attempt marker so the restored binary performs ordinary startup recovery.
func (m *MaintenanceManager) RestartAfterUpdate() error {
	if err := os.Unsetenv(updateAttemptEnvName()); err != nil {
		return fmt.Errorf("clear update attempt marker: %w", err)
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable for update restart: %w", err)
	}
	return restartUpdatedExecutable(executable)
}

// PendingUpdateAttemptFromEnvironment returns the updater-only attempt marker.
func PendingUpdateAttemptFromEnvironment() string {
	return os.Getenv(updateAttemptEnvName())
}
