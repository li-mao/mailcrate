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
// code. Extension remains only to identify incompatible legacy rows.
type ActivationCodeKind string

const (
	ActivationCodeFormal    ActivationCodeKind = "formal"
	ActivationCodeExtension ActivationCodeKind = "extension"
	ActivationCodeUnit      ActivationCodeKind = "unit"
)

// UnitPurpose identifies the capacity granted by a consumed unit code.
type UnitPurpose string

const (
	UnitPurposeMailbox UnitPurpose = "mailbox"
	UnitPurposeSending UnitPurpose = "sending"
)

// User is a control-plane account. HomeNodeID is empty until a normal user is
// assigned their permanent node.
type User struct {
	ID           string
	Username     string
	PasswordHash string
	Role         Role
	HomeNodeID   string
	CreatedAt    time.Time
}

// Node is a fixed mailbox-protocol server assignment target.
type Node struct {
	ID                   string
	SMTPHostname         string
	IMAPHostname         string
	UserCapacity         int
	AcceptingAssignments bool
	Healthy              bool
	AssignedUsers        int
	// Secret is returned only when a node is registered. Persistence and list
	// operations leave it empty so the raw credential cannot be recovered.
	Secret    string `json:"-"`
	CreatedAt time.Time
}

// Batch is the lifecycle container for a user's mailboxes.
type Batch struct {
	ID             string
	UserID         string
	NodeID         string
	Kind           BatchKind
	CreatedAt      time.Time
	ExpiresAt      time.Time
	ExtensionCount int
}

// Mailbox stores the metadata and password hash for one protocol mailbox.
type Mailbox struct {
	ID           string
	BatchID      string
	NodeID       string
	LocalPart    string
	Address      string
	PasswordHash string
	// PasswordPlaintext is nil for mailboxes migrated from hash-only storage.
	PasswordPlaintext *string
	CreatedAt         time.Time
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
type UnitRedemption struct {
	CodeID     string
	UserID     string
	BatchID    string
	Purpose    UnitPurpose
	TargetDate *string
	RedeemedAt time.Time
}
