// Package store defines persistence operations used by control-plane services.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/limao/mailcrate/internal/domain"
)

// ErrNotFound is returned when a requested row does not exist or is no longer
// eligible for the requested operation.
var ErrNotFound = errors.New("store: not found")

// ErrAlreadyExists is returned when a globally unique identifier conflicts
// with an existing row.
var ErrAlreadyExists = errors.New("store: already exists")

// ErrConflict is returned when a write would violate current persisted state.
var ErrConflict = errors.New("store: conflict")

// AdminBatchMetadata is the non-secret lifecycle state exposed to operators.
type AdminBatchMetadata struct {
	ID           string
	Kind         domain.BatchKind
	CreatedAt    time.Time
	ExpiresAt    time.Time
	MailboxCount int
	MailboxUnits int
	SendingUnits int
}

// AdminUserMetadata intentionally excludes credentials, mailbox addresses,
// activation codes, and message data.
type AdminUserMetadata struct {
	ID        string
	Username  string
	Role      domain.Role
	CreatedAt time.Time
	Batch     *AdminBatchMetadata
}

// DatabaseStats is a snapshot of row counts and physical database size used
// by the admin runtime panel.
type DatabaseStats struct {
	SizeBytes       int64 `json:"size_bytes"`
	Users           int64 `json:"users"`
	Admins          int64 `json:"admins"`
	Batches         int64 `json:"batches"`
	FormalBatches   int64 `json:"formal_batches"`
	TrialBatches    int64 `json:"trial_batches"`
	Mailboxes       int64 `json:"mailboxes"`
	Messages        int64 `json:"messages"`
	ActivationCodes int64 `json:"activation_codes"`
	RedeemedCodes   int64 `json:"redeemed_codes"`
	UnitRedemptions int64 `json:"unit_redemptions"`
	AuditEvents     int64 `json:"audit_events"`
}

// Store executes a function in one database transaction.
type Store interface {
	WithTx(context.Context, func(Tx) error) error
	GetUserByUsername(context.Context, string) (domain.User, error)
	GetUserByID(context.Context, string) (domain.User, error)
	CreateUserIfAbsent(context.Context, domain.User) (domain.User, bool, error)
	GetUserByExternalIdentity(context.Context, string, string) (domain.User, error)
	LinkExternalIdentity(context.Context, string, string, domain.User) (domain.User, error)
	ListAdminUsers(context.Context, time.Time, int, int, string) ([]AdminUserMetadata, bool, int, error)
	SetTOTPSecret(context.Context, string, string, bool, time.Time) error
	GetTOTPSecret(context.Context, string) (string, bool, error)
	DeleteTOTPSecret(context.Context, string) error
	InsertAuditEvent(context.Context, domain.AuditEvent) error
	ListAuditEvents(context.Context, int, int) ([]domain.AuditEvent, int, error)
	PruneAuditEvents(context.Context, time.Time) (int, error)
	DatabaseStats(context.Context) (DatabaseStats, error)
}

// Tx is the transaction boundary needed by assignment, lifecycle, and
// activation services.
type Tx interface {
	GetUserForUpdate(context.Context, string) (domain.User, error)
	GetUncleanedBatch(context.Context, string) (*domain.Batch, error)
	GetActiveBatch(context.Context, string, time.Time) (*domain.Batch, error)
	InsertBatch(context.Context, domain.Batch) error
	ExpireBatch(context.Context, string, time.Time) error
	InsertMailbox(context.Context, domain.Mailbox) error
	ListMailboxes(context.Context, string) ([]domain.Mailbox, error)
	GetMailboxForUpdate(context.Context, string, string, time.Time) (domain.Mailbox, error)
	UpdateMailboxPassword(context.Context, string, string, string) error
	DeleteBatchData(context.Context, string) error
	InsertActivationCode(context.Context, domain.ActivationCode) error
	DisableActivationCode(context.Context, string) error
	ConsumeActivationCode(context.Context, []byte, string, time.Time) (domain.ActivationCode, error)
	ConsumeUnitCodes(context.Context, [][]byte, string, time.Time) ([]domain.ActivationCode, error)
	InsertUnitRedemption(context.Context, domain.UnitRedemption) error
	ListRedemptions(context.Context, string) ([]domain.UnitRedemption, error)
	UpdateBatchExpiry(context.Context, string, time.Time) error
}
