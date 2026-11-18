// Package deliveryqueue provides the minimal durable SMTP delivery queue.
package deliveryqueue

import (
	"context"
	"errors"
	"time"
)

const (
	// MaxQueue bounds the number of unprocessed stream entries.
	MaxQueue = 10000
	// MaxRetries is the number of retries after the first attempt.
	MaxRetries = 3
	// MaxDeadLetters bounds the dead-letter stream.
	MaxDeadLetters = 1000
)

var (
	ErrFull = errors.New("delivery queue: full")
)

// Job is the durable unit written by SMTP and consumed by the worker.
type Job struct {
	ID          string    `json:"id"`
	BatchID     string    `json:"batch_id"`
	Sender      string    `json:"sender"`
	Recipients  []string  `json:"recipients"`
	Raw         []byte    `json:"raw"`
	QuotaKeys   []string  `json:"quota_keys"`
	QuotaAmount int64     `json:"quota_amount"`
	Attempts    int       `json:"attempts"`
	CreatedAt   time.Time `json:"created_at"`
}

type Handler func(context.Context, Job) error

// Queue is the producer/consumer boundary.
type Queue interface {
	Enqueue(context.Context, Job) error
	Consume(context.Context, Handler) error
}
