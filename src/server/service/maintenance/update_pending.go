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
)

// UpdateReadinessTimeout is the maximum time a replacement has to become ready.
const UpdateReadinessTimeout = 60 * time.Second

type pendingUpdateMetadata struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	InstallPath      string `json:"install_path"`
}

// UpdateReadinessWatchdog tracks a verified candidate until its local health
// endpoint passes and the required ready marker is written.
type UpdateReadinessWatchdog struct {
	dataDir string
	version string
	timer   *time.Timer
}

func updateAttemptEnvName() string {
	return strings.ToUpper(projectpath.ProjectName) + "_UPDATE_ATTEMPT"
}

func updateReadyPath(dataDir, version string) string {
	return filepath.Join(dataDir, "update", version+".ready")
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

// BeginUpdateReadiness starts a watchdog only for the exact candidate recorded
// by the protected pending-update record. A caller-provided environment value
// alone never authorizes skipping recovery.
func (m *MaintenanceManager) BeginUpdateReadiness(attempt string) (*UpdateReadinessWatchdog, error) {
	if attempt == "" {
		return nil, nil
	}
	if runtime.GOOS == "windows" {
		return nil, fmt.Errorf("windows update readiness handoff is awaiting its service-control contract")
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
	pending, err := readPendingUpdate(pendingUpdatePath(executable), uint32(os.Geteuid()), updateProcessIsElevated())
	if err != nil {
		return nil, err
	}
	if pending == nil || pending.AttemptedVersion != attempt || filepath.Clean(pending.InstallPath) != filepath.Clean(executable) {
		return nil, fmt.Errorf("update attempt marker does not match the pending candidate")
	}
	watchdog := &UpdateReadinessWatchdog{dataDir: m.paths.Data, version: attempt}
	watchdog.timer = time.AfterFunc(UpdateReadinessTimeout, func() { os.Exit(1) })
	return watchdog, nil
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
	if !validStagedUpdateVersion(pending.PreviousVersion) || !validStagedUpdateVersion(pending.AttemptedVersion) || !filepath.IsAbs(pending.InstallPath) {
		return nil, fmt.Errorf("pending update record is invalid")
	}
	return &pending, nil
}

func writePendingUpdate(path string, pending pendingUpdateMetadata) error {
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
	if runtime.GOOS == "windows" {
		return nil, fmt.Errorf("windows update readiness handoff is awaiting its service-control contract")
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve installed executable: %w", err)
	}
	elevated := updateProcessIsElevated()
	if elevated {
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return nil, fmt.Errorf("resolve installed executable symlink: %w", err)
		}
	}
	pendingPath := pendingUpdatePath(executable)
	ownerUID := uint32(os.Geteuid())
	if elevated {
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
	readyInfo, readyErr := os.Lstat(readyPath)
	if readyErr == nil && (!readyInfo.Mode().IsRegular() || readyInfo.Mode()&os.ModeSymlink != 0) {
		readyErr = fmt.Errorf("readiness marker is not a regular file")
	}
	var readyBytes []byte
	if readyErr == nil {
		readyBytes, readyErr = os.ReadFile(readyPath)
	}
	if readyErr == nil && strings.TrimSpace(string(readyBytes)) == pending.AttemptedVersion {
		if err := finalizePendingUpdate(executable, pendingPath, readyPath); err != nil {
			return nil, err
		}
		m.audit("update.installed", "success", map[string]interface{}{
			"previous_version": pending.PreviousVersion,
			"new_version":      pending.AttemptedVersion,
		})
		return &PendingUpdateResult{PreviousVersion: pending.PreviousVersion, AttemptedVersion: pending.AttemptedVersion, Installed: true}, nil
	}

	result := &PendingUpdateResult{
		PreviousVersion:  pending.PreviousVersion,
		AttemptedVersion: pending.AttemptedVersion,
		FailureStage:     "readiness",
		Reason:           "candidate did not reach readiness before the deadline",
		RolledBack:       true,
		RestartRequired:  true,
	}
	rollbackBinary, rollbackMetadata := updateRollbackPathsForInstall(executable)
	readRollback := readUserRollbackFile
	if elevated {
		readRollback = readProtectedRollbackFile
	}
	metadataData, err := readRollback(rollbackMetadata, ownerUID)
	if err != nil {
		return result, fmt.Errorf("read previous binary metadata: %w", err)
	}
	data, err := readRollback(rollbackBinary, ownerUID)
	if err != nil {
		return result, fmt.Errorf("read previous binary: %w", err)
	}
	var metadata updateRollbackMetadata
	if err := json.Unmarshal(metadataData, &metadata); err != nil {
		return result, fmt.Errorf("decode previous binary metadata: %w", err)
	}
	digest := sha256.Sum256(data)
	if metadata.Version != pending.PreviousVersion || metadata.GOOS != runtime.GOOS || metadata.GOARCH != runtime.GOARCH || metadata.OwnerUID != ownerUID || metadata.Mode == 0 || metadata.Mode > 0777 || !strings.EqualFold(hex.EncodeToString(digest[:]), metadata.SHA256) {
		return result, fmt.Errorf("previous binary does not match the pending update record")
	}
	m.audit("update.rollback_started", "failure", map[string]interface{}{
		"previous_version":  pending.PreviousVersion,
		"attempted_version": pending.AttemptedVersion,
		"failure_stage":     result.FailureStage,
		"reason":            result.Reason,
	})
	if err := replaceRunningBinary(executable, rollbackBinary, data); err != nil {
		return result, fmt.Errorf("restore previous binary: %w", err)
	}
	if err := os.Chmod(executable, os.FileMode(metadata.Mode)); err != nil {
		return result, fmt.Errorf("restore previous binary mode: %w", err)
	}
	if err := syncUpdateDirectory(filepath.Dir(executable)); err != nil {
		return result, fmt.Errorf("sync restored binary directory: %w", err)
	}
	if err := os.Remove(pendingPath); err != nil {
		return result, fmt.Errorf("remove pending update after rollback: %w", err)
	}
	for _, path := range []string{rollbackBinary, rollbackMetadata, readyPath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return result, fmt.Errorf("remove finalized update artifact: %w", err)
		}
	}
	m.audit("update.rolled_back", "failure", map[string]interface{}{
		"previous_version":  pending.PreviousVersion,
		"attempted_version": pending.AttemptedVersion,
		"failure_stage":     result.FailureStage,
		"reason":            result.Reason,
	})
	return result, nil
}

func finalizePendingUpdate(executable, pendingPath, readyPath string) error {
	rollbackBinary, rollbackMetadata := updateRollbackPathsForInstall(executable)
	if err := os.Remove(pendingPath); err != nil {
		return fmt.Errorf("remove pending update record: %w", err)
	}
	for _, path := range []string{readyPath, rollbackBinary, rollbackMetadata} {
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
