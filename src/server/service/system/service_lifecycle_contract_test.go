// SPDX-License-Identifier: MIT
//go:build linux

package system

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunitServiceCommand(t *testing.T) {
	tests := []struct {
		action string
		want   string
		ok     bool
	}{
		{action: "start", want: "up", ok: true},
		{action: "stop", want: "down", ok: true},
		{action: "restart", want: "restart", ok: true},
		{action: "status", ok: false},
	}
	for _, test := range tests {
		got, err := runitServiceCommand(test.action)
		if test.ok && (err != nil || got != test.want) {
			t.Errorf("runitServiceCommand(%q) = %q, %v; want %q, nil", test.action, got, err, test.want)
		}
		if !test.ok && err == nil {
			t.Errorf("runitServiceCommand(%q) = %q, nil; want error", test.action, got)
		}
	}
}

func TestFirstLinuxServiceManagerUsesDetectionOrder(t *testing.T) {
	tests := []struct {
		name  string
		flags [5]bool
		want  string
	}{
		{name: "systemd takes precedence", flags: [5]bool{true, true, true, true, true}, want: "systemd"},
		{name: "openrc precedes runit", flags: [5]bool{false, true, true, true, true}, want: "openrc"},
		{name: "runit precedes s6", flags: [5]bool{false, false, true, true, true}, want: "runit"},
		{name: "s6 precedes sysvinit", flags: [5]bool{false, false, false, true, true}, want: "s6"},
		{name: "sysvinit fallback", flags: [5]bool{false, false, false, false, true}, want: "sysv"},
		{name: "no manager", flags: [5]bool{}, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			flags := test.flags
			got := firstLinuxServiceManager(flags[0], flags[1], flags[2], flags[3], flags[4])
			if got != test.want {
				t.Fatalf("firstLinuxServiceManager(%v) = %q, want %q", flags, got, test.want)
			}
		})
	}
}

func TestWaitForRunitSupervise(t *testing.T) {
	servicePath := t.TempDir()
	readyPath := filepath.Join(servicePath, "supervise", "ok")
	if err := os.MkdirAll(filepath.Dir(readyPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readyPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := waitForRunitSupervise(servicePath, time.Second); err != nil {
		t.Fatalf("waitForRunitSupervise() with ready supervisor: %v", err)
	}
}

func TestWaitForRunitSuperviseTimesOut(t *testing.T) {
	if err := waitForRunitSupervise(t.TempDir(), 10*time.Millisecond); err == nil {
		t.Fatal("waitForRunitSupervise() succeeded without a supervise/ok socket")
	}
}
