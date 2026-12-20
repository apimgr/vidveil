// SPDX-License-Identifier: MIT
package database

import (
	"path/filepath"
	"testing"
)

func TestEnsureSchemaBackfillsSecurityReportWindow(t *testing.T) {
	manager, err := NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()

	_, err = manager.db.Exec(`CREATE TABLE security_reports (
		tracking_id VARCHAR(32) PRIMARY KEY,
		severity VARCHAR(16) NOT NULL,
		component VARCHAR(255) NOT NULL,
		status VARCHAR(16) NOT NULL DEFAULT 'received',
		body_enc BLOB NOT NULL,
		body_alg VARCHAR(16) NOT NULL,
		contact_enc BLOB,
		researcher_language VARCHAR(255) NOT NULL DEFAULT 'en',
		credit_pref VARCHAR(8) NOT NULL DEFAULT 'no',
		credit_name VARCHAR(100),
		researcher_comment TEXT NOT NULL DEFAULT '',
		disclosure_date DATE,
		cve_requested BOOLEAN NOT NULL DEFAULT FALSE,
		cve_id VARCHAR(32),
		token_hash VARCHAR(64) NOT NULL,
		token_last_used DATE,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		closed_at TIMESTAMP
	)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.db.Exec(`INSERT INTO security_reports
		(tracking_id, severity, component, body_enc, body_alg, token_hash, created_at)
		VALUES ('sec_legacy', 'low', 'test', X'00', 'aes-256-gcm', 'token-hash', '1970-01-03 00:00:01')`)
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.EnsureSchema(); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	var window int64
	if err := manager.db.QueryRow(`SELECT id_window FROM security_reports WHERE tracking_id = 'sec_legacy'`).Scan(&window); err != nil {
		t.Fatal(err)
	}
	if window != 1 {
		t.Fatalf("security report id_window = %d, want 1", window)
	}
}

func TestEnsureSchemaRejectsUnparseableSecurityReportWindow(t *testing.T) {
	manager, err := NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()

	_, err = manager.db.Exec(`CREATE TABLE security_reports (
		tracking_id VARCHAR(32) PRIMARY KEY,
		severity VARCHAR(16) NOT NULL,
		component VARCHAR(255) NOT NULL,
		status VARCHAR(16) NOT NULL DEFAULT 'received',
		body_enc BLOB NOT NULL,
		body_alg VARCHAR(16) NOT NULL,
		contact_enc BLOB,
		researcher_language VARCHAR(255) NOT NULL DEFAULT 'en',
		credit_pref VARCHAR(8) NOT NULL DEFAULT 'no',
		credit_name VARCHAR(100),
		researcher_comment TEXT NOT NULL DEFAULT '',
		disclosure_date DATE,
		cve_requested BOOLEAN NOT NULL DEFAULT FALSE,
		cve_id VARCHAR(32),
		token_hash VARCHAR(64) NOT NULL,
		token_last_used DATE,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		closed_at TIMESTAMP
	)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.db.Exec(`INSERT INTO security_reports
		(tracking_id, severity, component, body_enc, body_alg, token_hash, created_at)
		VALUES ('sec_legacy', 'low', 'test', X'00', 'aes-256-gcm', 'token-hash', 'not-a-time')`)
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.EnsureSchema(); err == nil {
		t.Fatal("EnsureSchema accepted an unparseable security report created_at")
	}
	var columns int
	if err := manager.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('security_reports') WHERE name = 'id_window'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if columns != 1 {
		t.Fatal("phase 2 did not retain the id_window column after the phase 3 backfill failure")
	}
	var window any
	if err := manager.db.QueryRow(`SELECT id_window FROM security_reports WHERE tracking_id = 'sec_legacy'`).Scan(&window); err != nil {
		t.Fatal(err)
	}
	if window != nil {
		t.Fatalf("failed backfill wrote id_window = %v, want NULL", window)
	}
}
