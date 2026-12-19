// SPDX-License-Identifier: MIT
package app

import (
	"reflect"
	"testing"

	"github.com/apimgr/vidveil/src/config"
)

func TestConfiguredIPBlockChangesAreDeterministicAndRespectAllowlists(t *testing.T) {
	previous := map[string]string{
		"192.0.2.1/32":   "removed",
		"192.0.2.8/29":   "fully allowlisted",
		"203.0.113.9/32": "removed from file",
		"2001:db9::/32":  "covered by allowlist union",
	}
	blocked := []config.BlockedIPEntry{
		{CIDR: "192.0.2.1/32", Description: "description changed only"},
		{CIDR: "192.0.2.8/29", Description: "fully allowlisted"},
		{CIDR: "198.51.100.0/24", Description: "new block"},
		{CIDR: "2001:db8::/32", Description: "partially allowlisted"},
		{CIDR: "2001:db9::/32", Description: "covered by allowlist union"},
		{CIDR: "198.51.100.0/24", Description: "duplicate"},
	}
	allowlist := []config.AllowlistEntry{
		{CIDR: "192.0.2.8/29"},
		{CIDR: "2001:db8::/33"},
		{CIDR: "2001:db9::/33"},
		{CIDR: "2001:db9:8000::/33"},
	}

	changes := configuredIPBlockChanges(previous, blocked, allowlist)
	wantAdded := []configuredIPBlockChange{
		{cidr: "198.51.100.0/24", description: "new block"},
		{cidr: "2001:db8::/32", description: "partially allowlisted"},
	}
	wantRemoved := []configuredIPBlockChange{
		{cidr: "192.0.2.8/29", description: "fully allowlisted"},
		{cidr: "2001:db9::/32", description: "covered by allowlist union"},
		{cidr: "203.0.113.9/32", description: "removed from file"},
	}
	if !reflect.DeepEqual(changes.added, wantAdded) {
		t.Fatalf("added blocks = %#v, want %#v", changes.added, wantAdded)
	}
	if !reflect.DeepEqual(changes.removed, wantRemoved) {
		t.Fatalf("removed blocks = %#v, want %#v", changes.removed, wantRemoved)
	}
}

func TestConfiguredIPBlockChangesIgnoreDescriptionEdits(t *testing.T) {
	previous := map[string]string{"198.51.100.7/32": "old description"}
	changes := configuredIPBlockChanges(previous, []config.BlockedIPEntry{{CIDR: "198.51.100.7/32", Description: "new description"}}, nil)
	if len(changes.added) != 0 || len(changes.removed) != 0 {
		t.Fatalf("description-only change generated block events: %#v", changes)
	}
}
