//go:build !windows

// SPDX-License-Identifier: MIT
package api

import (
	"os"

	"github.com/apimgr/vidveil/src/client/paths"
)

func privateOutputPath(path string, info os.FileInfo) bool {
	return info != nil && info.Mode().Perm()&0o077 == 0 && paths.EnsurePathOwnership(path) == nil
}

func privateOutputDirectory(path string, info os.FileInfo) bool {
	return info != nil && info.Mode().Perm() == 0o700 && paths.EnsurePathOwnership(path) == nil
}
