// Package redis implements cache.Cache using Redis-compatible servers,
// including Upstash endpoints supplied as rediss:// URLs.
package redis

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/cache"
	goredis "github.com/redis/go-redis/v9"
)

var (
	errInvalidURL   = errors.New("redis cache: invalid URL")
	errInvalidTTL   = errors.New("redis cache: TTL must be positive")
	errCommand      = errors.New("redis cache: command failed")
	errInvalidQuota = errors.New("redis cache: invalid quota reservation")
	errInvalidKey   = errors.New("redis cache: invalid key")
)

const (
	dialTimeout          = 5 * time.Second
	readTimeout          = 3 * time.Second
	writeTimeout         = 3 * time.Second
	maxOperationDuration = time.Second

	incrementScript    = "local value = redis.call('INCR', KEYS[1]); if value == 1 then redis.call('EXPIRE', KEYS[1], ARGV[1]); end; return value"
	reserveQuotaScript = `
local amount = tonumber(ARGV[1])
local keyCount = #KEYS
for i = 1, keyCount do
  local limit = tonumber(ARGV[1 + i])
  local current = redis.call('GET', KEYS[i])
  if current and tonumber(current) + amount > limit then
    return 0
  end
end
for i = 1, keyCount do
  local value = redis.call('INCRBY', KEYS[i], amount)
  if value == amount then
    redis.call('PEXPIRE', KEYS[i], ARGV[1 + keyCount + i])
  end
end
return 1`
	releaseQuotaScript = `
local amount = tonumber(ARGV[1])
for i = 1, #KEYS do
  redis.call('DECRBY', KEYS[i], amount)
end
return 1`
	repairQuotaScript = `
local current = redis.call('GET', KEYS[1])
if current and tonumber(current) > tonumber(ARGV[1]) then
  redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
  return 1
end
return 0`
)

// Cache uses go-redis's concurrency-safe connection pool for one endpoint.
type Cache struct {
	client *goredis.Client
}

var _ cache.Cache = (*Cache)(nil)

// Stats is a lightweight Redis runtime snapshot used by the admin panel.
type Stats struct {
	UsedMemoryBytes  int64 `json:"used_memory_bytes"`
	ConnectedClients int64 `json:"connected_clients"`
	Keys             int64 `json:"keys"`
}

// New constructs a pooled cache client from redis:// or rediss://. It does not
// connect until the first command; go-redis configures TLS 1.2+ for rediss.
func New(rawURL string) (*Cache, error) {
	endpoint, err := url.Parse(rawURL)
	if err != nil || (endpoint.Scheme != "redis" && endpoint.Scheme != "rediss") || endpoint.Hostname() == "" {
		return nil, errInvalidURL
	}
	options, err := goredis.ParseURL(rawURL)
	if err != nil {
		return nil, errInvalidURL
	}
	options.ContextTimeoutEnabled = true
	options.MaxRetries = -1
	options.DialTimeout = dialTimeout
	options.ReadTimeout = readTimeout
	options.WriteTimeout = writeTimeout
	return &Cache{client: goredis.NewClient(options)}, nil
}

// PutSession stores a user ID for the life of a hashed session token.
func (c *Cache) PutSession(ctx context.Context, tokenHash, userID string, ttl time.Duration) error {
	if ttl <= 0 {
		return errInvalidTTL
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Set(commandContext, sessionKey(tokenHash), userID, ttl).Result()
	return mapCommandError(ctx, err)
}

// GetSession returns the user ID associated with a non-expired hashed token.
func (c *Cache) GetSession(ctx context.Context, tokenHash string) (string, error) {
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	value, err := c.client.Get(commandContext, sessionKey(tokenHash)).Result()
	if errors.Is(err, goredis.Nil) {
		return "", cache.ErrNotFound
	}
	if err != nil {
		return "", mapCommandError(ctx, err)
	}
	return value, nil
}

// DeleteSession makes a session token unusable. Deleting a missing token is
// successful, matching Redis DEL's idempotent behavior.
func (c *Cache) DeleteSession(ctx context.Context, tokenHash string) error {
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Del(commandContext, sessionKey(tokenHash)).Result()
	return mapCommandError(ctx, err)
}

// PutValue stores an opaque short-lived value, used for OAuth state and other
// one-shot tokens that do not need the session interface.
func (c *Cache) PutValue(ctx context.Context, key, value string, ttl time.Duration) error {
	if key == "" {
		return errInvalidKey
	}
	if ttl <= 0 {
		return errInvalidTTL
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Set(commandContext, valueKey(key), value, ttl).Result()
	return mapCommandError(ctx, err)
}

// GetValue returns an opaque stored value, reporting cache.ErrNotFound when
// the key is missing or expired.
func (c *Cache) GetValue(ctx context.Context, key string) (string, error) {
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	value, err := c.client.Get(commandContext, valueKey(key)).Result()
	if errors.Is(err, goredis.Nil) {
		return "", cache.ErrNotFound
	}
	if err != nil {
		return "", mapCommandError(ctx, err)
	}
	return value, nil
}

// DeleteValue removes a stored value. Deleting a missing key is successful,
// matching Redis DEL's idempotent behavior.
func (c *Cache) DeleteValue(ctx context.Context, key string) error {
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Del(commandContext, valueKey(key)).Result()
	return mapCommandError(ctx, err)
}

// Increment atomically increments key and assigns its TTL only when first
// created, preserving a fixed rate-limit window under concurrent callers.
func (c *Cache) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	seconds, err := ttlSeconds(ttl)
	if err != nil {
		return 0, err
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	value, err := c.client.Eval(commandContext, incrementScript, []string{counterKey(key)}, seconds).Int64()
	if err != nil {
		return 0, mapCommandError(ctx, err)
	}
	return value, nil
}

// ReserveQuota atomically checks every counter and increments them only when
// no counter would exceed its limit, so concurrent deliveries cannot oversell
// a quota window. TTLs are applied only when a counter is first created.
func (c *Cache) ReserveQuota(ctx context.Context, keys []string, limits []int64, amount int64, ttls []time.Duration) (bool, error) {
	if len(keys) == 0 || len(keys) != len(limits) || len(keys) != len(ttls) || amount <= 0 {
		return false, errInvalidQuota
	}
	for _, ttl := range ttls {
		if ttl <= 0 {
			return false, errInvalidQuota
		}
	}
	args := make([]interface{}, 0, 1+2*len(keys))
	args = append(args, amount)
	for _, limit := range limits {
		args = append(args, limit)
	}
	for _, ttl := range ttls {
		args = append(args, ttl.Milliseconds())
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	value, err := c.client.Eval(commandContext, reserveQuotaScript, keys, args...).Int64()
	if err != nil {
		return false, mapCommandError(ctx, err)
	}
	return value == 1, nil
}

// ReleaseQuota decrements previously reserved counters, used to compensate a
// reservation when the subsequent message storage fails.
func (c *Cache) ReleaseQuota(ctx context.Context, keys []string, amount int64) error {
	if len(keys) == 0 || amount <= 0 {
		return errInvalidQuota
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Eval(commandContext, releaseQuotaScript, keys, amount).Result()
	return mapCommandError(ctx, err)
}

// RepairQuota lowers a quota counter to expected when it has drifted above it
// (for example after an uncompensated crash), resetting the window TTL. It
// never raises a counter, so recorded usage is never forgiven.
func (c *Cache) RepairQuota(ctx context.Context, key string, expected int64, ttl time.Duration) error {
	if key == "" || ttl <= 0 {
		return errInvalidQuota
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Eval(commandContext, repairQuotaScript, []string{key}, expected, ttl.Milliseconds()).Result()
	return mapCommandError(ctx, err)
}

// Close releases all pooled Redis connections. The concrete cache exposes
// lifecycle control without widening the shared cache.Cache interface.
func (c *Cache) Close() error {
	return c.client.Close()
}

// Ping checks the Redis-compatible dependency without exposing its endpoint
// or command error to the HTTP boundary.
func (c *Cache) Ping(ctx context.Context) error {
	return mapCommandError(ctx, c.client.Ping(ctx).Err())
}

// Stats samples Redis INFO and key count. Fields absent from the INFO reply
// (for example on limited managed endpoints) are reported as zero.
func (c *Cache) Stats(ctx context.Context) (Stats, error) {
	info, err := c.client.Info(ctx).Result()
	if err != nil {
		return Stats{}, errCommand
	}
	keys, err := c.client.DBSize(ctx).Result()
	if err != nil {
		return Stats{}, errCommand
	}
	stats := Stats{Keys: keys}
	for _, line := range strings.Split(info, "\n") {
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		switch strings.TrimSpace(key) {
		case "used_memory":
			stats.UsedMemoryBytes = parseInfoInt(value)
		case "connected_clients":
			stats.ConnectedClients = parseInfoInt(value)
		}
	}
	return stats, nil
}

func parseInfoInt(value string) int64 {
	parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return 0
	}
	return parsed
}

func mapCommandError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if contextError := ctx.Err(); contextError != nil {
		return contextError
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return errCommand
}

func sessionKey(tokenHash string) string { return "session:" + tokenHash }

func counterKey(key string) string { return "counter:" + key }

func valueKey(key string) string { return "value:" + key }

func ttlSeconds(ttl time.Duration) (int64, error) {
	if ttl <= 0 {
		return 0, errInvalidTTL
	}
	seconds := int64(ttl / time.Second)
	if ttl%time.Second != 0 {
		seconds++
	}
	return seconds, nil
}
