// Package redis 使用兼容 Redis 的服务器（包括以 rediss:// URL 提供的
// Upstash 端点）实现 cache.Cache。
package redis

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/cache"
	"github.com/limao/mailcrate/internal/quota"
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
	repairQuotasScript = `
local keyCount = #KEYS
-- MGET 是一个 redis.call，批次再多也只算一条命令；只有真正漂高的计数器
-- 才额外执行 SET。
local values = redis.call('MGET', unpack(KEYS))
for i = 1, keyCount do
  local current = tonumber(values[i])
  local expected = tonumber(ARGV[i])
  if current and expected and current > expected then
    redis.call('SET', KEYS[i], expected, 'PX', tonumber(ARGV[keyCount + i]))
  end
end
return keyCount`
)

// Cache 针对单个端点使用 go-redis 的并发安全连接池。
type Cache struct {
	client *goredis.Client
}

var _ cache.Cache = (*Cache)(nil)

// Stats 是供管理面板使用的轻量 Redis 运行时快照。
type Stats struct {
	UsedMemoryBytes  int64 `json:"used_memory_bytes"`
	ConnectedClients int64 `json:"connected_clients"`
	Keys             int64 `json:"keys"`
}

// New 从 redis:// 或 rediss:// 构建带连接池的缓存客户端。它在第一条命令
// 之前不会建立连接；go-redis 会为 rediss 配置 TLS 1.2+。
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

// PutSession 在哈希会话令牌的有效期内存储用户 ID。
func (c *Cache) PutSession(ctx context.Context, tokenHash, userID string, ttl time.Duration) error {
	if ttl <= 0 {
		return errInvalidTTL
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Set(commandContext, sessionKey(tokenHash), userID, ttl).Result()
	return mapCommandError(ctx, err)
}

// GetSession 返回与未过期的哈希令牌关联的用户 ID。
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

// DeleteSession 使会话令牌失效。删除不存在的令牌同样成功，与 Redis DEL
// 的幂等行为一致。
func (c *Cache) DeleteSession(ctx context.Context, tokenHash string) error {
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Del(commandContext, sessionKey(tokenHash)).Result()
	return mapCommandError(ctx, err)
}

// PutValue 存储一个不透明的短期值，用于 OAuth state 等不需要会话接口的
// 一次性令牌。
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

// GetValue 返回不透明存储值；键不存在或已过期时返回 cache.ErrNotFound。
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

// DeleteValue 删除存储值。删除不存在的键同样成功，与 Redis DEL 的幂等
// 行为一致。
func (c *Cache) DeleteValue(ctx context.Context, key string) error {
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Del(commandContext, valueKey(key)).Result()
	return mapCommandError(ctx, err)
}

// Increment 原子地递增 key，并且只在首次创建时设置 TTL，从而在并发调用
// 下保持固定的限流窗口。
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

// ReserveQuota 原子地检查所有计数器，并且只在没有任何计数器会超过其上限
// 时才递增，因此并发投递不会超卖配额窗口。TTL 仅在计数器首次创建时设置。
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

// ReleaseQuota 递减之前预留的计数器，用于在后续消息存储失败时补偿预留。
func (c *Cache) ReleaseQuota(ctx context.Context, keys []string, amount int64) error {
	if len(keys) == 0 || amount <= 0 {
		return errInvalidQuota
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Eval(commandContext, releaseQuotaScript, keys, amount).Result()
	return mapCommandError(ctx, err)
}

// RepairQuotas 在一次 Lua 调用中把多个配额计数器降低到期望值。它只降低
// 漂高的计数器并重置窗口 TTL，从不调高计数器，因此已记录的用量不会被
// 免除。把所有修复合并到一条 EVAL，避免按批次数线性消耗 Redis 命令。
func (c *Cache) RepairQuotas(ctx context.Context, repairs []quota.Repair) error {
	if len(repairs) == 0 {
		return nil
	}
	keys := make([]string, 0, len(repairs))
	args := make([]interface{}, 0, 2*len(repairs))
	for _, repair := range repairs {
		if repair.Key == "" || repair.Expected < 0 || repair.TTL <= 0 {
			return errInvalidQuota
		}
		keys = append(keys, repair.Key)
		args = append(args, repair.Expected)
	}
	for _, repair := range repairs {
		args = append(args, repair.TTL.Milliseconds())
	}
	commandContext, cancel := context.WithTimeout(ctx, maxOperationDuration)
	defer cancel()
	_, err := c.client.Eval(commandContext, repairQuotasScript, keys, args...).Result()
	return mapCommandError(ctx, err)
}

// Close 释放所有池化 Redis 连接。具体缓存类型在此暴露生命周期控制，而
// 不扩大共享的 cache.Cache 接口。
// Client exposes the underlying go-redis client to the delivery queue. It is
// not part of cache.Cache; callers must not use it for arbitrary commands.
func (c *Cache) Client() *goredis.Client {
	return c.client
}

func (c *Cache) Close() error {
	return c.client.Close()
}

// Ping 检查 Redis 兼容依赖，不向 HTTP 边界暴露端点或命令错误。
func (c *Cache) Ping(ctx context.Context) error {
	return mapCommandError(ctx, c.client.Ping(ctx).Err())
}

// Stats 采样 Redis INFO 与键数量。INFO 回复中缺失的字段（例如受限制的
// 托管端点）按零值报告。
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
