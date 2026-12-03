// SPDX-License-Identifier: MIT
//go:build windows

package paths

import "golang.org/x/sys/windows"

func privilegedModeAtStartup() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}
