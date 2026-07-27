// Package redis implements cache.Cache using Redis-compatible servers,
// including Upstash endpoints supplied as rediss:// URLs.
package redis

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/limao/mailsendbox/internal/cache"
)

var (
	errInvalidURL  = errors.New("redis cache: invalid URL")
	errInvalidTTL  = errors.New("redis cache: TTL must be positive")
	errUnavailable = errors.New("redis cache: unavailable")
	errCommand     = errors.New("redis cache: command failed")
)

const incrementScript = "local value = redis.call('INCR', KEYS[1]); if value == 1 then redis.call('EXPIRE', KEYS[1], ARGV[1]); end; return value"

// Cache connects on demand to one Redis endpoint. New accepts redis:// for
// local development and rediss:// for TLS-protected Upstash endpoints.
type Cache struct {
	address    string
	tls        bool
	serverName string
	username   string
	password   string
}

var _ cache.Cache = (*Cache)(nil)

// New constructs a cache client from a Redis endpoint URL. It does not make a
// network request, so applications can be configured before Redis is online.
func New(rawURL string) (*Cache, error) {
	endpoint, err := url.Parse(rawURL)
	if err != nil || (endpoint.Scheme != "redis" && endpoint.Scheme != "rediss") || endpoint.Hostname() == "" {
		return nil, errInvalidURL
	}
	port := endpoint.Port()
	if port == "" {
		if endpoint.Scheme == "rediss" {
			port = "6380"
		} else {
			port = "6379"
		}
	}
	username := ""
	password := ""
	if endpoint.User != nil {
		username = endpoint.User.Username()
		password, _ = endpoint.User.Password()
	}
	return &Cache{
		address:    net.JoinHostPort(endpoint.Hostname(), port),
		tls:        endpoint.Scheme == "rediss",
		serverName: endpoint.Hostname(),
		username:   username,
		password:   password,
	}, nil
}

// PutSession stores a user ID for the life of a hashed session token.
func (c *Cache) PutSession(ctx context.Context, tokenHash, userID string, ttl time.Duration) error {
	seconds, err := ttlSeconds(ttl)
	if err != nil {
		return err
	}
	_, err = c.command(ctx, "SET", sessionKey(tokenHash), userID, "EX", strconv.FormatInt(seconds, 10))
	return err
}

// GetSession returns the user ID associated with a non-expired hashed token.
func (c *Cache) GetSession(ctx context.Context, tokenHash string) (string, error) {
	response, err := c.command(ctx, "GET", sessionKey(tokenHash))
	if err != nil {
		return "", err
	}
	if response.nilBulk {
		return "", cache.ErrNotFound
	}
	return response.bulk, nil
}

// DeleteSession makes a session token unusable. Deleting a missing token is
// successful, matching Redis DEL's idempotent behavior.
func (c *Cache) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := c.command(ctx, "DEL", sessionKey(tokenHash))
	return err
}

// Increment atomically increments key and assigns its TTL only when first
// created, preserving a fixed rate-limit window under concurrent callers.
func (c *Cache) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	seconds, err := ttlSeconds(ttl)
	if err != nil {
		return 0, err
	}
	response, err := c.command(ctx, "EVAL", incrementScript, "1", counterKey(key), strconv.FormatInt(seconds, 10))
	if err != nil {
		return 0, err
	}
	return response.integer, nil
}

func (c *Cache) command(ctx context.Context, arguments ...string) (redisResponse, error) {
	connection, err := c.dial(ctx)
	if err != nil {
		return redisResponse{}, err
	}
	defer connection.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = connection.SetDeadline(deadline)
	}
	if c.password != "" {
		authentication := []string{"AUTH"}
		if c.username != "" {
			authentication = append(authentication, c.username)
		}
		authentication = append(authentication, c.password)
		if _, err := sendCommand(connection, authentication...); err != nil {
			return redisResponse{}, err
		}
	}
	return sendCommand(connection, arguments...)
}

func (c *Cache) dial(ctx context.Context) (net.Conn, error) {
	dialer := net.Dialer{}
	if c.tls {
		connection, err := (&tls.Dialer{NetDialer: &dialer, Config: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.serverName}}).DialContext(ctx, "tcp", c.address)
		if err != nil {
			return nil, safeDialError(ctx, err)
		}
		return connection, nil
	}
	connection, err := dialer.DialContext(ctx, "tcp", c.address)
	if err != nil {
		return nil, safeDialError(ctx, err)
	}
	return connection, nil
}

func safeDialError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errUnavailable
}

func sendCommand(connection net.Conn, arguments ...string) (redisResponse, error) {
	var request strings.Builder
	fmt.Fprintf(&request, "*%d\r\n", len(arguments))
	for _, argument := range arguments {
		fmt.Fprintf(&request, "$%d\r\n%s\r\n", len(argument), argument)
	}
	if _, err := io.WriteString(connection, request.String()); err != nil {
		return redisResponse{}, errUnavailable
	}
	response, err := readResponse(bufio.NewReader(connection))
	if err != nil {
		return redisResponse{}, err
	}
	return response, nil
}

type redisResponse struct {
	bulk    string
	nilBulk bool
	integer int64
}

func readResponse(reader *bufio.Reader) (redisResponse, error) {
	prefix, err := reader.ReadByte()
	if err != nil {
		return redisResponse{}, errUnavailable
	}
	line, err := readRESPLine(reader)
	if err != nil {
		return redisResponse{}, errUnavailable
	}
	switch prefix {
	case '+':
		return redisResponse{bulk: line}, nil
	case ':':
		integer, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			return redisResponse{}, errCommand
		}
		return redisResponse{integer: integer}, nil
	case '$':
		length, err := strconv.Atoi(line)
		if err != nil {
			return redisResponse{}, errCommand
		}
		if length == -1 {
			return redisResponse{nilBulk: true}, nil
		}
		if length < 0 {
			return redisResponse{}, errCommand
		}
		value := make([]byte, length+2)
		if _, err := io.ReadFull(reader, value); err != nil || value[length] != '\r' || value[length+1] != '\n' {
			return redisResponse{}, errUnavailable
		}
		return redisResponse{bulk: string(value[:length])}, nil
	case '-':
		return redisResponse{}, errCommand
	default:
		return redisResponse{}, errCommand
	}
}

func readRESPLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasSuffix(line, "\r\n") {
		return "", errCommand
	}
	return strings.TrimSuffix(line, "\r\n"), nil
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
