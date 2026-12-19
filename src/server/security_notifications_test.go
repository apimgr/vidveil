// SPDX-License-Identifier: MIT
package server

import (
	"bytes"
	"log"
	"strings"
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
			name:      "general flood alert",
			autoAlert: true, wantEvent: "Abuse Detection", wantAttempt: true,
			events: config.EmailEventsConfig{SecurityAlert: false},
		},
		{
			name:    "block switch off",
			blocked: true, wantEvent: "IP blocked", wantAttempt: false,
			events: config.EmailEventsConfig{SecurityAlert: true},
		},
		{
			name:    "optional block notification",
			blocked: true, wantEvent: "IP blocked", wantAttempt: true,
			events: config.EmailEventsConfig{IPBlocked: true},
		},
		{
			name:      "auto alert and block send one flood event",
			autoAlert: true, blocked: true, wantEvent: "Abuse Detection", wantAttempt: true,
			events: config.EmailEventsConfig{SecurityAlert: false, IPBlocked: false},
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

func TestDatabaseMirrorLifecycleRedactsEmailCredentialsFromError(t *testing.T) {
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previous) })
	s := &Server{}
	s.handleDatabaseMirrorLifecycle("db.degraded", map[string]interface{}{
		"error": "database connection failed: password=database-secret",
	})
	if strings.Contains(output.String(), "database-secret") {
		t.Fatalf("database mirror lifecycle log leaked credentials: %s", output.String())
	}
	if !strings.Contains(output.String(), "password=[REDACTED]") {
		t.Fatalf("database mirror lifecycle log did not preserve a redacted error: %s", output.String())
	}
}
