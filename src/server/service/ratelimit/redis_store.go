// SPDX-License-Identifier: MIT
package ratelimit

import (
	"context"
	"crypto/tls"
	"fmt"
	urlpkg "net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/vidveil/src/config"
	"github.com/redis/go-redis/v9"
)

const checkRedisWindowsScript = `
local function update(key, now, window)
  local start = math.floor(now / window) * window
  local oldStart = tonumber(redis.call('HGET', key, 'window_start') or start)
  local count = tonumber(redis.call('HGET', key, 'count') or 0)
  local previous = tonumber(redis.call('HGET', key, 'prev_count') or 0)
  if oldStart ~= start then
    if start - oldStart == window then
      previous = count
    else
      previous = 0
    end
    count = 0
    oldStart = start
  end
  count = count + 1
  redis.call('HSET', key, 'count', count, 'prev_count', previous, 'window_start', oldStart, 'updated_at', now)
  redis.call('EXPIRE', key, 172800)
  return {count, previous, oldStart, now}
end
local now = tonumber(ARGV[1])
local class = update(KEYS[1], now, tonumber(ARGV[2]))
local global = update(KEYS[2], now, tonumber(ARGV[3]))
return {class[1], class[2], class[3], class[4], global[1], global[2], global[3], global[4]}
`

const updateRedisCounterScript = `
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local start = math.floor(now / window) * window
local oldStart = tonumber(redis.call('HGET', KEYS[1], 'window_start') or start)
local count = tonumber(redis.call('HGET', KEYS[1], 'count') or 0)
local previous = tonumber(redis.call('HGET', KEYS[1], 'prev_count') or 0)
if oldStart ~= start then
  if start - oldStart == window then
    previous = count
  else
    previous = 0
  end
  count = 0
  oldStart = start
end
count = count + 1
redis.call('HSET', KEYS[1], 'count', count, 'prev_count', previous, 'window_start', oldStart, 'updated_at', now)
redis.call('EXPIRE', KEYS[1], 172800)
return {count, previous, oldStart, now}
`

const recordAuthFailureBudgetScript = `
local now = tonumber(ARGV[1])
local count = tonumber(ARGV[2])
local states = {}
local function prepare(index)
  local arg = 3 + (index - 1) * 2
  local window = tonumber(ARGV[arg])
  local limit = tonumber(ARGV[arg + 1])
  local start = math.floor(now / window) * window
  local oldStart = tonumber(redis.call('HGET', KEYS[index], 'window_start') or start)
  local current = tonumber(redis.call('HGET', KEYS[index], 'count') or 0)
  local previous = tonumber(redis.call('HGET', KEYS[index], 'prev_count') or 0)
  if oldStart ~= start then
    if start - oldStart == window then previous = current else previous = 0 end
    current = 0
    oldStart = start
  end
  current = current + 1
  local elapsed = math.max(0, math.min(window, now - oldStart))
  local weighted = previous * (1 - elapsed / window) + current
  local retry = 0
  if weighted > limit then
    local endAt = oldStart + window
    if current > limit then
      retry = endAt + window * (1 - limit / current)
    elseif previous <= 0 then
      retry = endAt
    else
      local needed = oldStart + window * (1 - (limit - current) / previous)
      if needed > now and needed < endAt then retry = needed else retry = endAt end
    end
  end
  states[index] = {current, previous, oldStart, window, retry}
end
for index = 1, count do prepare(index) end
for index = 1, count do
  if states[index][5] > 0 then
    return {0, math.max(1, math.ceil(states[index][5] - now))}
  end
end
for index = 1, count do
  local state = states[index]
  redis.call('HSET', KEYS[index], 'count', state[1], 'prev_count', state[2], 'window_start', state[3], 'updated_at', now)
  redis.call('EXPIRE', KEYS[index], 172800)
end
return {1, 0}
`

const checkRedisReportsScript = `
local function update(key, now, window)
  local start = math.floor(now / window) * window
  local oldStart = tonumber(redis.call('HGET', key, 'window_start') or start)
  local count = tonumber(redis.call('HGET', key, 'count') or 0)
  local previous = tonumber(redis.call('HGET', key, 'prev_count') or 0)
  if oldStart ~= start then
    if start - oldStart == window then previous = count else previous = 0 end
    count = 0
    oldStart = start
  end
  count = count + 1
  redis.call('HSET', key, 'count', count, 'prev_count', previous, 'window_start', oldStart, 'updated_at', now)
  redis.call('EXPIRE', key, 172800)
  return {count, previous, oldStart, now}
end
local now = tonumber(ARGV[1])
local minute = update(KEYS[1], now, 60)
local burst = update(KEYS[2], now, 10)
return {minute[1], minute[2], minute[3], minute[4], burst[1], burst[2], burst[3], burst[4]}
`

// RedisWindowStore applies weighted endpoint and global windows atomically.
type RedisWindowStore struct {
	client    *redis.Client
	prefix    string
	keySecret []byte
}

func NewRedisWindowStore(cfg config.CacheConfig, keySecret []byte) (*RedisWindowStore, error) {
	opts, err := redisWindowConnectionOptions(cfg)
	if err != nil {
		return nil, err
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
	return &RedisWindowStore{client: client, prefix: prefix + "rate-limit:", keySecret: append([]byte(nil), keySecret...)}, nil
}

func redisWindowConnectionOptions(cfg config.CacheConfig) (*redis.Options, error) {
	if cfg.URL != "" {
		options, err := redisURLConnectionOptions(cfg.URL)
		if err != nil {
			return nil, err
		}
		return applyRedisWindowPoolOptions(options, cfg), nil
	}
	options, err := redisHostConnectionOptions(cfg)
	if err != nil {
		return nil, err
	}
	return applyRedisWindowPoolOptions(options, cfg), nil
}

func redisURLConnectionOptions(raw string) (*redis.Options, error) {
	url := raw
	if strings.HasPrefix(strings.ToLower(url), "unix://") {
		parsed, err := urlpkg.Parse(url)
		if err != nil || parsed.Path == "" || !filepath.IsAbs(parsed.Path) {
			return nil, fmt.Errorf("rate-limit cache unix socket URL must contain an absolute socket path")
		}
		return &redis.Options{Network: "unix", Addr: parsed.Path}, nil
	}
	if strings.HasPrefix(url, "valkeys://") {
		url = "rediss://" + strings.TrimPrefix(url, "valkeys://")
	} else if strings.HasPrefix(url, "valkey://") {
		url = "redis://" + strings.TrimPrefix(url, "valkey://")
	}
	options, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("parse rate-limit cache URL: %w", err)
	}
	return options, nil
}

func redisHostConnectionOptions(cfg config.CacheConfig) (*redis.Options, error) {
	host := cfg.Host
	if strings.HasPrefix(strings.ToLower(host), "unix://") {
		parsed, err := urlpkg.Parse(host)
		if err != nil || parsed.Path == "" || !filepath.IsAbs(parsed.Path) || parsed.RawQuery != "" {
			return nil, fmt.Errorf("rate-limit cache unix socket host must contain an absolute socket path without a query")
		}
		return &redis.Options{Network: "unix", Addr: parsed.Path, Username: cfg.Username, Password: cfg.Password, DB: cfg.DB}, nil
	}
	if host == "" {
		host = "localhost"
	}
	port := cfg.Port
	if port == 0 {
		port = 6379
	}
	return &redis.Options{Addr: fmt.Sprintf("%s:%d", host, port), Username: cfg.Username, Password: cfg.Password, DB: cfg.DB}, nil
}

func applyRedisWindowPoolOptions(options *redis.Options, cfg config.CacheConfig) *redis.Options {
	if cfg.PoolSize > 0 {
		options.PoolSize = cfg.PoolSize
	}
	if cfg.MinIdle > 0 {
		options.MinIdleConns = cfg.MinIdle
	}
	if cfg.TLS && options.TLSConfig == nil {
		options.TLSConfig = &tls.Config{InsecureSkipVerify: cfg.TLSSkipVerify}
	}
	return options
}

func (s *RedisWindowStore) Check(ctx context.Context, identity, class string, now time.Time, classLimit int, classWindow time.Duration, globalLimit int, globalWindow time.Duration) (WindowDecision, error) {
	if s == nil || s.client == nil {
		return WindowDecision{}, fmt.Errorf("rate-limit cache is unavailable")
	}
	classSeconds := maxWindowSeconds(classWindow)
	globalSeconds := maxWindowSeconds(globalWindow)
	values, err := s.client.Eval(ctx, checkRedisWindowsScript,
		[]string{s.key(identity, class), s.key(identity, "global")}, now.Unix(), classSeconds, globalSeconds).Slice()
	if err != nil {
		return WindowDecision{}, err
	}
	if len(values) != 8 {
		return WindowDecision{}, fmt.Errorf("rate-limit cache returned an invalid weighted-window result")
	}
	classState := CounterState{Count: redisInt(values[0]), PrevCount: redisInt(values[1]), WindowStart: redisInt64(values[2]), UpdatedAt: redisInt64(values[3])}
	globalState := CounterState{Count: redisInt(values[4]), PrevCount: redisInt(values[5]), WindowStart: redisInt64(values[6]), UpdatedAt: redisInt64(values[7])}
	return weightedDecision(classState, now, classLimit, classWindow, globalState, globalLimit, globalWindow), nil
}

func (s *RedisWindowStore) CheckReports(ctx context.Context, identity string, now time.Time, minuteLimit, burstLimit int) (ReportDecision, error) {
	if s == nil || s.client == nil {
		return ReportDecision{}, fmt.Errorf("rate-limit cache is unavailable")
	}
	values, err := s.client.Eval(ctx, checkRedisReportsScript, []string{s.key(identity, "reports_minute"), s.key(identity, "reports_burst")}, now.Unix()).Slice()
	if err != nil {
		return ReportDecision{}, err
	}
	if len(values) != 8 {
		return ReportDecision{}, fmt.Errorf("rate-limit cache returned an invalid reports-window result")
	}
	minute := CounterState{Count: redisInt(values[0]), PrevCount: redisInt(values[1]), WindowStart: redisInt64(values[2]), UpdatedAt: redisInt64(values[3])}
	burst := CounterState{Count: redisInt(values[4]), PrevCount: redisInt(values[5]), WindowStart: redisInt64(values[6]), UpdatedAt: redisInt64(values[7])}
	minuteCount, burstCount := weightedCount(minute, now, time.Minute), weightedCount(burst, now, 10*time.Second)
	decision := ReportDecision{Allowed: minuteCount <= float64(minuteLimit) && burstCount <= float64(burstLimit)}
	if minuteCount > float64(minuteLimit) {
		decision.ResetAt = resetAt(minute, now, minuteLimit, time.Minute)
	}
	if burstCount > float64(burstLimit) {
		at := resetAt(burst, now, burstLimit, 10*time.Second)
		if at.After(decision.ResetAt) {
			decision.ResetAt = at
		}
	}
	return decision, nil
}

func (s *RedisWindowStore) Count(ctx context.Context, identity, class string, now time.Time, window time.Duration) (int, error) {
	state, err := s.loadCounter(ctx, s.key(identity, class))
	if err != nil {
		if err == redis.Nil {
			return 0, nil
		}
		return 0, err
	}
	return roundedWeightedCount(state, now, window), nil
}

func (s *RedisWindowStore) ResetAt(ctx context.Context, identity, class string, now time.Time, limit int, window time.Duration) (time.Time, error) {
	state, err := s.loadCounter(ctx, s.key(identity, class))
	if err != nil {
		if err == redis.Nil {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	return resetAt(state, now, limit, window), nil
}

func (s *RedisWindowStore) Record(ctx context.Context, identity, class string, now time.Time, classWindow, globalWindow time.Duration) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("rate-limit cache is unavailable")
	}
	_, err := s.client.Eval(ctx, updateRedisCounterScript,
		[]string{s.key(identity, class)}, now.Unix(), maxWindowSeconds(classWindow)).Result()
	if err != nil {
		return err
	}
	_, err = s.client.Eval(ctx, updateRedisCounterScript,
		[]string{s.key(identity, "global")}, now.Unix(), maxWindowSeconds(globalWindow)).Result()
	return err
}

func (s *RedisWindowStore) RecordClass(ctx context.Context, identity, class string, now time.Time, window time.Duration) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("rate-limit cache is unavailable")
	}
	_, err := s.client.Eval(ctx, updateRedisCounterScript, []string{s.key(identity, class)}, now.Unix(), maxWindowSeconds(window)).Result()
	return err
}

func (s *RedisWindowStore) RecordAuthFailureBudget(ctx context.Context, ip, prefix string, hasPrefix bool, now time.Time, window time.Duration, ipLimit, prefixLimit, globalLimit int) (time.Duration, bool, error) {
	if s == nil || s.client == nil {
		return 0, false, fmt.Errorf("rate-limit cache is unavailable")
	}
	identities := []struct {
		identity string
		class    string
		limit    int
	}{
		{ip, "auth_failure", ipLimit},
		{"auth-failure-global", "auth_failure_global", globalLimit},
	}
	if hasPrefix {
		identities = append(identities, struct {
			identity string
			class    string
			limit    int
		}{"auth-prefix:" + prefix, "auth_failure_prefix", prefixLimit})
	}
	keys := make([]string, 0, len(identities))
	args := []interface{}{now.Unix(), len(identities)}
	for _, item := range identities {
		keys = append(keys, s.key(item.identity, item.class))
		args = append(args, maxWindowSeconds(window), item.limit)
	}
	result, err := s.client.Eval(ctx, recordAuthFailureBudgetScript, keys, args...).Int64Slice()
	if err != nil {
		return 0, false, err
	}
	if len(result) != 2 {
		return 0, false, fmt.Errorf("rate-limit cache returned an invalid authentication budget result")
	}
	return time.Duration(result[1]) * time.Second, result[0] == 0, nil
}

func (s *RedisWindowStore) SeedCounter(ctx context.Context, key string, state CounterState) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("rate-limit cache is unavailable")
	}
	redisKey := s.prefix + key
	pipe := s.client.Pipeline()
	pipe.HSet(ctx, redisKey, "count", state.Count, "prev_count", state.PrevCount, "window_start", state.WindowStart, "updated_at", state.UpdatedAt)
	pipe.Expire(ctx, redisKey, 48*time.Hour)
	_, err := pipe.Exec(ctx)
	return err
}

func (s *RedisWindowStore) Snapshot(ctx context.Context, since time.Time) (map[string]CounterState, error) {
	if s == nil || s.client == nil {
		return nil, fmt.Errorf("rate-limit cache is unavailable")
	}
	result := make(map[string]CounterState)
	var cursor uint64
	pattern := s.prefix + "*"
	for {
		keys, next, err := s.client.Scan(ctx, cursor, pattern, 256).Result()
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			values, err := s.client.HGetAll(ctx, key).Result()
			if err != nil {
				return nil, err
			}
			state := CounterState{Count: parseRedisInt(values["count"]), PrevCount: parseRedisInt(values["prev_count"]), WindowStart: parseRedisInt64(values["window_start"]), UpdatedAt: parseRedisInt64(values["updated_at"])}
			if state.UpdatedAt >= since.Unix() {
				result[strings.TrimPrefix(key, s.prefix)] = state
			}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return result, nil
}

func (s *RedisWindowStore) loadCounter(ctx context.Context, key string) (CounterState, error) {
	values, err := s.client.HGetAll(ctx, key).Result()
	if err != nil {
		return CounterState{}, err
	}
	if len(values) == 0 {
		return CounterState{}, redis.Nil
	}
	return CounterState{Count: parseRedisInt(values["count"]), PrevCount: parseRedisInt(values["prev_count"]), WindowStart: parseRedisInt64(values["window_start"]), UpdatedAt: parseRedisInt64(values["updated_at"])}, nil
}

func (s *RedisWindowStore) key(identity, class string) string {
	return s.prefix + rateLimitKey(s.keySecret, identity, class)
}

func (s *RedisWindowStore) Close() error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Close()
}

func maxWindowSeconds(window time.Duration) int64 {
	seconds := int64(window / time.Second)
	if seconds < 1 {
		return 1
	}
	return seconds
}

func redisInt(value interface{}) int {
	return int(redisInt64(value))
}

func redisInt64(value interface{}) int64 {
	switch parsed := value.(type) {
	case int64:
		return parsed
	case int:
		return int64(parsed)
	case string:
		return parseRedisInt64(parsed)
	case []byte:
		return parseRedisInt64(string(parsed))
	default:
		return 0
	}
}

func parseRedisInt(value string) int {
	return int(parseRedisInt64(value))
}

func parseRedisInt64(value string) int64 {
	var parsed int64
	_, _ = fmt.Sscan(value, &parsed)
	return parsed
}
