// SPDX-License-Identifier: MIT
package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestEnsureSchemaMigratesLegacyApplicationSecretRotationColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal("open legacy database:", err)
	}
	_, err = legacy.Exec(`CREATE TABLE app_secrets (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		rotated_at DATETIME,
		expires_at DATETIME,
		previous_value TEXT
	)`)
	if err == nil {
		_, err = legacy.Exec(`INSERT INTO app_secrets (key, value, created_at, rotated_at, expires_at, previous_value)
			VALUES (?, ?, ?, ?, ?, ?)`, "installation_secret", "bmV3", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(6*24*time.Hour), "b2xk")
	}
	closeErr := legacy.Close()
	if err != nil {
		t.Fatal("seed legacy application secret:", err)
	}
	if closeErr != nil {
		t.Fatal("close legacy database:", closeErr)
	}

	manager, err := NewSchemaManager(path)
	if err != nil {
		t.Fatal("open schema manager:", err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		t.Fatal("migrate legacy application secrets:", err)
	}
	if err := manager.EnsureSchema(); err != nil {
		t.Fatal("repeat schema migration:", err)
	}
	secrets, err := manager.GetAppDatabase().ReadApplicationSecrets(context.Background())
	if err != nil {
		t.Fatal("read migrated application secrets:", err)
	}
	if secrets["installation_secret"] != "bmV3" || secrets["installation_secret_previous"] != "b2xk" {
		t.Fatalf("migrated application secrets = %#v", secrets)
	}
	if _, ok := secrets["installation_secret_previous_until"]; !ok {
		t.Fatal("legacy expiry was not migrated to installation_secret_previous_until")
	}
	var stalePrevious sql.NullString
	if err := manager.GetAppDatabase().QueryRowContext(context.Background(), `SELECT previous_value FROM app_secrets WHERE name = ?`, "installation_secret").Scan(&stalePrevious); err != nil {
		t.Fatal("read legacy previous-value column:", err)
	}
	if stalePrevious.Valid {
		t.Fatal("legacy previous-value column retained migrated secret data")
	}
}

func TestEnsureSchemaCreatesCanonicalApplicationSecretColumns(t *testing.T) {
	manager, err := NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal("open schema manager:", err)
	}
	defer func() { _ = manager.Close() }()
	if err := manager.EnsureSchema(); err != nil {
		t.Fatal("create canonical schema:", err)
	}
	columns, err := manager.tableColumns(context.Background(), "app_secrets")
	if err != nil {
		t.Fatal("inspect canonical application-secret schema:", err)
	}
	for _, column := range []string{"name", "value", "updated_at"} {
		if !columns[column] {
			t.Errorf("canonical app_secrets schema is missing %q", column)
		}
	}
	if columns["key"] {
		t.Fatal("canonical app_secrets schema contains the legacy key column")
	}
}
