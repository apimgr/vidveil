// SPDX-License-Identifier: MIT
// AI.md PART 28: Unit tests for secrets service

package secret

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"

	_ "modernc.org/sqlite"
)

func setupTestDB(t *testing.T) (*sql.DB, func()) {
	t.Helper()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}

	// Create app_secrets table
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS app_secrets (
		name TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}

	cleanup := func() {
		if err := db.Close(); err != nil {
			t.Errorf("close test database: %v", err)
		}
	}

	return db, cleanup
}

type rawDBTestStore struct{ db *sql.DB }

type countedSecretStore struct {
	Store
	writes int
}

func (s *countedSecretStore) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	s.writes++
	return s.Store.Write(ctx, fn)
}

type secretTestReader struct{ db *sql.DB }
type secretTestRow struct{ row *sql.Row }

func (r secretTestReader) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return r.db.QueryContext(ctx, query, args...)
}
func (r secretTestReader) QueryRowContext(ctx context.Context, query string, args ...any) dbstore.RowScanner {
	return secretTestRow{row: r.db.QueryRowContext(ctx, query, args...)}
}
func (r secretTestReader) PingContext(ctx context.Context) error { return r.db.PingContext(ctx) }
func (r secretTestRow) Scan(dest ...any) error                   { return r.row.Scan(dest...) }

func (s rawDBTestStore) Read(ctx context.Context, fn func(context.Context, dbstore.Reader) error) error {
	return fn(ctx, secretTestReader(s))
}

func (s rawDBTestStore) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func testStore(db *sql.DB) Store { return rawDBTestStore{db: db} }

func TestNewManager(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	m := NewManager(testStore(db))
	if m == nil {
		t.Fatal("NewManager returned nil")
	}
	if m.db != (rawDBTestStore{db: db}) {
		t.Error("Manager db not set correctly")
	}
}

func TestEnsureSecrets_CreatesAll(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	store := &countedSecretStore{Store: testStore(db)}
	m := NewManager(store)
	ctx := context.Background()

	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}
	if store.writes != 1 {
		t.Fatalf("EnsureSecrets used %d write transactions, want 1", store.writes)
	}

	// Verify all secrets exist
	for _, key := range []SecretKey{InstallationSecret, CookieSigningKey, CSRFTokenSecret} {
		secret, err := m.Get(ctx, key)
		if err != nil {
			t.Errorf("Get %s: %v", key, err)
		}
		if len(secret) != 32 {
			t.Errorf("secret %s length = %d, want 32", key, len(secret))
		}
	}
}

func TestEnsureSecrets_Idempotent(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	m := NewManager(testStore(db))
	ctx := context.Background()

	// Run twice
	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("first EnsureSecrets: %v", err)
	}

	// Get value after first run
	first, err := m.Get(ctx, InstallationSecret)
	if err != nil {
		t.Fatalf("Get after first: %v", err)
	}

	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("second EnsureSecrets: %v", err)
	}

	// Value should be same
	second, err := m.Get(ctx, InstallationSecret)
	if err != nil {
		t.Fatalf("Get after second: %v", err)
	}

	if !bytes.Equal(first, second) {
		t.Error("EnsureSecrets regenerated existing secret")
	}
}

func TestGetInstallationSecret(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	m := NewManager(testStore(db))
	ctx := context.Background()

	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}

	secret, err := m.GetInstallationSecret(ctx)
	if err != nil {
		t.Fatalf("GetInstallationSecret: %v", err)
	}
	if len(secret) != 32 {
		t.Errorf("secret length = %d, want 32", len(secret))
	}
}

func TestGet_NotFound(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	m := NewManager(testStore(db))
	ctx := context.Background()

	_, err := m.Get(ctx, "nonexistent")
	if err == nil {
		t.Error("Get nonexistent: expected error")
	}
}

func TestRotate(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	m := NewManager(testStore(db))
	ctx := context.Background()

	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}

	// Get original value
	original, err := m.Get(ctx, InstallationSecret)
	if err != nil {
		t.Fatalf("Get original: %v", err)
	}

	// Rotate
	if err := m.Rotate(ctx, InstallationSecret); err != nil {
		t.Fatalf("Rotate: %v", err)
	}

	// Get new value
	rotated, err := m.Get(ctx, InstallationSecret)
	if err != nil {
		t.Fatalf("Get rotated: %v", err)
	}

	// Should be different
	if bytes.Equal(original, rotated) {
		t.Error("Rotate did not change secret")
	}
}

func TestRotateImmediatelyInvalidatesPrevious(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	m := NewManager(testStore(db))
	ctx := context.Background()
	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}
	previous, err := m.Get(ctx, CSRFTokenSecret)
	if err != nil {
		t.Fatalf("Get CSRF secret: %v", err)
	}
	if err := m.RotateImmediately(ctx, CSRFTokenSecret); err != nil {
		t.Fatalf("RotateImmediately: %v", err)
	}
	valid, err := m.ValidateWithPrevious(ctx, CSRFTokenSecret, previous)
	if err != nil {
		t.Fatalf("ValidateWithPrevious: %v", err)
	}
	if valid {
		t.Fatal("previous CSRF secret remained valid after immediate rotation")
	}
}

func TestRetireExpiredPreviousSecrets(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	manager := NewManager(testStore(db))
	ctx := context.Background()
	if err := manager.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}
	for _, key := range []SecretKey{InstallationSecret, CookieSigningKey} {
		if err := manager.Rotate(ctx, key); err != nil {
			t.Fatalf("Rotate %s: %v", key, err)
		}
		if _, err := db.Exec(`UPDATE app_secrets SET value = ? WHERE name = ?`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), string(key)+"_previous_until"); err != nil {
			t.Fatalf("expire previous %s: %v", key, err)
		}
	}
	retired, err := RetireExpiredPreviousSecrets(ctx, testStore(db), time.Now().UTC())
	if err != nil || retired != 2 {
		t.Fatalf("RetireExpiredPreviousSecrets() = %d, %v; want 2, nil", retired, err)
	}
	var remaining int
	if err := db.QueryRow(`SELECT COUNT(*) FROM app_secrets WHERE name LIKE '%_previous%'`).Scan(&remaining); err != nil {
		t.Fatal("count previous rotation rows:", err)
	}
	if remaining != 0 {
		t.Fatalf("previous rotation rows remaining = %d, want 0", remaining)
	}
}

func TestRotateIfDue(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	m := NewManager(testStore(db))
	ctx := context.Background()
	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}
	if _, err := db.Exec(`UPDATE app_secrets SET updated_at = ? WHERE name = ?`, time.Now().Add(-181*24*time.Hour).UTC().Format(time.RFC3339Nano), string(CSRFTokenSecret)); err != nil {
		t.Fatalf("age CSRF secret: %v", err)
	}
	rotated, err := m.RotateIfDue(ctx, CSRFTokenSecret, 180*24*time.Hour)
	if err != nil || !rotated {
		t.Fatalf("RotateIfDue() = %v, %v; want true, nil", rotated, err)
	}
	rotated, err = m.RotateIfDue(ctx, CSRFTokenSecret, 180*24*time.Hour)
	if err != nil || rotated {
		t.Fatalf("RotateIfDue() after rotation = %v, %v; want false, nil", rotated, err)
	}
}

func TestRotateIfDueWithGraceRetainsPreviousAndWaitsForRetirement(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	m := NewManager(testStore(db))
	ctx := context.Background()
	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}
	if _, err := db.Exec(`UPDATE app_secrets SET updated_at = ? WHERE name = ?`, time.Now().Add(-91*24*time.Hour).UTC().Format(time.RFC3339Nano), string(CookieSigningKey)); err != nil {
		t.Fatalf("age cookie signing key: %v", err)
	}
	previous, err := m.Get(ctx, CookieSigningKey)
	if err != nil {
		t.Fatalf("get original cookie signing key: %v", err)
	}
	rotated, err := m.RotateIfDueWithGrace(ctx, CookieSigningKey, 90*24*time.Hour, 7*24*time.Hour)
	if err != nil || !rotated {
		t.Fatalf("RotateIfDueWithGrace() = %v, %v; want true, nil", rotated, err)
	}
	current, err := m.Get(ctx, CookieSigningKey)
	if err != nil || string(current) == string(previous) {
		t.Fatalf("current cookie key = %x, %v; want a new key", current, err)
	}
	valid, err := m.ValidateWithPrevious(ctx, CookieSigningKey, previous)
	if err != nil || !valid {
		t.Fatalf("previous cookie key validation = %v, %v; want true, nil", valid, err)
	}
	rotated, err = m.RotateIfDueWithGrace(ctx, CookieSigningKey, 90*24*time.Hour, 7*24*time.Hour)
	if err != nil || rotated {
		t.Fatalf("rotation with previous key retained = %v, %v; want false, nil", rotated, err)
	}
	unchanged, err := m.Get(ctx, CookieSigningKey)
	if err != nil || string(unchanged) != string(current) {
		t.Fatalf("cookie key changed while previous key remained: %v", err)
	}
}

func TestValidateWithPrevious_CurrentValue(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	m := NewManager(testStore(db))
	ctx := context.Background()

	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}

	secret, err := m.Get(ctx, InstallationSecret)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	valid, err := m.ValidateWithPrevious(ctx, InstallationSecret, secret)
	if err != nil {
		t.Fatalf("ValidateWithPrevious: %v", err)
	}
	if !valid {
		t.Error("current value should validate")
	}
}

func TestValidateWithPrevious_PreviousValue(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	m := NewManager(testStore(db))
	ctx := context.Background()

	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}

	// Get original value
	original, err := m.Get(ctx, InstallationSecret)
	if err != nil {
		t.Fatalf("Get original: %v", err)
	}

	// Rotate
	if err := m.Rotate(ctx, InstallationSecret); err != nil {
		t.Fatalf("Rotate: %v", err)
	}

	// Original should still validate (within 7-day window)
	valid, err := m.ValidateWithPrevious(ctx, InstallationSecret, original)
	if err != nil {
		t.Fatalf("ValidateWithPrevious: %v", err)
	}
	if !valid {
		t.Error("previous value should validate within window")
	}
}

func TestValidateWithPrevious_InvalidValue(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()

	m := NewManager(testStore(db))
	ctx := context.Background()

	if err := m.EnsureSecrets(ctx); err != nil {
		t.Fatalf("EnsureSecrets: %v", err)
	}

	for _, invalid := range [][]byte{make([]byte, 32), []byte("short"), make([]byte, 33)} {
		valid, err := m.ValidateWithPrevious(ctx, InstallationSecret, invalid)
		if err != nil {
			t.Fatalf("ValidateWithPrevious: %v", err)
		}
		if valid {
			t.Errorf("invalid value of length %d should not validate", len(invalid))
		}
	}
}

func TestGenerateSecretBytes(t *testing.T) {
	secretBytes, err := generateSecretBytes()
	if err != nil {
		t.Fatalf("generateSecretBytes: %v", err)
	}
	if len(secretBytes) != 32 {
		t.Errorf("length = %d, want 32", len(secretBytes))
	}

	// Generate another - should be different
	secretBytes2, err := generateSecretBytes()
	if err != nil {
		t.Fatalf("generateSecretBytes 2: %v", err)
	}
	if bytes.Equal(secretBytes, secretBytes2) {
		t.Error("two generated secrets should differ")
	}
}

func TestSecretKeyConstants(t *testing.T) {
	if InstallationSecret != "installation_secret" {
		t.Errorf("InstallationSecret = %q", InstallationSecret)
	}
	if CookieSigningKey != "cookie_signing_key" {
		t.Errorf("CookieSigningKey = %q", CookieSigningKey)
	}
	if CSRFTokenSecret != "csrf_token_secret" {
		t.Errorf("CSRFTokenSecret = %q", CSRFTokenSecret)
	}
}

func TestSecretTimestampRoundTripsSigned64BitEpochs(t *testing.T) {
	cases := []struct {
		seconds int64
		text    string
	}{
		{seconds: 2147483647, text: "2038-01-19T03:14:07Z"},
		{seconds: 2147483648, text: "2038-01-19T03:14:08Z"},
		{seconds: 2208988800, text: "2040-01-01T00:00:00Z"},
		{seconds: 253402300799, text: "9999-12-31T23:59:59Z"},
	}
	for _, test := range cases {
		formatted := time.Unix(test.seconds, 0).UTC().Format(time.RFC3339Nano)
		if formatted != test.text {
			t.Errorf("Unix epoch %d formatted as %q, want %q", test.seconds, formatted, test.text)
			continue
		}
		parsed, err := parseSecretTimestamp(formatted)
		if err != nil {
			t.Errorf("parse schema text timestamp %q: %v", formatted, err)
			continue
		}
		if parsed.UTC().Unix() != test.seconds || parsed.UTC().Format(time.RFC3339Nano) != test.text {
			t.Errorf("schema text timestamp round-trip for epoch %d = %d (%q)", test.seconds, parsed.UTC().Unix(), parsed.UTC().Format(time.RFC3339Nano))
		}
	}
}
