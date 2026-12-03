// SPDX-License-Identifier: MIT
package maintenance

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/server/service/database"
)

func TestUpdateCheckStateUpsertAndRead(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TABLE update_check_state (
			id TEXT PRIMARY KEY, channel TEXT NOT NULL, current_version TEXT NOT NULL,
			latest_version TEXT NOT NULL, available INTEGER NOT NULL, checked_at INTEGER NOT NULL
		)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	manager := NewMaintenanceManager("", "", "1.2.3")
	manager.SetDatabase(db)
	first := time.Date(2026, 12, 1, 20, 15, 0, 0, time.FixedZone("offset", -5*60*60))
	if err := manager.RecordUpdateCheck(context.Background(), &UpdateInfo{
		CurrentVersion: "1.2.3", LatestVersion: "1.3.0", UpdateAvailable: true,
	}, first); err != nil {
		t.Fatal(err)
	}
	second := first.Add(3 * time.Hour)
	if err := manager.RecordUpdateCheck(context.Background(), &UpdateInfo{
		CurrentVersion: "1.2.3", LatestVersion: "1.2.3", UpdateAvailable: false,
	}, second); err != nil {
		t.Fatal(err)
	}
	state, err := manager.ReadUpdateCheckState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.Channel != "stable" || state.CurrentVersion != "1.2.3" || state.LatestVersion != "1.2.3" || state.Available {
		t.Fatalf("persisted state = %#v", state)
	}
	if !state.CheckedAt.Equal(second.UTC()) || state.CheckedAt.Location() != time.UTC {
		t.Errorf("checked_at = %s, want %s UTC", state.CheckedAt, second.UTC())
	}
}

func TestRecordUpdateCheckDefaultsLatestToCurrent(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TABLE update_check_state (
			id TEXT PRIMARY KEY, channel TEXT NOT NULL, current_version TEXT NOT NULL,
			latest_version TEXT NOT NULL, available INTEGER NOT NULL, checked_at INTEGER NOT NULL
		)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	manager := NewMaintenanceManager("", "", "1.2.3")
	manager.SetDatabase(db)
	if err := manager.RecordUpdateCheck(context.Background(), &UpdateInfo{CurrentVersion: "1.2.3"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	state, err := manager.ReadUpdateCheckState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.LatestVersion != state.CurrentVersion {
		t.Errorf("latest version = %q, want current version %q", state.LatestVersion, state.CurrentVersion)
	}
}

func TestClaimUpdateAvailableNotificationOnlyOncePerVersion(t *testing.T) {
	db, err := database.NewAppDatabase(database.DatabaseConfig{Driver: database.DriverSQLite, Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TABLE server_state (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	manager := NewMaintenanceManager("", "", "1.2.3")
	manager.SetDatabase(db)
	first, err := manager.ClaimUpdateAvailableNotification(context.Background(), "1.3.0")
	if err != nil || !first {
		t.Fatalf("first notification claim = %t, err=%v; want true", first, err)
	}
	second, err := manager.ClaimUpdateAvailableNotification(context.Background(), "1.3.0")
	if err != nil || second {
		t.Fatalf("duplicate notification claim = %t, err=%v; want false", second, err)
	}
	third, err := manager.ClaimUpdateAvailableNotification(context.Background(), "1.4.0")
	if err != nil || !third {
		t.Fatalf("new-version notification claim = %t, err=%v; want true", third, err)
	}
}
