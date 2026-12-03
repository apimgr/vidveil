// SPDX-License-Identifier: MIT
//go:build windows

package paths

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestPrivilegedModeUsesWindowsProcessToken(t *testing.T) {
	if got, want := IsPrivilegedMode(), windows.GetCurrentProcessToken().IsElevated(); got != want {
		t.Fatalf("IsPrivilegedMode() = %t, want Windows token elevation %t", got, want)
	}
}
