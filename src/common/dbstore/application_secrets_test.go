// SPDX-License-Identifier: MIT
package dbstore

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

func TestApplicationSecretsUseLegacyKey(t *testing.T) {
	for _, test := range []struct {
		name       string
		createSQL  string
		wantLegacy bool
	}{
		{
			name:       "legacy schema",
			createSQL:  `CREATE TABLE app_secrets (key TEXT, name TEXT, value TEXT, updated_at TEXT)`,
			wantLegacy: true,
		},
		{
			name:      "canonical schema",
			createSQL: `CREATE TABLE app_secrets (name TEXT, value TEXT, updated_at TEXT)`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.Exec(test.createSQL); err != nil {
				t.Fatal(err)
			}
			tx, err := db.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()

			got, err := ApplicationSecretsUseLegacyKey(context.Background(), tx)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.wantLegacy {
				t.Fatalf("legacy key detection = %t, want %t", got, test.wantLegacy)
			}
		})
	}
}
