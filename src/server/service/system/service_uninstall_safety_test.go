// SPDX-License-Identifier: MIT
package system

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateProjectRemovalPath(t *testing.T) {
	for _, path := range []string{"/", "/home/alice", "/home"} {
		if err := validateProjectRemovalPath(path, "/home/alice"); err == nil {
			t.Errorf("validateProjectRemovalPath(%q) should reject the target", path)
		}
	}
	if err := validateProjectRemovalPath("/var/lib/apimgr/vidveil", "/home/alice"); err != nil {
		t.Errorf("validateProjectRemovalPath(project data) error = %v", err)
	}
}

func TestValidateProjectRemovalPathRejectsSymlinkParent(t *testing.T) {
	base := t.TempDir()
	actual := filepath.Join(base, "actual")
	if err := os.Mkdir(actual, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "project-link")
	if err := os.Symlink(actual, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := validateProjectRemovalPath(filepath.Join(link, "vidveil"), filepath.Join(base, "home")); err == nil {
		t.Fatal("validateProjectRemovalPath accepted a target through a symlinked parent")
	}
}

func TestIsVarRunAlias(t *testing.T) {
	tests := []struct {
		probe    string
		resolved string
		want     bool
	}{
		{probe: "/var/run", resolved: "/run", want: true},
		{probe: "/var/run/apimgr/vidveil", resolved: "/run/apimgr/vidveil", want: true},
		{probe: "/var/run/apimgr/vidveil", resolved: "/tmp/vidveil", want: false},
		{probe: "/tmp/var/run/vidveil", resolved: "/run/vidveil", want: false},
	}
	for _, test := range tests {
		if got := isVarRunAlias(test.probe, test.resolved); got != test.want {
			t.Errorf("isVarRunAlias(%q, %q) = %t, want %t", test.probe, test.resolved, got, test.want)
		}
	}
}
