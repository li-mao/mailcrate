// Package domain 包含控制面的持久化业务实体。
package domain

import "time"

// Role 控制授予用户的权限。
type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

// BatchKind 区分受限试用批次与正式邮箱批次。
type BatchKind string

const (
	BatchTrial  BatchKind = "trial"
	BatchFormal BatchKind = "formal"
	BatchCustom BatchKind = "custom"
)

// ActivationCodeKind 标识激活码授权的操作。
type ActivationCodeKind string

const (
	ActivationCodeUnit ActivationCodeKind = "unit"
)

// UnitPurpose 标识已消费单元码授予的容量。
type UnitPurpose string

const (
	UnitPurposeMailbox UnitPurpose = "mailbox"
	UnitPurposeSending UnitPurpose = "sending"
)

// User 是控制面账号。
type User struct {
	ID           string
	Username     string
	PasswordHash string
	Role         Role
	CreatedAt    time.Time
}

// Batch 是用户邮箱的生命周期容器。正式版固定 1 个邮箱单元；
// 自定义版使用 MailboxUnits 和 SendingUnits，SendingUnits 是总层数。
type Batch struct {
	ID            string
	UserID        string
	Kind          BatchKind
	CreatedAt     time.Time
	ExpiresAt     time.Time
	MailboxUnits  int
	SendingUnits  int
}

// Mailbox 存储单个协议邮箱的元数据与密码哈希。
type Mailbox struct {
	ID           string
	BatchID      string
	LocalPart    string
	Address      string
	PasswordHash string
	// PasswordPlaintext 对从仅哈希存储迁移过来的邮箱为 nil。
	PasswordPlaintext *string
	Nickname          string
	CreatedAt         time.Time
	// ExpiresAt 是邮箱停止可用的时间。基础邮箱随批次到期；已兑换邮箱在其
	// 窗口结束时到期。
	ExpiresAt time.Time
}

// ActivationCode 只存储一次性正式码或单元码的哈希。
type ActivationCode struct {
	ID               string
	CodeHash         []byte
	Kind             ActivationCodeKind
	Disabled         bool
	CreatedAt        time.Time
	ExpiresAt        *time.Time
	RedeemedByUserID *string
	RedeemedAt       *time.Time
	RedeemedBatchID  *string
}

// UnitRedemption 记录分配给一个码的单一容量用途。同一次兑换动作中每个已
// 消费的码共享 RedemptionGroup；StartDate/EndDate 定义租用窗口，Units 为
// 组大小。
type UnitRedemption struct {
	CodeID          string
	UserID          string
	BatchID         string
	Purpose         UnitPurpose
	RedemptionGroup string
	StartDate       *string
	EndDate         *string
	Units           int
	RedeemedAt      time.Time
}

// QuotaPolicy 携带可调优的发件限制。值必须为正；MaxSendingMultiplier 是
// 发件单元总数的上限（默认 2，即最多 2 倍）。
type QuotaPolicy struct {
	MailboxHourlyBase    int
	MailboxDailyUnitBase int
	MaxSendingMultiplier int
}

// AuditEvent 记录与安全相关的控制面动作。元数据绝不能包含凭据、明文码或
// 消息内容。
type AuditEvent struct {
	ID          string
	ActorUserID string
	Action      string
	SubjectType string
	SubjectID   string
	Metadata    map[string]string
	CreatedAt   time.Time
}
