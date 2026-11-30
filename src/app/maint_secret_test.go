package app

import (
	"context"
	"database/sql"
	"github.com/apimgr/vidveil/src/common/dbstore"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/apimgr/vidveil/src/server/service/secret"
	"github.com/google/uuid"
)

func TestHandleMaintenanceSecretArgumentValidation(t *testing.T) {
	for _, arg := range []string{"", "rotate", "generate installation_secret", "rotate installation_secret extra"} {
		err := handleMaintenanceSecret(arg, t.TempDir(), t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "Usage:") {
			t.Errorf("arg %q: got %v, want usage error", arg, err)
		}
	}
}

func TestRotateEncryptionKeyReencryptsAllAtRestData(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dataDir := filepath.Join(base, "data")
	cfg, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	oldKey := cfg.Server.Security.EncryptionKey
	mgr, err := openSecretDB(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	db := mgr.GetAppDatabase()
	ownerID := "test-owner"
	if err := execDatabaseTest(db, `INSERT INTO owners (id) VALUES (?)`, ownerID); err != nil {
		_ = mgr.Close()
		t.Fatal(err)
	}
	rawToken := "own_" + strings.Repeat("a", 32)
	hash := apitoken.HashToken(rawToken)
	storedHash, err := apitoken.EncryptHash(oldKey, hash)
	if err != nil {
		_ = mgr.Close()
		t.Fatal(err)
	}
	storedToken, err := apitoken.EncryptToken(oldKey, rawToken)
	if err != nil {
		_ = mgr.Close()
		t.Fatal(err)
	}
	tokenID, err := uuid.NewV7()
	if err != nil {
		_ = mgr.Close()
		t.Fatal(err)
	}
	if err := execDatabaseTest(db, `INSERT INTO api_tokens (id, owner_id, kind, token_hash, token_prefix, token_last4, token_enc) VALUES (?, ?, 'primary', ?, ?, ?, ?)`, tokenID.String(), ownerID, storedHash, rawToken[:12], rawToken[len(rawToken)-4:], storedToken); err != nil {
		_ = mgr.Close()
		t.Fatal(err)
	}
	reportBody, err := secreport.EncryptAESGCM(oldKey, []byte("sensitive report"))
	if err != nil {
		_ = mgr.Close()
		t.Fatal(err)
	}
	contact, err := secreport.EncryptAESGCM(oldKey, []byte(`{"email":"researcher@example.com"}`))
	if err != nil {
		_ = mgr.Close()
		t.Fatal(err)
	}
	if err := execDatabaseTest(db, `INSERT INTO security_reports (tracking_id, id_window, severity, component, body_enc, body_alg, contact_enc, token_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, "test-report", 1, "low", "test", reportBody, string(secreport.EncryptionMethodAES), contact, "test-hash"); err != nil {
		_ = mgr.Close()
		t.Fatal(err)
	}
	if err := mgr.Close(); err != nil {
		t.Fatal(err)
	}

	if err := rotateEncryptionKey(configDir, dataDir); err != nil {
		t.Fatal(err)
	}
	updated, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	newKey := updated.Server.Security.EncryptionKey
	if newKey == oldKey {
		t.Fatal("encryption-key rotation kept the previous key")
	}
	mgr, err = openSecretDB(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	var rotatedHash string
	if err := queryDatabaseTest(mgr.GetAppDatabase(), `SELECT token_hash FROM api_tokens WHERE id = ?`, []any{tokenID.String()}, func(row dbstore.RowScanner) error { return row.Scan(&rotatedHash) }); err != nil {
		t.Fatal(err)
	}
	if got, err := apitoken.DecryptHash(newKey, rotatedHash); err != nil || got != hash {
		t.Fatalf("rotated API-token digest = (%q, %v), want original digest", got, err)
	}
	var rotatedToken string
	if err := queryDatabaseTest(mgr.GetAppDatabase(), `SELECT token_enc FROM api_tokens WHERE id = ?`, []any{tokenID.String()}, func(row dbstore.RowScanner) error { return row.Scan(&rotatedToken) }); err != nil {
		t.Fatal(err)
	}
	if got, err := apitoken.DecryptToken(newKey, rotatedToken); err != nil || got != rawToken {
		t.Fatalf("rotated API-token copy = (%q, %v), want original token", got, err)
	}
	var rotatedBody []byte
	if err := queryDatabaseTest(mgr.GetAppDatabase(), `SELECT body_enc FROM security_reports WHERE tracking_id = ?`, []any{"test-report"}, func(row dbstore.RowScanner) error { return row.Scan(&rotatedBody) }); err != nil {
		t.Fatal(err)
	}
	plain, err := secreport.DecryptAESGCM(newKey, rotatedBody)
	if err != nil || string(plain) != "sensitive report" {
		t.Fatalf("rotated report body = (%q, %v), want original body", plain, err)
	}
	var rotatedContact []byte
	if err := queryDatabaseTest(mgr.GetAppDatabase(), `SELECT contact_enc FROM security_reports WHERE tracking_id = ?`, []any{"test-report"}, func(row dbstore.RowScanner) error { return row.Scan(&rotatedContact) }); err != nil {
		t.Fatal(err)
	}
	contactPlain, err := secreport.DecryptAESGCM(newKey, rotatedContact)
	if err != nil || string(contactPlain) != `{"email":"researcher@example.com"}` {
		t.Fatalf("rotated report contact = (%q, %v), want original contact", contactPlain, err)
	}
	previousKey, valid, err := secret.LoadPreviousEncryptionKey(context.Background(), mgr.GetAppDatabase(), newKey, time.Now().UTC())
	if err != nil || !valid || previousKey != oldKey {
		t.Fatal("rotation did not preserve previous encryption key for the grace period")
	}
	if _, err := os.Stat(filepath.Join(configDir, "secrets.yml.new")); !os.IsNotExist(err) {
		t.Fatalf("staged secrets file remains after completed rotation: %v", err)
	}
}

func TestRecoverStagedEncryptionKeyPersistsPreviousBeforeActivation(t *testing.T) {
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	dataDir := filepath.Join(base, "data")
	cfg, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	oldKey := cfg.Server.Security.EncryptionKey
	newKey := strings.Repeat("c", 64)
	if err := config.StageEncryptionKey(configDir, newKey, cfg.Server.Security.EncryptionKeyVersion+1); err != nil {
		t.Fatal(err)
	}
	mgr, err := openSecretDB(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Close() }()
	ctx := context.Background()
	gotKey, version, recovered, err := recoverStagedEncryptionKey(ctx, mgr.GetAppDatabase(), configDir, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if !recovered || gotKey != newKey || version != cfg.Server.Security.EncryptionKeyVersion+1 {
		t.Fatalf("recoverStagedEncryptionKey() = (%q, %d, %v), want staged key, next version, recovered", gotKey, version, recovered)
	}
	previousKey, valid, err := secret.LoadPreviousEncryptionKey(ctx, mgr.GetAppDatabase(), newKey, time.Now().UTC())
	if err != nil || !valid || previousKey != oldKey {
		t.Fatalf("recovered previous key = (%q, %v, %v), want original key", previousKey, valid, err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "secrets.yml.new")); !os.IsNotExist(err) {
		t.Fatalf("staged secrets file remains after recovery: %v", err)
	}
	updated, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Server.Security.EncryptionKey != newKey {
		t.Fatal("recovered encryption key was not installed in secrets.yml")
	}
}

func execDatabaseTest(db *database.AppDatabase, query string, args ...any) error {
	return db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	})
}

func queryDatabaseTest(db *database.AppDatabase, query string, args []any, scan func(dbstore.RowScanner) error) error {
	return db.Read(context.Background(), func(ctx context.Context, readDB dbstore.Reader) error {
		return scan(readDB.QueryRowContext(ctx, query, args...))
	})
}

func TestHandleMaintenanceSecretRejectsAutomaticSecrets(t *testing.T) {
	for _, name := range []string{"cookie_signing_key", "csrf_token_secret", "unknown"} {
		err := handleMaintenanceSecret("rotate "+name, t.TempDir(), t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "unsupported secret name") {
			t.Errorf("name %q: got %v, want rejection", name, err)
		}
	}
}
