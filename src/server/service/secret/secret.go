// SPDX-License-Identifier: MIT
// AI.md PART 11: App Secrets Management
// Manages installation_secret, cookie_signing_key, and csrf_token_secret

package secret

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
)

// SecretKey identifies a secret in the app_secrets table
type SecretKey string

const (
	// InstallationSecret is the 32-byte root secret for HMAC/PGP derivation
	// Per PART 11: Used for security.txt ID generation, PGP key encryption
	InstallationSecret SecretKey = "installation_secret"

	// CookieSigningKey is used to sign session cookies (HMAC-SHA256)
	// Per PART 11: Auto-rotated every 90 days; previous key valid for 7 days
	CookieSigningKey SecretKey = "cookie_signing_key"

	// CSRFTokenSecret is used to generate CSRF tokens
	CSRFTokenSecret SecretKey = "csrf_token_secret"
)

// Manager handles app secrets lifecycle
type Manager struct {
	db Store
}

// Store is the only database capability used by the secret service.
type Store interface {
	Read(context.Context, func(context.Context, dbstore.Reader) error) error
	Write(context.Context, func(*sql.Tx) error) error
}

var errSecretRotationDeferred = errors.New("secret rotation deferred while remote database is degraded")

// NewManager creates a new secrets manager
func NewManager(db Store) *Manager {
	return &Manager{db: db}
}

// EnsureSecrets initializes all required secrets on first run
// Per PART 11: Secrets are generated on first startup if missing
func (m *Manager) EnsureSecrets(ctx context.Context) error {
	if m == nil || m.db == nil {
		return fmt.Errorf("secret database is not initialized")
	}
	return m.db.Write(ctx, func(tx *sql.Tx) error {
		legacyKey, err := dbstore.ApplicationSecretsUseLegacyKey(ctx, tx)
		if err != nil {
			return fmt.Errorf("inspect application-secret columns: %w", err)
		}
		for _, key := range []SecretKey{InstallationSecret, CookieSigningKey, CSRFTokenSecret} {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_secrets WHERE name = ?`, string(key)).Scan(&count); err != nil {
				return fmt.Errorf("check secret %s: %w", key, err)
			}
			if count > 0 {
				continue
			}
			secretBytes, err := generateSecretBytes()
			if err != nil {
				return fmt.Errorf("generate secret %s: %w", key, err)
			}
			name := string(key)
			if err := dbstore.InsertApplicationSecretRow(ctx, tx, legacyKey, name, base64.StdEncoding.EncodeToString(secretBytes), time.Now().UTC().Format(time.RFC3339Nano), true); err != nil {
				return fmt.Errorf("store secret %s: %w", key, err)
			}
		}
		return nil
	})
}

// Get retrieves a secret value (base64-encoded)
func (m *Manager) Get(ctx context.Context, key SecretKey) ([]byte, error) {
	if m == nil || m.db == nil {
		return nil, fmt.Errorf("secret %s unavailable: database is not initialized", key)
	}
	var value string
	err := m.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		return db.QueryRowContext(readCtx, "SELECT value FROM app_secrets WHERE name = ?", string(key)).Scan(&value)
	})
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("secret %s not found", key)
		}
		return nil, fmt.Errorf("get secret %s: %w", key, err)
	}

	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("decode secret %s: %w", key, err)
	}
	return decoded, nil
}

// GetInstallationSecret returns the installation secret bytes
// Convenience method for the most commonly used secret
func (m *Manager) GetInstallationSecret(ctx context.Context) ([]byte, error) {
	return m.Get(ctx, InstallationSecret)
}

// Rotate rotates a secret, keeping the previous value for 7 days
// Per PART 11: Previous secret kept for 7 days to validate in-flight operations
func (m *Manager) Rotate(ctx context.Context, key SecretKey) error {
	return m.rotate(ctx, key, 7*24*time.Hour)
}

// RotateImmediately replaces a secret without accepting its previous value.
// This is used for CSRF token revocation, where key rotation must invalidate
// all outstanding double-submit tokens immediately.
func (m *Manager) RotateImmediately(ctx context.Context, key SecretKey) error {
	return m.rotate(ctx, key, 0)
}

func (m *Manager) rotate(ctx context.Context, key SecretKey, grace time.Duration) error {
	var currentValue string
	newValue, err := generateSecretBytes()
	if err != nil {
		return fmt.Errorf("generate new secret: %w", err)
	}

	now := time.Now().UTC()
	expiresAt := now.Add(grace)

	err = m.db.Write(ctx, func(tx *sql.Tx) error {
		legacyKey, err := dbstore.ApplicationSecretsUseLegacyKey(ctx, tx)
		if err != nil {
			return fmt.Errorf("inspect application-secret columns: %w", err)
		}
		if err := tx.QueryRowContext(ctx, "SELECT value FROM app_secrets WHERE name = ?", string(key)).Scan(&currentValue); err != nil {
			return fmt.Errorf("get current secret: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_secrets SET value = ?, updated_at = ? WHERE name = ?`, base64.StdEncoding.EncodeToString(newValue), now.Format(time.RFC3339Nano), string(key)); err != nil {
			return err
		}
		previousName, untilName := string(key)+"_previous", string(key)+"_previous_until"
		if grace <= 0 {
			_, err := tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE name IN (?, ?)`, previousName, untilName)
			return err
		}
		if err := upsertSecretRow(ctx, tx, legacyKey, previousName, currentValue, now); err != nil {
			return err
		}
		return upsertSecretRow(ctx, tx, legacyKey, untilName, expiresAt.Format(time.RFC3339Nano), now)
	})
	if err != nil {
		return fmt.Errorf("rotate secret: %w", err)
	}

	return nil
}

// RotateIfDue rotates a secret once its creation or most recent rotation is at
// least maxAge old. It returns whether a rotation occurred.
func (m *Manager) RotateIfDue(ctx context.Context, key SecretKey, maxAge time.Duration) (bool, error) {
	if maxAge <= 0 {
		return false, fmt.Errorf("secret rotation age must be positive")
	}
	var updatedAt string
	if err := m.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		return db.QueryRowContext(readCtx, `SELECT updated_at FROM app_secrets WHERE name = ?`, string(key)).Scan(&updatedAt)
	}); err != nil {
		return false, fmt.Errorf("get secret rotation time: %w", err)
	}
	lastChanged, err := parseSecretTimestamp(updatedAt)
	if err != nil {
		return false, fmt.Errorf("parse secret rotation time: %w", err)
	}
	if time.Since(lastChanged) < maxAge {
		return false, nil
	}
	if err := m.RotateImmediately(ctx, key); err != nil {
		return false, err
	}
	return true, nil
}

// RotateIfDueWithGrace rotates an aged secret only when no previous version
// remains. The age check, previous-key guard, and writes share one transaction.
func (m *Manager) RotateIfDueWithGrace(ctx context.Context, key SecretKey, maxAge, grace time.Duration) (bool, error) {
	if m == nil || m.db == nil {
		return false, fmt.Errorf("secret database is not initialized")
	}
	if maxAge <= 0 || grace <= 0 {
		return false, fmt.Errorf("secret rotation age and grace period must be positive")
	}
	if store, ok := m.db.(interface{ RemoteDegraded() bool }); ok && store.RemoteDegraded() {
		return false, nil
	}

	now := time.Now().UTC()
	rotated := false
	err := m.db.Write(ctx, func(tx *sql.Tx) error {
		var err error
		rotated, err = m.rotateAgedSecretInTransaction(ctx, tx, key, maxAge, grace, now)
		return err
	})
	if errors.Is(err, errSecretRotationDeferred) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("rotate secret %s when due: %w", key, err)
	}
	return rotated, nil
}

func (m *Manager) rotateAgedSecretInTransaction(ctx context.Context, tx *sql.Tx, key SecretKey, maxAge, grace time.Duration, now time.Time) (bool, error) {
	state, due, err := m.agedSecretRotationState(ctx, tx, key, maxAge, now)
	if err != nil || !due {
		return false, err
	}
	newValue, err := generateSecretBytes()
	if err != nil {
		return false, fmt.Errorf("generate new secret %s: %w", key, err)
	}
	if err := persistAgedSecretRotation(ctx, tx, key, state.legacyKey, state.currentValue, newValue, grace, now); err != nil {
		return false, err
	}
	return true, nil
}

type agedSecretRotationState struct {
	legacyKey    bool
	currentValue string
}

func (m *Manager) agedSecretRotationState(ctx context.Context, tx *sql.Tx, key SecretKey, maxAge time.Duration, now time.Time) (agedSecretRotationState, bool, error) {
	if store, ok := m.db.(interface{ RemoteDegraded() bool }); ok && store.RemoteDegraded() {
		return agedSecretRotationState{}, false, errSecretRotationDeferred
	}
	legacyKey, err := dbstore.ApplicationSecretsUseLegacyKey(ctx, tx)
	if err != nil {
		return agedSecretRotationState{}, false, fmt.Errorf("inspect application-secret columns: %w", err)
	}
	var currentValue, updatedAt string
	if err := tx.QueryRowContext(ctx, `SELECT value, updated_at FROM app_secrets WHERE name = ?`, string(key)).Scan(&currentValue, &updatedAt); err != nil {
		return agedSecretRotationState{}, false, fmt.Errorf("get secret %s rotation state: %w", key, err)
	}
	lastChanged, err := parseSecretTimestamp(updatedAt)
	if err != nil {
		return agedSecretRotationState{}, false, fmt.Errorf("parse secret %s rotation time: %w", key, err)
	}
	if now.Sub(lastChanged) < maxAge {
		return agedSecretRotationState{}, false, nil
	}
	var previousCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_secrets WHERE name IN (?, ?)`, string(key)+"_previous", string(key)+"_previous_until").Scan(&previousCount); err != nil {
		return agedSecretRotationState{}, false, fmt.Errorf("check previous secret %s: %w", key, err)
	}
	if previousCount > 0 {
		return agedSecretRotationState{}, false, nil
	}
	return agedSecretRotationState{legacyKey: legacyKey, currentValue: currentValue}, true, nil
}

func persistAgedSecretRotation(ctx context.Context, tx *sql.Tx, key SecretKey, legacyKey bool, currentValue string, newValue []byte, grace time.Duration, now time.Time) error {
	if err := upsertSecretRow(ctx, tx, legacyKey, string(key)+"_previous", currentValue, now); err != nil {
		return fmt.Errorf("store previous secret %s: %w", key, err)
	}
	if err := upsertSecretRow(ctx, tx, legacyKey, string(key)+"_previous_until", now.Add(grace).Format(time.RFC3339Nano), now); err != nil {
		return fmt.Errorf("store previous secret %s expiry: %w", key, err)
	}
	if err := upsertSecretRow(ctx, tx, legacyKey, string(key)+"_rotation_audit_pending", "pending", now); err != nil {
		return fmt.Errorf("store pending rotation audit for secret %s: %w", key, err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE app_secrets SET value = ?, updated_at = ? WHERE name = ?`, base64.StdEncoding.EncodeToString(newValue), now.Format(time.RFC3339Nano), string(key))
	if err != nil {
		return fmt.Errorf("update secret %s: %w", key, err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return fmt.Errorf("verify secret %s update: %w", key, err)
		}
		return fmt.Errorf("secret %s update affected %d rows", key, count)
	}
	return nil
}

// RotationAuditPending reports whether a completed key rotation still needs
// its audit event emitted.
func (m *Manager) RotationAuditPending(ctx context.Context, key SecretKey) (bool, error) {
	if m == nil || m.db == nil {
		return false, fmt.Errorf("secret database is not initialized")
	}
	var count int
	if err := m.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		return db.QueryRowContext(readCtx, `SELECT COUNT(*) FROM app_secrets WHERE name = ?`, string(key)+"_rotation_audit_pending").Scan(&count)
	}); err != nil {
		return false, fmt.Errorf("check pending rotation audit for secret %s: %w", key, err)
	}
	return count > 0, nil
}

// ClearRotationAuditPending removes the durable rotation-audit marker after
// the corresponding event has been appended to the audit log.
func (m *Manager) ClearRotationAuditPending(ctx context.Context, key SecretKey) error {
	if m == nil || m.db == nil {
		return fmt.Errorf("secret database is not initialized")
	}
	err := m.db.Write(ctx, func(tx *sql.Tx) error {
		if store, ok := m.db.(interface{ RemoteDegraded() bool }); ok && store.RemoteDegraded() {
			return errSecretRotationDeferred
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE name = ?`, string(key)+"_rotation_audit_pending")
		return err
	})
	if errors.Is(err, errSecretRotationDeferred) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("clear pending rotation audit for secret %s: %w", key, err)
	}
	return nil
}

// ValidateWithPrevious checks if a value matches current or previous (unexpired) secret
// Per PART 11: Previous key valid for 7 days after rotation
func (m *Manager) ValidateWithPrevious(ctx context.Context, key SecretKey, value []byte) (bool, error) {
	current, previous, validPrevious, err := m.currentAndPrevious(ctx, key)
	if err != nil {
		return false, fmt.Errorf("get secret for validation: %w", err)
	}

	currentBytes, err := base64.StdEncoding.DecodeString(current)
	if err == nil && constantTimeBytesEqual(currentBytes, value) {
		return true, nil
	}
	if validPrevious {
		prevBytes, err := base64.StdEncoding.DecodeString(previous)
		if err == nil && constantTimeBytesEqual(prevBytes, value) {
			return true, nil
		}
	}

	return false, nil
}

func constantTimeBytesEqual(left, right []byte) bool {
	leftHash := sha256.Sum256(left)
	rightHash := sha256.Sum256(right)
	return subtle.ConstantTimeCompare(leftHash[:], rightHash[:]) == 1
}

// ValidateDerivedWithPrevious applies validate to the current secret and any
// unexpired previous secret. It lets callers validate derived values such as
// HMACs without exposing the previous secret outside this manager.
func (m *Manager) ValidateDerivedWithPrevious(ctx context.Context, key SecretKey, validate func([]byte) bool) (bool, error) {
	if validate == nil {
		return false, fmt.Errorf("secret validator is required")
	}
	current, previous, validPrevious, err := m.currentAndPrevious(ctx, key)
	if err != nil {
		return false, fmt.Errorf("get secret for validation: %w", err)
	}

	valid := false
	if currentBytes, err := base64.StdEncoding.DecodeString(current); err == nil {
		valid = validate(currentBytes)
	}
	if validPrevious {
		if previousBytes, err := base64.StdEncoding.DecodeString(previous); err == nil {
			valid = validate(previousBytes) || valid
		}
	}
	return valid, nil
}

func (m *Manager) currentAndPrevious(ctx context.Context, key SecretKey) (string, string, bool, error) {
	if reader, ok := m.db.(interface {
		ReadApplicationSecrets(context.Context) (map[string]string, error)
	}); ok {
		secrets, err := reader.ReadApplicationSecrets(ctx)
		if err != nil {
			return "", "", false, err
		}
		current, exists := secrets[string(key)]
		if !exists {
			return "", "", false, sql.ErrNoRows
		}
		previous := secrets[string(key)+"_previous"]
		until := secrets[string(key)+"_previous_until"]
		if previous == "" || until == "" {
			return current, previous, false, nil
		}
		expiresAt, err := parseSecretTimestamp(until)
		return current, previous, err == nil && time.Now().Before(expiresAt), nil
	}
	var current, previous, until string
	err := m.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		if err := db.QueryRowContext(readCtx, `SELECT value FROM app_secrets WHERE name = ?`, string(key)).Scan(&current); err != nil {
			return err
		}
		if err := db.QueryRowContext(readCtx, `SELECT value FROM app_secrets WHERE name = ?`, string(key)+"_previous").Scan(&previous); err != nil && err != sql.ErrNoRows {
			return err
		}
		if previous == "" {
			return nil
		}
		if err := db.QueryRowContext(readCtx, `SELECT value FROM app_secrets WHERE name = ?`, string(key)+"_previous_until").Scan(&until); err != nil && err != sql.ErrNoRows {
			return err
		}
		return nil
	})
	if err != nil {
		return "", "", false, err
	}
	valid := false
	if previous != "" && until != "" {
		expiresAt, err := parseSecretTimestamp(until)
		valid = err == nil && time.Now().Before(expiresAt)
	}
	return current, previous, valid, nil
}

func upsertSecretRow(ctx context.Context, tx *sql.Tx, legacyKey bool, name, value string, updatedAt time.Time) error {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM app_secrets WHERE name = ?`, name).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		_, err := tx.ExecContext(ctx, `UPDATE app_secrets SET value = ?, updated_at = ? WHERE name = ?`, value, updatedAt.Format(time.RFC3339Nano), name)
		return err
	}
	return dbstore.InsertApplicationSecretRow(ctx, tx, legacyKey, name, value, updatedAt.Format(time.RFC3339Nano), false)
}

func parseSecretTimestamp(value string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02 15:04:05-07:00"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp format")
}

// RetireExpiredPreviousSecrets deletes expired installation and cookie
// rotation rows during the daily security cleanup task.
func RetireExpiredPreviousSecrets(ctx context.Context, db Store, now time.Time) (int, error) {
	retired := 0
	err := db.Write(ctx, func(tx *sql.Tx) error {
		for _, name := range []SecretKey{InstallationSecret, CookieSigningKey} {
			untilName := string(name) + "_previous_until"
			var until string
			if err := tx.QueryRowContext(ctx, `SELECT value FROM app_secrets WHERE name = ?`, untilName).Scan(&until); err != nil {
				if err == sql.ErrNoRows {
					continue
				}
				return err
			}
			expiresAt, err := parseSecretTimestamp(until)
			if err != nil {
				return fmt.Errorf("parse %s: %w", untilName, err)
			}
			if now.Before(expiresAt) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM app_secrets WHERE name IN (?, ?)`, string(name)+"_previous", untilName); err != nil {
				return fmt.Errorf("retire previous %s: %w", name, err)
			}
			retired++
		}
		return nil
	})
	return retired, err
}

// generateSecretBytes generates 32 random bytes
func generateSecretBytes() ([]byte, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return nil, fmt.Errorf("generate random bytes: %w", err)
	}
	return bytes, nil
}
