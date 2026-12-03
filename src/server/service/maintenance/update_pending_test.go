// SPDX-License-Identifier: MIT
package maintenance

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPendingUpdateRecordRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vidveil.update-pending.json")
	want := pendingUpdateMetadata{
		PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3",
		InstallPath: filepath.Join(t.TempDir(), "vidveil"),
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
	paths = append(paths, readyPath)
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
