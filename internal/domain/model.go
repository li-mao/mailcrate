// Package domain contains the control plane's persistent business entities.
package domain

import "time"

// Role controls the capabilities granted to a user.
type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

// BatchKind distinguishes the limited trial from a formal mailbox batch.
type BatchKind string

const (
	BatchTrial  BatchKind = "trial"
	BatchFormal BatchKind = "formal"
)

// ActivationCodeKind identifies the operation authorized by an activation
// code.
type ActivationCodeKind string

const (
	ActivationCodeFormal ActivationCodeKind = "formal"
	ActivationCodeUnit   ActivationCodeKind = "unit"
)

// UnitPurpose identifies the capacity granted by a consumed unit code.
type UnitPurpose string

const (
	UnitPurposeMailbox UnitPurpose = "mailbox"
	UnitPurposeSending UnitPurpose = "sending"
)

// User is a control-plane account.
type User struct {
	ID           string
	Username     string
	PasswordHash string
	Role         Role
	CreatedAt    time.Time
}

// Batch is the lifecycle container for a user's mailboxes.
type Batch struct {
	ID        string
	UserID    string
	Kind      BatchKind
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Mailbox stores the metadata and password hash for one protocol mailbox.
type Mailbox struct {
	ID           string
	BatchID      string
	LocalPart    string
	Address      string
	PasswordHash string
	// PasswordPlaintext is nil for mailboxes migrated from hash-only storage.
	PasswordPlaintext *string
	Nickname          string
	CreatedAt         time.Time
	// ExpiresAt is the time the mailbox stops being usable. Base mailboxes
	// expire with their batch; redeemed mailboxes expire at their window end.
	ExpiresAt time.Time
}

// ActivationCode stores only the hash of a one-time formal or unit code.
type ActivationCode struct {
	ID               string
	CodeHash         []byte
	Kind             ActivationCodeKind
	Disabled         bool
	CreatedAt        time.Time
	ExpiresAt        *time.Time
	RedeemedByUserID *string
	RedeemedAt       *time.Time
}

// UnitRedemption records the single capacity purpose assigned to one code.
// Every consumed code of one redemption action shares RedemptionGroup;
// StartDate/EndDate define the rental window and Units the group size.
type UnitRedemption struct {
	CodeID          string
	UserID          string
	BatchID         string
	Purpose         UnitPurpose
	RedemptionGroup string
	StartDate       *string
	EndDate         *string
	Units           int
	// TargetDate remains only for the legacy per-date redemption methods that
	// Task 3 removes; new redemptions use StartDate/EndDate.
	TargetDate *string
	RedeemedAt time.Time
}

// QuotaPolicy carries the performance-tunable sending limits. Values must be
// positive; MaxSendingMultiplier caps the daily/hourly multiplier (1 + units).
type QuotaPolicy struct {
	MailboxHourlyBase    int
	MailboxDailyUnitBase int
	MaxSendingMultiplier int
}

// AuditEvent records a security-relevant control-plane action. Metadata must
// never contain credentials, plaintext codes, or message content.
type AuditEvent struct {
	ID          string
	ActorUserID string
	Action      string
	SubjectType string
	SubjectID   string
	Metadata    map[string]string
	CreatedAt   time.Time
}
