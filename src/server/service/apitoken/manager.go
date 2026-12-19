// SPDX-License-Identifier: MIT
// Package apitoken implements anonymous owner-token lifecycle operations.
package apitoken

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/google/uuid"
)

const tokenAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// OwnerCookieName is the project-specific, stable browser credential name.
const OwnerCookieName = "vidveil_owner_token_ab5213f6"

// CookieMaxAge converts the configured sliding-cookie lifetime to seconds.
func CookieMaxAge(value string) int {
	const defaultAge = 365 * 24 * time.Hour
	if value == "" {
		return int(defaultAge.Seconds())
	}
	var duration time.Duration
	if strings.HasSuffix(value, "d") || strings.HasSuffix(value, "y") {
		unit := time.Hour * 24
		if strings.HasSuffix(value, "y") {
			unit *= 365
		}
		count, err := strconv.ParseInt(value[:len(value)-1], 10, 32)
		if err == nil && count > 0 && count <= int64((1<<63-1)/unit) {
			duration = unit * time.Duration(count)
		}
	} else if parsed, err := time.ParseDuration(value); err == nil {
		duration = parsed
	}
	if duration <= 0 {
		return int(defaultAge.Seconds())
	}
	return int(duration.Seconds())
}

// Manager owns API-token persistence and validation.
type Manager struct {
	db                      secret.Store
	idColumn                string
	legacyResourceColumns   bool
	encryptionKey           string
	encryptionKeyMu         sync.RWMutex
	decryptionFailureLogger func(table, rowID string)
}

type storedOwnerToken struct {
	id                               string
	owner, kind, scope, hash, prefix string
	revoked, expires, used           sql.NullInt64
}

type tokenHashRewrite struct {
	id    string
	value string
}

func (m *Manager) currentEncryptionKey() string {
	m.encryptionKeyMu.RLock()
	defer m.encryptionKeyMu.RUnlock()
	return m.encryptionKey
}

// SetEncryptionKey applies a live config reload after the DB key marker commits.
func (m *Manager) SetEncryptionKey(key string) {
	if m == nil {
		return
	}
	m.encryptionKeyMu.Lock()
	m.encryptionKey = key
	m.encryptionKeyMu.Unlock()
}

// SetDecryptionFailureLogger installs a sanitized security-event callback.
func (m *Manager) SetDecryptionFailureLogger(logger func(table, rowID string)) {
	if m != nil {
		m.decryptionFailureLogger = logger
	}
}

func (m *Manager) logDecryptionFailure(table, rowID string) {
	if m != nil && m.decryptionFailureLogger != nil {
		m.decryptionFailureLogger(table, rowID)
	}
}

// Principal is the owner resolved from a valid token.
type Principal struct {
	OwnerID string
	TokenID string
	Kind    string
	Scope   string
	Prefix  string
}

// IssuedToken contains a raw token only at the issuance boundary.
type IssuedToken struct {
	OwnerID string
	TokenID string
	Token   string
	Prefix  string
}

// LinkedToken contains safe metadata; raw token values are never included.
type LinkedToken struct {
	ID        string
	Name      string
	Scope     string
	Prefix    string
	Suffix    string
	CreatedAt int64
	LastUsed  sql.NullInt64
	ExpiresAt sql.NullInt64
	RevokedAt sql.NullInt64
}

// PrimaryTokenMetadata contains masked primary-token details for preferences views.
type PrimaryTokenMetadata struct {
	ID        string
	Prefix    string
	Scope     string
	Suffix    string
	CreatedAt int64
	LastUsed  sql.NullInt64
}

// RestoreResult describes the identity selected by a browser token restore.
type RestoreResult struct {
	Primary           Principal
	Merged            bool
	PreviousOwnerID   string
	PreviousPrefix    string
	MovedLinkedTokens int64
	MovedResources    int64
}

// RestoreLinkedTokenLimitError reports the resulting active linked-token count.
type RestoreLinkedTokenLimitError struct {
	Count int
	Limit int
}

func (e *RestoreLinkedTokenLimitError) Error() string {
	return fmt.Sprintf("restore would create %d active linked tokens; limit is %d", e.Count, e.Limit)
}

// NewManager creates a token manager backed by the application database.
func NewManager(db secret.Store, encryptionKey string) (*Manager, error) {
	if db == nil {
		return nil, fmt.Errorf("API-token database is required")
	}
	if encryptionKey == "" {
		return nil, fmt.Errorf("API-token encryption key is required")
	}
	idColumn := ""
	legacyResourceColumns := false
	err := db.Read(context.Background(), func(ctx context.Context, readDB dbstore.Reader) (callbackErr error) {
		var err error
		idColumn, err = apiTokenPublicIDColumn(ctx, readDB)
		if err != nil {
			return err
		}
		rows, err := readDB.QueryContext(ctx, `PRAGMA table_info(api_tokens)`)
		if err != nil {
			return err
		}
		defer func() { callbackErr = errors.Join(callbackErr, rows.Close()) }()
		columns := make(map[string]bool)
		for rows.Next() {
			var cid, notNull, primaryKey int
			var name, columnType string
			var defaultValue sql.NullString
			if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
				return err
			}
			columns[name] = true
		}
		if err := rows.Err(); err != nil {
			return err
		}
		legacyResourceColumns = columns["resource_type"] && columns["resource_id"]
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve API-token public identifier: %w", err)
	}
	return &Manager{db: db, idColumn: idColumn, legacyResourceColumns: legacyResourceColumns, encryptionKey: encryptionKey}, nil
}

type tokenSchemaQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func apiTokenPublicIDColumn(ctx context.Context, queryer tokenSchemaQueryer) (string, error) {
	rows, err := queryer.QueryContext(ctx, `PRAGMA table_info(api_tokens)`)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	idType := ""
	publicID := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return "", err
		}
		if name == "id" {
			idType = columnType
		}
		if name == "public_id" {
			publicID = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if idType == "" {
		return "", fmt.Errorf("api_tokens.id is missing")
	}
	if publicID && !strings.EqualFold(idType, "TEXT") {
		return "public_id", nil
	}
	return "id", nil
}

// IssuePrimary creates an anonymous owner and its non-expiring primary token.
func (m *Manager) IssuePrimary(ctx context.Context) (IssuedToken, error) {
	ownerID, err := randomID()
	if err != nil {
		return IssuedToken{}, err
	}
	token, err := generateOwnerToken()
	if err != nil {
		return IssuedToken{}, err
	}
	prefix := token[:12]
	tokenID, err := uuid.NewV7()
	if err != nil {
		return IssuedToken{}, fmt.Errorf("generate primary token id: %w", err)
	}
	key := m.currentEncryptionKey()
	storedHash, storedToken, err := m.encryptWithKey(token, key)
	if err != nil {
		return IssuedToken{}, err
	}
	columns := fmt.Sprintf(`%s, owner_id, kind, name, scope, token_hash, token_prefix, token_last4, token_enc`, m.idColumn)
	values := `?, ?, 'primary', NULL, 'global', ?, ?, ?, ?`
	if m.legacyResourceColumns {
		columns += `, resource_type, resource_id`
		values += `, 'owner', ?`
	}
	query := fmt.Sprintf(`INSERT INTO api_tokens (%s) VALUES (%s)`, columns, values)
	err = m.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_prefix = token_prefix WHERE 0`); err != nil {
			return err
		}
		if err := secreport.ValidateCurrentEncryptionKey(ctx, tx, key); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO owners(id) VALUES (?)`, ownerID); err != nil {
			return fmt.Errorf("create token owner: %w", err)
		}
		args := []any{tokenID.String(), ownerID, storedHash, prefix, token[len(token)-4:], storedToken}
		if m.legacyResourceColumns {
			args = append(args, ownerID)
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("store primary token: %w", err)
		}
		return nil
	})
	if err != nil {
		return IssuedToken{}, fmt.Errorf("commit owner token issuance: %w", err)
	}
	return IssuedToken{OwnerID: ownerID, TokenID: tokenID.String(), Token: token, Prefix: prefix}, nil
}

// Authenticate resolves an active owner token and updates bounded last-use data.
func (m *Manager) Authenticate(ctx context.Context, raw string) (Principal, error) {
	return m.authenticate(ctx, raw, true, true)
}

// ValidateOnly checks an owner token without changing last-use metadata.
func (m *Manager) ValidateOnly(ctx context.Context, raw string) (Principal, error) {
	return m.authenticate(ctx, raw, false, true)
}

// ValidateReadOnly checks an owner token without updating use data or rewrapping its digest.
func (m *Manager) ValidateReadOnly(ctx context.Context, raw string) (Principal, error) {
	return m.authenticate(ctx, raw, false, false)
}

// Restore validates the pasted primary token without changing token metadata.
// If a different valid primary token is saved, it atomically merges that
// owner's resources and tokens into the pasted token's owner.
func (m *Manager) Restore(ctx context.Context, raw, currentRaw string, maxLinked int) (RestoreResult, error) {
	primary, err := m.ValidateReadOnly(ctx, strings.TrimSpace(raw))
	if err != nil || primary.Kind != "primary" {
		return RestoreResult{}, ErrInvalidToken
	}
	result := RestoreResult{Primary: primary}
	if strings.TrimSpace(currentRaw) == "" {
		return result, nil
	}
	current, err := m.ValidateReadOnly(ctx, strings.TrimSpace(currentRaw))
	if err != nil || current.Kind != "primary" || current.OwnerID == primary.OwnerID {
		return result, nil
	}
	result.PreviousOwnerID = current.OwnerID
	result.PreviousPrefix = current.Prefix
	result.Merged = true
	key := m.currentEncryptionKey()
	previousKey, hasPreviousKey, err := secret.LoadPreviousEncryptionKey(ctx, m.db, key, time.Now().UTC())
	if err != nil {
		return RestoreResult{}, err
	}
	if !hasPreviousKey {
		previousKey = ""
	}
	err = m.db.Write(ctx, func(tx *sql.Tx) error {
		return m.mergeRestoreOwners(ctx, tx, primary, current, strings.TrimSpace(raw), strings.TrimSpace(currentRaw), key, previousKey, maxLinked, &result)
	})
	if err != nil {
		return RestoreResult{}, err
	}
	return result, nil
}

type restoreLinkedToken struct {
	id   string
	name string
}

func (m *Manager) mergeRestoreOwners(ctx context.Context, tx *sql.Tx, primary, current Principal, raw, currentRaw, key, previousKey string, maxLinked int, result *RestoreResult) error {
	if err := m.verifyPrimaryToken(ctx, tx, primary, raw, key, previousKey); err != nil {
		return err
	}
	if err := m.verifyPrimaryToken(ctx, tx, current, currentRaw, key, previousKey); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_prefix = token_prefix WHERE 0`); err != nil {
		return err
	}
	if err := secreport.ValidateCurrentEncryptionKey(ctx, tx, key); err != nil {
		return err
	}
	if err := enforceRestoreLinkedTokenLimit(ctx, tx, primary.OwnerID, current.OwnerID, maxLinked); err != nil {
		return err
	}
	usedNames, err := linkedTokenNames(ctx, tx, primary.OwnerID)
	if err != nil {
		return err
	}
	moved, err := m.moveRestoreLinkedTokens(ctx, tx, primary.OwnerID, current.OwnerID, usedNames)
	if err != nil {
		return err
	}
	if err := m.moveRestorePrimaryToken(ctx, tx, primary.OwnerID, current, usedNames); err != nil {
		return err
	}
	resources, err := moveRestoreFavorites(ctx, tx, primary.OwnerID, current.OwnerID)
	if err != nil {
		return err
	}
	result.MovedLinkedTokens = int64(moved + 1)
	result.MovedResources = resources
	_, err = tx.ExecContext(ctx, `DELETE FROM owners WHERE id = ?`, current.OwnerID)
	if err != nil {
		return fmt.Errorf("remove previous owner after restore: %w", err)
	}
	return nil
}

func enforceRestoreLinkedTokenLimit(ctx context.Context, tx *sql.Tx, targetOwner, sourceOwner string, limit int) error {
	var targetCount, sourceCount int
	now := time.Now().Unix()
	query := `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ? AND kind = 'linked' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`
	if err := tx.QueryRowContext(ctx, query, targetOwner, now).Scan(&targetCount); err != nil {
		return fmt.Errorf("count target linked tokens for restore: %w", err)
	}
	if err := tx.QueryRowContext(ctx, query, sourceOwner, now).Scan(&sourceCount); err != nil {
		return fmt.Errorf("count source linked tokens for restore: %w", err)
	}
	activeCount := targetCount + sourceCount + 1
	if activeCount > limit {
		return &RestoreLinkedTokenLimitError{Count: activeCount, Limit: limit}
	}
	return nil
}

func (m *Manager) moveRestoreLinkedTokens(ctx context.Context, tx *sql.Tx, targetOwner, sourceOwner string, usedNames map[string]struct{}) (int, error) {
	linked, err := listRestoreLinkedTokens(ctx, tx, m.idColumn, sourceOwner)
	if err != nil {
		return 0, err
	}
	for _, item := range linked {
		name := mergedTokenName(item.name, usedNames)
		query := `UPDATE api_tokens SET owner_id = ?, name = ? WHERE ` + m.idColumn + ` = ? AND owner_id = ? AND kind = 'linked'`
		if _, err := tx.ExecContext(ctx, query, targetOwner, name, item.id, sourceOwner); err != nil {
			return 0, fmt.Errorf("move linked token during restore: %w", err)
		}
	}
	return len(linked), nil
}

func listRestoreLinkedTokens(ctx context.Context, tx *sql.Tx, idColumn, ownerID string) ([]restoreLinkedToken, error) {
	query := `SELECT ` + idColumn + `, COALESCE(name, '') FROM api_tokens WHERE owner_id = ? AND kind = 'linked' ORDER BY created_at, ` + idColumn
	rows, err := tx.QueryContext(ctx, query, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list source linked tokens for restore: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var linked []restoreLinkedToken
	for rows.Next() {
		var item restoreLinkedToken
		if err := rows.Scan(&item.id, &item.name); err != nil {
			return nil, fmt.Errorf("scan source linked token for restore: %w", err)
		}
		linked = append(linked, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read source linked tokens for restore: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close source linked tokens for restore: %w", err)
	}
	return linked, nil
}

func (m *Manager) moveRestorePrimaryToken(ctx context.Context, tx *sql.Tx, targetOwner string, current Principal, usedNames map[string]struct{}) error {
	name := mergedTokenName("Linked from this browser ("+time.Now().UTC().Format("2006-01-02")+")", usedNames)
	query := `UPDATE api_tokens SET owner_id = ?, kind = 'linked', name = ?, scope = 'read-write', expires_at = NULL WHERE ` + m.idColumn + ` = ? AND owner_id = ? AND kind = 'primary' AND revoked_at IS NULL`
	result, err := tx.ExecContext(ctx, query, targetOwner, name, current.TokenID, current.OwnerID)
	if err != nil {
		return fmt.Errorf("link previous primary token during restore: %w", err)
	}
	moved, err := result.RowsAffected()
	if err != nil || moved != 1 {
		return ErrInvalidToken
	}
	return nil
}

func moveRestoreFavorites(ctx context.Context, tx *sql.Tx, targetOwner, sourceOwner string) (int64, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM favorites WHERE owner_id = ? AND id NOT IN (SELECT MIN(id) FROM favorites WHERE owner_id = ? GROUP BY url)`, sourceOwner, sourceOwner); err != nil {
		return 0, fmt.Errorf("deduplicate source favorites during restore: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM favorites WHERE owner_id = ? AND url IN (SELECT url FROM favorites WHERE owner_id = ?)`, sourceOwner, targetOwner); err != nil {
		return 0, fmt.Errorf("merge duplicate favorites during restore: %w", err)
	}
	var moved int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM favorites WHERE owner_id = ?`, sourceOwner).Scan(&moved); err != nil {
		return 0, fmt.Errorf("count moved favorites during restore: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE favorites SET owner_id = ?, visitor_id = ? WHERE owner_id = ?`, targetOwner, targetOwner, sourceOwner); err != nil {
		return 0, fmt.Errorf("move favorites during restore: %w", err)
	}
	return moved, nil
}

func (m *Manager) verifyPrimaryToken(ctx context.Context, tx *sql.Tx, principal Principal, raw, currentKey, previousKey string) error {
	var stored string
	query := `SELECT token_hash FROM api_tokens WHERE ` + m.idColumn + ` = ? AND owner_id = ? AND kind = 'primary' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`
	err := tx.QueryRowContext(ctx, query, principal.TokenID, principal.OwnerID, time.Now().Unix()).Scan(&stored)
	if err == sql.ErrNoRows {
		return ErrInvalidToken
	}
	if err != nil {
		return fmt.Errorf("verify primary token for restore: %w", err)
	}
	storedHash, _, err := DecryptHashWithPrevious(currentKey, previousKey, stored)
	if err != nil {
		m.logDecryptionFailure("api_tokens", principal.TokenID)
		return fmt.Errorf("decrypt primary token hash for restore: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(storedHash), []byte(HashToken(raw))) != 1 {
		return ErrInvalidToken
	}
	return nil
}

func linkedTokenNames(ctx context.Context, queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, ownerID string) (map[string]struct{}, error) {
	rows, err := queryer.QueryContext(ctx, `SELECT COALESCE(name, '') FROM api_tokens WHERE owner_id = ? AND kind = 'linked'`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list target linked-token names for restore: %w", err)
	}
	defer func() { _ = rows.Close() }()
	used := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan target linked-token name for restore: %w", err)
		}
		used[strings.ToLower(name)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read target linked-token names for restore: %w", err)
	}
	return used, nil
}

func mergedTokenName(name string, used map[string]struct{}) string {
	if name == "" {
		name = "Linked token"
	}
	if _, exists := used[strings.ToLower(name)]; !exists {
		used[strings.ToLower(name)] = struct{}{}
		return name
	}
	for suffixNumber := 2; ; suffixNumber++ {
		suffix := fmt.Sprintf(" (%d)", suffixNumber)
		candidate := name
		for len(candidate)+len(suffix) > 64 {
			_, size := utf8.DecodeLastRuneInString(candidate)
			candidate = candidate[:len(candidate)-size]
		}
		candidate += suffix
		if _, exists := used[strings.ToLower(candidate)]; !exists {
			used[strings.ToLower(candidate)] = struct{}{}
			return candidate
		}
	}
}

func (m *Manager) authenticate(ctx context.Context, raw string, updateLastUsed, allowRewrap bool) (Principal, error) {
	if !isOwnerToken(raw) {
		return Principal{}, ErrInvalidToken
	}
	want := HashToken(raw)
	query := fmt.Sprintf(`SELECT %s, owner_id, kind, scope, token_hash, token_prefix, revoked_at, expires_at, last_used_at
		FROM api_tokens ORDER BY %s`, m.idColumn, m.idColumn)
	items, err := m.readStoredOwnerTokens(ctx, query)
	if err != nil {
		return Principal{}, err
	}
	currentKey := m.currentEncryptionKey()
	found, rewrites, err := m.matchStoredOwnerToken(ctx, items, currentKey, want)
	if err != nil {
		return Principal{}, err
	}
	now := time.Now().Unix()
	if found == nil || found.owner == "system" || found.revoked.Valid || (found.expires.Valid && found.expires.Int64 <= now) {
		return Principal{}, ErrInvalidToken
	}
	if err := m.updateAuthenticatedOwnerToken(ctx, *found, rewrites, currentKey, now, updateLastUsed, allowRewrap); err != nil {
		return Principal{}, err
	}
	return Principal{OwnerID: found.owner, TokenID: found.id, Kind: found.kind, Scope: found.scope, Prefix: found.prefix}, nil
}

func (m *Manager) readStoredOwnerTokens(ctx context.Context, query string) ([]storedOwnerToken, error) {
	var items []storedOwnerToken
	err := m.db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		rows, err := readDB.QueryContext(readCtx, query)
		if err != nil {
			return fmt.Errorf("read owner tokens: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var item storedOwnerToken
			if err := rows.Scan(&item.id, &item.owner, &item.kind, &item.scope, &item.hash, &item.prefix, &item.revoked, &item.expires, &item.used); err != nil {
				return fmt.Errorf("scan owner token: %w", err)
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}

func (m *Manager) matchStoredOwnerToken(ctx context.Context, items []storedOwnerToken, currentKey, expectedHash string) (*storedOwnerToken, []tokenHashRewrite, error) {
	var found *storedOwnerToken
	var rewrites []tokenHashRewrite
	for _, item := range items {
		storedHash, usedPrevious, err := DecryptHashWithPrevious(currentKey, "", item.hash)
		if err != nil {
			previous, valid, previousErr := secret.LoadPreviousEncryptionKey(ctx, m.db, currentKey, time.Now().UTC())
			if previousErr != nil {
				return nil, nil, previousErr
			}
			if valid {
				storedHash, usedPrevious, err = DecryptHashWithPrevious(currentKey, previous, item.hash)
			}
		}
		if err != nil {
			m.logDecryptionFailure("api_tokens", item.id)
			return nil, nil, fmt.Errorf("validate stored owner token %s: %w", item.id, err)
		}
		if usedPrevious {
			rewrites = append(rewrites, tokenHashRewrite{id: item.id, value: storedHash})
		}
		if subtle.ConstantTimeCompare([]byte(storedHash), []byte(expectedHash)) == 1 {
			matched := item
			found = &matched
		}
	}
	return found, rewrites, nil
}

func (m *Manager) updateAuthenticatedOwnerToken(ctx context.Context, found storedOwnerToken, rewrites []tokenHashRewrite, currentKey string, now int64, updateLastUsed, allowRewrap bool) error {
	shouldRewrap := allowRewrap && len(rewrites) > 0
	shouldUpdateUse := updateLastUsed && (!found.used.Valid || found.used.Int64 <= now-60)
	if !shouldRewrap && !shouldUpdateUse {
		return nil
	}
	return m.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_prefix = token_prefix WHERE 0`); err != nil {
			return err
		}
		if err := secreport.ValidateCurrentEncryptionKey(ctx, tx, currentKey); err != nil {
			return err
		}
		if shouldRewrap {
			if err := rewrapOwnerTokenHashes(ctx, tx, m.idColumn, rewrites); err != nil {
				return err
			}
		}
		if shouldUpdateUse {
			if err := updateOwnerTokenUse(ctx, tx, m.idColumn, found, now); err != nil {
				return err
			}
		}
		return nil
	})
}

func rewrapOwnerTokenHashes(ctx context.Context, tx *sql.Tx, idColumn string, rewrites []tokenHashRewrite) error {
	for _, rewrite := range rewrites {
		if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_hash = ? WHERE `+idColumn+` = ?`, rewrite.value, rewrite.id); err != nil {
			return fmt.Errorf("rewrite owner-token digest %s with current key: %w", rewrite.id, err)
		}
	}
	return nil
}

func updateOwnerTokenUse(ctx context.Context, tx *sql.Tx, idColumn string, found storedOwnerToken, now int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ? WHERE `+idColumn+` = ?`, now, found.id); err != nil {
		return fmt.Errorf("update token use time: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE owners SET last_seen_at = ? WHERE id = ?`, now, found.owner); err != nil {
		return fmt.Errorf("update owner use time: %w", err)
	}
	return nil
}

// CreateLinked issues a revocable owner-scoped token after validating primary authority.
func (m *Manager) CreateLinked(ctx context.Context, primary Principal, name string, expiresAt *int64, maxLinked int) (IssuedToken, error) {
	return m.CreateLinkedWithScope(ctx, primary, name, "read-write", expiresAt, maxLinked)
}

// CreateLinkedWithScope issues a linked token with a validated resource scope.
func (m *Manager) CreateLinkedWithScope(ctx context.Context, primary Principal, name, scope string, expiresAt *int64, maxLinked int) (IssuedToken, error) {
	name, err := validateLinkedTokenRequest(primary, name, scope, maxLinked)
	if err != nil {
		return IssuedToken{}, err
	}
	key := m.currentEncryptionKey()
	token, err := generateOwnerToken()
	if err != nil {
		return IssuedToken{}, err
	}
	hash, copy, err := m.encryptWithKey(token, key)
	if err != nil {
		return IssuedToken{}, err
	}
	tokenID, err := uuid.NewV7()
	if err != nil {
		return IssuedToken{}, fmt.Errorf("generate linked token id: %w", err)
	}
	record := linkedTokenRecord{
		ID: tokenID.String(), Name: name, Scope: scope,
		Hash: hash, Prefix: token[:12], LastFour: token[len(token)-4:],
		Encrypted: copy, ExpiresAt: expiresAt, EncryptionKey: key,
	}
	if err := m.storeLinkedToken(ctx, primary, record, maxLinked); err != nil {
		if err == ErrDuplicateTokenName {
			return IssuedToken{}, ErrDuplicateTokenName
		}
		return IssuedToken{}, fmt.Errorf("commit linked-token creation: %w", err)
	}
	return IssuedToken{OwnerID: primary.OwnerID, TokenID: record.ID, Token: token, Prefix: record.Prefix}, nil
}

type linkedTokenRecord struct {
	ID, Name, Scope, Hash, Prefix, LastFour, Encrypted string
	EncryptionKey                                      string
	ExpiresAt                                          *int64
}

func validateLinkedTokenRequest(primary Principal, name, scope string, maxLinked int) (string, error) {
	name = strings.TrimSpace(name)
	if primary.Kind != "primary" || primary.OwnerID == "" {
		return "", ErrManagementForbidden
	}
	if len(name) < 1 || len(name) > 64 {
		return "", fmt.Errorf("token name must be 1 to 64 characters")
	}
	if scope != "read" && scope != "read-write" {
		return "", fmt.Errorf("linked-token scope must be read or read-write")
	}
	if maxLinked < 1 {
		return "", fmt.Errorf("linked-token limit must be positive")
	}
	return name, nil
}

func (m *Manager) storeLinkedToken(ctx context.Context, primary Principal, record linkedTokenRecord, maxLinked int) error {
	columns := fmt.Sprintf(`%s, owner_id, kind, name, scope, token_hash, token_prefix, token_last4, token_enc, expires_at`, m.idColumn)
	values := `?, ?, 'linked', ?, ?, ?, ?, ?, ?, ?`
	if m.legacyResourceColumns {
		columns += `, resource_type, resource_id`
		values += `, 'owner', ?`
	}
	query := fmt.Sprintf(`INSERT INTO api_tokens (%s) VALUES (%s)`, columns, values)
	err := m.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_prefix = token_prefix WHERE 0`); err != nil {
			return err
		}
		if err := secreport.ValidateCurrentEncryptionKey(ctx, tx, record.EncryptionKey); err != nil {
			return err
		}
		if err := m.verifyPrimary(ctx, txRowQueryer{tx: tx}, primary); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ? AND kind = 'linked' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`, primary.OwnerID, time.Now().Unix()).Scan(&count); err != nil {
			return fmt.Errorf("count active linked tokens: %w", err)
		}
		if count >= maxLinked {
			return ErrLinkedTokenLimit
		}
		var duplicate int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ? AND kind = 'linked' AND lower(name) = lower(?)`, primary.OwnerID, record.Name).Scan(&duplicate); err != nil {
			return fmt.Errorf("check linked-token name: %w", err)
		}
		if duplicate > 0 {
			return ErrDuplicateTokenName
		}
		args := []any{record.ID, primary.OwnerID, record.Name, record.Scope, record.Hash, record.Prefix, record.LastFour, record.Encrypted, record.ExpiresAt}
		if m.legacyResourceColumns {
			args = append(args, primary.OwnerID)
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("store linked token: %w", err)
		}
		return nil
	})
	return err
}

// Reveal returns a token only after primary-owner authorization.
func (m *Manager) Reveal(ctx context.Context, primary Principal, id string) (string, error) {
	if primary.Kind != "primary" || primary.OwnerID == "" {
		return "", ErrManagementForbidden
	}
	if err := m.verifyPrimaryStore(ctx, primary); err != nil {
		return "", err
	}
	encrypted, err := m.encryptedTokenForReveal(ctx, primary, id)
	if err != nil {
		return "", err
	}
	return m.decryptTokenForReveal(ctx, id, encrypted)
}

func (m *Manager) encryptedTokenForReveal(ctx context.Context, primary Principal, id string) (string, error) {
	var encrypted string
	query := `SELECT token_enc FROM api_tokens WHERE ` + m.idColumn + ` = ? AND owner_id = ? AND revoked_at IS NULL`
	if err := m.queryRow(ctx, query, []any{id, primary.OwnerID}, &encrypted); err != nil {
		if err == sql.ErrNoRows {
			return "", ErrInvalidToken
		}
		return "", fmt.Errorf("read token for reveal: %w", err)
	}
	return encrypted, nil
}

func (m *Manager) decryptTokenForReveal(ctx context.Context, id, encrypted string) (string, error) {
	currentKey := m.currentEncryptionKey()
	token, err := DecryptToken(currentKey, encrypted)
	if err != nil {
		previous, valid, previousErr := secret.LoadPreviousEncryptionKey(ctx, m.db, currentKey, time.Now().UTC())
		if previousErr != nil {
			return "", previousErr
		}
		if valid {
			token, usedPrevious, fallbackErr := DecryptTokenWithPrevious(currentKey, previous, encrypted)
			if fallbackErr == nil && usedPrevious {
				rewritten, encErr := EncryptToken(currentKey, token)
				if encErr != nil {
					return "", encErr
				}
				txErr := m.db.Write(ctx, func(tx *sql.Tx) error {
					if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_prefix = token_prefix WHERE 0`); err != nil {
						return err
					}
					if err := secreport.ValidateCurrentEncryptionKey(ctx, tx, currentKey); err != nil {
						return err
					}
					_, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_enc = ? WHERE `+m.idColumn+` = ?`, rewritten, id)
					return err
				})
				if txErr != nil {
					return "", txErr
				}
				err = nil
			} else {
				err = fallbackErr
			}
		}
	}
	if err != nil {
		m.logDecryptionFailure("api_tokens", id)
		return "", fmt.Errorf("decrypt token for reveal: %w", err)
	}
	return token, nil
}

// Rotate replaces a token in place while preserving owner, name, expiry and resource ownership.
func (m *Manager) Rotate(ctx context.Context, primary Principal, id string) (IssuedToken, error) {
	if primary.Kind != "primary" || primary.OwnerID == "" {
		return IssuedToken{}, ErrManagementForbidden
	}
	key := m.currentEncryptionKey()
	token, err := generateOwnerToken()
	if err != nil {
		return IssuedToken{}, err
	}
	hash, copy, err := m.encryptWithKey(token, key)
	if err != nil {
		return IssuedToken{}, err
	}
	query := `UPDATE api_tokens SET token_hash = ?, token_prefix = ?, token_last4 = ?, token_enc = ?, rotated_at = ?
		WHERE ` + m.idColumn + ` = ? AND owner_id = ? AND revoked_at IS NULL AND (kind = 'linked' OR (kind = 'primary' AND ` + m.idColumn + ` = ?))`
	err = m.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_prefix = token_prefix WHERE 0`); err != nil {
			return err
		}
		if err := secreport.ValidateCurrentEncryptionKey(ctx, tx, key); err != nil {
			return err
		}
		if err := m.verifyPrimary(ctx, txRowQueryer{tx: tx}, primary); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, query, hash, token[:12], token[len(token)-4:], copy, time.Now().Unix(), id, primary.OwnerID, primary.TokenID)
		if err != nil {
			return fmt.Errorf("rotate owner token: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("verify token rotation: %w", err)
		}
		if changed != 1 {
			return ErrInvalidToken
		}
		return nil
	})
	if err != nil {
		return IssuedToken{}, err
	}
	return IssuedToken{OwnerID: primary.OwnerID, TokenID: id, Token: token, Prefix: token[:12]}, nil
}

// ListLinked returns safe metadata for every linked token, including expired and revoked entries.
func (m *Manager) ListLinked(ctx context.Context, primary Principal) ([]LinkedToken, error) {
	if primary.Kind != "primary" || primary.OwnerID == "" {
		return nil, ErrManagementForbidden
	}
	query := fmt.Sprintf(`SELECT %s, COALESCE(name, ''), scope, token_prefix, token_last4, created_at, last_used_at, expires_at, revoked_at
		FROM api_tokens WHERE owner_id = ? AND kind = 'linked' ORDER BY created_at DESC, %s DESC`, m.idColumn, m.idColumn)
	var tokens []LinkedToken
	err := m.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		rows, err := db.QueryContext(readCtx, query, primary.OwnerID)
		if err != nil {
			return fmt.Errorf("list linked tokens: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var item LinkedToken
			if err := rows.Scan(&item.ID, &item.Name, &item.Scope, &item.Prefix, &item.Suffix, &item.CreatedAt, &item.LastUsed, &item.ExpiresAt, &item.RevokedAt); err != nil {
				return fmt.Errorf("scan linked token: %w", err)
			}
			tokens = append(tokens, item)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read linked tokens: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tokens, nil
}

// PrimaryMetadata returns masked primary-token details without decrypting its credential.
func (m *Manager) PrimaryMetadata(ctx context.Context, primary Principal) (PrimaryTokenMetadata, error) {
	if primary.Kind != "primary" || primary.OwnerID == "" {
		return PrimaryTokenMetadata{}, ErrManagementForbidden
	}
	if err := m.verifyPrimaryStore(ctx, primary); err != nil {
		return PrimaryTokenMetadata{}, err
	}
	var item PrimaryTokenMetadata
	query := `SELECT ` + m.idColumn + `, token_prefix, scope, token_last4, created_at, last_used_at
		FROM api_tokens WHERE owner_id = ? AND kind = 'primary' AND revoked_at IS NULL`
	err := m.queryRow(ctx, query, []any{primary.OwnerID}, &item.ID, &item.Prefix, &item.Scope, &item.Suffix, &item.CreatedAt, &item.LastUsed)
	if err == sql.ErrNoRows {
		return PrimaryTokenMetadata{}, ErrInvalidToken
	}
	if err != nil {
		return PrimaryTokenMetadata{}, fmt.Errorf("read primary token metadata: %w", err)
	}
	return item, nil
}

// PurgeIdleOwners removes owner tokens for identities that have no favorites
// and have not used a token within the configured idle period.
func (m *Manager) PurgeIdleOwners(ctx context.Context, idleDays int) (int64, error) {
	if idleDays <= 0 {
		return 0, nil
	}
	days := int64(idleDays)
	const secondsPerDay = int64(24 * time.Hour / time.Second)
	if days > (1<<63-1)/secondsPerDay {
		return 0, fmt.Errorf("idle owner purge period is too large")
	}
	cutoff := time.Now().Unix() - days*secondsPerDay
	const batchSize = 250
	var removed int64
	for {
		ownersRemoved, rowsRemoved, err := m.purgeIdleOwnerBatch(ctx, cutoff, batchSize)
		if err != nil {
			return 0, fmt.Errorf("purge idle owners: %w", err)
		}
		removed += ownersRemoved
		if rowsRemoved == 0 {
			return removed, nil
		}
		if err := yieldPurgeBatch(ctx); err != nil {
			return 0, fmt.Errorf("purge idle owners: %w", err)
		}
	}
}

func (m *Manager) purgeIdleOwnerBatch(ctx context.Context, cutoff int64, batchSize int) (int64, int64, error) {
	var ownersRemoved, rowsRemoved int64
	err := m.db.Write(ctx, func(tx *sql.Tx) error {
		tokens, err := tx.ExecContext(ctx, `DELETE FROM api_tokens WHERE `+m.idColumn+` IN (
			SELECT t.`+m.idColumn+` FROM api_tokens t JOIN owners o ON o.id = t.owner_id
			WHERE o.id <> 'system' AND o.last_seen_at <= ?
			AND NOT EXISTS (SELECT 1 FROM favorites f WHERE f.owner_id = o.id)
			LIMIT ?
		)`, cutoff, batchSize)
		if err != nil {
			return fmt.Errorf("delete idle owner tokens: %w", err)
		}
		tokenRows, err := tokens.RowsAffected()
		if err != nil {
			return fmt.Errorf("count deleted idle owner tokens: %w", err)
		}
		owners, err := tx.ExecContext(ctx, `DELETE FROM owners WHERE id IN (
			SELECT o.id FROM owners o
			WHERE o.id <> 'system' AND o.last_seen_at <= ?
			AND NOT EXISTS (SELECT 1 FROM favorites f WHERE f.owner_id = o.id)
			AND NOT EXISTS (SELECT 1 FROM api_tokens t WHERE t.owner_id = o.id)
			LIMIT ?
		)`, cutoff, batchSize)
		if err != nil {
			return fmt.Errorf("delete idle owners: %w", err)
		}
		ownersRemoved, err = owners.RowsAffected()
		if err != nil {
			return fmt.Errorf("count purged idle owners: %w", err)
		}
		rowsRemoved = tokenRows + ownersRemoved
		return nil
	})
	return ownersRemoved, rowsRemoved, err
}

func yieldPurgeBatch(ctx context.Context) error {
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// RevokeLinked permanently revokes one linked token belonging to the owner.
func (m *Manager) RevokeLinked(ctx context.Context, primary Principal, id string) error {
	if primary.Kind != "primary" || primary.OwnerID == "" {
		return ErrManagementForbidden
	}
	return m.db.Write(ctx, func(tx *sql.Tx) error {
		if err := m.verifyPrimary(ctx, txRowQueryer{tx: tx}, primary); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE api_tokens SET revoked_at = ?, revoked_reason = 'owner_revoked' WHERE `+m.idColumn+` = ? AND owner_id = ? AND kind = 'linked' AND revoked_at IS NULL`, time.Now().Unix(), id, primary.OwnerID)
		if err != nil {
			return fmt.Errorf("revoke linked token: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("verify linked-token revocation: %w", err)
		}
		if changed != 1 {
			return ErrInvalidToken
		}
		return nil
	})
}

// OwnerDeletionCounts describes the rows deleted when an owner revokes its primary token.
type OwnerDeletionCounts struct {
	Tokens    int64
	Resources int64
	Prefix    string
}

// RevokePrimary atomically deletes an owner's favorites, owner row, and cascading tokens.
func (m *Manager) RevokePrimary(ctx context.Context, primary Principal, confirmation string) (OwnerDeletionCounts, error) {
	var counts OwnerDeletionCounts
	if primary.Kind != "primary" || primary.OwnerID == "" {
		return counts, ErrManagementForbidden
	}
	err := m.db.Write(ctx, func(tx *sql.Tx) error {
		if err := m.confirmPrimaryRevocation(ctx, tx, primary, confirmation); err != nil {
			return err
		}
		deletionCounts, err := countOwnerDeletion(ctx, tx, primary)
		if err != nil {
			return err
		}
		counts = deletionCounts
		return deleteOwnerData(ctx, tx, primary, counts)
	})
	if err != nil {
		return OwnerDeletionCounts{}, err
	}
	return counts, nil
}

func (m *Manager) confirmPrimaryRevocation(ctx context.Context, tx *sql.Tx, primary Principal, confirmation string) error {
	if err := m.verifyPrimary(ctx, txRowQueryer{tx: tx}, primary); err != nil {
		return err
	}
	var last4 string
	query := `SELECT token_last4 FROM api_tokens WHERE ` + m.idColumn + ` = ? AND owner_id = ? AND kind = 'primary' AND revoked_at IS NULL`
	if err := tx.QueryRowContext(ctx, query, primary.TokenID, primary.OwnerID).Scan(&last4); err != nil {
		if err == sql.ErrNoRows {
			return ErrInvalidToken
		}
		return fmt.Errorf("read primary-token confirmation: %w", err)
	}
	if len(confirmation) != len(last4) || subtle.ConstantTimeCompare([]byte(confirmation), []byte(last4)) != 1 {
		return ErrInvalidConfirmation
	}
	return nil
}

func countOwnerDeletion(ctx context.Context, tx *sql.Tx, primary Principal) (OwnerDeletionCounts, error) {
	counts := OwnerDeletionCounts{Prefix: primary.Prefix}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ?`, primary.OwnerID).Scan(&counts.Tokens); err != nil {
		return OwnerDeletionCounts{}, fmt.Errorf("count owner tokens: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM favorites WHERE owner_id = ?`, primary.OwnerID).Scan(&counts.Resources); err != nil {
		return OwnerDeletionCounts{}, fmt.Errorf("count owner favorites: %w", err)
	}
	return counts, nil
}

func deleteOwnerData(ctx context.Context, tx *sql.Tx, primary Principal, counts OwnerDeletionCounts) error {
	if err := deleteOwnerRows(ctx, tx, `DELETE FROM favorites WHERE owner_id = ?`, primary.OwnerID, counts.Resources, "owner favorites"); err != nil {
		return err
	}
	if err := deleteOwnerRows(ctx, tx, `DELETE FROM api_tokens WHERE owner_id = ?`, primary.OwnerID, counts.Tokens, "owner tokens"); err != nil {
		return err
	}
	return deleteOwnerRow(ctx, tx, `DELETE FROM owners WHERE id = ?`, primary.OwnerID)
}

func deleteOwnerRows(ctx context.Context, tx *sql.Tx, query, ownerID string, expected int64, label string) error {
	result, err := tx.ExecContext(ctx, query, ownerID)
	if err != nil {
		return fmt.Errorf("delete %s: %w", label, err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count deleted %s: %w", label, err)
	}
	if deleted != expected {
		return fmt.Errorf("%s count changed during revocation", label)
	}
	return nil
}

func deleteOwnerRow(ctx context.Context, tx *sql.Tx, query, ownerID string) error {
	result, err := tx.ExecContext(ctx, query, ownerID)
	if err != nil {
		return fmt.Errorf("delete owner: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("verify owner deletion: %w", err)
	}
	if deleted != 1 {
		return ErrInvalidToken
	}
	return nil
}

// UpdateLinked changes a linked token's name and expiry without changing its credential.
func (m *Manager) UpdateLinked(ctx context.Context, primary Principal, id, name string, expiresAt *int64) error {
	if primary.Kind != "primary" || primary.OwnerID == "" {
		return ErrManagementForbidden
	}
	name = strings.TrimSpace(name)
	if len(name) < 1 || len(name) > 64 {
		return fmt.Errorf("token name must be 1 to 64 characters")
	}
	return m.db.Write(ctx, func(tx *sql.Tx) error {
		if err := m.verifyPrimary(ctx, txRowQueryer{tx: tx}, primary); err != nil {
			return err
		}
		var duplicate int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE owner_id = ? AND kind = 'linked' AND `+m.idColumn+` <> ? AND lower(name) = lower(?)`, primary.OwnerID, id, name).Scan(&duplicate); err != nil {
			return fmt.Errorf("check linked-token name: %w", err)
		}
		if duplicate > 0 {
			return ErrDuplicateTokenName
		}
		result, err := tx.ExecContext(ctx, `UPDATE api_tokens SET name = ?, expires_at = ? WHERE `+m.idColumn+` = ? AND owner_id = ? AND kind = 'linked' AND revoked_at IS NULL`, name, expiresAt, id, primary.OwnerID)
		if err != nil {
			return fmt.Errorf("update linked token: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("verify linked-token update: %w", err)
		}
		if changed != 1 {
			return ErrInvalidToken
		}
		return nil
	})
}

func (m *Manager) queryRow(ctx context.Context, query string, args []any, dest ...any) error {
	return m.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		return db.QueryRowContext(readCtx, query, args...).Scan(dest...)
	})
}

type rowQueryer interface {
	QueryRowContext(context.Context, string, ...any) dbstore.RowScanner
}

type txRowQueryer struct{ tx *sql.Tx }

func (q txRowQueryer) QueryRowContext(ctx context.Context, query string, args ...any) dbstore.RowScanner {
	return q.tx.QueryRowContext(ctx, query, args...)
}

func (m *Manager) verifyPrimaryStore(ctx context.Context, primary Principal) error {
	return m.db.Read(ctx, func(readCtx context.Context, db dbstore.Reader) error {
		return m.verifyPrimary(readCtx, db, primary)
	})
}

func (m *Manager) verifyPrimary(ctx context.Context, db rowQueryer, primary Principal) error {
	var count int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE `+m.idColumn+` = ? AND owner_id = ? AND kind = 'primary' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`, primary.TokenID, primary.OwnerID, time.Now().Unix()).Scan(&count)
	if err != nil {
		return fmt.Errorf("verify primary token: %w", err)
	}
	if count != 1 {
		return ErrManagementForbidden
	}
	return nil
}

// ErrManagementForbidden is returned when a linked token attempts token management.
var ErrManagementForbidden = fmt.Errorf("token management requires the primary token")

// ErrInvalidConfirmation reports a missing or incorrect owner-delete confirmation.
var ErrInvalidConfirmation = fmt.Errorf("primary-token confirmation did not match")

// ErrLinkedTokenLimit indicates the owner already has the configured number of active linked tokens.
var ErrLinkedTokenLimit = fmt.Errorf("active linked-token limit reached")

// ErrDuplicateTokenName indicates a linked token already uses the name.
var ErrDuplicateTokenName = fmt.Errorf("linked-token name already exists")

// ErrInvalidToken intentionally represents missing, revoked, and expired tokens identically.
var ErrInvalidToken = fmt.Errorf("invalid token")

func (m *Manager) encrypt(token string) (string, string, error) {
	return m.encryptWithKey(token, m.currentEncryptionKey())
}

func (m *Manager) encryptWithKey(token, key string) (string, string, error) {
	hash := HashToken(token)
	copy, err := EncryptToken(key, token)
	if err != nil {
		return "", "", err
	}
	return hash, copy, nil
}

func generateOwnerToken() (string, error) {
	var token strings.Builder
	token.Grow(36)
	token.WriteString("own_")
	max := big.NewInt(int64(len(tokenAlphabet)))
	for range 32 {
		index, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		token.WriteByte(tokenAlphabet[index.Int64()])
	}
	return token.String(), nil
}

func isOwnerToken(token string) bool {
	if len(token) != 36 || (!strings.HasPrefix(token, "own_") && !strings.HasPrefix(token, "tok_")) {
		return false
	}
	for _, char := range token[4:] {
		if !strings.ContainsRune(tokenAlphabet, char) {
			return false
		}
	}
	return true
}

func randomID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}
