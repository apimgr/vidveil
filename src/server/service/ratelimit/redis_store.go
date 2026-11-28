// SPDX-License-Identifier: MIT
package ratelimit

import (
	"context"
	"crypto/tls"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/redis/go-redis/v9"
)

var redisEventSequence atomic.Uint64

const checkRedisWindowsScript = `
local now = tonumber(ARGV[1])
local classWindow = tonumber(ARGV[2])
local globalWindow = tonumber(ARGV[3])
local member = ARGV[4]
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now - classWindow)
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', now - globalWindow)
redis.call('ZADD', KEYS[1], now, member)
redis.call('ZADD', KEYS[2], now, member)
local ttl = math.max(classWindow, globalWindow) + 1000
redis.call('PEXPIRE', KEYS[1], ttl)
redis.call('PEXPIRE', KEYS[2], ttl)
local classCount = redis.call('ZCARD', KEYS[1])
local globalCount = redis.call('ZCARD', KEYS[2])
local classOldest = redis.call('ZRANGE', KEYS[1], 0, 0, 'WITHSCORES')
local globalOldest = redis.call('ZRANGE', KEYS[2], 0, 0, 'WITHSCORES')
return {classCount, classOldest[2] or now, globalCount, globalOldest[2] or now}
`

// RedisWindowStore applies both windows atomically in Valkey/Redis.
type RedisWindowStore struct {
	client    *redis.Client
	prefix    string
	retention time.Duration
}

func NewRedisWindowStore(cfg config.CacheConfig) (*RedisWindowStore, error) {
	var opts *redis.Options
	if cfg.URL != "" {
		url := cfg.URL
		if strings.HasPrefix(url, "valkeys://") {
			url = "rediss://" + strings.TrimPrefix(url, "valkeys://")
		} else if strings.HasPrefix(url, "valkey://") {
			url = "redis://" + strings.TrimPrefix(url, "valkey://")
		}
		parsed, err := redis.ParseURL(url)
		if err != nil {
			return nil, fmt.Errorf("parse rate-limit cache URL: %w", err)
		}
		opts = parsed
	} else {
		host := cfg.Host
		if host == "" {
			host = "localhost"
		}
		port := cfg.Port
		if port == 0 {
			port = 6379
		}
		opts = &redis.Options{Addr: fmt.Sprintf("%s:%d", host, port), Username: cfg.Username, Password: cfg.Password, DB: cfg.DB}
	}
	if cfg.PoolSize > 0 {
		opts.PoolSize = cfg.PoolSize
	}
	if cfg.MinIdle > 0 {
		opts.MinIdleConns = cfg.MinIdle
	}
	if cfg.TLS && opts.TLSConfig == nil {
		opts.TLSConfig = &tls.Config{InsecureSkipVerify: cfg.TLSSkipVerify}
	}
	client := redis.NewClient(opts)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("connect rate-limit cache: %w", err)
	}
	prefix := cfg.Prefix
	if prefix == "" {
		prefix = "vidveil:"
	}
	return &RedisWindowStore{client: client, prefix: prefix + "rate-limit:", retention: time.Hour}, nil
}

func (s *RedisWindowStore) SetRetention(retention time.Duration) {
	if s != nil && retention > 0 { s.retention = retention }
}

func (s *RedisWindowStore) Check(ctx context.Context, identity, class string, now time.Time, classLimit int, classWindow time.Duration, globalLimit int, globalWindow time.Duration) (WindowDecision, error) {
	if s == nil || s.client == nil {
		return WindowDecision{}, fmt.Errorf("rate-limit cache is unavailable")
	}
	identityKey := s.prefix + identity
	classKey := identityKey + ":" + class
	globalKey := identityKey + ":global"
	member := fmt.Sprintf("%d:%d", now.UnixNano(), redisEventSequence.Add(1))
	values, err := s.client.Eval(ctx, checkRedisWindowsScript, []string{classKey, globalKey}, now.UnixMilli(), classWindow.Milliseconds(), globalWindow.Milliseconds(), member).Slice()
	if err != nil {
		return WindowDecision{}, err
	}
	if len(values) != 4 {
		return WindowDecision{}, fmt.Errorf("rate-limit cache returned an invalid window result")
	}
	classCount := redisInt(values[0])
	classOldest := time.UnixMilli(redisInt64(values[1]))
	globalCount := redisInt(values[2])
	globalOldest := time.UnixMilli(redisInt64(values[3]))
	decision := WindowDecision{Allowed: classCount <= classLimit && globalCount <= globalLimit, Remaining: minInt(classLimit-classCount, globalLimit-globalCount)}
	if classCount > classLimit {
		decision.ResetAt = classOldest.Add(classWindow)
	}
	if globalCount > globalLimit {
		reset := globalOldest.Add(globalWindow)
		if reset.After(decision.ResetAt) {
			decision.ResetAt = reset
		}
	}
	return decision, nil
}

func (s *RedisWindowStore) Count(ctx context.Context, identity, class string, now time.Time, window time.Duration) (int, error) {
	if s == nil || s.client == nil {
		return 0, fmt.Errorf("rate-limit cache is unavailable")
	}
	key := s.prefix + identity + ":" + class
	pipe := s.client.Pipeline()
	pipe.ZRemRangeByScore(ctx, key, "-inf", fmt.Sprintf("%d", now.Add(-window).UnixMilli()))
	count := pipe.ZCard(ctx, key)
	_, err := pipe.Exec(ctx)
	return int(count.Val()), err
}

func (s *RedisWindowStore) Oldest(ctx context.Context, identity, class string, now time.Time, window time.Duration) (time.Time, error) {
	if s == nil || s.client == nil {
		return time.Time{}, fmt.Errorf("rate-limit cache is unavailable")
	}
	key := s.prefix + identity + ":" + class
	pipe := s.client.Pipeline()
	pipe.ZRemRangeByScore(ctx, key, "-inf", fmt.Sprintf("%d", now.Add(-window).UnixMilli()))
	oldest := pipe.ZRangeWithScores(ctx, key, 0, 0)
	_, err := pipe.Exec(ctx)
	if err != nil { return time.Time{}, err }
	if len(oldest.Val()) == 0 { return time.Time{}, nil }
	return time.UnixMilli(int64(oldest.Val()[0].Score)), nil
}

func (s *RedisWindowStore) Record(ctx context.Context, identity, class string, at time.Time) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("rate-limit cache is unavailable")
	}
	key := s.prefix + identity + ":" + class
	globalKey := s.prefix + identity + ":global"
	member := fmt.Sprintf("%d:%d", at.UnixNano(), redisEventSequence.Add(1))
	pipe := s.client.Pipeline()
	pipe.ZAdd(ctx, key, redis.Z{Score: float64(at.UnixMilli()), Member: member})
	pipe.ZAdd(ctx, globalKey, redis.Z{Score: float64(at.UnixMilli()), Member: member})
	retention := s.retention
	if retention <= 0 { retention = time.Hour }
	pipe.PExpire(ctx, key, retention)
	pipe.PExpire(ctx, globalKey, retention)
	_, err := pipe.Exec(ctx)
	return err
}

func (s *RedisWindowStore) Close() error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Close()
}

func redisInt(v interface{}) int {
	return int(redisInt64(v))
}

func redisInt64(v interface{}) int64 {
	switch value := v.(type) {
	case int64:
		return value
	case string:
		var parsed int64
		_, _ = fmt.Sscan(value, &parsed)
		return parsed
	case []byte:
		var parsed int64
		_, _ = fmt.Sscan(string(value), &parsed)
		return parsed
	default:
		return 0
	}
}
