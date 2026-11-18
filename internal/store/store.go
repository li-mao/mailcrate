// Package store 定义控制面服务使用的持久化操作。
package store

import (
	"context"
	"errors"
	"time"

	"github.com/limao/mailcrate/internal/domain"
)

// ErrNotFound 在请求的行不存在或已不再符合请求操作的条件时返回。
var ErrNotFound = errors.New("store: not found")

// ErrAlreadyExists 在全局唯一标识与现有行冲突时返回。
var ErrAlreadyExists = errors.New("store: already exists")

// ErrConflict 在写入会违反当前持久化状态时返回。
var ErrConflict = errors.New("store: conflict")

// AdminBatchMetadata 是面向运维暴露的非机密生命周期状态。
type AdminBatchMetadata struct {
	ID           string
	Kind         domain.BatchKind
	CreatedAt    time.Time
	ExpiresAt    time.Time
	MailboxCount int
	MailboxUnits int
	SendingUnits int
}

// AdminUserMetadata 刻意排除凭据、邮箱地址、激活码与消息数据。
type AdminUserMetadata struct {
	ID        string
	Username  string
	Role      domain.Role
	CreatedAt time.Time
	Batch     *AdminBatchMetadata
}

// DatabaseStats 是管理运行时面板使用的行数与数据库物理大小快照。
type DatabaseStats struct {
	SizeBytes       int64 `json:"size_bytes"`
	Users           int64 `json:"users"`
	Admins          int64 `json:"admins"`
	Batches         int64 `json:"batches"`
	FormalBatches   int64 `json:"formal_batches"`
	TrialBatches    int64 `json:"trial_batches"`
	CustomBatches   int64 `json:"custom_batches"`
	Mailboxes       int64 `json:"mailboxes"`
	Messages        int64 `json:"messages"`
	ActivationCodes int64 `json:"activation_codes"`
	RedeemedCodes   int64 `json:"redeemed_codes"`
	AuditEvents     int64 `json:"audit_events"`

	MaxOpenConnections int64 `json:"max_open_connections"`
	OpenConnections    int64 `json:"open_connections"`
	InUseConnections   int64 `json:"in_use_connections"`
	IdleConnections    int64 `json:"idle_connections"`
	WaitCount          int64 `json:"wait_count"`
	WaitDurationMS     int64 `json:"wait_duration_ms"`
}

// Store 在一个数据库事务中执行函数。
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

// Tx 是分配、生命周期与激活服务所需的事务边界。
type Tx interface {
	GetUserForUpdate(context.Context, string) (domain.User, error)
	GetUncleanedBatch(context.Context, string) (*domain.Batch, error)
	GetActiveBatch(context.Context, string, time.Time) (*domain.Batch, error)
	InsertBatch(context.Context, domain.Batch) error
	ExpireBatch(context.Context, string, time.Time) error
	UpdateBatchCapacity(context.Context, string, int, int, time.Time) error
	UpdateMailboxesExpiry(context.Context, string, time.Time) error
	InsertMailbox(context.Context, domain.Mailbox) error
	ListMailboxes(context.Context, string) ([]domain.Mailbox, error)
	GetMailboxForUpdate(context.Context, string, string, time.Time) (domain.Mailbox, error)
	UpdateMailboxPassword(context.Context, string, string, string) error
	DeleteBatchData(context.Context, string) error
	InsertActivationCode(context.Context, domain.ActivationCode) error
	DisableActivationCode(context.Context, string) error
	ConsumeUnitCodes(context.Context, [][]byte, string, string, time.Time) ([]domain.ActivationCode, error)
}
