// SPDX-License-Identifier: MIT
package cve

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func trivyTestDatabase(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "trivy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open test Trivy database: %v", err)
	}
	if _, err := db.Exec("CREATE TABLE test (id INTEGER PRIMARY KEY)"); err != nil {
		_ = db.Close()
		t.Fatalf("create test Trivy database table: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close test Trivy database: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read test Trivy database: %v", err)
	}
	return data
}

func trivyTestLayer(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	archive := tar.NewWriter(gz)
	for name, contents := range files {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(contents)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatalf("write archive header: %v", err)
		}
		if _, err := archive.Write(contents); err != nil {
			t.Fatalf("write archive contents: %v", err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatalf("close Trivy test archive: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close compressed Trivy test archive: %v", err)
	}
	return compressed.Bytes()
}

func TestExtractTrivyLayerAndValidateDatabase(t *testing.T) {
	directory := t.TempDir()
	metadata, err := json.Marshal(trivyMetadata{Version: 2, UpdatedAt: time.Now().UTC().Add(-time.Hour), NextUpdate: time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatalf("encode Trivy metadata: %v", err)
	}
	archive := trivyTestLayer(t, map[string][]byte{"trivy.db": trivyTestDatabase(t), "metadata.json": metadata})
	if err := extractTrivyLayer(bytes.NewReader(archive), directory); err != nil {
		t.Fatalf("extract Trivy database layer: %v", err)
	}
	if !trivyDataValid(directory) {
		t.Fatal("extracted Trivy database and metadata should validate")
	}
}

func TestExtractTrivyLayerRejectsDuplicateDatabaseEntries(t *testing.T) {
	directory := t.TempDir()
	metadata := []byte(fmt.Sprintf(`{"Version":2,"UpdatedAt":%q,"NextUpdate":%q}`, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), time.Now().UTC().Add(time.Hour).Format(time.RFC3339)))
	database := trivyTestDatabase(t)
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	archive := tar.NewWriter(gz)
	for _, item := range []struct {
		name string
		data []byte
	}{{"trivy.db", database}, {"trivy.db", database}, {"metadata.json", metadata}} {
		if err := archive.WriteHeader(&tar.Header{Name: item.name, Mode: 0o644, Size: int64(len(item.data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatalf("write duplicate header: %v", err)
		}
		if _, err := archive.Write(item.data); err != nil {
			t.Fatalf("write duplicate contents: %v", err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatalf("close duplicate tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close duplicate gzip: %v", err)
	}
	if err := extractTrivyLayer(bytes.NewReader(compressed.Bytes()), directory); err == nil {
		t.Fatal("duplicate entries should be rejected")
	}
}
