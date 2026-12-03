// SPDX-License-Identifier: MIT
// Package ipblock manages configured permanent blocks and persisted temporary blocks.
package ipblock

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/vidveil/src/common/dbstore"
	"github.com/apimgr/vidveil/src/config"
	"github.com/apimgr/vidveil/src/server/service/database"
)

type BlockType string

const (
	BlockTypeTemporary BlockType = "temporary"
	BlockTypePermanent BlockType = "permanent"
)

type IPBlock struct {
	IP           string     `json:"ip"`
	CIDR         string     `json:"cidr,omitempty"`
	Type         BlockType  `json:"type"`
	Reason       string     `json:"reason"`
	BlockedAt    time.Time  `json:"blocked_at"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	OffenseCount int        `json:"offense_count"`
	AutoBlocked  bool       `json:"auto_blocked"`
}

type Service struct {
	db        *database.AppDatabase
	mu        sync.RWMutex
	allow     []*net.IPNet
	permanent []*net.IPNet
}

// SetDatabase attaches the recovered persistent IP-block store and removes
// expired blocks before normal request processing resumes.
func (s *Service) SetDatabase(ctx context.Context, db *database.AppDatabase) error {
	s.mu.Lock()
	s.db = db
	s.mu.Unlock()
	return s.CleanupExpired(ctx)
}

func NewIPBlockService(ctx context.Context, db *database.AppDatabase, allow []config.AllowlistEntry, blocked []config.BlockedIPEntry) (*Service, error) {
	s := &Service{db: db}
	if err := s.SetConfig(allow, blocked); err != nil {
		return nil, err
	}
	if db != nil {
		if err := s.CleanupExpired(ctx); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func parseCIDR(raw string) (*net.IPNet, string, error) {
	raw = strings.TrimSpace(raw)
	if ip := net.ParseIP(raw); ip != nil {
		bits := 128
		if ip.To4() != nil {
			bits = 32
		}
		normalized := fmt.Sprintf("%s/%d", ip.String(), bits)
		_, network, err := net.ParseCIDR(normalized)
		return network, normalized, err
	}
	ip, network, err := net.ParseCIDR(raw)
	if err != nil {
		return nil, "", err
	}
	bits, _ := network.Mask.Size()
	return network, fmt.Sprintf("%s/%d", ip.String(), bits), nil
}

func (s *Service) SetConfig(allow []config.AllowlistEntry, blocked []config.BlockedIPEntry) error {
	var a, p []*net.IPNet
	for _, entry := range allow {
		if n, _, err := parseCIDR(entry.CIDR); err == nil {
			a = append(a, n)
		}
	}
	for _, entry := range blocked {
		if n, _, err := parseCIDR(entry.CIDR); err == nil {
			p = append(p, n)
		}
	}
	s.mu.Lock()
	s.allow, s.permanent = a, p
	s.mu.Unlock()
	if s.db != nil && len(a) > 0 {
		return s.db.Write(context.Background(), func(tx *sql.Tx) error {
			rows, err := tx.Query(`SELECT ip FROM ip_blocks`)
			if err != nil {
				return err
			}
			defer func() { _ = rows.Close() }()
			var release []string
			for rows.Next() {
				var raw string
				if err := rows.Scan(&raw); err != nil {
					return err
				}
				if ip := net.ParseIP(raw); ip != nil && contains(a, ip) {
					release = append(release, raw)
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
			for _, ip := range release {
				if _, err := tx.Exec(`DELETE FROM ip_blocks WHERE ip = ?`, ip); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return nil
}

func contains(nets []*net.IPNet, ip net.IP) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
func (s *Service) IsBlocked(raw string) bool {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if contains(s.allow, ip) {
		return false
	}
	if contains(s.permanent, ip) {
		return true
	}
	if s.db == nil {
		return false
	}
	var count int
	err := s.db.Read(context.Background(), func(ctx context.Context, r dbstore.Reader) error {
		return r.QueryRowContext(ctx, `SELECT COUNT(*) FROM ip_blocks WHERE ip = ? AND expires_at > ?`, ip.String(), time.Now().UTC().Unix()).Scan(&count)
	})
	return err == nil && count > 0
}

func (s *Service) AddTemporary(ctx context.Context, raw, reason string, duration time.Duration, offenses int) error {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		return fmt.Errorf("invalid IP address")
	}
	s.mu.RLock()
	trusted := contains(s.allow, ip)
	s.mu.RUnlock()
	if trusted {
		return nil
	}
	if s.db == nil {
		return fmt.Errorf("IP block database unavailable")
	}
	if duration <= 0 {
		duration = time.Hour
	}
	if offenses < 1 {
		offenses = 1
	}
	now := time.Now().UTC()
	expires := now.Add(duration)
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO ip_blocks(ip,reason,blocked_at,expires_at,offense_count,auto_blocked) VALUES(?,?,?,?,?,1) ON CONFLICT(ip) DO UPDATE SET reason=excluded.reason,blocked_at=excluded.blocked_at,expires_at=excluded.expires_at,offense_count=excluded.offense_count,auto_blocked=1`, ip.String(), reason, now.Unix(), expires.Unix(), offenses)
		return err
	})
}

func (s *Service) CleanupExpired(ctx context.Context) error {
	if s.db == nil {
		return nil
	}
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM ip_blocks WHERE expires_at <= ?`, time.Now().UTC().Unix())
		return err
	})
}
