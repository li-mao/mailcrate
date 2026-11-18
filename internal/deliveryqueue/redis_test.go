package deliveryqueue

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	miniredis "github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"
)

func newQueueTest(t *testing.T) (*RedisQueue, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	queue := NewRedis(client)
	t.Cleanup(func() { _ = queue.Close() })
	return queue, server
}

func TestEnqueueRejectsWhenFull(t *testing.T) {
	queue, server := newQueueTest(t)
	client := goredis.NewClient(&goredis.Options{Addr: server.Addr()})
	defer client.Close()
	pipe := client.Pipeline()
	for i := 0; i < MaxQueue; i++ {
		pipe.XAdd(context.Background(), &goredis.XAddArgs{Stream: DefaultStream, Values: []any{"job", "x"}})
	}
	if _, err := pipe.Exec(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := queue.Enqueue(context.Background(), Job{ID: "extra"}); !errors.Is(err, ErrFull) {
		t.Fatalf("Enqueue full error = %v, want ErrFull", err)
	}
}

func TestConsumeAcknowledgesSuccessfulJob(t *testing.T) {
	queue, _ := newQueueTest(t)
	if err := queue.Enqueue(context.Background(), Job{ID: "one", BatchID: "batch"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	var calls atomic.Int32
	go func() {
		_ = queue.Consume(ctx, func(_ context.Context, job Job) error {
			if job.ID != "one" {
				t.Errorf("job id = %q", job.ID)
			}
			calls.Add(1)
			cancel()
			close(done)
			return nil
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("consumer did not receive job")
	}
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestConsumeRetriesThenAcknowledges(t *testing.T) {
	queue, _ := newQueueTest(t)
	if err := queue.Enqueue(context.Background(), Job{ID: "retry", BatchID: "batch"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	var calls atomic.Int32
	go func() {
		_ = queue.Consume(ctx, func(_ context.Context, job Job) error {
			if calls.Add(1) == 1 {
				return errors.New("temporary")
			}
			cancel()
			close(done)
			return nil
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("consumer did not retry job")
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}
