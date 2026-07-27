package redis

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/cache"
)

func TestSessionExpires(t *testing.T) {
	server := newTestRedis(t)
	c, err := New(server.URL())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if err := c.PutSession(ctx, "token-hash", "user-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, err := c.GetSession(ctx, "token-hash"); err != nil || got != "user-1" {
		t.Fatalf("GetSession() = %q, %v; want user-1, nil", got, err)
	}

	server.Advance(time.Minute)
	if _, err := c.GetSession(ctx, "token-hash"); !errors.Is(err, cache.ErrNotFound) {
		t.Fatalf("GetSession after expiry error = %v, want ErrNotFound", err)
	}
}

// This catches a session deletion that leaves an authenticated token usable.
func TestDeleteSessionRemovesSession(t *testing.T) {
	server := newTestRedis(t)
	c, err := New(server.URL())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if err := c.PutSession(ctx, "token-hash", "user-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteSession(ctx, "token-hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetSession(ctx, "token-hash"); !errors.Is(err, cache.ErrNotFound) {
		t.Fatalf("GetSession after deletion error = %v, want ErrNotFound", err)
	}
}

// This catches a non-atomic read-modify-write counter, which loses increments
// when concurrent callers consume the same limit.
func TestIncrementIsAtomicUnderConcurrency(t *testing.T) {
	server := newTestRedis(t)
	c, err := New(server.URL())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const callers = 40

	values := make(chan int64, callers)
	errs := make(chan error, callers)
	var group sync.WaitGroup
	for range callers {
		group.Add(1)
		go func() {
			defer group.Done()
			value, err := c.Increment(ctx, "rate:user-1", time.Minute)
			if err != nil {
				errs <- err
				return
			}
			values <- value
		}()
	}
	group.Wait()
	close(values)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	seen := make(map[int64]bool, callers)
	for value := range values {
		seen[value] = true
	}
	if len(seen) != callers || !seen[1] || !seen[callers] {
		t.Fatalf("increment values = %#v, want every value 1 through %d", seen, callers)
	}
}

// This catches a counter implementation that never applies the expiration
// requested by its caller, allowing rate-limit state to outlive its window.
func TestIncrementExpiresCounter(t *testing.T) {
	server := newTestRedis(t)
	c, err := New(server.URL())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if got, err := c.Increment(ctx, "rate:user-1", time.Minute); err != nil || got != 1 {
		t.Fatalf("Increment() = %d, %v; want 1, nil", got, err)
	}
	server.Advance(time.Minute)
	if got, err := c.Increment(ctx, "rate:user-1", time.Minute); err != nil || got != 1 {
		t.Fatalf("Increment after expiry = %d, %v; want 1, nil", got, err)
	}
}

type testRedis struct {
	t        *testing.T
	listener net.Listener
	mu       sync.Mutex
	now      time.Time
	values   map[string]testRedisValue
}

type testRedisValue struct {
	value     string
	expiresAt time.Time
}

func newTestRedis(t *testing.T) *testRedis {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &testRedis{
		t:        t,
		listener: listener,
		now:      time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC),
		values:   make(map[string]testRedisValue),
	}
	go server.serve()
	t.Cleanup(func() { _ = listener.Close() })
	return server
}

func (s *testRedis) URL() string { return "redis://" + s.listener.Addr().String() }

func (s *testRedis) Advance(duration time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = s.now.Add(duration)
}

func (s *testRedis) serve() {
	for {
		connection, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.handle(connection)
	}
}

func (s *testRedis) handle(connection net.Conn) {
	defer connection.Close()
	reader := bufio.NewReader(connection)
	for {
		command, err := readTestRESPArray(reader)
		if err != nil {
			return
		}
		response := s.execute(command)
		if _, err := io.WriteString(connection, response); err != nil {
			return
		}
	}
}

func (s *testRedis) execute(command []string) string {
	if len(command) == 0 {
		return "-ERR empty command\r\n"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeExpired()

	switch strings.ToUpper(command[0]) {
	case "SET":
		if len(command) != 5 || strings.ToUpper(command[3]) != "EX" {
			return "-ERR invalid SET\r\n"
		}
		seconds, err := strconv.ParseInt(command[4], 10, 64)
		if err != nil || seconds <= 0 {
			return "-ERR invalid expiry\r\n"
		}
		s.values[command[1]] = testRedisValue{value: command[2], expiresAt: s.now.Add(time.Duration(seconds) * time.Second)}
		return "+OK\r\n"
	case "GET":
		value, ok := s.values[command[1]]
		if !ok {
			return "$-1\r\n"
		}
		return fmt.Sprintf("$%d\r\n%s\r\n", len(value.value), value.value)
	case "DEL":
		delete(s.values, command[1])
		return ":1\r\n"
	case "EVAL":
		if len(command) != 5 || command[2] != "1" {
			return "-ERR invalid EVAL\r\n"
		}
		seconds, err := strconv.ParseInt(command[4], 10, 64)
		if err != nil || seconds <= 0 {
			return "-ERR invalid expiry\r\n"
		}
		key := command[3]
		value := int64(0)
		if stored, ok := s.values[key]; ok {
			value, _ = strconv.ParseInt(stored.value, 10, 64)
		}
		value++
		expiresAt := time.Time{}
		if stored, ok := s.values[key]; ok {
			expiresAt = stored.expiresAt
		} else {
			expiresAt = s.now.Add(time.Duration(seconds) * time.Second)
		}
		s.values[key] = testRedisValue{value: strconv.FormatInt(value, 10), expiresAt: expiresAt}
		return fmt.Sprintf(":%d\r\n", value)
	default:
		return "-ERR unsupported command\r\n"
	}
}

func (s *testRedis) removeExpired() {
	for key, value := range s.values {
		if !value.expiresAt.IsZero() && !value.expiresAt.After(s.now) {
			delete(s.values, key)
		}
	}
}

func readTestRESPArray(reader *bufio.Reader) ([]string, error) {
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "*") {
		return nil, errors.New("invalid RESP array")
	}
	count, err := strconv.Atoi(strings.TrimSpace(line[1:]))
	if err != nil {
		return nil, err
	}
	parts := make([]string, count)
	for index := range parts {
		line, err = reader.ReadString('\n')
		if err != nil || !strings.HasPrefix(line, "$") {
			return nil, errors.New("invalid RESP bulk string")
		}
		length, err := strconv.Atoi(strings.TrimSpace(line[1:]))
		if err != nil {
			return nil, err
		}
		bytes := make([]byte, length+2)
		if _, err := io.ReadFull(reader, bytes); err != nil {
			return nil, err
		}
		parts[index] = string(bytes[:length])
	}
	return parts, nil
}
