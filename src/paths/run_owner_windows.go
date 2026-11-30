// SPDX-License-Identifier: MIT
//go:build windows

package paths

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

// ProjectRunIsActive reports whether the PID recorded by a run directory exists.
func ProjectRunIsActive(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, ".owner.pid"))
	if err != nil {
		return false
	}
	pid, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
	if err != nil || pid == 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(handle)
	return true
}
