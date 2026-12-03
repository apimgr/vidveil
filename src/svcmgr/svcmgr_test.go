// SPDX-License-Identifier: MIT
package svcmgr

import "testing"

func TestNewServiceManagerReturnsManager(t *testing.T) {
	manager := NewServiceManager("vidveil", "", t.TempDir(), t.TempDir())
	if manager == nil {
		t.Fatal("NewServiceManager() returned nil")
	}
}
