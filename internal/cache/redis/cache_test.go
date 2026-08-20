package redis

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	miniredisserver "github.com/alicebob/miniredis/v2/server"
	"github.com/limao/mailcrate/internal/cache"
)

func TestNewConfiguresRedissTLSAndConnectionPool(t *testing.T) {
	c, err := New("rediss://user:secret@cache.example.com:6380")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	options := c.client.Options()
	if options.TLSConfig == nil || options.TLSConfig.MinVersion < tls.VersionTLS12 || options.TLSConfig.ServerName != "cache.example.com" {
		t.Fatal("rediss URL did not configure TLS 1.2+ with endpoint SNI")
	}
	if options.PoolSize <= 1 {
		t.Fatalf("Redis pool size = %d, want greater than 1", options.PoolSize)
	}
}

func TestCloseReleasesRedisConnections(t *testing.T) {
	server := miniredis.RunT(t)
	c, err := New("redis://" + server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.PutSession(context.Background(), "token-hash", "user-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if server.CurrentConnectionCount() == 0 {
		t.Fatal("Redis client did not retain a pooled connection")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for server.CurrentConnectionCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := server.CurrentConnectionCount(); got != 0 {
		t.Fatalf("connections after Close = %d, want 0", got)
	}
}

func TestSessionExpires(t *testing.T) {
	c, server := newTestCache(t)
	ctx := context.Background()

	if err := c.PutSession(ctx, "token-hash", "user-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, err := c.GetSession(ctx, "token-hash"); err != nil || got != "user-1" {
		t.Fatalf("GetSession() = %q, %v; want user-1, nil", got, err)
	}

	server.FastForward(time.Minute)
	if _, err := c.GetSession(ctx, "token-hash"); !errors.Is(err, cache.ErrNotFound) {
		t.Fatalf("GetSession after expiry error = %v, want ErrNotFound", err)
	}
}

func TestStatsSamplesRedisKeys(t *testing.T) {
	server := miniredis.RunT(t)
	cache, err := New("redis://" + server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cache.Close() })
	if err := server.Set("session:test", "value"); err != nil {
		t.Fatal(err)
	}

	stats, err := cache.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Keys != 1 {
		t.Fatalf("keys = %d, want 1", stats.Keys)
	}
}

// 该测试捕捉“删除会话后已认证令牌仍可用”的缺陷。
func TestDeleteSessionRemovesSession(t *testing.T) {
	c, _ := newTestCache(t)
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

func TestValueStoreRoundTripAndExpiry(t *testing.T) {
	c, server := newTestCache(t)
	ctx := context.Background()

	if err := c.PutValue(ctx, "oauth-state", "state-1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, err := c.GetValue(ctx, "oauth-state"); err != nil || got != "state-1" {
		t.Fatalf("GetValue() = %q, %v; want state-1, nil", got, err)
	}
	if err := c.DeleteValue(ctx, "oauth-state"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetValue(ctx, "oauth-state"); !errors.Is(err, cache.ErrNotFound) {
		t.Fatalf("GetValue after deletion error = %v, want ErrNotFound", err)
	}

	if err := c.PutValue(ctx, "oauth-expiring", "state-2", time.Minute); err != nil {
		t.Fatal(err)
	}
	server.FastForward(time.Minute)
	if _, err := c.GetValue(ctx, "oauth-expiring"); !errors.Is(err, cache.ErrNotFound) {
		t.Fatalf("GetValue after expiry error = %v, want ErrNotFound", err)
	}
}

// 该测试捕捉非原子的读-改-写计数器，这种实现会在并发调用方消耗同一上限
// 时丢失递增。
func TestIncrementIsAtomicUnderConcurrency(t *testing.T) {
	c, _ := newTestCache(t)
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

// 该测试捕捉从不应用调用方所请求过期时间的计数器实现，这种实现会让限流
// 状态超出其窗口仍然存活。
func TestIncrementExpiresCounter(t *testing.T) {
	c, server := newTestCache(t)
	ctx := context.Background()

	if got, err := c.Increment(ctx, "rate:user-1", time.Minute); err != nil || got != 1 {
		t.Fatalf("Increment() = %d, %v; want 1, nil", got, err)
	}
	server.FastForward(time.Minute)
	if got, err := c.Increment(ctx, "rate:user-1", time.Minute); err != nil || got != 1 {
		t.Fatalf("Increment after expiry = %d, %v; want 1, nil", got, err)
	}
}

// 该测试捕捉每次命中都会延长 TTL 的固定窗口计数器。
func TestIncrementDoesNotRenewCounterTTL(t *testing.T) {
	c, server := newTestCache(t)
	ctx := context.Background()

	if got, err := c.Increment(ctx, "rate:user-1", time.Minute); err != nil || got != 1 {
		t.Fatalf("first Increment() = %d, %v; want 1, nil", got, err)
	}
	server.FastForward(30 * time.Second)
	if got, err := c.Increment(ctx, "rate:user-1", time.Minute); err != nil || got != 2 {
		t.Fatalf("second Increment() = %d, %v; want 2, nil", got, err)
	}
	server.FastForward(30 * time.Second)
	if got, err := c.Increment(ctx, "rate:user-1", time.Minute); err != nil || got != 1 {
		t.Fatalf("Increment after original expiry = %d, %v; want 1, nil", got, err)
	}
}

// 该测试捕捉“除非上下文带有显式截止时间，否则忽略取消”的在途 Redis 读：
// 取消后命令必须及时返回，且后续命令受包装层超时约束、不会被永久卡死。
func TestGetSessionReturnsWhenContextCanceledWithoutDeadline(t *testing.T) {
	server := newStalledRedis(t)
	c, err := New(server.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := c.GetSession(ctx, "token-hash")
		result <- err
	}()

	select {
	case <-server.accepted:
	case <-time.After(time.Second):
		t.Fatal("Redis client did not connect")
	}
	select {
	case <-server.received:
	case <-time.After(time.Second):
		t.Fatal("Redis client did not begin an in-flight command")
	}
	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("GetSession cancellation error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("GetSession did not return promptly after context cancellation")
	}

	// go-redis v9.22 在取消时不再立即关闭连接，而是把连接交还池中、由后续
	// 使用清理。这里验证后续命令仍受包装层超时约束，不会因残留的在途读而
	// 永久阻塞。
	recovered := make(chan error, 1)
	go func() {
		_, err := c.GetSession(context.Background(), "token-hash")
		recovered <- err
	}()
	select {
	case <-recovered:
		// 后续命令返回即说明客户端未被永久卡死。
	case <-time.After(3 * time.Second):
		t.Fatal("subsequent GetSession hung after cancellation")
	}
}

func TestCanceledIncrementClosesConnectionWithoutRetrying(t *testing.T) {
	server := miniredis.RunT(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var evalCalls atomic.Int32
	server.Server().SetPreHook(func(_ *miniredisserver.Peer, command string, _ ...string) bool {
		if command != "EVAL" {
			return false
		}
		evalCalls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return true
	})
	c, err := New("redis://" + server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := c.Increment(ctx, "rate:user-1", time.Minute)
		result <- err
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("Increment did not reach EVAL")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Increment cancellation error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Increment did not exit within its bounded deadline")
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for server.CurrentConnectionCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := server.CurrentConnectionCount(); got != 0 {
		t.Fatalf("connections after canceled Increment = %d, want 0", got)
	}
	if got := evalCalls.Load(); got != 1 {
		t.Fatalf("EVAL calls after cancellation = %d, want 1", got)
	}
	if server.Exists(counterKey("rate:user-1")) {
		t.Fatal("canceled blocked Increment created a counter")
	}
}

func newTestCache(t *testing.T) (*Cache, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	c, err := New("redis://" + server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, server
}

type stalledRedis struct {
	listener net.Listener
	accepted chan struct{}
	received chan struct{}
	closed   chan struct{}
	mu       sync.Mutex
	conns    []net.Conn
}

func newStalledRedis(t *testing.T) *stalledRedis {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &stalledRedis{
		listener: listener,
		accepted: make(chan struct{}, 1),
		received: make(chan struct{}, 1),
		closed:   make(chan struct{}, 1),
	}
	go server.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		server.mu.Lock()
		defer server.mu.Unlock()
		for _, connection := range server.conns {
			_ = connection.Close()
		}
	})
	return server
}

func (s *stalledRedis) URL() string { return "redis://" + s.listener.Addr().String() }

func (s *stalledRedis) serve() {
	for {
		connection, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, connection)
		s.mu.Unlock()
		go s.watch(connection)
		select {
		case s.accepted <- struct{}{}:
		default:
		}
	}
}

func (s *stalledRedis) watch(connection net.Conn) {
	buffer := make([]byte, 4096)
	reported := false
	for {
		bytesRead, err := connection.Read(buffer)
		if bytesRead > 0 && !reported {
			reported = true
			select {
			case s.received <- struct{}{}:
			default:
			}
		}
		if err != nil {
			select {
			case s.closed <- struct{}{}:
			default:
			}
			return
		}
	}
}
