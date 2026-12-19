// SPDX-License-Identifier: MIT
package dbstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// ApplicationSecretsUseLegacyKey reports whether an existing app_secrets table
// still requires its legacy key column for inserts.
func ApplicationSecretsUseLegacyKey(ctx context.Context, tx *sql.Tx) (bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info("app_secrets")`)
	if err != nil {
		return false, err
	}
	foundColumn := false
	legacyKey := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var column, dataType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &column, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return false, err
		}
		foundColumn = true
		if strings.EqualFold(column, "key") {
			legacyKey = true
		}
	}
	rowsErr := rows.Err()
	closeErr := rows.Close()
	if rowsErr != nil {
		return false, rowsErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	if !foundColumn {
		return false, fmt.Errorf("app_secrets table has no columns")
	}
	return legacyKey, nil
}

// InsertApplicationSecretRow writes a named secret to either the canonical
// schema or a database that still has the legacy key column.
func InsertApplicationSecretRow(ctx context.Context, tx *sql.Tx, legacyKey bool, name, value, updatedAt string, ignoreConflict bool) error {
	verb := "INSERT INTO"
	if ignoreConflict {
		verb = "INSERT OR IGNORE INTO"
	}
	if legacyKey {
		_, err := tx.ExecContext(ctx, verb+" app_secrets (key, name, value, updated_at) VALUES (?, ?, ?, ?)", name, name, value, updatedAt)
		return err
	}
	_, err := tx.ExecContext(ctx, verb+" app_secrets (name, value, updated_at) VALUES (?, ?, ?)", name, value, updatedAt)
	return err
}
