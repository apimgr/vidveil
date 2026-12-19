package pgp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/server/service/database"
)

// RecoverStagedRotation completes a committed key install, or removes staged
// files when the database fingerprint marker proves the transaction did not
// commit. It must run before any report submission can be accepted.
func RecoverStagedRotation(configDir string, db *database.AppDatabase) error {
	path := filepath.Join(SecurityDir(configDir), StagedPublicKeyFile)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		privatePath := filepath.Join(SecurityDir(configDir), StagedPrivateKeyFile)
		if _, privateErr := os.Stat(privatePath); os.IsNotExist(privateErr) {
			return nil
		} else if privateErr != nil {
			return fmt.Errorf("inspect staged PGP private key: %w", privateErr)
		}
		return RemoveStagedKeypair(configDir)
	} else if err != nil {
		return fmt.Errorf("inspect staged PGP rotation: %w", err)
	}
	fingerprint, err := StagedFingerprint(configDir)
	if err != nil {
		return fmt.Errorf("read staged PGP fingerprint: %w", err)
	}
	meta, err := GetKeypairMeta(db)
	if err != nil {
		return err
	}
	if meta != nil && meta.Fingerprint == fingerprint {
		if err := InstallStagedKeypair(configDir); err != nil {
			return fmt.Errorf("finish committed PGP rotation: %w", err)
		}
		return nil
	}
	if err := RemoveStagedKeypair(configDir); err != nil {
		return fmt.Errorf("discard uncommitted PGP rotation: %w", err)
	}
	return nil
}

// AdoptKeypairMetadata recovers metadata when key files were written before a
// prior process stopped or when an installation predates the metadata table.
func AdoptKeypairMetadata(configDir string, db *database.AppDatabase) error {
	meta, err := GetKeypairMeta(db)
	if err != nil || meta != nil {
		return err
	}
	armored, err := LoadPublicKey(configDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read PGP public key for metadata adoption: %w", err)
	}
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil || len(ring) == 0 {
		return fmt.Errorf("read PGP public key for metadata adoption: invalid key")
	}
	entity := ring[0]
	created := entity.PrimaryKey.CreationTime.UTC()
	var expires time.Time
	if identity := entity.PrimaryIdentity(); identity != nil && identity.SelfSignature != nil && identity.SelfSignature.KeyLifetimeSecs != nil {
		expires = created.Add(time.Duration(*identity.SelfSignature.KeyLifetimeSecs) * time.Second)
	}
	if expires.IsZero() {
		return fmt.Errorf("read PGP public key for metadata adoption: key expiry is unavailable")
	}
	kp := &Keypair{
		Fingerprint: strings.ToUpper(hex.EncodeToString(entity.PrimaryKey.Fingerprint)),
		CreatedAt:   created,
		ExpiresAt:   expires,
	}
	return SaveKeypairMeta(db, kp)
}

// storeQueryTimeout bounds every keypair-metadata query so a stalled DB cannot
// hang a caller (backend-rules: never run a DB query without a context timeout).
const storeQueryTimeout = 5 * time.Second

// KeypairMeta is the on-disk-independent metadata persisted in security_pgp_key_metadata.
type KeypairMeta struct {
	Fingerprint         string
	CreatedAt           time.Time
	ExpiresAt           time.Time
	LastRotatedAt       *time.Time
	KeyserversPublished []KeyserverState
	Revoked             bool
}

// KeyserverState records that the public key was published to a keyserver.
type KeyserverState struct {
	URL         string     `json:"url"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	PublishedAt time.Time  `json:"published_at,omitempty"`
	Attempts    int        `json:"attempts,omitempty"`
	NextAttempt *time.Time `json:"next_attempt,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	Permanent   bool       `json:"permanent,omitempty"`
}

// SaveKeypairMeta replaces the single keypair metadata row with the given
// keypair's details. Any prior row is removed first so the table always
// reflects the current live keypair.
func SaveKeypairMeta(db *database.AppDatabase, kp *Keypair) error {
	ctx, cancel := context.WithTimeout(context.Background(), storeQueryTimeout)
	defer cancel()
	return db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM security_pgp_key_metadata WHERE id = 1`); err != nil {
			return fmt.Errorf("clear keypair meta: %w", err)
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO security_pgp_key_metadata (id, fingerprint, created_at, expires_at, keyservers_published, revoked)
		 VALUES (1, ?, ?, ?, '[]', FALSE)`,
			kp.Fingerprint, kp.CreatedAt.UTC(), kp.ExpiresAt.UTC(),
		)
		if err != nil {
			return fmt.Errorf("insert keypair meta: %w", err)
		}
		return nil
	})
}

// SetLastRotated stamps the current keypair row's last_rotated_at column,
// recording when the keypair was most recently rotated (AI.md PART 12 keypair
// field "last_rotated_at"). It returns an error if there is no keypair row.
func SetLastRotated(db *database.AppDatabase, t time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), storeQueryTimeout)
	defer cancel()
	return db.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE security_pgp_key_metadata SET last_rotated_at = ? WHERE id = 1`,
			t.UTC(),
		)
		if err != nil {
			return fmt.Errorf("update last_rotated_at: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("no keypair row to stamp last_rotated_at")
		}
		return nil
	})
}

// MarkRevoked flags the current keypair row as revoked (AI.md PART 12 keypair
// field "revoked": set if Delete was used — the key file may be gone but the
// fingerprint stays in audit history). It returns an error if no row exists.
func MarkRevoked(db *database.AppDatabase) error {
	ctx, cancel := context.WithTimeout(context.Background(), storeQueryTimeout)
	defer cancel()
	return db.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE security_pgp_key_metadata SET revoked = TRUE WHERE id = 1`,
		)
		if err != nil {
			return fmt.Errorf("mark keypair revoked: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("no keypair row to revoke")
		}
		return nil
	})
}

// GetKeypairMeta returns the current keypair metadata, or (nil, nil) if none.
func GetKeypairMeta(db *database.AppDatabase) (*KeypairMeta, error) {
	ctx, cancel := context.WithTimeout(context.Background(), storeQueryTimeout)
	defer cancel()
	var m KeypairMeta
	var rotated sql.NullTime
	var expires sql.NullTime
	var published string
	var revoked bool
	err := db.Read(ctx, func(readCtx context.Context, readDB dbstore.Reader) error {
		return readDB.QueryRowContext(readCtx,
			`SELECT fingerprint, created_at, expires_at, last_rotated_at, keyservers_published, revoked
		 FROM security_pgp_key_metadata WHERE id = 1`,
		).Scan(&m.Fingerprint, &m.CreatedAt, &expires, &rotated, &published, &revoked)
	})
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan keypair meta: %w", err)
	}
	if rotated.Valid {
		m.LastRotatedAt = &rotated.Time
	}
	if expires.Valid {
		m.ExpiresAt = expires.Time
	}
	m.Revoked = revoked
	if published != "" {
		if err := json.Unmarshal([]byte(published), &m.KeyserversPublished); err != nil {
			return nil, fmt.Errorf("decode keyservers_published: %w", err)
		}
	}
	return &m, nil
}
