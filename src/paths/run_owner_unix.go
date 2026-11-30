// SPDX-License-Identifier: MIT
//go:build !windows

package paths

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// ProjectRunIsActive reports whether the PID recorded by a run directory exists.
func ProjectRunIsActive(dir string) bool {
	data, err := os.ReadFile(dir + string(os.PathSeparator) + ".owner.pid")
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid < 1 {
		return false
	}
	return syscall.Kill(pid, 0) == nil || syscall.Kill(pid, 0) == syscall.EPERM
}
