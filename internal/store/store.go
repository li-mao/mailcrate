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

// ErrAlreadyExists is returned when a globally unique identifier conflicts
// with an existing row.
var ErrAlreadyExists = errors.New("store: already exists")

// ErrConflict is returned when a write would violate current persisted state.
var ErrConflict = errors.New("store: conflict")

// NodePatch contains only administrator-provided node fields. Nil fields are
// left unchanged by the atomic persistence operation.
type NodePatch struct {
	SMTPHostname         *string
	IMAPHostname         *string
	UserCapacity         *int
	AcceptingAssignments *bool
}

// AdminBatchMetadata is the non-secret lifecycle state exposed to operators.
type AdminBatchMetadata struct {
	Kind           domain.BatchKind
	CreatedAt      time.Time
	ExpiresAt      time.Time
	ExtensionCount int
}

// AdminUserMetadata intentionally excludes credentials, mailbox addresses,
// activation codes, and message data.
type AdminUserMetadata struct {
	ID         string
	Username   string
	Role       domain.Role
	HomeNodeID string
	CreatedAt  time.Time
	Batch      *AdminBatchMetadata
}

// Store executes a function in one database transaction.
type Store interface {
	WithTx(context.Context, func(Tx) error) error
	GetUserByUsername(context.Context, string) (domain.User, error)
	GetUserByID(context.Context, string) (domain.User, error)
	CreateUserIfAbsent(context.Context, domain.User) (domain.User, bool, error)
	ListAdminUsers(context.Context) ([]AdminUserMetadata, error)
	CreateNode(context.Context, domain.Node, []byte) error
	GetNode(context.Context, string) (domain.Node, error)
	GetNodeSecretHash(context.Context, string) ([]byte, error)
	ListNodes(context.Context) ([]domain.Node, error)
	UpdateNode(context.Context, string, NodePatch) (domain.Node, error)
	ResetNodeSecret(context.Context, string, []byte) (domain.Node, error)
	SetNodeHealth(context.Context, string, []byte, bool) (domain.Node, error)
}

// Tx is the transaction boundary needed by assignment, lifecycle, and
// activation services.
type Tx interface {
	GetUserForUpdate(context.Context, string) (domain.User, error)
	GetNode(context.Context, string) (domain.Node, error)
	SelectNodeForAssignment(context.Context) (domain.Node, error)
	SetUserHomeNode(context.Context, string, string) error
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
	CountMailboxUnits(context.Context, string) (int, error)
	InsertMailboxUnitRedemption(context.Context, domain.UnitRedemption) error
	SendingLayers(context.Context, string) (map[string]int, error)
	InsertSendingRedemption(context.Context, domain.UnitRedemption) error
}
