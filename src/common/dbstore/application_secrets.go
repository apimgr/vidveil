// SPDX-License-Identifier: MIT
package dbstore

import (
	"database/sql"
)

func InsertApplicationSecretRow(tx *sql.Tx, name, value, updatedAt string, ignoreConflict bool) error {
	verb := "INSERT INTO"
	if ignoreConflict {
		verb = "INSERT OR IGNORE INTO"
	}
	_, err := tx.Exec(verb+" app_secrets (name, value, updated_at) VALUES (?, ?, ?)", name, value, updatedAt)
	return err
}
