// SPDX-License-Identifier: MIT
package pgp

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAdoptKeypairMetadataFromPublicKey(t *testing.T) {
	db := newTestDB(t)
	configDir := t.TempDir()
	keypair, err := GenerateKeypair("VidVeil Security", "security@example.com", DefaultValidity)
	if err != nil {
		t.Fatal(err)
	}
	securityDir := SecurityDir(configDir)
	if err := os.MkdirAll(securityDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(securityDir, PublicKeyFile), keypair.PublicArmored, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := AdoptKeypairMetadata(configDir, db); err != nil {
		t.Fatalf("AdoptKeypairMetadata: %v", err)
	}
	meta, err := GetKeypairMeta(db)
	if err != nil {
		t.Fatalf("GetKeypairMeta: %v", err)
	}
	if meta == nil || meta.Fingerprint != keypair.Fingerprint {
		t.Fatalf("adopted metadata = %+v, want fingerprint %s", meta, keypair.Fingerprint)
	}
	if !meta.CreatedAt.Equal(keypair.CreatedAt.Truncate(time.Second)) || meta.ExpiresAt.Sub(keypair.ExpiresAt.Truncate(time.Second)) > time.Second || meta.ExpiresAt.Sub(keypair.ExpiresAt.Truncate(time.Second)) < -time.Second {
		t.Fatalf("adopted dates = %s / %s, want %s / %s", meta.CreatedAt, meta.ExpiresAt, keypair.CreatedAt, keypair.ExpiresAt)
	}
	if meta.LastRotatedAt != nil {
		t.Fatalf("adopted last_rotated_at = %s, want NULL", meta.LastRotatedAt)
	}
}
