// SPDX-License-Identifier: MIT
//go:build !windows

package cmd

import (
	"os"
	"strings"
)

func cliConsoleSupportsUnicode() bool {
	for _, variable := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		locale := strings.ToUpper(strings.TrimSpace(os.Getenv(variable)))
		if locale == "" {
			continue
		}
		return strings.Contains(locale, "UTF-8") || strings.Contains(locale, "UTF8")
	}
	return false
}
