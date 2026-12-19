// SPDX-License-Identifier: MIT
package secreport

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
)

type legacyReport struct {
	trackingID, status, severity, component, endpoint, summary, algorithm, email, researcherKey string
	body                                                                                        []byte
	cve, disclosed                                                                              int
	creditPref                                                                                  string
	creditName, tokenHash, lastUsed, comment                                                    sql.NullString
	disclosure, closedAt                                                                        sql.NullTime
	createdAt, updatedAt                                                                        time.Time
}

type migratedReport struct {
	trackingID, severity, component, status, algorithm string
	body, contact                                      []byte
	creditPref                                         string
	creditName, comment                                any
	disclosure, lastUsed                               any
	cve                                                int
	tokenHash                                          string
	createdAt, updatedAt                               time.Time
	closedAt                                           any
}

// AdoptLegacySchema converts the pre-PART-11 report table before server startup.
func AdoptLegacySchema(ctx context.Context, db Store, configDir, encryptionKeyHex string, installationSecret []byte) error {
	state, err := inspectLegacyReportSchema(ctx, db)
	if err != nil || state.canonical || !state.exists {
		return err
	}
	prepared, err := prepareLegacyReports(state.reports, configDir, encryptionKeyHex, installationSecret)
	if err != nil {
		return err
	}
	return replaceLegacyReportTable(ctx, db, prepared)
}

type legacySchemaState struct {
	canonical bool
	exists    bool
	reports   []legacyReport
}

func inspectLegacyReportSchema(ctx context.Context, db Store) (legacySchemaState, error) {
	var state legacySchemaState
	err := db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		var canonical, exists int
		if err := readDB.QueryRowContext(readCtx, `SELECT COUNT(*) FROM pragma_table_info('security_reports') WHERE name = 'body_enc'`).Scan(&canonical); err != nil {
			return fmt.Errorf("inspect security report schema: %w", err)
		}
		state.canonical = canonical != 0
		if state.canonical {
			return nil
		}
		if err := readDB.QueryRowContext(readCtx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='security_reports'`).Scan(&exists); err != nil {
			return fmt.Errorf("inspect legacy security report table: %w", err)
		}
		state.exists = exists != 0
		if !state.exists {
			return nil
		}
		var err error
		state.reports, err = readLegacyReports(readCtx, readDB)
		return err
	})
	return state, err
}

func readLegacyReports(ctx context.Context, readDB dbstore.Reader) ([]legacyReport, error) {
	rows, err := readDB.QueryContext(ctx, `SELECT tracking_id, status, severity, component, endpoint, summary, encrypted_body, encryption_method,
	researcher_email, researcher_gpg_fingerprint, cve_requested, credit_preference, credit_name, disclosed,
	report_token_hash, report_token_last_used_date, maintainer_comments, expected_disclosure_date,
	created_at, updated_at, closed_at FROM security_reports ORDER BY created_at, tracking_id`)
	if err != nil {
		return nil, fmt.Errorf("read legacy security reports: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var reports []legacyReport
	for rows.Next() {
		item, err := scanLegacyReport(rows)
		if err != nil {
			return nil, err
		}
		reports = append(reports, item)
	}
	return reports, rows.Err()
}

func scanLegacyReport(rows *sql.Rows) (legacyReport, error) {
	var item legacyReport
	var endpoint, email, researcherKey, creditName, lastUsed, comment sql.NullString
	var disclosure, closedAt sql.NullTime
	if err := rows.Scan(&item.trackingID, &item.status, &item.severity, &item.component, &endpoint, &item.summary, &item.body, &item.algorithm,
		&email, &researcherKey, &item.cve, &item.creditPref, &creditName, &item.disclosed, &item.tokenHash, &lastUsed, &comment,
		&disclosure, &item.createdAt, &item.updatedAt, &closedAt); err != nil {
		return legacyReport{}, fmt.Errorf("scan legacy security report: %w", err)
	}
	item.endpoint, item.email, item.researcherKey = endpoint.String, email.String, researcherKey.String
	item.creditName, item.lastUsed, item.comment = creditName, lastUsed, comment
	item.disclosure, item.closedAt = disclosure, closedAt
	return item, nil
}

func prepareLegacyReports(reports []legacyReport, configDir, encryptionKeyHex string, installationSecret []byte) ([]migratedReport, error) {
	prepared := make([]migratedReport, 0, len(reports))
	for _, item := range reports {
		converted, err := prepareLegacyReport(item, configDir, encryptionKeyHex, installationSecret)
		if err != nil {
			return nil, err
		}
		prepared = append(prepared, converted)
	}
	return prepared, nil
}

func prepareLegacyReport(item legacyReport, configDir, encryptionKeyHex string, installationSecret []byte) (migratedReport, error) {
	plain, err := DecryptReportBody(configDir, installationSecret, encryptionKeyHex, EncryptionMethod(item.algorithm), item.body)
	if err != nil {
		return migratedReport{}, fmt.Errorf("decrypt legacy report %s: %w", item.trackingID, err)
	}
	body, algorithm, err := encryptLegacyReportBody(configDir, encryptionKeyHex, item, plain)
	if err != nil {
		return migratedReport{}, err
	}
	contactData, err := json.Marshal(ContactDetails{Email: item.email, ResearcherKey: item.researcherKey})
	if err != nil {
		return migratedReport{}, err
	}
	contact, err := EncryptAESGCM(encryptionKeyHex, contactData)
	if err != nil {
		return migratedReport{}, fmt.Errorf("encrypt legacy report contact %s: %w", item.trackingID, err)
	}
	return migratedReportFor(item, body, algorithm, contact), nil
}

func encryptLegacyReportBody(configDir, encryptionKeyHex string, item legacyReport, plain []byte) ([]byte, EncryptionMethod, error) {
	parts := make([]string, 0, 3)
	if item.endpoint != "" {
		parts = append(parts, "Endpoint: "+item.endpoint)
	}
	if item.summary != "" {
		parts = append(parts, "Summary: "+item.summary)
	}
	parts = append(parts, string(plain))
	body, algorithm, err := EncryptReportBody(configDir, encryptionKeyHex, []byte(strings.Join(parts, "\n\n")))
	if err != nil {
		return nil, "", fmt.Errorf("reencrypt legacy report %s: %w", item.trackingID, err)
	}
	return body, algorithm, nil
}

func migratedReportFor(item legacyReport, body []byte, algorithm EncryptionMethod, contact []byte) migratedReport {
	pref, name, err := normalizeCredit(item.creditPref, item.creditName.String)
	if err != nil {
		pref, name = "no", nil
	}
	status := item.status
	if !validStatus(status) {
		status = StatusReceived
	}
	if item.disclosed != 0 {
		status = StatusDisclosed
	}
	return migratedReport{
		trackingID: item.trackingID, severity: strings.ToLower(item.severity), component: item.component,
		status: status, algorithm: string(algorithm), body: body, contact: contact, creditPref: pref,
		creditName: name, comment: item.comment.String, disclosure: legacyDisclosure(item), cve: item.cve,
		tokenHash: legacyTokenHash(item), lastUsed: item.lastUsed.String, createdAt: item.createdAt,
		updatedAt: item.updatedAt, closedAt: legacyClosedAt(item, status),
	}
}

func legacyDisclosure(item legacyReport) any {
	if item.disclosure.Valid {
		return item.disclosure.Time.UTC().Format("2006-01-02")
	}
	return nil
}

func legacyTokenHash(item legacyReport) string {
	if item.tokenHash.Valid && item.tokenHash.String != "" {
		return item.tokenHash.String
	}
	return strings.Repeat("0", 64)
}

func legacyClosedAt(item legacyReport, status string) any {
	if item.closedAt.Valid {
		return item.closedAt.Time.UTC()
	}
	if status == StatusDisclosed || status == StatusWontFix {
		return item.updatedAt.UTC()
	}
	return nil
}

func replaceLegacyReportTable(ctx context.Context, db Store, reports []migratedReport) error {
	return db.Write(ctx, func(tx *sql.Tx) error {
		if err := renameLegacyReportTable(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS idx_security_reports_status`); err != nil {
			return fmt.Errorf("replace legacy security report index: %w", err)
		}
		if err := createCanonicalReportTables(ctx, tx); err != nil {
			return err
		}
		for _, report := range reports {
			if err := insertMigratedReport(ctx, tx, report); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE security_reports_legacy`); err != nil {
			return fmt.Errorf("remove legacy security report table: %w", err)
		}
		return nil
	})
}

func renameLegacyReportTable(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `ALTER TABLE security_reports RENAME TO security_reports_legacy`); err != nil {
		return fmt.Errorf("preserve legacy security report table: %w", err)
	}
	return nil
}

func createCanonicalReportTables(ctx context.Context, tx *sql.Tx) error {
	for _, ddl := range []string{
		`CREATE TABLE security_reports (tracking_id VARCHAR(32) PRIMARY KEY, id_window BIGINT NOT NULL, severity VARCHAR(16) NOT NULL, component VARCHAR(255) NOT NULL, status VARCHAR(16) NOT NULL DEFAULT 'received', body_enc BLOB NOT NULL, body_alg VARCHAR(16) NOT NULL, contact_enc BLOB, researcher_language VARCHAR(255) NOT NULL DEFAULT 'en', credit_pref VARCHAR(8) NOT NULL DEFAULT 'no', credit_name VARCHAR(100), researcher_comment TEXT NOT NULL DEFAULT '', disclosure_date DATE, cve_requested BOOLEAN NOT NULL DEFAULT FALSE, cve_id VARCHAR(32), token_hash VARCHAR(64) NOT NULL, token_last_used DATE, created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, closed_at TIMESTAMP)`,
		`CREATE INDEX idx_security_reports_status ON security_reports(status, created_at)`,
		`CREATE TABLE IF NOT EXISTS security_thanks (tracking_id VARCHAR(32) PRIMARY KEY, credit VARCHAR(120) NOT NULL, visible BOOLEAN NOT NULL DEFAULT TRUE, severity VARCHAR(16) NOT NULL, disclosed_on DATE NOT NULL)`,
	} {
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("create canonical security report schema: %w", err)
		}
	}
	return nil
}

func insertMigratedReport(ctx context.Context, tx *sql.Tx, item migratedReport) error {
	window := windowIndex(item.createdAt.UTC())
	_, err := tx.ExecContext(ctx, `INSERT INTO security_reports (tracking_id,id_window,severity,component,status,body_enc,body_alg,contact_enc,credit_pref,credit_name,researcher_comment,disclosure_date,cve_requested,token_hash,token_last_used,created_at,updated_at,closed_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		item.trackingID, window, item.severity, item.component, item.status, item.body, item.algorithm, item.contact, item.creditPref, item.creditName,
		item.comment, item.disclosure, item.cve, item.tokenHash, item.lastUsed, item.createdAt, item.updatedAt, item.closedAt)
	if err != nil {
		return fmt.Errorf("copy legacy security report %s: %w", item.trackingID, err)
	}
	if item.status == StatusDisclosed && item.creditPref != "no" {
		return insertLegacyThanks(ctx, tx, item)
	}
	return nil
}

func insertLegacyThanks(ctx context.Context, tx *sql.Tx, item migratedReport) error {
	credit := ""
	if item.creditPref == "anon" {
		var anonymousCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM security_thanks WHERE credit LIKE 'Anonymous Researcher #%'`).Scan(&anonymousCount); err != nil {
			return err
		}
		credit = fmt.Sprintf("Anonymous Researcher #%d", anonymousCount+1)
	} else if name, ok := item.creditName.(string); ok {
		credit = name
	}
	if credit == "" {
		return nil
	}
	disclosedOn := item.updatedAt.UTC().Format("2006-01-02")
	if closedAt, ok := item.closedAt.(time.Time); ok {
		disclosedOn = closedAt.UTC().Format("2006-01-02")
	}
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO security_thanks (tracking_id,credit,severity,disclosed_on) VALUES (?,?,?,?)`, item.trackingID, credit, item.severity, disclosedOn)
	return err
}
