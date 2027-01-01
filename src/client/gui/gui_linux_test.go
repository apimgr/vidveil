// SPDX-License-Identifier: MIT
// AI.md PART 32: Linux GUI dependencies stay pure Go and avoid the OS window layer.

//go:build linux

package gui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLinuxClientDependenciesExcludePlatformWindowAndGoFFI(t *testing.T) {
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate Linux GUI dependency test")
	}

	root := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "../../.."))
	command := exec.Command("go", "list", "-deps", "./src/client")
	command.Dir = root
	command.Env = append(os.Environ(), "CGO_ENABLED=0")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("list Linux client dependencies: %v", err)
	}

	for _, dependency := range strings.Split(string(output), "\n") {
		if dependency == "github.com/gogpu/gogpu" || strings.Contains(dependency, "goffi") {
			t.Errorf("Linux client includes forbidden GUI dependency %q", dependency)
		}
	}
}
