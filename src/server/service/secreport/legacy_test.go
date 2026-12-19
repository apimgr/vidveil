// SPDX-License-Identifier: MIT
package secreport

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestAdoptLegacySchemaPreservesEncryptedReportData(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE security_reports (
		tracking_id TEXT PRIMARY KEY,
		status TEXT NOT NULL,
		severity TEXT NOT NULL,
		component TEXT NOT NULL,
		endpoint TEXT,
		summary TEXT NOT NULL,
		encrypted_body BLOB NOT NULL,
		encryption_method TEXT NOT NULL,
		researcher_email TEXT,
		researcher_gpg_fingerprint TEXT,
		cve_requested INTEGER NOT NULL DEFAULT 0,
		credit_preference TEXT NOT NULL DEFAULT 'no',
		credit_name TEXT NOT NULL DEFAULT '',
		disclosed INTEGER NOT NULL DEFAULT 0,
		report_token_hash TEXT,
		report_token_last_used_date TEXT,
		maintainer_comments TEXT,
		expected_disclosure_date TEXT,
		created_at TIMESTAMP NOT NULL,
		updated_at TIMESTAMP NOT NULL,
		closed_at TIMESTAMP
	)`)
	if err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	key := strings.Repeat("01", 32)
	legacyBody, err := EncryptAESGCM(key, []byte("legacy report body"))
	if err != nil {
		t.Fatalf("encrypt legacy body: %v", err)
	}
	created := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	_, err = db.Exec(`INSERT INTO security_reports (
		tracking_id,status,severity,component,endpoint,summary,encrypted_body,encryption_method,
		researcher_email,researcher_gpg_fingerprint,cve_requested,credit_preference,credit_name,
		disclosed,report_token_hash,maintainer_comments,created_at,updated_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		"sec_1234567890abcdef", StatusReceived, "high", "search", "https://example.test", "legacy summary",
		legacyBody, string(EncryptionMethodAES), "researcher@example.test", "", 0, "no", "", 0,
		strings.Repeat("0", 64), "operator comment", created, created)
	if err != nil {
		t.Fatalf("insert legacy report: %v", err)
	}

	if err := AdoptLegacySchema(context.Background(), reportTestStore(db), t.TempDir(), key, nil); err != nil {
		t.Fatalf("adopt legacy table: %v", err)
	}
	var canonical, legacy int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('security_reports') WHERE name = 'body_enc'`).Scan(&canonical); err != nil {
		t.Fatalf("inspect canonical table: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='security_reports_legacy'`).Scan(&legacy); err != nil {
		t.Fatalf("inspect legacy table: %v", err)
	}
	if canonical != 1 || legacy != 0 {
		t.Fatalf("adoption result: canonical body_enc=%d, legacy table=%d; want 1, 0", canonical, legacy)
	}
	var body, contact []byte
	var bodyAlgorithm string
	var idWindow int64
	if err := db.QueryRow(`SELECT id_window,body_enc,body_alg,contact_enc FROM security_reports WHERE tracking_id=?`, "sec_1234567890abcdef").Scan(&idWindow, &body, &bodyAlgorithm, &contact); err != nil {
		t.Fatalf("read adopted report: %v", err)
	}
	if want := created.Unix() / windowSeconds; idWindow != want {
		t.Fatalf("id_window=%d, want %d", idWindow, want)
	}
	plaintext, err := DecryptAESGCM(key, body)
	if err != nil {
		t.Fatalf("decrypt adopted report: %v", err)
	}
	if bodyAlgorithm != string(EncryptionMethodAES) || !bytes.Contains(plaintext, []byte("legacy report body")) || !bytes.Contains(plaintext, []byte("legacy summary")) {
		t.Fatalf("adopted body metadata/content: algorithm=%q body=%q", bodyAlgorithm, plaintext)
	}
	contactPlaintext, err := DecryptAESGCM(key, contact)
	if err != nil {
		t.Fatalf("decrypt adopted contact: %v", err)
	}
	var details ContactDetails
	if err := json.Unmarshal(contactPlaintext, &details); err != nil {
		t.Fatalf("decode adopted contact: %v", err)
	}
	if details.Email != "researcher@example.test" {
		t.Fatalf("adopted contact email=%q", details.Email)
	}
}
