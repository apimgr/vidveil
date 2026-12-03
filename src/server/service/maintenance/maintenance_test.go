// SPDX-License-Identifier: MIT
// Tests for the maintenance package: NewMaintenanceManager, IsMaintenanceMode,
// SetMaintenanceMode, encryptBackup, decryptBackup, and verifySQLiteIntegrity.
package maintenance

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newTestManager creates a MaintenanceManager backed by a temp directory so
// no test writes to real system paths.
func newTestManager(t *testing.T) *MaintenanceManager {
	t.Helper()
	dir := t.TempDir()
	return NewMaintenanceManager(dir, dir, "0.1.0")
}

// ---- NewMaintenanceManager ----

func TestNewMaintenanceManagerReturnsNonNil(t *testing.T) {
	m := newTestManager(t)
	if m == nil {
		t.Fatal("NewMaintenanceManager returned nil")
	}
}

func TestNewMaintenanceManagerVersionStored(t *testing.T) {
	m := newTestManager(t)
	if m.version != "0.1.0" {
		t.Errorf("version = %q, want %q", m.version, "0.1.0")
	}
}

func TestNewMaintenanceManagerPathsNonNil(t *testing.T) {
	m := newTestManager(t)
	if m.paths == nil {
		t.Error("paths must be non-nil after construction")
	}
}

// ---- IsMaintenanceMode ----

func TestIsMaintenanceModeInitiallyFalse(t *testing.T) {
	m := newTestManager(t)
	if m.IsMaintenanceMode() {
		t.Error("IsMaintenanceMode should be false before SetMaintenanceMode is called")
	}
}

// ---- SetMaintenanceMode ----

func TestSetMaintenanceModeEnableReturnsTrueOnCheck(t *testing.T) {
	m := newTestManager(t)
	if err := m.SetMaintenanceMode(true); err != nil {
		t.Fatalf("SetMaintenanceMode(true) error: %v", err)
	}
	if !m.IsMaintenanceMode() {
		t.Error("IsMaintenanceMode should be true after SetMaintenanceMode(true)")
	}
}

func TestSetMaintenanceModeDisableReturnsFalseOnCheck(t *testing.T) {
	m := newTestManager(t)
	if err := m.SetMaintenanceMode(true); err != nil {
		t.Fatalf("SetMaintenanceMode(true) error: %v", err)
	}
	if err := m.SetMaintenanceMode(false); err != nil {
		t.Fatalf("SetMaintenanceMode(false) error: %v", err)
	}
	if m.IsMaintenanceMode() {
		t.Error("IsMaintenanceMode should be false after SetMaintenanceMode(false)")
	}
}

func TestSetMaintenanceModeDisableWhenAlreadyOffNoError(t *testing.T) {
	m := newTestManager(t)
	// Calling disable when already off must not return an error
	if err := m.SetMaintenanceMode(false); err != nil {
		t.Errorf("SetMaintenanceMode(false) on an inactive flag returned error: %v", err)
	}
}

func TestSetMaintenanceModeToggle(t *testing.T) {
	m := newTestManager(t)
	for i, enabled := range []bool{true, false, true, false} {
		if err := m.SetMaintenanceMode(enabled); err != nil {
			t.Fatalf("iteration %d: SetMaintenanceMode(%v) error: %v", i, enabled, err)
		}
		if got := m.IsMaintenanceMode(); got != enabled {
			t.Errorf("iteration %d: IsMaintenanceMode() = %v, want %v", i, got, enabled)
		}
	}
}

// ---- encryptBackup ----

func TestEncryptBackupReturnsDifferentBytes(t *testing.T) {
	m := newTestManager(t)
	data := []byte("hello world backup data")
	enc, err := m.encryptBackup(data, "testpassword")
	if err != nil {
		t.Fatalf("encryptBackup error: %v", err)
	}
	if bytes.Equal(enc, data) {
		t.Error("encrypted output must differ from plaintext")
	}
}

func TestEncryptBackupMinimumLength(t *testing.T) {
	m := newTestManager(t)
	data := []byte("x")
	enc, err := m.encryptBackup(data, "p")
	if err != nil {
		t.Fatalf("encryptBackup error: %v", err)
	}
	// Header is 55 bytes, followed by the plaintext and the 16-byte GCM tag.
	if len(enc) < 55+1+16 {
		t.Errorf("encrypted length = %d, want >= 72", len(enc))
	}
}

func TestEncryptedBackupHeaderAndBaseAreAuthenticated(t *testing.T) {
	m := newTestManager(t)
	enc, err := m.encryptBackupWithBase([]byte("payload"), "secret", "full.tar.gz.enc")
	if err != nil {
		t.Fatal(err)
	}
	if string(enc[:5]) != "BKUP1" || string(enc[45:53]) == "" {
		t.Fatalf("encrypted backup header is invalid: %q", enc[:55])
	}
	if memory, iterations, parallel := binary.BigEndian.Uint32(enc[21:25]), binary.BigEndian.Uint32(enc[25:29]), binary.BigEndian.Uint32(enc[29:33]); memory != 65536 || iterations != 3 || parallel != 4 {
		t.Fatalf("Argon2id header parameters = %d/%d/%d, want 65536/3/4", memory, iterations, parallel)
	}
	baseLen := int(binary.BigEndian.Uint16(enc[53:55]))
	if baseLen != len("full.tar.gz.enc") || string(enc[55:55+baseLen]) != "full.tar.gz.enc" {
		t.Fatalf("base metadata = len %d, value %q", baseLen, enc[55:55+baseLen])
	}
	if _, err := m.decryptBackup(enc, "secret"); err != nil {
		t.Fatalf("decrypt valid archive: %v", err)
	}
	enc[55] ^= 1
	if _, err := m.decryptBackup(enc, "secret"); err == nil {
		t.Fatal("modified authenticated base filename was accepted")
	}
}

func TestDecryptBackupRejectsOversizedBaseHeaderBeforeKDF(t *testing.T) {
	m := newTestManager(t)
	enc, err := m.encryptBackup([]byte("payload"), "secret")
	if err != nil {
		t.Fatal(err)
	}
	binary.BigEndian.PutUint16(enc[53:55], 256)
	if _, err := m.decryptBackup(enc, "secret"); err == nil {
		t.Fatal("oversized base filename was accepted")
	}
}

func TestEncryptedBackupRejectsOutOfRangeKDFParameters(t *testing.T) {
	cases := []struct {
		name       string
		memory     uint32
		iterations uint32
		parallel   uint32
	}{
		{name: "memory below minimum", memory: 8191, iterations: 1, parallel: 1},
		{name: "memory above maximum", memory: 65537, iterations: 1, parallel: 1},
		{name: "iterations above maximum", memory: 8192, iterations: 4, parallel: 1},
		{name: "parallelism above maximum", memory: 8192, iterations: 1, parallel: 5},
		{name: "memory below parallelism floor", memory: 8, iterations: 1, parallel: 2},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			data := make([]byte, 55+16)
			copy(data[:5], "BKUP1")
			binary.BigEndian.PutUint32(data[21:25], test.memory)
			binary.BigEndian.PutUint32(data[25:29], test.iterations)
			binary.BigEndian.PutUint32(data[29:33], test.parallel)
			copy(data[45:53], "0123abcd")
			if _, err := newTestManager(t).decryptBackup(data, "password"); err == nil {
				t.Fatal("decrypt accepted out-of-range Argon2id parameters")
			}
			if _, err := backupKeyIDForPassword(data, "password"); err == nil {
				t.Fatal("key ID inspection accepted out-of-range Argon2id parameters")
			}
		})
	}
}

func TestEncryptBackupTwoCallsDifferentOutput(t *testing.T) {
	m := newTestManager(t)
	data := []byte("same data every time")
	enc1, err1 := m.encryptBackup(data, "password")
	enc2, err2 := m.encryptBackup(data, "password")
	if err1 != nil || err2 != nil {
		t.Fatalf("encryptBackup errors: %v, %v", err1, err2)
	}
	if bytes.Equal(enc1, enc2) {
		t.Error("two encryptions of the same data must produce different ciphertext (random salt/nonce)")
	}
}

func TestTestBackupReportsPasswordMismatch(t *testing.T) {
	m := newTestManager(t)
	archive, err := m.encryptBackup([]byte("encrypted archive payload"), "correct-password")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "archive.tar.gz.enc")
	if err := os.WriteFile(path, archive, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = m.TestBackup(path, "wrong-password")
	if err == nil || !strings.Contains(err.Error(), "password_mismatch") {
		t.Fatalf("TestBackup error = %v, want password_mismatch", err)
	}
}

// ---- decryptBackup ----

func TestDecryptBackupRoundTrip(t *testing.T) {
	m := newTestManager(t)
	original := []byte("round-trip payload 1234567890")
	enc, err := m.encryptBackup(original, "secret")
	if err != nil {
		t.Fatalf("encryptBackup error: %v", err)
	}
	dec, err := m.decryptBackup(enc, "secret")
	if err != nil {
		t.Fatalf("decryptBackup error: %v", err)
	}
	if !bytes.Equal(dec, original) {
		t.Errorf("decrypted = %q, want %q", dec, original)
	}
}

func TestDecryptBackupWrongPasswordReturnsError(t *testing.T) {
	m := newTestManager(t)
	enc, err := m.encryptBackup([]byte("data"), "correctpass")
	if err != nil {
		t.Fatalf("encryptBackup error: %v", err)
	}
	_, err = m.decryptBackup(enc, "wrongpass")
	if err == nil {
		t.Error("expected error when decrypting with wrong password")
	}
}

func TestDecryptBackupDataTooShortReturnsError(t *testing.T) {
	m := newTestManager(t)
	// Fewer than 28 bytes (salt+nonce minimum)
	_, err := m.decryptBackup(make([]byte, 10), "anypassword")
	if err == nil {
		t.Error("expected error for data shorter than 28 bytes")
	}
}

func TestDecryptBackupEmptyDataReturnsError(t *testing.T) {
	m := newTestManager(t)
	_, err := m.decryptBackup([]byte{}, "password")
	if err == nil {
		t.Error("expected error for empty encrypted data")
	}
}

func TestDecryptBackupExactly27BytesReturnsError(t *testing.T) {
	m := newTestManager(t)
	// 27 bytes is one byte under the minimum (salt=16, nonce=12 → 28)
	_, err := m.decryptBackup(make([]byte, 27), "password")
	if err == nil {
		t.Error("expected error for 27-byte input (below minimum 28)")
	}
}

// ---- verifySQLiteIntegrity ----

func TestVerifySQLiteIntegrityEmptyBytesReturnsError(t *testing.T) {
	if err := verifySQLiteIntegrity([]byte{}); err == nil {
		t.Error("expected error for empty byte slice")
	}
}

func TestVerifySQLiteIntegrityNonSQLiteDataReturnsError(t *testing.T) {
	if err := verifySQLiteIntegrity([]byte("this is not a database file at all")); err == nil {
		t.Error("expected error for non-SQLite data")
	}
}

func TestVerifySQLiteIntegrityTooSmallReturnsError(t *testing.T) {
	// Only 5 bytes — well under the 16-byte SQLite magic header
	if err := verifySQLiteIntegrity([]byte("SQL")); err == nil {
		t.Error("expected error for data shorter than SQLite magic header")
	}
}

func TestVerifySQLiteIntegrityWrongMagicReturnsError(t *testing.T) {
	// Exactly 16 bytes but wrong content
	if err := verifySQLiteIntegrity([]byte("SQLite format 4\x00")); err == nil {
		t.Error("expected error for data with wrong SQLite magic header")
	}
}

func TestVerifySQLiteIntegrityValidMagicReturnsNil(t *testing.T) {
	// Valid SQLite magic header followed by padding to satisfy length check
	magic := make([]byte, 100)
	copy(magic, "SQLite format 3\x00")
	if err := verifySQLiteIntegrity(magic); err != nil {
		t.Errorf("expected nil error for valid SQLite magic header: %v", err)
	}
}

func TestValidateArchiveEntryNameRejectsNUL(t *testing.T) {
	if err := validateArchiveEntryName("config/server\x00.yml"); err == nil {
		t.Fatal("validateArchiveEntryName accepted an entry containing NUL")
	}
}
