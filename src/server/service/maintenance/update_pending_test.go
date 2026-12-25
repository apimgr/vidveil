// SPDX-License-Identifier: MIT
package maintenance

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPendingUpdateRecordRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vidveil.update-pending.json")
	want := pendingUpdateMetadata{
		PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3",
		InstallPath: filepath.Join(t.TempDir(), "vidveil"),
		Attempt:     "1.2.3",
	}
	if err := writePendingUpdate(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readPendingUpdate(path, uint32(os.Geteuid()), false)
	if err != nil {
		t.Fatal(err)
	}
	if *got != want {
		t.Fatalf("pending update = %#v, want %#v", *got, want)
	}
}

func TestConsumeUpdateAttemptIsOneShot(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "update"), 0700); err != nil {
		t.Fatal(err)
	}
	path := updateAttemptPath(dataDir, "1.2.3")
	if err := os.WriteFile(path, []byte("1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(path string) ([]byte, error) { return os.ReadFile(path) }
	consumed, err := consumeUpdateAttempt(dataDir, "1.2.3", read, os.Rename)
	if err != nil || !consumed {
		t.Fatalf("first consume = %t, %v; want true, nil", consumed, err)
	}
	if _, err := os.Stat(updateAttemptConsumedPath(dataDir, "1.2.3")); err != nil {
		t.Fatalf("consumed marker missing: %v", err)
	}
	consumed, err = consumeUpdateAttempt(dataDir, "1.2.3", read, os.Rename)
	if err != nil || consumed {
		t.Fatalf("second consume = %t, %v; want false, nil", consumed, err)
	}
}

func TestConsumeUpdateAttemptRejectsMismatchAndSymlink(t *testing.T) {
	dataDir := t.TempDir()
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := updateAttemptPath(dataDir, "1.2.3")
	if err := os.WriteFile(path, []byte("1.2.4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	read := func(path string) ([]byte, error) { return os.ReadFile(path) }
	if consumed, err := consumeUpdateAttempt(dataDir, "1.2.3", read, os.Rename); err == nil || consumed {
		t.Fatalf("mismatched marker consume = %t, %v; want error", consumed, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(updateDir, "target")
	if err := os.WriteFile(target, []byte("1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if consumed, err := consumeUpdateAttempt(dataDir, "1.2.3", read, os.Rename); err == nil || consumed {
		t.Fatalf("symlink marker consume = %t, %v; want error", consumed, err)
	}
}

func TestSecureUpdateAttemptIsOneShotAndRejectsSymlinkedDirectory(t *testing.T) {
	dataDir := t.TempDir()
	updateDir := filepath.Join(dataDir, "update")
	if err := os.Mkdir(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	ownerUID := uint32(os.Geteuid())
	if err := writeUpdateAttemptMarker(dataDir, "1.2.3", ownerUID); err != nil {
		t.Fatal(err)
	}
	consumed, err := consumeUpdateAttemptSecure(dataDir, "1.2.3", ownerUID)
	if err != nil || !consumed {
		t.Fatalf("first secure consume = %t, %v; want true, nil", consumed, err)
	}
	consumed, err = consumeUpdateAttemptSecure(dataDir, "1.2.3", ownerUID)
	if err != nil || consumed {
		t.Fatalf("second secure consume = %t, %v; want false, nil", consumed, err)
	}
	if err := os.Remove(updateAttemptConsumedPath(dataDir, "1.2.3")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(updateDir); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, updateDir); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, err := consumeUpdateAttemptSecure(dataDir, "1.2.3", ownerUID); err == nil {
		t.Fatal("symlinked update directory was accepted")
	}
}

func TestEffectiveUpdateAttempt(t *testing.T) {
	if got := effectiveUpdateAttempt("1.2.4", "1.2.3"); got != "1.2.4" {
		t.Fatalf("explicit attempt = %q, want 1.2.4", got)
	}
	if got := effectiveUpdateAttempt("", "1.2.3"); got != "1.2.3" {
		t.Fatalf("environment attempt = %q, want 1.2.3", got)
	}
	if got := effectiveUpdateAttempt("", ""); got != "" {
		t.Fatalf("empty attempt = %q, want empty", got)
	}
}

func TestUpdateFailureNotifierReceivesSanitizedContext(t *testing.T) {
	manager := &MaintenanceManager{}
	var got []string
	manager.SetUpdateFailureNotifier(func(previous, attempted, stage, reason string) {
		got = []string{previous, attempted, stage, reason}
	})
	manager.notifyUpdateFailure("1.2.2", "1.2.3", "readiness", "candidate did not reach readiness before the deadline")
	want := []string{"1.2.2", "1.2.3", "readiness", "candidate did not reach readiness before the deadline"}
	if len(got) != len(want) {
		t.Fatalf("notification fields = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("notification fields = %#v, want %#v", got, want)
		}
	}
}

func TestUpdateReadyMarkerMatchesAttemptAndRejectsLinks(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "update"), 0700); err != nil {
		t.Fatal(err)
	}
	readyPath := updateReadyPath(dataDir, "1.2.3")
	if err := os.WriteFile(readyPath, []byte("1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ready, err := updateReadyMarkerMatches(dataDir, "1.2.3", uint32(os.Geteuid()))
	if err != nil || !ready {
		t.Fatalf("matching readiness marker = %t, %v; want true, nil", ready, err)
	}
	if err := os.WriteFile(readyPath, []byte("1.2.4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if ready, err := updateReadyMarkerMatches(dataDir, "1.2.3", uint32(os.Geteuid())); err == nil || ready {
		t.Fatalf("mismatched readiness marker = %t, %v; want false and error", ready, err)
	}
	if err := os.Remove(readyPath); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dataDir, "update", "target")
	if err := os.WriteFile(target, []byte("1.2.3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, readyPath); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if ready, err := updateReadyMarkerMatches(dataDir, "1.2.3", uint32(os.Geteuid())); err == nil || ready {
		t.Fatalf("linked readiness marker = %t, %v; want false and error", ready, err)
	}
}

func TestWindowsRollbackNoticeIsReadAndRemovedOnce(t *testing.T) {
	dataDir := t.TempDir()
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := windowsRollbackNoticePath(dataDir, "1.2.3")
	data := []byte(`{"previous_version":"1.2.2","attempted_version":"1.2.3","failure_stage":"readiness","reason":"candidate did not reach readiness before the deadline"}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	notice, err := ReadWindowsRollbackNotice(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if notice == nil || notice.PreviousVersion != "1.2.2" || notice.AttemptedVersion != "1.2.3" {
		t.Fatalf("rollback notice = %#v, want versions 1.2.2 and 1.2.3", notice)
	}
	if err := RemoveWindowsRollbackNotice(dataDir, notice.AttemptedVersion); err != nil {
		t.Fatal(err)
	}
	notice, err = ReadWindowsRollbackNotice(dataDir)
	if err != nil || notice != nil {
		t.Fatalf("second rollback notice = %#v, %v; want no notice", notice, err)
	}
}

func TestStartupRollbackNoticeCanBeWrittenForTheServiceOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("startup notice ownership is platform-specific on Windows")
	}
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "update"), 0700); err != nil {
		t.Fatal(err)
	}
	notice := WindowsRollbackNotice{
		PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3",
		FailureStage: "readiness", Reason: "candidate did not reach readiness before the deadline",
	}
	if err := WriteStartupRollbackNotice(dataDir, notice, uint32(os.Geteuid())); err != nil {
		t.Fatalf("write startup rollback notice: %v", err)
	}
	got, err := ReadWindowsRollbackNotice(dataDir)
	if err != nil {
		t.Fatalf("read startup rollback notice: %v", err)
	}
	if got == nil || *got != notice {
		t.Fatalf("startup rollback notice = %#v, want %#v", got, notice)
	}
}

func TestPendingUpdateRecordRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "record.json")
	if err := os.WriteFile(target, []byte(`{"previous_version":"1.2.2","attempted_version":"1.2.3","install_path":"/tmp/vidveil"}`), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "linked.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, err := readPendingUpdate(link, uint32(os.Geteuid()), false); err == nil {
		t.Fatal("symlinked pending update record was accepted")
	}
}

func TestUpdateReadinessMarkerIsWrittenOwnerOnly(t *testing.T) {
	dataDir := t.TempDir()
	watchdog := &UpdateReadinessWatchdog{dataDir: dataDir, version: "1.2.3"}
	if err := watchdog.MarkReady(); err != nil {
		t.Fatal(err)
	}
	path := updateReadyPath(dataDir, "1.2.3")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "1.2.3\n" {
		t.Fatalf("readiness marker = %q, want version line", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("readiness marker mode = %04o, want 0600", info.Mode().Perm())
	}
}

func TestFinalizePendingUpdateRemovesRollbackArtifacts(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "vidveil")
	rollbackBinary, rollbackMetadata := updateRollbackPathsForInstall(executable)
	paths := []string{pendingUpdatePath(executable), rollbackBinary, rollbackMetadata}
	readyPath := filepath.Join(t.TempDir(), "1.2.3.ready")
	paths = append(paths, readyPath, filepath.Join(filepath.Dir(readyPath), "1.2.3.attempt"), filepath.Join(filepath.Dir(readyPath), "1.2.3.attempt.consumed"))
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("artifact"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := finalizePendingUpdate(executable, pendingUpdatePath(executable), readyPath); err != nil {
		t.Fatalf("finalizePendingUpdate: %v", err)
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("finalized artifact %q still exists or could not be checked: %v", path, err)
		}
	}
}
