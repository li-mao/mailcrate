// Package store defines persistence operations used by control-plane services.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
)

// ErrNotFound is returned when a requested row does not exist or is no longer
// eligible for the requested operation.
var ErrNotFound = errors.New("store: not found")

// Store executes a function in one database transaction.
type Store interface {
	WithTx(context.Context, func(Tx) error) error
	GetUserByUsername(context.Context, string) (domain.User, error)
	GetUserByID(context.Context, string) (domain.User, error)
	CreateUserIfAbsent(context.Context, domain.User) (domain.User, bool, error)
}

// Tx is the transaction boundary needed by lifecycle and activation services.
type Tx interface {
	GetUserForUpdate(context.Context, string) (domain.User, error)
	GetActiveBatch(context.Context, string, time.Time) (*domain.Batch, error)
	InsertBatch(context.Context, domain.Batch) error
	ExpireBatch(context.Context, string, time.Time) error
	InsertMailbox(context.Context, domain.Mailbox) error
	DeleteBatchData(context.Context, string) error
	ConsumeActivationCode(context.Context, []byte, string, time.Time) (domain.ActivationCode, error)
}
