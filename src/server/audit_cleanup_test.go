// SPDX-License-Identifier: MIT
package server

import (
	"context"
	"testing"
	"time"
)

func TestCleanupAuditMirrorRowsRetainsRecentEntries(t *testing.T) {
	s := newTestServer(t)
	db := s.migrationMgr.GetAppDatabase()
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	oldTimestamp := now.Add(-91 * 24 * time.Hour).Unix()
	recentTimestamp := now.Add(-89 * 24 * time.Hour).Unix()
	if _, err := db.Exec(`INSERT INTO audit_log (timestamp, category, action, success) VALUES (?, 'test', 'cleanup.old', 1)`, oldTimestamp); err != nil {
		t.Fatalf("insert old audit row: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO audit_log (timestamp, category, action, success) VALUES (?, 'test', 'cleanup.recent', 1)`, recentTimestamp); err != nil {
		t.Fatalf("insert recent audit row: %v", err)
	}

	removed, err := cleanupAuditMirrorRows(context.Background(), db, now)
	if err != nil {
		t.Fatalf("cleanupAuditMirrorRows: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d rows, want 1", removed)
	}
	var oldCount, recentCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'cleanup.old'`).Scan(&oldCount); err != nil {
		t.Fatalf("count old rows: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'cleanup.recent'`).Scan(&recentCount); err != nil {
		t.Fatalf("count recent rows: %v", err)
	}
	if oldCount != 0 || recentCount != 1 {
		t.Fatalf("old/recent counts = %d/%d, want 0/1", oldCount, recentCount)
	}
}
