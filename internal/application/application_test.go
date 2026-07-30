package application

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunShutsDownHTTPBeforeDatabaseAndRedisWithDeadline(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	app := &Application{
		handler:  http.NotFoundHandler(),
		database: &fakeCloser{name: "database-close", record: record},
		cache:    &fakeCloser{name: "redis-close", record: record},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.run(ctx, server, 100*time.Millisecond) }()
	<-server.started
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}

	want := []string{"http-shutdown-start", "http-shutdown-drained", "database-close", "redis-close"}
	if got := record.snapshot(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("shutdown order = %v, want %v", got, want)
	}
	if server.shutdownDeadline.IsZero() || time.Until(server.shutdownDeadline) > 100*time.Millisecond {
		t.Fatalf("shutdown deadline = %v, want bounded deadline", server.shutdownDeadline)
	}
}

func TestHTTPServerAllowsMaximumSynchronousCapacityResponse(t *testing.T) {
	server := newHTTPServer(http.NotFoundHandler(), "127.0.0.1:0")
	if server.WriteTimeout != 90*time.Second {
		t.Fatalf("WriteTimeout = %v, want 90s", server.WriteTimeout)
	}
	if server.ReadHeaderTimeout != 5*time.Second || server.ReadTimeout != 10*time.Second {
		t.Fatalf("read timeouts = %v/%v, want 5s/10s", server.ReadHeaderTimeout, server.ReadTimeout)
	}
}

func TestRunForcesHTTPClosedBeforeDependenciesAfterShutdownTimeout(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	server.shutdownError = errors.New("https://private.example?token=shutdown-secret")
	app := &Application{
		handler:  http.NotFoundHandler(),
		database: &fakeCloser{name: "database-close", record: record},
		cache:    &fakeCloser{name: "redis-close", record: record},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.run(ctx, server, 20*time.Millisecond) }()
	<-server.started
	cancel()
	err := <-result
	if err == nil || strings.Contains(err.Error(), "private.example") || strings.Contains(err.Error(), "shutdown-secret") {
		t.Fatalf("shutdown error = %v", err)
	}

	want := []string{"http-shutdown-start", "http-force-close", "database-close", "redis-close"}
	if got := record.snapshot(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("forced shutdown order = %v, want %v", got, want)
	}
}

func TestRunSanitizesListenAndDependencyCloseErrors(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	server.listenError = errors.New("listen https://user:server-secret@private.example")
	app := &Application{
		handler: http.NotFoundHandler(),
		database: &fakeCloser{
			name: "database-close", record: record,
			err: errors.New("libsql://user:database-secret@private.example"),
		},
		cache: &fakeCloser{
			name: "redis-close", record: record,
			err: errors.New("rediss://user:redis-secret@private.example"),
		},
	}
	err := app.run(context.Background(), server, time.Second)
	if err == nil {
		t.Fatal("run returned nil after listener failure")
	}
	for _, secret := range []string{"private.example", "server-secret", "database-secret", "redis-secret"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("run error disclosed %q: %v", secret, err)
		}
	}
	if got := record.snapshot(); strings.Join(got, ",") != "database-close,redis-close" {
		t.Fatalf("listener failure close order = %v", got)
	}
}

func TestRunBoundsForceCloseAndLeavesDependenciesOpenUntilHTTPStops(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	server.blockShutdown = true
	server.blockClose = true
	app := &Application{
		handler:  http.NotFoundHandler(),
		database: &fakeCloser{name: "database-close", record: record},
		cache:    &fakeCloser{name: "redis-close", record: record},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.run(ctx, server, 20*time.Millisecond) }()
	<-server.started
	cancel()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "shutdown") {
			t.Fatalf("bounded shutdown error = %v", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Run exceeded its shutdown bound while force close was blocked")
	}
	if got := record.snapshot(); strings.Join(got, ",") != "http-shutdown-start,http-force-close" {
		t.Fatalf("blocked HTTP shutdown events = %v", got)
	}
}

func TestRunBoundsDependencyCloseAndPreservesDatabaseBeforeRedisOrder(t *testing.T) {
	record := &eventRecord{}
	server := newFakeHTTPServer(record)
	app := &Application{
		handler: http.NotFoundHandler(),
		database: &fakeCloser{
			name: "database-close", record: record, block: make(chan struct{}),
		},
		cache: &fakeCloser{name: "redis-close", record: record},
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- app.run(ctx, server, 20*time.Millisecond) }()
	<-server.started
	cancel()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "dependency") {
			t.Fatalf("bounded dependency error = %v", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Run exceeded its shutdown bound while database close was blocked")
	}
	want := []string{"http-shutdown-start", "http-shutdown-drained", "database-close"}
	if got := record.snapshot(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("blocked dependency close events = %v, want %v", got, want)
	}
}

type fakeHTTPServer struct {
	record           *eventRecord
	started          chan struct{}
	stopped          chan struct{}
	stopOnce         sync.Once
	listenError      error
	shutdownError    error
	blockShutdown    bool
	blockClose       bool
	shutdownDeadline time.Time
}

func newFakeHTTPServer(record *eventRecord) *fakeHTTPServer {
	return &fakeHTTPServer{record: record, started: make(chan struct{}), stopped: make(chan struct{})}
}

func (s *fakeHTTPServer) ListenAndServe() error {
	close(s.started)
	if s.listenError != nil {
		return s.listenError
	}
	<-s.stopped
	return http.ErrServerClosed
}

func (s *fakeHTTPServer) Shutdown(ctx context.Context) error {
	s.record.add("http-shutdown-start")
	s.shutdownDeadline, _ = ctx.Deadline()
	if s.blockShutdown {
		<-ctx.Done()
		return ctx.Err()
	}
	if s.shutdownError != nil {
		return s.shutdownError
	}
	s.record.add("http-shutdown-drained")
	s.stopOnce.Do(func() { close(s.stopped) })
	return nil
}

func (s *fakeHTTPServer) Close() error {
	s.record.add("http-force-close")
	if s.blockClose {
		select {}
	}
	s.stopOnce.Do(func() { close(s.stopped) })
	return nil
}

type fakeCloser struct {
	name   string
	record *eventRecord
	err    error
	block  chan struct{}
}

func (c *fakeCloser) Close() error {
	c.record.add(c.name)
	if c.block != nil {
		<-c.block
	}
	return c.err
}

type eventRecord struct {
	mu     sync.Mutex
	events []string
}

func (r *eventRecord) add(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *eventRecord) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}
