package deliveryqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

const (
	DefaultStream = "mailcrate:delivery"
	DefaultGroup  = "mailcrate-delivery-workers"
	DefaultDLQ    = "mailcrate:delivery:dlq"
)

var enqueueScript = goredis.NewScript(`
local length = redis.call('XLEN', KEYS[1])
if length >= tonumber(ARGV[1]) then
  return 0
end
redis.call('XADD', KEYS[1], 'MAXLEN', ARGV[1], '*', 'job', ARGV[2])
return 1
`)

// RedisQueue is intentionally single-consumer. Turso/libSQL has one writer, so
// adding consumers would only move contention into the database.
type RedisQueue struct {
	client   *goredis.Client
	stream   string
	group    string
	consumer string
	dlq      string
}

func NewRedis(client *goredis.Client) *RedisQueue {
	options := *client.Options()
	// XREADGROUP uses a long block. Use a dedicated client so the shared cache
	// client keeps its short read timeout for latency-sensitive commands.
	options.ReadTimeout = 35 * time.Second
	options.WriteTimeout = 5 * time.Second
	return &RedisQueue{
		client: goredis.NewClient(&options), stream: DefaultStream, group: DefaultGroup,
		consumer: "worker-1", dlq: DefaultDLQ,
	}
}

// Close releases the queue's dedicated Redis connections.
func (q *RedisQueue) Close() error {
	if q == nil || q.client == nil {
		return nil
	}
	return q.client.Close()
}

func (q *RedisQueue) Enqueue(ctx context.Context, job Job) error {
	if q == nil || q.client == nil {
		return errors.New("delivery queue: unavailable")
	}
	encoded, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("encode delivery job: %w", err)
	}
	added, err := enqueueScript.Run(ctx, q.client, []string{q.stream}, MaxQueue, encoded).Int64()
	if err != nil {
		return fmt.Errorf("enqueue delivery job: %w", err)
	}
	if added == 0 {
		return ErrFull
	}
	return nil
}

// Consume runs one worker until ctx is cancelled. It deliberately does not
// implement XAUTOCLAIM; a process crash can leave a message pending. This is
// the minimal version; the pending message remains visible in Redis and can be
// recovered manually or by a later enhancement.
func (q *RedisQueue) Consume(ctx context.Context, handler Handler) error {
	if q == nil || q.client == nil || handler == nil {
		return errors.New("delivery queue: invalid consumer")
	}
	if err := q.client.XGroupCreateMkStream(ctx, q.stream, q.group, "0").Err(); err != nil && !strings.Contains(strings.ToLower(err.Error()), "busygroup") {
		return fmt.Errorf("create delivery group: %w", err)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		result, err := q.client.XReadGroup(ctx, &goredis.XReadGroupArgs{
			Group: q.group, Consumer: q.consumer,
			Streams: []string{q.stream, ">"}, Count: 1, Block: 30 * time.Second,
		}).Result()
		if errors.Is(err, goredis.Nil) {
			q.reclaimPending(ctx, handler)
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			log.Printf("delivery queue read: %v", err)
			time.Sleep(time.Second)
			continue
		}
		for _, stream := range result {
			for _, message := range stream.Messages {
				q.process(ctx, message, handler)
			}
		}
	}
}

func (q *RedisQueue) reclaimPending(ctx context.Context, handler Handler) {
	result, _, err := q.client.XAutoClaim(ctx, &goredis.XAutoClaimArgs{
		Stream: q.stream, Group: q.group, Consumer: q.consumer,
		MinIdle: 60 * time.Second, Start: "0-0", Count: 10,
	}).Result()
	if err != nil {
		if !errors.Is(err, goredis.Nil) && ctx.Err() == nil {
			log.Printf("delivery queue reclaim: %v", err)
		}
		return
	}
	for _, message := range result {
		q.process(ctx, message, handler)
	}
}

func (q *RedisQueue) process(ctx context.Context, message goredis.XMessage, handler Handler) {
	raw, ok := message.Values["job"].(string)
	if !ok {
		_ = q.deadLetter(ctx, []byte(fmt.Sprintf("malformed message %s", message.ID)))
		q.ack(ctx, message.ID)
		return
	}
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		_ = q.deadLetter(ctx, []byte(raw))
		q.ack(ctx, message.ID)
		return
	}
	if err := handler(ctx, job); err != nil {
		if job.Attempts >= MaxRetries {
			_ = q.deadLetter(ctx, []byte(raw))
			q.ack(ctx, message.ID)
			return
		}
		job.Attempts++
		if err := q.Enqueue(ctx, job); err != nil {
			_ = q.deadLetter(ctx, []byte(raw))
			q.ack(ctx, message.ID)
			return
		}
		q.ack(ctx, message.ID)
		backoff := time.Duration(1<<uint(job.Attempts-1)) * time.Second
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		return
	}
	q.ack(ctx, message.ID)
}

func (q *RedisQueue) ack(ctx context.Context, id string) {
	if err := q.client.XAck(ctx, q.stream, q.group, id).Err(); err != nil {
		log.Printf("delivery queue ack: %v", err)
	}
	if err := q.client.XDel(ctx, q.stream, id).Err(); err != nil {
		log.Printf("delivery queue delete: %v", err)
	}
}

func (q *RedisQueue) deadLetter(ctx context.Context, raw []byte) error {
	return q.client.XAdd(ctx, &goredis.XAddArgs{
		Stream: q.dlq, MaxLen: MaxDeadLetters, Approx: true,
		Values: []any{"job", string(raw)},
	}).Err()
}
