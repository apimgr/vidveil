// SPDX-License-Identifier: MIT
// AI.md PART 11: sensitive project-secret rotation.
package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/common/terminal"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/apitoken"
	"github.com/apimgr/vidveil/src/server/service/database"
	"github.com/apimgr/vidveil/src/server/service/logging"
	"github.com/apimgr/vidveil/src/server/service/pgp"
	"github.com/apimgr/vidveil/src/server/service/secreport"
	"github.com/apimgr/vidveil/src/server/service/secret"
)

// handleMaintenanceSecret implements --maintenance secret rotate <name>.
func handleMaintenanceSecret(arg, configDir, dataDir string) error {
	fields := strings.Fields(arg)
	binaryName := filepath.Base(os.Args[0])
	usage := fmt.Sprintf("Usage: %s --maintenance secret rotate <installation_secret|encryption_key>", binaryName)
	if len(fields) != 2 || fields[0] != "rotate" {
		return fmt.Errorf("invalid secret action or arguments\n   %s", usage)
	}
	name := fields[1]
	if name != "installation_secret" && name != "encryption_key" {
		return fmt.Errorf("unsupported secret name %q (cookie_signing_key and csrf_token_secret are auto-rotated only)\n   %s", name, usage)
	}
	if err := authorizeSensitiveOperation(configDir, dataDir); err != nil {
		return err
	}
	if promptLine("Type ROTATE to confirm: ") != "ROTATE" {
		return fmt.Errorf("rotation cancelled: typed confirmation did not match ROTATE")
	}

	var err error
	switch name {
	case "installation_secret":
		err = rotateInstallationSecret(configDir, dataDir)
	case "encryption_key":
		err = rotateEncryptionKey(configDir, dataDir)
	}
	if err != nil {
		return fmt.Errorf("secret rotation failed: %w", err)
	}
	fmt.Println(terminal.StatusIcon(true) + " Secret rotated: " + name)
	return nil
}

func openSecretDB(configDir, dataDir string) (*database.SchemaManager, error) {
	appConfig, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return nil, err
	}
	mgr, err := openConfiguredSchemaManager(appConfig, configDir, dataDir)
	if err != nil {
		return nil, err
	}
	if err := mgr.RunMigrations(); err != nil {
		_ = mgr.Close()
		return nil, err
	}
	return mgr, nil
}

func rotateInstallationSecret(configDir, dataDir string) error {
	mgr, err := openSecretDB(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = mgr.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	secrets := secret.NewManager(mgr.GetAppDatabase())
	if err := secrets.EnsureSecrets(ctx); err != nil {
		return err
	}
	old, err := secrets.GetInstallationSecret(ctx)
	if err != nil {
		return err
	}
	priv, privErr := pgp.LoadPrivateKey(configDir, old)
	if privErr != nil && !os.IsNotExist(privErr) {
		return fmt.Errorf("decrypt PGP private key: %w", privErr)
	}
	if err := secrets.Rotate(ctx, secret.InstallationSecret); err != nil {
		return err
	}
	newSecret, err := secrets.GetInstallationSecret(ctx)
	if err != nil {
		return err
	}
	if privErr == nil {
		kp, _, _, err := pgp.ParsePrivateKey(priv)
		if err != nil {
			return fmt.Errorf("parse PGP private key: %w", err)
		}
		if err := pgp.WriteKeypair(configDir, kp, newSecret); err != nil {
			return fmt.Errorf("re-encrypt PGP private key: %w", err)
		}
	}
	return emitSecretRotationAudit(configDir, dataDir, "security.installation_secret_rotated")
}

func rotateEncryptionKey(configDir, dataDir string) error {
	cfg, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	old := cfg.Server.Security.EncryptionKey
	if len(old) == 0 {
		return fmt.Errorf("security.encryption_key is not configured")
	}
	mgr, err := openSecretDB(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = mgr.Close() }()
	db := mgr.GetAppDatabase()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if unlock := secreport.LockKeyRotation(); unlock != nil {
		defer unlock()
	}
	if err := prepareEncryptionKeyRotation(ctx, db, old); err != nil {
		return err
	}
	newKey, newVersion, err := stageEncryptionKeyRotation(ctx, db, configDir, cfg.Server.Security.EncryptionKeyVersion, old)
	if err != nil {
		return err
	}
	return activateEncryptionKeyRotation(ctx, db, configDir, dataDir, cfg, old, newKey, newVersion)
}

func prepareEncryptionKeyRotation(ctx context.Context, db *database.AppDatabase, old string) error {
	if err := secret.ImportLegacyPreviousEncryptionKey(ctx, db, old); err != nil {
		return err
	}
	exists, err := secret.PreviousEncryptionKeyExists(ctx, db)
	if err != nil || !exists {
		return err
	}
	previous, valid, err := secret.LoadPreviousEncryptionKey(ctx, db, old, time.Now().UTC())
	if err != nil {
		return err
	}
	if !valid {
		previous = ""
	}
	if err := completeEncryptionKeyRotation(ctx, db, old, previous); err != nil {
		return fmt.Errorf("cannot rotate again until previous encryption-key data is complete: %w", err)
	}
	return db.Write(ctx, func(tx *sql.Tx) error {
		return secret.DeletePreviousEncryptionKey(ctx, tx)
	})
}

func stageEncryptionKeyRotation(ctx context.Context, db *database.AppDatabase, configDir string, currentVersion int, old string) (string, int, error) {
	newBytes := make([]byte, 32)
	if _, err := rand.Read(newBytes); err != nil {
		return "", 0, err
	}
	newKey := hex.EncodeToString(newBytes)
	newVersion := currentVersion + 1
	if newVersion < 1 {
		newVersion = 1
	}
	if err := config.StageEncryptionKey(configDir, newKey, newVersion); err != nil {
		return "", 0, fmt.Errorf("stage rotated encryption key: %w", err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_prefix = token_prefix WHERE id = ''`); err != nil {
			return err
		}
		return secret.StorePreviousEncryptionKey(ctx, tx, old, newKey, time.Now().UTC().Add(30*24*time.Hour))
	}); err != nil {
		return "", 0, fmt.Errorf("persist wrapped previous encryption key: %w", err)
	}
	return newKey, newVersion, nil
}

func activateEncryptionKeyRotation(ctx context.Context, db *database.AppDatabase, configDir, dataDir string, cfg *config.AppConfig, old, newKey string, newVersion int) error {
	cfg.Server.Security.EncryptionKey = newKey
	cfg.Server.Security.EncryptionKeyVersion = newVersion
	if err := config.InstallStagedEncryptionKey(configDir); err != nil {
		return fmt.Errorf("activate rotated encryption key; staged recovery state retained: %w", err)
	}
	if err := completeEncryptionKeyRotation(ctx, db, newKey, old); err != nil {
		return fmt.Errorf("rotation key saved; eager re-encryption will resume at startup: %w", err)
	}
	if err := emitSecretRotationAudit(configDir, dataDir, "security.encryption_key_rotated"); err != nil {
		return err
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		return secret.DeletePendingEncryptionKey(ctx, tx)
	}); err != nil {
		return err
	}
	return nil
}

// recoverStagedEncryptionKey resumes an interrupted rotation from the durable
// secrets.yml.new file before normal key recovery and re-encryption run.
func recoverStagedEncryptionKey(ctx context.Context, db *database.AppDatabase, configDir, currentKey string) (string, int, bool, error) {
	newKey, version, exists, err := config.LoadStagedEncryptionKey(configDir)
	if err != nil || !exists {
		return currentKey, 0, false, err
	}
	if newKey == currentKey {
		if err := config.InstallStagedEncryptionKey(configDir); err != nil {
			return "", 0, false, err
		}
		return currentKey, version, false, nil
	}
	existsPrevious, err := secret.PreviousEncryptionKeyExists(ctx, db)
	if err != nil {
		return "", 0, false, err
	}
	if !existsPrevious {
		if err := db.Write(ctx, func(tx *sql.Tx) error {
			return secret.StorePreviousEncryptionKey(ctx, tx, currentKey, newKey, time.Now().UTC().Add(30*24*time.Hour))
		}); err != nil {
			return "", 0, false, fmt.Errorf("resume wrapped previous encryption-key write: %w", err)
		}
	} else {
		previous, valid, err := secret.LoadPreviousEncryptionKey(ctx, db, newKey, time.Now().UTC())
		if err == nil && valid && previous != currentKey {
			return "", 0, false, fmt.Errorf("staged encryption key does not match persisted rotation state")
		}
		if err != nil || !valid {
			if err := db.Write(ctx, func(tx *sql.Tx) error {
				return secret.StorePreviousEncryptionKey(ctx, tx, currentKey, newKey, time.Now().UTC().Add(30*24*time.Hour))
			}); err != nil {
				return "", 0, false, fmt.Errorf("resume incomplete wrapped previous encryption-key write: %w", err)
			}
		}
	}
	if err := config.InstallStagedEncryptionKey(configDir); err != nil {
		return "", 0, false, err
	}
	return newKey, version, true, nil
}

// completeEncryptionKeyRotation eagerly rewrites any AES data still readable
// only with the wrapped grace-period key. It is safe to rerun after a crash.
func completeEncryptionKeyRotation(ctx context.Context, db *database.AppDatabase, currentKey, previousKey string) error {
	const batch = 100
	if err := completeAPITokenEncryptionRotation(ctx, db, currentKey, previousKey, batch); err != nil {
		return err
	}
	return completeSecurityReportEncryptionRotation(ctx, db, currentKey, previousKey, batch)
}

type encryptedAPIToken struct {
	id, hash, token string
}

func completeAPITokenEncryptionRotation(ctx context.Context, db *database.AppDatabase, currentKey, previousKey string, batch int) error {
	for offset := 0; ; offset += batch {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, err := rotateAPITokenBatch(ctx, db, currentKey, previousKey, batch, offset)
		if err != nil {
			return err
		}
		if count < batch {
			break
		}
		if err := yieldRotationBatch(ctx); err != nil {
			return err
		}
	}
	return nil
}

func rotateAPITokenBatch(ctx context.Context, db *database.AppDatabase, currentKey, previousKey string, batch, offset int) (int, error) {
	count := 0
	err := db.Write(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, token_hash, token_enc FROM api_tokens ORDER BY id LIMIT ? OFFSET ?`, batch, offset)
		if err != nil {
			return fmt.Errorf("read owner-token encryption state: %w", err)
		}
		items := make([]encryptedAPIToken, 0, batch)
		for rows.Next() {
			var value encryptedAPIToken
			if err := rows.Scan(&value.id, &value.hash, &value.token); err != nil {
				_ = rows.Close()
				return err
			}
			items = append(items, value)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		count = len(items)
		for _, item := range items {
			if err := rotateAPIToken(ctx, tx, item, currentKey, previousKey); err != nil {
				return err
			}
		}
		return nil
	})
	return count, err
}

func rotateAPIToken(ctx context.Context, tx *sql.Tx, item encryptedAPIToken, currentKey, previousKey string) error {
	hash, usedPrevious, err := apitoken.DecryptHashWithPrevious(currentKey, previousKey, item.hash)
	if err != nil {
		return fmt.Errorf("decrypt API token digest %s during recovery: %w", item.id, err)
	}
	if usedPrevious {
		if _, err := tx.ExecContext(ctx, `UPDATE api_tokens SET token_hash = ? WHERE id = ?`, hash, item.id); err != nil {
			return err
		}
	}
	if item.token == "" {
		return nil
	}
	token, usedPrevious, err := apitoken.DecryptTokenWithPrevious(currentKey, previousKey, item.token)
	if err != nil {
		return fmt.Errorf("decrypt API token %s during recovery: %w", item.id, err)
	}
	if !usedPrevious {
		return nil
	}
	encrypted, err := apitoken.EncryptToken(currentKey, token)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE api_tokens SET token_enc = ? WHERE id = ?`, encrypted, item.id)
	return err
}

func completeSecurityReportEncryptionRotation(ctx context.Context, db *database.AppDatabase, currentKey, previousKey string, batch int) error {
	for _, field := range []struct{ column, label string }{{"body_enc", "security report"}, {"contact_enc", "security contact"}} {
		for offset := 0; ; offset += batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			count, err := rotateSecurityReportBatch(ctx, db, currentKey, previousKey, field.column, field.label, batch, offset)
			if err != nil {
				return err
			}
			if count < batch {
				break
			}
			if err := yieldRotationBatch(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

type encryptedSecurityValue struct {
	id   string
	data []byte
}

func rotateSecurityReportBatch(ctx context.Context, db *database.AppDatabase, currentKey, previousKey, column, label string, batch, offset int) (int, error) {
	count := 0
	err := db.Write(ctx, func(tx *sql.Tx) error {
		items, err := readSecurityReportBatch(ctx, tx, column, label, batch, offset)
		if err != nil {
			return err
		}
		count = len(items)
		for _, item := range items {
			if err := rotateSecurityReportValue(ctx, tx, item, column, label, currentKey, previousKey); err != nil {
				return err
			}
		}
		return nil
	})
	return count, err
}

func readSecurityReportBatch(ctx context.Context, tx *sql.Tx, column, label string, batch, offset int) ([]encryptedSecurityValue, error) {
	query := `SELECT tracking_id, ` + column + ` FROM security_reports WHERE ` + column + ` IS NOT NULL`
	if column == "body_enc" {
		query += ` AND body_alg = ? ORDER BY tracking_id LIMIT ? OFFSET ?`
	} else {
		query += ` ORDER BY tracking_id LIMIT ? OFFSET ?`
	}
	var rows *sql.Rows
	var err error
	if column == "body_enc" {
		rows, err = tx.QueryContext(ctx, query, string(secreport.EncryptionMethodAES), batch, offset)
	} else {
		rows, err = tx.QueryContext(ctx, query, batch, offset)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s during recovery: %w", label, err)
	}
	defer func() { _ = rows.Close() }()
	items := make([]encryptedSecurityValue, 0, batch)
	for rows.Next() {
		var item encryptedSecurityValue
		if err := rows.Scan(&item.id, &item.data); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return items, nil
}

func rotateSecurityReportValue(ctx context.Context, tx *sql.Tx, item encryptedSecurityValue, column, label, currentKey, previousKey string) error {
	_, err := secreport.DecryptAESGCM(currentKey, item.data)
	if err == nil {
		return nil
	}
	if previousKey == "" {
		return fmt.Errorf("decrypt %s %s with current encryption key: %w", label, item.id, err)
	}
	plain, err := secreport.DecryptAESGCM(previousKey, item.data)
	if err != nil {
		return fmt.Errorf("decrypt %s %s with current or previous encryption key: %w", label, item.id, err)
	}
	encrypted, err := secreport.EncryptAESGCM(currentKey, plain)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE security_reports SET `+column+` = ?, updated_at = CURRENT_TIMESTAMP WHERE tracking_id = ?`, encrypted, item.id)
	return err
}

func yieldRotationBatch(ctx context.Context) error {
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func emitSecretRotationAudit(configDir, dataDir, event string) error {
	cfg, _, err := config.LoadAppConfig(configDir, dataDir)
	if err != nil {
		return fmt.Errorf("audit log unavailable: %w", err)
	}
	logger, err := logging.NewAppLogger(cfg)
	if err != nil {
		return fmt.Errorf("audit log unavailable: %w", err)
	}
	defer logger.Close()
	operator := "root"
	if u, e := user.Current(); e == nil {
		operator = u.Username
	}
	logger.Audit(event, operator, "operator", localOperatorIP(), "success", map[string]interface{}{"grace_period": map[string]string{"security.installation_secret_rotated": "7d", "security.encryption_key_rotated": "30d"}[event]})
	return nil
}
