package imapserver

import (
	"context"
	"time"
)

// Message 是存储层返回的协议消息视图。Raw 仅在请求正文/头部相关字段时
// 加载，避免把完整正文读进内存。
type Message struct {
	UID          uint32
	Raw          []byte
	Flags        []string
	InternalDate time.Time
	Size         uint32
}

// MessageFields 选择 ListMailboxMessages 必须加载的列。UID 始终包含；
// 只有调用方需要消息正文或头部时才应请求 Raw。
type MessageFields struct {
	UID          bool
	Flags        bool
	InternalDate bool
	Size         bool
	Raw          bool
}

// FlagsOp 是一次 STORE 操作的三种形态，与协议库解耦，供存储层实现。
type FlagsOp int

const (
	FlagsOpSet FlagsOp = iota
	FlagsOpAdd
	FlagsOpDel
)

// Repository 是 IMAP 服务器与存储层之间的持久化边界。
type Repository interface {
	ListMailboxMessages(context.Context, string, string, MessageFields) ([]Message, error)
	AppendMailboxMessage(context.Context, string, string, []byte, []string, time.Time) (uint32, error)
	UpdateMailboxMessageFlags(context.Context, string, string, []uint32, FlagsOp, []string, time.Time) error
	CopyMailboxMessages(context.Context, string, string, []uint32, string, time.Time) ([]uint32, error)
	MoveMailboxMessages(context.Context, string, string, []uint32, string, time.Time) ([]uint32, error)
	ExpungeMailboxMessages(context.Context, string, string, []uint32, time.Time) error
}
