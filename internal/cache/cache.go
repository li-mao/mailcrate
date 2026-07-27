// Package cache defines ephemeral state operations used by control-plane
// services, such as sessions and rate-limit counters.
package cache

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned when a session does not exist or has expired.
var ErrNotFound = errors.New("cache: not found")

// Cache stores short-lived sessions and atomically incremented counters.
type Cache interface {
	PutSession(ctx context.Context, tokenHash, userID string, ttl time.Duration) error
	GetSession(ctx context.Context, tokenHash string) (string, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	Increment(ctx context.Context, key string, ttl time.Duration) (int64, error)
}
