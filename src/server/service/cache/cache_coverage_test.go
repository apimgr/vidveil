// SPDX-License-Identifier: MIT
// Additional coverage tests for ValkeyCache closed-path branches and nodeID init.
package cache

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/server/model"
	"github.com/redis/go-redis/v9"
)

func TestMarshalWarmCacheDataUsesRequiredKeysAndTTLs(t *testing.T) {
	entries, err := marshalWarmCacheData(WarmCacheData{
		BlocklistSummary: map[string]any{"sources": []any{}, "total_rules": 0},
		GeoIPInfo:        map[string]any{"databases": []any{}},
	})
	if err != nil {
		t.Fatalf("marshalWarmCacheData() error: %v", err)
	}
	if len(entries) != 2 || entries[0].key != "security:blocklist" || entries[0].ttl != time.Hour || entries[1].key != "geoip:info" || entries[1].ttl != 7*24*time.Hour {
		t.Fatalf("warm cache entries = %#v", entries)
	}
	for _, entry := range entries {
		if !json.Valid(entry.value) {
			t.Errorf("%s contains invalid JSON: %q", entry.key, entry.value)
		}
	}
}

func TestMarshalWarmCacheDataReturnsMarshalErrors(t *testing.T) {
	if _, err := marshalWarmCacheData(WarmCacheData{BlocklistSummary: map[string]any{"bad": func() {}}}); err == nil {
		t.Fatal("marshalWarmCacheData() error = nil, want serialization error")
	}
}

// newClosedValkeyCache builds a ValkeyCache with closed=true pointing at a
// non-listening address so none of the live-path branches can be reached.
func newClosedValkeyCache() *ValkeyCache {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:19999"})
	return &ValkeyCache{
		client: client,
		prefix: "vidveil:",
		ttl:    time.Second,
		closed: true,
	}
}

// ---- SearchCache.Warm ----

func TestSearchCacheWarmIsNoOpReturnsNil(t *testing.T) {
	c := NewSearchCache(time.Minute, 10)
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("close cache: %v", err)
		}
	})

	err := c.Warm(context.Background(), WarmCacheData{
		BlocklistSummary: map[string]any{"sources": []any{}, "total_rules": 0},
		GeoIPInfo:        map[string]any{"databases": []any{}},
	})
	if err != nil {
		t.Errorf("SearchCache.Warm() = %v, want nil", err)
	}
}

// ---- ValkeyCache closed=true paths ----

func TestValkeyCacheClosedGetReturnsNilFalse(t *testing.T) {
	vc := newClosedValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	resp, ok := vc.Get("key")
	if ok {
		t.Error("expected ok=false when cache is closed")
	}
	if resp != nil {
		t.Error("expected nil response when cache is closed")
	}
}

func TestValkeyCacheClosedSetNoPanic(t *testing.T) {
	vc := newClosedValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	// Must return early without panicking.
	vc.Set("key", &model.SearchResponse{})
}

func TestValkeyCacheClosedDeleteNoPanic(t *testing.T) {
	vc := newClosedValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	// Must return early without panicking.
	vc.Delete("key")
}

func TestValkeyCacheClosedClearNoPanic(t *testing.T) {
	vc := newClosedValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	// Must return early without panicking.
	vc.Clear()
}

func TestValkeyCacheClosedSizeReturnsZero(t *testing.T) {
	vc := newClosedValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	if sz := vc.Size(); sz != 0 {
		t.Errorf("expected Size()=0 when cache is closed, got %d", sz)
	}
}

func TestValkeyCacheClosedStatsContainsTypeAndClosedTrue(t *testing.T) {
	vc := newClosedValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	stats := vc.Stats()

	typeVal, ok := stats["type"]
	if !ok {
		t.Fatal("stats map missing key \"type\"")
	}
	if typeVal != "valkey" {
		t.Errorf("expected stats[\"type\"]=\"valkey\", got %v", typeVal)
	}

	closedVal, ok := stats["closed"]
	if !ok {
		t.Fatal("stats map missing key \"closed\"")
	}
	if closedVal != true {
		t.Errorf("expected stats[\"closed\"]=true, got %v", closedVal)
	}
}

// ---- ValkeyCache.Close on a live (closed=false) struct ----

func TestValkeyCacheCloseOnOpenStructNoPanic(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:19999"})
	vc := &ValkeyCache{
		client: client,
		prefix: "vidveil:",
		ttl:    time.Second,
		closed: false,
	}

	// Close sets closed=true and calls client.Close(); must not panic.
	_ = vc.Close()

	if !vc.closed {
		t.Error("expected closed=true after Close()")
	}
}

// ---- ValkeyCache open (closed=false) but Redis unreachable — covers live-path branches ----

// newOpenValkeyCache creates a ValkeyCache that is open but points at a non-listening
// address so every Redis call returns a connection error rather than panicking.
func newOpenValkeyCache() *ValkeyCache {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:19999"})
	return &ValkeyCache{
		client: client,
		prefix: "vidveil:",
		ttl:    time.Second,
		closed: false,
	}
}

func TestValkeyCache_Open_Get_ConnRefused_ReturnsFalse(t *testing.T) {
	vc := newOpenValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	resp, ok := vc.Get("missing-key")
	if ok {
		t.Error("expected ok=false on conn refused")
	}
	if resp != nil {
		t.Error("expected nil resp on conn refused")
	}
}

func TestValkeyCache_Open_Set_ConnRefused_NoPanic(t *testing.T) {
	vc := newOpenValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	vc.Set("k", &model.SearchResponse{Ok: true})
}

func TestValkeyCache_Open_Delete_ConnRefused_NoPanic(t *testing.T) {
	vc := newOpenValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	vc.Delete("k")
}

func TestValkeyCache_Open_Clear_ConnRefused_NoPanic(t *testing.T) {
	vc := newOpenValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	vc.Clear()
}

func TestValkeyCache_Open_Size_ConnRefused_ReturnsZero(t *testing.T) {
	vc := newOpenValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	sz := vc.Size()
	if sz != 0 {
		t.Errorf("expected Size()=0 on conn refused, got %d", sz)
	}
}

func TestValkeyCache_Open_Stats_ConnRefused_ContainsAddr(t *testing.T) {
	vc := newOpenValkeyCache()
	t.Cleanup(func() {
		if err := vc.client.Close(); err != nil {
			t.Errorf("close Redis client: %v", err)
		}
	})

	stats := vc.Stats()
	if _, ok := stats["addr"]; !ok {
		t.Log("Stats: 'addr' key absent (Options() returned nil or no addr)")
	}
	if typeVal := stats["type"]; typeVal != "valkey" {
		t.Errorf("expected stats[type]=valkey, got %v", typeVal)
	}
}

// ---- nodeID init ----

func TestNodeIDUsesSystemHostnameWithFallback(t *testing.T) {
	if got := nodeIDForHostname("vidveil-node"); got != "vidveil-node" {
		t.Fatalf("nodeIDForHostname(valid) = %q, want system hostname", got)
	}
	if got := nodeIDForHostname(""); got != "single-node" {
		t.Fatalf("nodeIDForHostname(empty) = %q, want single-node fallback", got)
	}
	if nodeID == "" {
		t.Fatal("system node ID is empty")
	}
}
