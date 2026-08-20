// Package cache 定义控制面服务使用的临时状态操作，例如会话与限流计数器。
package cache

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound 在会话不存在或已过期时返回。
var ErrNotFound = errors.New("cache: not found")

// Cache 存储短期会话与原子递增的计数器。
type Cache interface {
	PutSession(ctx context.Context, tokenHash, userID string, ttl time.Duration) error
	GetSession(ctx context.Context, tokenHash string) (string, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	Increment(ctx context.Context, key string, ttl time.Duration) (int64, error)
}
