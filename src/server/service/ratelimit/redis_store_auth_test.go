// SPDX-License-Identifier: MIT
package ratelimit

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/vidveil/src/config"
)

func TestRedisAuthFailureBudgetsAtomicallyRejectConcurrentExcess(t *testing.T) {
	redisURL := os.Getenv("VIDVEIL_TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("VIDVEIL_TEST_REDIS_URL is not configured")
	}
	store, err := NewRedisWindowStore(config.CacheConfig{URL: redisURL, Prefix: "vidveil-test-auth-budget:"}, []byte("redis-auth-budget-test-key"))
	if err != nil {
		t.Fatalf("connect to test Redis: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var cursor uint64
		for {
			keys, next, err := store.client.Scan(ctx, cursor, store.prefix+"*", 256).Result()
			if err != nil {
				break
			}
			if len(keys) > 0 {
				_ = store.client.Del(ctx, keys...).Err()
			}
			cursor = next
			if cursor == 0 {
				break
			}
		}
		_ = store.Close()
	})
	now := time.Now().UTC()
	var allowed atomic.Int32
	var limited atomic.Int32
	var failures atomic.Int32
	var requests sync.WaitGroup
	for range 12 {
		requests.Add(1)
		go func() {
			defer requests.Done()
			_, wasLimited, err := store.RecordAuthFailureBudget(context.Background(), "192.0.2.30", "", false, now, 15*time.Minute, 12, 0, 1)
			if err != nil {
				failures.Add(1)
			} else if wasLimited {
				limited.Add(1)
			} else {
				allowed.Add(1)
			}
		}()
	}
	requests.Wait()
	if failures.Load() != 0 || allowed.Load() != 1 || limited.Load() != 11 {
		t.Fatalf("Redis budget results = allowed %d, limited %d, errors %d; want 1, 11, 0", allowed.Load(), limited.Load(), failures.Load())
	}
}
