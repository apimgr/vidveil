// SPDX-License-Identifier: MIT
//go:build darwin

package display

import (
	"os"
	"os/user"
	"strconv"
	"syscall"
)

func macOSUserGUIAvailable() bool {
	account, err := user.Current()
	if err != nil {
		return false
	}
	console, err := os.Stat("/dev/console")
	if err != nil {
		return false
	}
	stat, ok := console.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return strconv.FormatUint(uint64(stat.Uid), 10) == account.Uid
}
