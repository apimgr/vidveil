// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"path/filepath"
	"testing"
)

func TestEnsureSchemaCreatesCanonicalSecurityThanksColumns(t *testing.T) {
	manager, err := NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	columns, err := manager.tableColumns(context.Background(), "security_thanks")
	if err != nil {
		t.Fatalf("inspect security_thanks columns: %v", err)
	}
	for _, column := range []string{"tracking_id", "credit", "visible", "severity", "disclosed_on"} {
		if !columns[column] {
			t.Errorf("security_thanks missing canonical column %q", column)
		}
	}
	if columns["handle"] {
		t.Error("security_thanks contains the unsupported handle column")
	}
}

func TestEnsureSchemaPreservesLegacySecurityThanksHandleColumn(t *testing.T) {
	manager, err := NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	if _, err := manager.db.Exec(`CREATE TABLE security_thanks (
		tracking_id VARCHAR(32) PRIMARY KEY,
		credit VARCHAR(120) NOT NULL,
		handle VARCHAR(120),
		severity VARCHAR(16) NOT NULL,
		disclosed_on DATE NOT NULL
	)`); err != nil {
		t.Fatalf("create legacy security_thanks: %v", err)
	}
	if _, err := manager.db.Exec(`INSERT INTO security_thanks (tracking_id, credit, handle, severity, disclosed_on) VALUES ('legacy', 'researcher-handle', 'researcher-handle', 'high', '2026-12-01')`); err != nil {
		t.Fatalf("insert legacy security_thanks row: %v", err)
	}
	if err := manager.EnsureSchema(); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	columns, err := manager.tableColumns(context.Background(), "security_thanks")
	if err != nil {
		t.Fatalf("inspect legacy security_thanks columns: %v", err)
	}
	if !columns["handle"] || !columns["visible"] {
		t.Fatalf("legacy security_thanks columns = %#v, want preserved handle and added visible", columns)
	}
	var credit string
	if err := manager.db.QueryRow(`SELECT credit FROM security_thanks WHERE tracking_id = 'legacy'`).Scan(&credit); err != nil {
		t.Fatalf("read preserved security_thanks row: %v", err)
	}
	if credit != "researcher-handle" {
		t.Fatalf("legacy credit = %q, want preserved handle value in credit", credit)
	}
}
