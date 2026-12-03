// SPDX-License-Identifier: MIT
package app

import "testing"

func TestDispatchRuntimeCommandFallsThroughForServerStartup(t *testing.T) {
	tests := []struct {
		name    string
		command []string
	}{
		{name: "no command"},
		{name: "unknown command", command: []string{"unknown"}},
		{name: "bare maintenance", command: []string{"--maintenance"}},
		{name: "scheduler command", command: []string{"--maintenance", "scheduler", "list"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if dispatchRuntimeCommand(test.command, "", "", "") {
				t.Fatal("dispatchRuntimeCommand reported handled; want server startup to continue")
			}
		})
	}
}
