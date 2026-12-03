// SPDX-License-Identifier: MIT
//go:build !windows

package paths

import "os"

func privilegedModeAtStartup() bool {
	return os.Geteuid() == 0
}
