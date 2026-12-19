// SPDX-License-Identifier: MIT
// AI.md PART 11: Security Reports — Coordinated Disclosure Pipeline
// Tracking-metadata store for the security_reports table. The report body
// is encrypted at rest and plaintext is never persisted; there is no admin
// web UI/API for this table (AI.md PART 11 "Security Administration") —
// status/comments are set by out-of-band maintainer tooling.
package secreport

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/apimgr/vidveil/src/common/dbstore"
)

// Status values for security_reports.status, per AI.md PART 11 "Public
// Pages" researcher status page states.
const (
	StatusReceived  = "received"
	StatusTriaged   = "triaged"
	StatusConfirmed = "confirmed"
	StatusPatching  = "patching"
	StatusDisclosed = "disclosed"
	StatusWontFix   = "wont_fix"
)

// reportTokenGrace is how long a one-shot report status token remains valid
// after the report is closed (AI.md PART 11: "expires after the report is
// closed for 30 days").
const reportTokenGrace = 30 * 24 * time.Hour

var rotationMu sync.RWMutex
var cveIDPattern = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)

// ValidateCVEID validates the public CVE identifier accepted by maintainer updates.
func ValidateCVEID(value string) bool {
	return cveIDPattern.MatchString(strings.ToUpper(strings.TrimSpace(value)))
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// LockKeyRotation pauses report submissions until the key rotation commit and
// staged-file install finish. The returned function releases the lock.
func LockKeyRotation() func() {
	rotationMu.Lock()
	return rotationMu.Unlock
}

// Input carries the security-mode contact form fields for a new report.
type Input struct {
	IDWindow  int64
	Severity  string
	Component string
	// Body contains only vulnerability details. Contact details are encrypted
	// independently in contact_enc.
	Body                     []byte
	ResearcherEmail          string
	ResearcherLanguage       string
	ResearcherGPGFingerprint string
	CVERequested             bool
	DisclosureWindowDays     int
	CreditPreference         string
	CreditName               string
	AppVersion               string
	CommitHash               string
}

// ContactDetails contains the sensitive researcher contact data. It is stored
// only as AES-256-GCM ciphertext in security_reports.contact_enc.
type ContactDetails struct {
	Email         string `json:"email,omitempty"`
	ResearcherKey string `json:"researcher_key,omitempty"`
	Language      string `json:"-"`
}

// ThanksEntry is the public, contact-free hall-of-fame row.
type ThanksEntry struct {
	Credit      string `json:"credit"`
	Severity    string `json:"severity"`
	DisclosedOn string `json:"date"`
}

// ReportSummary is safe for operator list output and contains no report or
// contact content.
type ReportSummary struct {
	TrackingID string
	Status     string
	Severity   string
	Component  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ReportDetails contains only metadata and the researcher's non-sensitive
// status comment. It never includes report body or contact ciphertext.
type ReportDetails struct {
	ReportSummary
	ResearcherComment string
	DisclosureDate    sql.NullTime
}

// UpdateInput describes an operator-authenticated maintenance update.
type UpdateInput struct {
	Status         *string
	Comment        *string
	DisclosureDate *time.Time
	Severity       *string
	CVEID          *string
}

// UpdateResult contains the old and new public status for audit logging.
type UpdateResult struct {
	OldStatus   string
	NewStatus   string
	CVEID       string
	CVEAssigned bool
}

// Submission is returned to the caller after a report is stored: the
// tracking id (safe to return/email) and the one-shot report token
// (returned ONLY here and in the researcher acknowledgment email; only its
// SHA-256 hash is persisted).
type Submission struct {
	TrackingID    string
	ReportToken   string
	EncryptedBody []byte
	BodyAlgorithm EncryptionMethod
}

// Store exposes the read-only query handle and transaction-scoped writer.
type Store interface {
	Read(context.Context, func(context.Context, dbstore.Reader) error) error
	Write(context.Context, func(*sql.Tx) error) error
}

func readReportRow(ctx context.Context, db Store, query string, args []any, dest ...any) error {
	return db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		return readDB.QueryRowContext(readCtx, query, args...).Scan(dest...)
	})
}

// CreateReport encrypts in.Body at rest and inserts a new security_reports
// row. Per AI.md PART 11 step 7, this function does not log report content;
// callers are responsible for the security.log security.report_received
// entry (tracking_id, severity, sanitized component — no PII/content).
func CreateReport(ctx context.Context, db Store, configDir, encryptionKeyHex string, in Input) (*Submission, error) {
	rotationMu.RLock()
	defer rotationMu.RUnlock()
	prepared, err := prepareReportSubmission(configDir, encryptionKeyHex, in)
	if err != nil {
		return nil, err
	}
	if err := insertSecurityReport(ctx, db, encryptionKeyHex, in, prepared); err != nil {
		return nil, err
	}
	return &Submission{
		TrackingID:    prepared.trackingID,
		ReportToken:   prepared.reportToken,
		EncryptedBody: append([]byte(nil), prepared.encryptedBody...),
		BodyAlgorithm: prepared.bodyAlgorithm,
	}, nil
}

type preparedReportSubmission struct {
	trackingID         string
	reportToken        string
	tokenHash          string
	severity           string
	component          string
	contactEnc         []byte
	researcherLanguage string
	creditPreference   string
	creditName         any
	encryptedBody      []byte
	bodyAlgorithm      EncryptionMethod
}

func prepareReportSubmission(configDir, encryptionKeyHex string, in Input) (*preparedReportSubmission, error) {
	if err := validateReportSubmission(in); err != nil {
		return nil, err
	}
	creditPref, creditName, err := normalizeCredit(in.CreditPreference, in.CreditName)
	if err != nil {
		return nil, err
	}
	trackingID, err := newTrackingID()
	if err != nil {
		return nil, fmt.Errorf("generate tracking id: %w", err)
	}
	reportToken, tokenHash, err := newReportToken()
	if err != nil {
		return nil, fmt.Errorf("generate report token: %w", err)
	}
	contact, err := json.Marshal(ContactDetails{Email: in.ResearcherEmail, ResearcherKey: in.ResearcherGPGFingerprint})
	if err != nil {
		return nil, fmt.Errorf("encode researcher contact details: %w", err)
	}
	contactEnc, err := EncryptAESGCM(encryptionKeyHex, contact)
	if err != nil {
		return nil, fmt.Errorf("encrypt researcher contact details: %w", err)
	}
	researcherLanguage := strings.TrimSpace(in.ResearcherLanguage)
	if researcherLanguage == "" {
		researcherLanguage = "en"
	}
	encryptedBody, method, err := EncryptReportBody(configDir, encryptionKeyHex, in.Body)
	if err != nil {
		return nil, fmt.Errorf("encrypt report body: %w", err)
	}
	return &preparedReportSubmission{
		trackingID:         trackingID,
		reportToken:        reportToken,
		tokenHash:          tokenHash,
		severity:           strings.ToLower(in.Severity),
		component:          strings.TrimSpace(in.Component),
		contactEnc:         contactEnc,
		researcherLanguage: researcherLanguage,
		creditPreference:   creditPref,
		creditName:         creditName,
		encryptedBody:      encryptedBody,
		bodyAlgorithm:      method,
	}, nil
}

func validateReportSubmission(in Input) error {
	if in.IDWindow == 0 {
		return fmt.Errorf("missing validated security-id window")
	}
	if !validSeverity(in.Severity) {
		return fmt.Errorf("invalid report severity")
	}
	if strings.TrimSpace(in.Component) == "" || len(in.Component) > 255 || len(in.Body) == 0 {
		return fmt.Errorf("invalid report component or body")
	}
	return nil
}

func insertSecurityReport(ctx context.Context, db Store, encryptionKeyHex string, in Input, prepared *preparedReportSubmission) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		// Hold the key marker lock while encrypting so a key rotation cannot miss this row.
		if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET updated_at = updated_at WHERE tracking_id = ?`, prepared.trackingID); err != nil {
			return fmt.Errorf("lock security report submission: %w", err)
		}
		if err := ValidateCurrentEncryptionKey(ctx, tx, encryptionKeyHex); err != nil {
			return fmt.Errorf("reject security report with stale encryption key: %w", err)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO security_reports (tracking_id, id_window, severity, component, status, body_enc, body_alg, contact_enc, researcher_language, credit_pref, credit_name, cve_requested, token_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, prepared.trackingID, in.IDWindow, prepared.severity, prepared.component, StatusReceived, prepared.encryptedBody, string(prepared.bodyAlgorithm), prepared.contactEnc, prepared.researcherLanguage, prepared.creditPreference, prepared.creditName, boolToInt(in.CVERequested), prepared.tokenHash)
		if err != nil {
			return fmt.Errorf("insert security report: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("submit security report: %w", err)
	}
	return nil
}

// SecurityReportStatus is the researcher-facing view of a report, per AI.md PART 11
// "/server/security/report/{tracking_id}".
type SecurityReportStatus struct {
	TrackingID             string
	Status                 string
	MaintainerComments     string
	ExpectedDisclosureDate sql.NullTime
	CreatedAt              time.Time
}

// GetReportStatus validates the one-shot token (constant-time, hashed
// comparison) and returns the researcher-facing status. The token is
// single-use-per-day: repeat lookups on the same calendar date are allowed,
// but the "last used" date is recorded so a distinct researcher UI/tool can
// rate-limit; the token itself always expires 30 days after closed_at.
func GetReportStatus(ctx context.Context, db Store, trackingID, token string) (*SecurityReportStatus, error) {
	var statusResult *SecurityReportStatus
	err := db.Write(ctx, func(tx *sql.Tx) error {
		var status, tokenHash string
		var maintainerComments sql.NullString
		var createdAt time.Time
		var closedAt sql.NullTime
		var expectedDisclosure sql.NullTime
		var lastUsedDate sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT status, token_hash, researcher_comment, created_at, closed_at, disclosure_date, token_last_used FROM security_reports WHERE tracking_id = ?`, trackingID).Scan(&status, &tokenHash, &maintainerComments, &createdAt, &closedAt, &expectedDisclosure, &lastUsedDate)
		if err == sql.ErrNoRows {
			return fmt.Errorf("report not found")
		}
		if err != nil {
			return fmt.Errorf("get report status: %w", err)
		}
		if !validTokenHash(tokenHash, token) {
			return fmt.Errorf("invalid report token")
		}
		if closedAt.Valid && time.Now().After(closedAt.Time.Add(reportTokenGrace)) {
			return fmt.Errorf("report token expired")
		}
		usedDate := time.Now().UTC().Format("2006-01-02")
		if lastUsedDate.Valid && lastUsedDate.String == usedDate {
			return fmt.Errorf("report token already used today")
		}
		result, err := tx.ExecContext(ctx, `UPDATE security_reports SET token_last_used = ? WHERE tracking_id = ? AND (token_last_used IS NULL OR token_last_used <> ?)`, usedDate, trackingID, usedDate)
		if err != nil {
			return fmt.Errorf("record report status token use: %w", err)
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("check report status token use: %w", err)
		}
		if updated != 1 {
			return fmt.Errorf("report token already used today")
		}
		statusResult = &SecurityReportStatus{TrackingID: trackingID, Status: status, MaintainerComments: maintainerComments.String, ExpectedDisclosureDate: expectedDisclosure, CreatedAt: createdAt}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return statusResult, nil
}

// ListThanks returns the public hall-of-fame entries newest first. The table
// deliberately contains no contact data and is never affected by report cleanup.
func ListThanks(ctx context.Context, db Store) ([]ThanksEntry, error) {
	entries := make([]ThanksEntry, 0)
	err := db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		rows, err := readDB.QueryContext(readCtx, `SELECT credit, severity, disclosed_on FROM security_thanks WHERE visible = TRUE ORDER BY disclosed_on DESC, tracking_id DESC`)
		if err != nil {
			return fmt.Errorf("query security thanks: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var entry ThanksEntry
			var disclosedOn sql.NullTime
			if err := rows.Scan(&entry.Credit, &entry.Severity, &disclosedOn); err != nil {
				return fmt.Errorf("scan security thanks entry: %w", err)
			}
			if disclosedOn.Valid {
				entry.DisclosedOn = disclosedOn.Time.UTC().Format("2006-01-02")
			}
			entries = append(entries, entry)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read security thanks: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// ListReports returns report metadata only. Encrypted bodies and contact
// ciphertext are never selected by this maintenance listing.
func ListReports(ctx context.Context, db Store, status string) ([]ReportSummary, error) {
	query := `SELECT tracking_id, status, severity, component, created_at, updated_at FROM security_reports`
	args := []any{}
	if status != "" {
		if !validStatus(status) {
			return nil, fmt.Errorf("invalid security report status %q", status)
		}
		query += ` WHERE status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC, tracking_id`
	reports := make([]ReportSummary, 0)
	err := db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		rows, err := readDB.QueryContext(readCtx, query, args...)
		if err != nil {
			return fmt.Errorf("query security reports: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var report ReportSummary
			if err := rows.Scan(&report.TrackingID, &report.Status, &report.Severity, &report.Component, &report.CreatedAt, &report.UpdatedAt); err != nil {
				return fmt.Errorf("scan security report summary: %w", err)
			}
			reports = append(reports, report)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read security reports: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return reports, nil
}

// GetReportDetails returns operator-visible metadata and the researcher
// comment, never report content or private contact details.
func GetReportDetails(ctx context.Context, db Store, trackingID string) (*ReportDetails, error) {
	var report ReportDetails
	err := readReportRow(ctx, db, `
		SELECT tracking_id, status, severity, component, created_at, updated_at,
		       researcher_comment, disclosure_date
		FROM security_reports WHERE tracking_id = ?`, []any{trackingID},
		&report.TrackingID, &report.Status, &report.Severity, &report.Component,
		&report.CreatedAt, &report.UpdatedAt, &report.ResearcherComment, &report.DisclosureDate)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("security report %q not found", trackingID)
		}
		return nil, fmt.Errorf("get security report metadata: %w", err)
	}
	return &report, nil
}

// EncryptedBody returns the original stored ciphertext and algorithm label for
// an encrypted notification export. It never decrypts report content.
func EncryptedBody(ctx context.Context, db Store, trackingID string) ([]byte, EncryptionMethod, error) {
	return EncryptedBodyWithKeys(ctx, db, trackingID, "", "")
}

// EncryptedBodyWithKeys opportunistically migrates an AES ciphertext still
// encrypted by the grace-period key, then returns only encrypted bytes.
func EncryptedBodyWithKeys(ctx context.Context, db Store, trackingID, currentKey, previousKey string) ([]byte, EncryptionMethod, error) {
	var body []byte
	var method string
	if err := readReportRow(ctx, db, `SELECT body_enc, body_alg FROM security_reports WHERE tracking_id = ?`, []any{trackingID}, &body, &method); err != nil {
		if err == sql.ErrNoRows {
			return nil, "", fmt.Errorf("security report %q not found", trackingID)
		}
		return nil, "", fmt.Errorf("read encrypted security report: %w", err)
	}
	if method != string(EncryptionMethodPGP) && method != string(EncryptionMethodAES) {
		return nil, "", fmt.Errorf("unsupported report body algorithm %q", method)
	}
	originalBody := append([]byte(nil), body...)
	if method == string(EncryptionMethodAES) && currentKey != "" {
		_, err := DecryptAESGCM(currentKey, body)
		if err != nil {
			if previousKey == "" {
				return nil, "", fmt.Errorf("decrypt security report %s with current key: %w", trackingID, err)
			}
			plain, err := DecryptAESGCM(previousKey, body)
			if err != nil {
				return nil, "", fmt.Errorf("decrypt security report %s with current or previous key: %w", trackingID, err)
			}
			body, err = EncryptAESGCM(currentKey, plain)
			if err != nil {
				return nil, "", err
			}
			if err := db.Write(ctx, func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET updated_at = updated_at WHERE tracking_id = ?`, trackingID); err != nil {
					return fmt.Errorf("lock security report body rewrite: %w", err)
				}
				if err := ValidateCurrentEncryptionKey(ctx, tx, currentKey); err != nil {
					return fmt.Errorf("reject security report body rewrite with stale key: %w", err)
				}
				if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET body_enc = ?, updated_at = CURRENT_TIMESTAMP WHERE tracking_id = ? AND body_enc = ?`, body, trackingID, originalBody); err != nil {
					return fmt.Errorf("store reencrypted security report %s: %w", trackingID, err)
				}
				return nil
			}); err != nil {
				return nil, "", err
			}
		}
	}
	return body, EncryptionMethod(method), nil
}

// GetContact decrypts only the contact envelope needed for a researcher status
// notice. It never decrypts or returns the vulnerability report body.
func GetContact(ctx context.Context, db Store, trackingID, encryptionKeyHex string) (*ContactDetails, error) {
	return GetContactWithPrevious(ctx, db, trackingID, encryptionKeyHex, "")
}

// GetContactWithPrevious tries the current key first, then the optional grace
// key. A successful fallback is immediately rewritten under the current key.
func GetContactWithPrevious(ctx context.Context, db Store, trackingID, encryptionKeyHex, previousKeyHex string) (*ContactDetails, error) {
	var encrypted []byte
	var language string
	if err := readReportRow(ctx, db, `SELECT contact_enc, researcher_language FROM security_reports WHERE tracking_id = ?`, []any{trackingID}, &encrypted, &language); err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("security report %q not found", trackingID)
		}
		return nil, fmt.Errorf("read encrypted security contact: %w", err)
	}
	if len(encrypted) == 0 {
		return nil, fmt.Errorf("security report %q has no contact details", trackingID)
	}
	plain, err := DecryptAESGCM(encryptionKeyHex, encrypted)
	if err != nil && previousKeyHex != "" {
		plain, err = DecryptAESGCM(previousKeyHex, encrypted)
		if err == nil {
			rewritten, encErr := EncryptAESGCM(encryptionKeyHex, plain)
			if encErr != nil {
				return nil, fmt.Errorf("reencrypt security contact: %w", encErr)
			}
			txErr := db.Write(ctx, func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET updated_at = updated_at WHERE tracking_id = ?`, trackingID); err != nil {
					return fmt.Errorf("lock security contact rewrite: %w", err)
				}
				if err := ValidateCurrentEncryptionKey(ctx, tx, encryptionKeyHex); err != nil {
					return fmt.Errorf("reject security contact rewrite with stale key: %w", err)
				}
				if _, err := tx.ExecContext(ctx, `UPDATE security_reports SET contact_enc = ?, updated_at = CURRENT_TIMESTAMP WHERE tracking_id = ? AND contact_enc = ?`, rewritten, trackingID, encrypted); err != nil {
					return fmt.Errorf("store reencrypted security contact: %w", err)
				}
				return nil
			})
			if txErr != nil {
				return nil, txErr
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("decrypt security contact: %w", err)
	}
	var contact ContactDetails
	if err := json.Unmarshal(plain, &contact); err != nil {
		return nil, fmt.Errorf("decode security contact: %w", err)
	}
	contact.Language = language
	return &contact, nil
}

// UpdateReport applies a forward-only operator update and writes the public
// hall-of-fame row atomically with a first transition to disclosed.
func UpdateReport(ctx context.Context, db Store, trackingID string, update UpdateInput, now time.Time) (*UpdateResult, error) {
	var result *UpdateResult
	err := db.Write(ctx, func(tx *sql.Tx) error {
		state, err := readReportUpdateState(ctx, tx, trackingID, update)
		if err != nil {
			return err
		}
		values, err := normalizeReportUpdate(state, update, now)
		if err != nil {
			return err
		}
		if err := writeReportUpdate(ctx, tx, trackingID, state, values, now); err != nil {
			return err
		}
		result = &UpdateResult{OldStatus: state.status, NewStatus: values.status, CVEID: values.cveID, CVEAssigned: values.cveID != "" && values.cveID != state.previousCVE.String}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update security report: %w", err)
	}
	return result, nil
}

type reportUpdateState struct {
	status      string
	severity    string
	creditPref  string
	creditName  sql.NullString
	previousCVE sql.NullString
	comment     string
	disclosure  sql.NullTime
}

type reportUpdateValues struct {
	status         string
	severity       string
	cveID          string
	comment        string
	disclosureDate any
	closedAt       any
}

func readReportUpdateState(ctx context.Context, tx *sql.Tx, trackingID string, update UpdateInput) (reportUpdateState, error) {
	var state reportUpdateState
	err := tx.QueryRowContext(ctx, `SELECT status, severity, credit_pref, credit_name, cve_id, researcher_comment, disclosure_date FROM security_reports WHERE tracking_id = ?`, trackingID).
		Scan(&state.status, &state.severity, &state.creditPref, &state.creditName, &state.previousCVE, &state.comment, &state.disclosure)
	if err != nil {
		if err == sql.ErrNoRows {
			return state, fmt.Errorf("security report %q not found", trackingID)
		}
		return state, fmt.Errorf("read security report for update: %w", err)
	}
	if update.Comment != nil {
		state.comment = strings.TrimSpace(*update.Comment)
		if len(state.comment) > 2000 {
			return state, fmt.Errorf("researcher comment exceeds 2000 characters")
		}
	}
	return state, nil
}

func normalizeReportUpdate(state reportUpdateState, update UpdateInput, now time.Time) (reportUpdateValues, error) {
	values := reportUpdateValues{status: state.status, severity: state.severity, cveID: state.previousCVE.String, comment: state.comment}
	if update.Status != nil {
		values.status = strings.ToLower(strings.TrimSpace(*update.Status))
		if !validStatus(values.status) || !statusMayAdvance(state.status, values.status) {
			return values, fmt.Errorf("security report status cannot move from %q to %q", state.status, values.status)
		}
	}
	if update.Severity != nil {
		values.severity = strings.ToLower(strings.TrimSpace(*update.Severity))
		if !validSeverity(values.severity) {
			return values, fmt.Errorf("invalid security report severity")
		}
	}
	if update.CVEID != nil {
		values.cveID = strings.ToUpper(strings.TrimSpace(*update.CVEID))
		if !cveIDPattern.MatchString(values.cveID) {
			return values, fmt.Errorf("invalid CVE identifier")
		}
	}
	if update.DisclosureDate != nil {
		values.disclosureDate = update.DisclosureDate.UTC().Format("2006-01-02")
	} else if state.disclosure.Valid {
		values.disclosureDate = state.disclosure.Time.UTC().Format("2006-01-02")
	}
	if values.status == StatusDisclosed || values.status == StatusWontFix {
		values.closedAt = now.UTC()
	}
	return values, nil
}

func writeReportUpdate(ctx context.Context, tx *sql.Tx, trackingID string, state reportUpdateState, values reportUpdateValues, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE security_reports SET status = ?, severity = ?, researcher_comment = ?, disclosure_date = ?, cve_id = ?, closed_at = COALESCE(closed_at, ?), updated_at = ? WHERE tracking_id = ?`,
		values.status, values.severity, values.comment, values.disclosureDate, nullableString(values.cveID), values.closedAt, now.UTC(), trackingID)
	if err != nil {
		return fmt.Errorf("update security report: %w", err)
	}
	if state.status != StatusDisclosed && values.status == StatusDisclosed && state.creditPref != "no" {
		return addReportThanks(ctx, tx, trackingID, state, values.severity, now)
	}
	return nil
}

func addReportThanks(ctx context.Context, tx *sql.Tx, trackingID string, state reportUpdateState, severity string, now time.Time) error {
	credit := state.creditName.String
	switch state.creditPref {
	case "anon":
		var anonymousCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM security_thanks WHERE credit LIKE 'Anonymous Researcher #%'`).Scan(&anonymousCount); err != nil {
			return fmt.Errorf("count anonymous security thanks entries: %w", err)
		}
		credit = fmt.Sprintf("Anonymous Researcher #%d", anonymousCount+1)
	case "name", "handle":
		if !state.creditName.Valid || strings.TrimSpace(credit) == "" {
			return fmt.Errorf("security report credit name is missing")
		}
	default:
		return fmt.Errorf("invalid security report credit preference %q", state.creditPref)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO security_thanks (tracking_id, credit, severity, disclosed_on) VALUES (?, ?, ?, ?)`, trackingID, credit, severity, now.UTC().Format("2006-01-02")); err != nil {
		return fmt.Errorf("add security thanks entry: %w", err)
	}
	return nil
}

// CleanupClosedReports deletes only reports whose closed_at has passed the
// configured retention interval. security_thanks is intentionally retained.
func CleanupClosedReports(ctx context.Context, db Store, retentionDays int, now time.Time) (int64, error) {
	if retentionDays <= 0 {
		retentionDays = 365
	}
	cutoff := now.UTC().AddDate(0, 0, -retentionDays)
	const batchSize = 500
	var total int64
	for {
		var batchCount int64
		err := db.Write(ctx, func(tx *sql.Tx) error {
			batchCount = 0
			result, err := tx.ExecContext(ctx, `DELETE FROM security_reports WHERE tracking_id IN (
				SELECT tracking_id FROM security_reports WHERE closed_at IS NOT NULL AND closed_at <= ? LIMIT ?
			)`, cutoff, batchSize)
			if err != nil {
				return fmt.Errorf("delete expired security reports: %w", err)
			}
			batchCount, err = result.RowsAffected()
			if err != nil {
				return fmt.Errorf("count deleted security reports: %w", err)
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
		total += batchCount
		if batchCount < batchSize {
			return total, nil
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-timer.C:
		}
	}
}

func statusMayAdvance(oldStatus, newStatus string) bool {
	if oldStatus == newStatus {
		return true
	}
	if oldStatus == StatusDisclosed || oldStatus == StatusWontFix {
		return false
	}
	if newStatus == StatusWontFix {
		return true
	}
	rank := map[string]int{StatusReceived: 0, StatusTriaged: 1, StatusConfirmed: 2, StatusPatching: 3, StatusDisclosed: 4}
	return rank[newStatus] > rank[oldStatus]
}

func validStatus(status string) bool {
	return status == StatusReceived || status == StatusTriaged || status == StatusConfirmed || status == StatusPatching || status == StatusDisclosed || status == StatusWontFix
}

func validSeverity(severity string) bool {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical", "high", "medium", "low", "informational":
		return true
	default:
		return false
	}
}

func normalizeCredit(preference, name string) (string, any, error) {
	name = strings.TrimSpace(name)
	switch strings.ToLower(strings.TrimSpace(preference)) {
	case "":
		return "no", nil, nil
	case "name", "real_name":
		if name == "" || utf8.RuneCountInString(name) > 100 {
			return "", nil, fmt.Errorf("invalid security report credit name")
		}
		return "name", name, nil
	case "handle":
		if name == "" || utf8.RuneCountInString(name) > 100 {
			return "", nil, fmt.Errorf("invalid security report credit handle")
		}
		return "handle", name, nil
	case "anon", "anonymous":
		return "anon", nil, nil
	case "no", "none":
		return "no", nil, nil
	default:
		return "", nil, fmt.Errorf("invalid security report credit preference")
	}
}

func validTokenHash(storedHash, suppliedToken string) bool {
	sum := sha256.Sum256([]byte(suppliedToken))
	expectedHash := sha256.Sum256([]byte(hex.EncodeToString(sum[:])))
	storedHashDigest := sha256.Sum256([]byte(storedHash))
	return subtle.ConstantTimeCompare(storedHashDigest[:], expectedHash[:]) == 1
}

func newTrackingID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "sec_" + hex.EncodeToString(b), nil
}

func newReportToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	token = hex.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(sum[:]), nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
