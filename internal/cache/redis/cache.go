// Package redis implements cache.Cache using Redis-compatible servers,
// including Upstash endpoints supplied as rediss:// URLs.
package redis

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/limao/mailsendbox/internal/cache"
	goredis "github.com/redis/go-redis/v9"
)

var (
	errInvalidURL = errors.New("redis cache: invalid URL")
	errInvalidTTL = errors.New("redis cache: TTL must be positive")
	errCommand    = errors.New("redis cache: command failed")
)

const (
	dialTimeout  = 5 * time.Second
	readTimeout  = 3 * time.Second
	writeTimeout = 3 * time.Second

	incrementScript = "local value = redis.call('INCR', KEYS[1]); if value == 1 then redis.call('EXPIRE', KEYS[1], ARGV[1]); end; return value"
)

// Cache uses go-redis's concurrency-safe connection pool for one endpoint.
type Cache struct {
	client *goredis.Client
}

var _ cache.Cache = (*Cache)(nil)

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
	_, err := await(ctx, func() (string, error) {
		return c.client.Set(ctx, sessionKey(tokenHash), userID, ttl).Result()
	})
	return mapCommandError(ctx, err)
}

// GetSession returns the user ID associated with a non-expired hashed token.
func (c *Cache) GetSession(ctx context.Context, tokenHash string) (string, error) {
	value, err := await(ctx, func() (string, error) {
		return c.client.Get(ctx, sessionKey(tokenHash)).Result()
	})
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
	_, err := await(ctx, func() (int64, error) {
		return c.client.Del(ctx, sessionKey(tokenHash)).Result()
	})
	return mapCommandError(ctx, err)
}

// Increment atomically increments key and assigns its TTL only when first
// created, preserving a fixed rate-limit window under concurrent callers.
func (c *Cache) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	seconds, err := ttlSeconds(ttl)
	if err != nil {
		return 0, err
	}
	value, err := await(ctx, func() (int64, error) {
		return c.client.Eval(ctx, incrementScript, []string{counterKey(key)}, seconds).Int64()
	})
	if err != nil {
		return 0, mapCommandError(ctx, err)
	}
	return value, nil
}

type commandResult[T any] struct {
	value T
	err   error
}

// go-redis applies context deadlines to sockets. For a cancellable context
// without a deadline, this select releases the caller immediately; the fixed
// library I/O timeouts bound the lifetime of the in-flight pooled command.
func await[T any](ctx context.Context, command func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if ctx.Done() == nil {
		return command()
	}
	result := make(chan commandResult[T], 1)
	go func() {
		value, err := command()
		result <- commandResult[T]{value: value, err: err}
	}()
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case completed := <-result:
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		return completed.value, completed.err
	}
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
