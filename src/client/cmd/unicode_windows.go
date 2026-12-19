// SPDX-License-Identifier: MIT
//go:build windows

package cmd

import "golang.org/x/sys/windows"

func cliConsoleSupportsUnicode() bool {
	codePage, err := windows.GetConsoleOutputCP()
	return err == nil && codePage == 65001
}
