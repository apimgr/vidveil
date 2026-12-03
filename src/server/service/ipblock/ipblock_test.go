// SPDX-License-Identifier: MIT
package ipblock

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
)

func newTestIPBlocks(t *testing.T, allow []config.AllowlistEntry, blocked []config.BlockedIPEntry) (*Service, *database.SchemaManager) {
	t.Helper()
	schema, err := database.NewSchemaManager(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = schema.Close() })
	if err := schema.EnsureSchema(); err != nil {
		t.Fatal(err)
	}
	svc, err := NewIPBlockService(context.Background(), schema.GetAppDatabase(), allow, blocked)
	if err != nil {
		t.Fatal(err)
	}
	return svc, schema
}

func TestParseCIDRNormalizesBareIPv4AndIPv6(t *testing.T) {
	for raw, want := range map[string]string{"192.0.2.7": "192.0.2.7/32", "2001:db8::7": "2001:db8::7/128", "192.0.2.0/24": "192.0.2.0/24"} {
		_, got, err := parseCIDR(raw)
		if err != nil {
			t.Fatalf("parseCIDR(%q): %v", raw, err)
		}
		if got != want {
			t.Errorf("parseCIDR(%q) normalized to %q, want %q", raw, got, want)
		}
	}
}

func TestPermanentCIDRAndAllowlistPrecedence(t *testing.T) {
	svc, _ := newTestIPBlocks(t,
		[]config.AllowlistEntry{{CIDR: "192.0.2.8"}},
		[]config.BlockedIPEntry{{CIDR: "192.0.2.0/24", Description: "test block"}},
	)
	if !svc.IsBlocked("192.0.2.9") {
		t.Fatal("address in permanent CIDR was not blocked")
	}
	if svc.IsBlocked("192.0.2.8") {
		t.Fatal("allowlist did not override overlapping permanent block")
	}
}

func TestTemporaryBlockPersistsAndAllowlistReleases(t *testing.T) {
	svc, schema := newTestIPBlocks(t, nil, nil)
	if err := svc.AddTemporary(context.Background(), "198.51.100.22", "flood", time.Hour, 3); err != nil {
		t.Fatal(err)
	}
	if !svc.IsBlocked("198.51.100.22") {
		t.Fatal("temporary block not active")
	}
	loaded, err := NewIPBlockService(context.Background(), schema.GetAppDatabase(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.IsBlocked("198.51.100.22") {
		t.Fatal("temporary block did not survive service reload")
	}
	if err := loaded.SetConfig([]config.AllowlistEntry{{CIDR: "198.51.100.0/24"}}, nil); err != nil {
		t.Fatal(err)
	}
	if loaded.IsBlocked("198.51.100.22") {
		t.Fatal("allowlisted temporary block remained active")
	}
	var count int
	if err := schema.GetAppDatabase().Read(context.Background(), func(ctx context.Context, r dbstore.Reader) error {
		return r.QueryRowContext(ctx, `SELECT COUNT(*) FROM ip_blocks WHERE ip = ?`, "198.51.100.22").Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("allowlist release left %d persisted rows", count)
	}
}

func TestCleanupExpiredRemovesTemporaryBlocks(t *testing.T) {
	svc, schema := newTestIPBlocks(t, nil, nil)
	db := schema.GetAppDatabase()
	if err := db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO ip_blocks(ip,reason,blocked_at,expires_at,offense_count,auto_blocked) VALUES(?,?,?,?,?,1)`, "203.0.113.40", "expired", time.Now().Add(-2*time.Hour).Unix(), time.Now().Add(-time.Hour).Unix(), 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.CleanupExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if svc.IsBlocked("203.0.113.40") {
		t.Fatal("expired temporary block remained active")
	}
}
