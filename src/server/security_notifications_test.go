// SPDX-License-Identifier: MIT
package server

import (
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestRequestFloodEmailEventUsesTheMatchingSwitch(t *testing.T) {
	for _, test := range []struct {
		name        string
		autoAlert   bool
		blocked     bool
		events      config.EmailEventsConfig
		wantEvent   string
		wantAttempt bool
	}{
		{
			name: "general flood alert",
			autoAlert: true, wantEvent: "Request flood detected", wantAttempt: true,
			events: config.EmailEventsConfig{SecurityAlert: true},
		},
		{
			name: "block switch off",
			blocked: true, wantEvent: "IP blocked", wantAttempt: false,
			events: config.EmailEventsConfig{SecurityAlert: true},
		},
		{
			name: "optional block notification",
			blocked: true, wantEvent: "IP blocked", wantAttempt: true,
			events: config.EmailEventsConfig{IPBlocked: true},
		},
		{
			name: "auto alert and block send one flood event",
			autoAlert: true, blocked: true, wantEvent: "Request flood detected", wantAttempt: true,
			events: config.EmailEventsConfig{SecurityAlert: true},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			event, attempt := requestFloodEmailEvent(test.autoAlert, test.blocked, test.events)
			if event != test.wantEvent || attempt != test.wantAttempt {
				t.Fatalf("requestFloodEmailEvent() = (%q, %t), want (%q, %t)", event, attempt, test.wantEvent, test.wantAttempt)
			}
		})
	}
}
