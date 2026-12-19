// SPDX-License-Identifier: MIT
package system

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestServiceStatusParsers(t *testing.T) {
	commandError := errors.New("command failed")
	sysvCommand := exec.Command(os.Args[0], "-test.run=TestServiceStatusExitCodeProcess")
	sysvCommand.Env = append(os.Environ(), "VIDVEIL_TEST_SYSV_EXIT=3")
	sysvStopped := sysvCommand.Run()
	tests := []struct {
		name    string
		parse   func(string, error) (string, error)
		text    string
		err     error
		want    string
		wantErr bool
	}{
		{"systemd running", systemdServiceStatusFromOutput, "Active: active (running)", nil, "running", false},
		{"systemd inactive", systemdServiceStatusFromOutput, "inactive (dead)", commandError, "stopped", false},
		{"systemd missing", systemdServiceStatusFromOutput, "Unit not loaded", commandError, "unknown", false},
		{"systemd command error", systemdServiceStatusFromOutput, "permission denied", commandError, "unknown", true},
		{"openrc running", openRCServiceStatusFromOutput, "", nil, "running", false},
		{"openrc stopped", openRCServiceStatusFromOutput, "service is stopped", commandError, "stopped", false},
		{"openrc command error", openRCServiceStatusFromOutput, "permission denied", commandError, "unknown", true},
		{"runit running", runitServiceStatusFromOutput, "run: vidveil: (pid 123) 5s", nil, "running", false},
		{"runit down", runitServiceStatusFromOutput, "down: vidveil: 5s, normally up", commandError, "stopped", false},
		{"runit command error", runitServiceStatusFromOutput, "permission denied", commandError, "unknown", true},
		{"s6 running", s6ServiceStatusFromOutput, "up (pid 123) 5 seconds", nil, "running", false},
		{"s6 stopped", s6ServiceStatusFromOutput, "down (exitcode 0) 5 seconds", nil, "stopped", false},
		{"s6 command error", s6ServiceStatusFromOutput, "", commandError, "unknown", true},
		{"sysv stopped", func(_ string, err error) (string, error) { return sysVServiceStatusFromError(err) }, "", sysvStopped, "stopped", false},
		{"sysv command error", func(_ string, err error) (string, error) { return sysVServiceStatusFromError(err) }, "", commandError, "unknown", true},
		{"launchd running", launchdServiceStatusFromOutput, "123 0 io.github.apimgr.vidveil", nil, "running", false},
		{"launchd stopped", launchdServiceStatusFromOutput, "", commandError, "stopped", false},
		{"launchd empty", launchdServiceStatusFromOutput, "", nil, "unknown", false},
		{"BSD running", bsdServiceStatusFromOutput, "", nil, "running", false},
		{"BSD stopped", bsdServiceStatusFromOutput, "service is not running", commandError, "stopped", false},
		{"BSD command error", bsdServiceStatusFromOutput, "permission denied", commandError, "unknown", true},
		{"Windows running", windowsServiceStatusFromOutput, "STATE : 4 RUNNING", nil, "running", false},
		{"Windows stopped", windowsServiceStatusFromOutput, "STATE : 1 STOPPED", nil, "stopped", false},
		{"Windows command error", windowsServiceStatusFromOutput, "", commandError, "unknown", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.parse(test.text, test.err)
			if got != test.want {
				t.Errorf("status = %q, want %q", got, test.want)
			}
			if (err != nil) != test.wantErr {
				t.Errorf("error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

func TestServiceStatusExitCodeProcess(t *testing.T) {
	if os.Getenv("VIDVEIL_TEST_SYSV_EXIT") == "3" {
		os.Exit(3)
	}
}
