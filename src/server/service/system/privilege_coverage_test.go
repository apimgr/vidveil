// SPDX-License-Identifier: MIT
// Coverage tests for privilege_unix.go and service.go helpers.
// All tests call exported/unexported functions in the same package (package system).
//
//go:build !windows

package system

import (
	"testing"
)

// ── ShouldDropPrivileges / GetPrivilegeDropUser / IsElevated ─────────────────

// TestShouldDropPrivilegesBool verifies the function returns a bool without panicking.
func TestShouldDropPrivilegesBool(t *testing.T) {
	// Result depends on whether the test runs as root; just verify no panic.
	_ = ShouldDropPrivileges()
}

func TestGetPrivilegeDropUserReturnsBinaryName(t *testing.T) {
	name := GetPrivilegeDropUser()
	if name == "" {
		t.Error("GetPrivilegeDropUser() returned empty string")
	}
}

func TestIsElevatedReturnsBool(t *testing.T) {
	_ = IsElevated()
}

// ── canEscalate ──────────────────────────────────────────────────────────────

// TestCanEscalateReturnsBool verifies the function returns without panicking.
// When running as root, IsElevated() is true and the function returns true immediately.
func TestCanEscalateReturnsBool(t *testing.T) {
	result := canEscalate()
	// Just verify no panic; value depends on the test environment.
	_ = result
}

// ── HandleEscalation ─────────────────────────────────────────────────────────

// TestHandleEscalationAlreadyElevatedReturnsNil verifies that HandleEscalation
// returns nil when IsElevated() is true (i.e. running as root).
func TestHandleEscalationAlreadyElevated(t *testing.T) {
	if !IsElevated() {
		t.Skip("not running as root; HandleEscalation early-return branch not reachable")
	}
	err := HandleEscalation("test-action")
	if err != nil {
		t.Errorf("HandleEscalation when already elevated = %v, want nil", err)
	}
}

func TestRequestEscalationNoninteractiveDoesNotExecute(t *testing.T) {
	args := []string{"vidveil", "--service", "--install"}
	called := false
	err := requestEscalation("install service", "en", false, args, func(got []string) error {
		called = true
		if len(got) != len(args) || got[0] != args[0] || got[1] != args[1] || got[2] != args[2] {
			t.Fatalf("execute args = %v, want %v", got, args)
		}
		return nil
	})
	if err == nil {
		t.Fatal("requestEscalation() error = nil, want unavailable error")
	}
	if called {
		t.Fatal("requestEscalation() executed an elevation attempt non-interactively")
	}
	if !IsEscalationDenied(err) {
		t.Fatalf("requestEscalation() error = %v, want an escalation-denied error", err)
	}
}

func TestIsElevationAuthenticationFailure(t *testing.T) {
	for _, test := range []struct {
		command string
		stderr  string
		want    bool
	}{
		{command: "sudo", stderr: "sudo: a password is required", want: true},
		{command: "sudo", stderr: "sudo: 1 incorrect password attempt", want: true},
		{command: "doas", stderr: "doas: Authentication failed", want: true},
		{command: "su", stderr: "su: Authentication failure", want: true},
		{command: "pkexec", stderr: "==== AUTHENTICATION FAILED ====", want: true},
		{command: "pkexec", stderr: "Error executing command as another user: Not authorized", want: true},
		{command: "pkexec", stderr: "vidveil: authentication failed", want: false},
		{command: "pkexec", stderr: "vidveil: not authorized to stop service", want: false},
		{command: "sudo", stderr: "vidveil: service could not be stopped", want: false},
		{command: "sudo", stderr: "sudo: child process exited with status 1", want: false},
		{command: "su", stderr: "service action failed", want: false},
		{command: "pkexec", stderr: "vidveil: service action failed", want: false},
	} {
		if got := isElevationAuthenticationFailure(test.command, test.stderr); got != test.want {
			t.Errorf("isElevationAuthenticationFailure(%q, %q) = %t, want %t", test.command, test.stderr, got, test.want)
		}
	}
}

func TestIsOSAScriptConsentDenial(t *testing.T) {
	if !isOSAScriptConsentDenial("execution error: User canceled. (-128)") {
		t.Fatal("cancelled administrator prompt was not recognized")
	}
	if isOSAScriptConsentDenial("execution error: service command failed") {
		t.Fatal("service operation failure was recognized as a cancelled prompt")
	}
}

// ── IsRunningAsRoot / IsRunningInContainer / DetectServiceManager ─────────────

func TestIsRunningAsRootReturnsBool(t *testing.T) {
	_ = IsRunningAsRoot()
}

func TestIsRunningInContainerReturnsBool(t *testing.T) {
	_ = IsRunningInContainer()
}

func TestDetectServiceManagerReturnsKnownValue(t *testing.T) {
	got := DetectServiceManager()
	valid := map[string]bool{
		"systemd": true, "launchd": true, "runit": true, "s6": true,
		"sysv": true, "rcd": true, "container": true, "manual": true,
	}
	if !valid[got] {
		t.Errorf("DetectServiceManager() = %q, not a recognised service manager", got)
	}
}

// ── ShouldDaemonize ──────────────────────────────────────────────────────────

func TestShouldDaemonizeServiceStartForeground(t *testing.T) {
	// isServiceStart=true with a container/systemd service manager → false
	result := ShouldDaemonize(true, false, false, false)
	_ = result
}

func TestShouldDaemonizeDaemonFlagTrue(t *testing.T) {
	if got := ShouldDaemonize(false, true, true, false); !got {
		t.Error("ShouldDaemonize(false, daemonFlag=true, false) = false, want true")
	}
}

func TestShouldDaemonizeConfigDaemonizeTrue(t *testing.T) {
	if got := ShouldDaemonize(false, false, false, true); !got {
		t.Error("ShouldDaemonize(false, false, configDaemonize=true) = false, want true")
	}
}

func TestShouldDaemonizeFalseByDefault(t *testing.T) {
	if got := ShouldDaemonize(false, false, false, false); got {
		t.Error("ShouldDaemonize(false, false, false) = true, want false")
	}
}

func TestShouldDaemonizeExplicitFalseOverridesConfig(t *testing.T) {
	if got := ShouldDaemonize(false, false, true, true); got {
		t.Error("ShouldDaemonize with explicit false flag and true config = true, want false")
	}
}

// TestShouldDaemonizeServiceStartSysV exercises the sysv/rcd branch.
// We can't control the environment manager, so we only verify no panic.
func TestShouldDaemonizeServiceStartNoPanic(t *testing.T) {
	_ = ShouldDaemonize(true, true, true, true)
}
