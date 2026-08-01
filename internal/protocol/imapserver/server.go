// Package imapserver adapts the mailbox repository to go-imap's server API.
package imapserver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	goimapserver "github.com/emersion/go-imap/server"
	"github.com/limao/mailsendbox/internal/mail"
)

type Message struct {
	UID          uint32
	Raw          []byte
	Flags        []string
	InternalDate time.Time
}

type Repository interface {
	ListMailboxMessages(context.Context, string, string) ([]Message, error)
	AppendMailboxMessage(context.Context, string, string, []byte, []string, time.Time) error
}

type Backend struct {
	service    *mail.Service
	repository Repository
}

type Server = goimapserver.Server

func NewBackend(service *mail.Service, repository Repository) *Backend {
	return &Backend{service: service, repository: repository}
}

func NewServer(service *mail.Service, repository Repository) *Server {
	return goimapserver.New(NewBackend(service, repository))
}

func (b *Backend) Login(_ *imap.ConnInfo, username, password string) (backend.User, error) {
	account, err := b.service.Authenticate(context.Background(), username, password)
	if err != nil {
		return nil, backend.ErrInvalidCredentials
	}
	return &user{account: account, repository: b.repository}, nil
}

type user struct {
	account    mail.Account
	repository Repository
}

func (u *user) Username() string { return u.account.Address }

func (u *user) ListMailboxes(bool) ([]backend.Mailbox, error) {
	return []backend.Mailbox{newMailbox(u, "INBOX"), newMailbox(u, "Sent"), newMailbox(u, "Trash")}, nil
}

func (u *user) GetMailbox(name string) (backend.Mailbox, error) {
	if name != "INBOX" && name != "Sent" && name != "Trash" {
		return nil, backend.ErrNoSuchMailbox
	}
	return newMailbox(u, name), nil
}

func (u *user) CreateMailbox(string) error         { return backend.ErrMailboxAlreadyExists }
func (u *user) DeleteMailbox(string) error         { return backend.ErrNoSuchMailbox }
func (u *user) RenameMailbox(string, string) error { return backend.ErrNoSuchMailbox }
func (u *user) Logout() error                      { return nil }

type mailbox struct {
	user *user
	name string
}

func newMailbox(user *user, name string) *mailbox { return &mailbox{user: user, name: name} }
func (m *mailbox) Name() string                   { return m.name }

func (m *mailbox) Info() (*imap.MailboxInfo, error) {
	info := &imap.MailboxInfo{Name: m.name}
	if m.name == "Sent" {
		info.Attributes = []string{"\\Sent"}
	}
	if m.name == "Trash" {
		info.Attributes = []string{"\\Trash"}
	}
	return info, nil
}

func (m *mailbox) messages() ([]Message, error) {
	return m.user.repository.ListMailboxMessages(context.Background(), m.user.account.MailboxID, m.name)
}

func (m *mailbox) Status(items []imap.StatusItem) (*imap.MailboxStatus, error) {
	messages, err := m.messages()
	if err != nil {
		return nil, err
	}
	status := imap.NewMailboxStatus(m.name, items)
	status.Flags = []string{}
	status.PermanentFlags = []string{imap.SeenFlag, imap.DeletedFlag}
	for _, item := range items {
		switch item {
		case imap.StatusMessages:
			status.Messages = uint32(len(messages))
		case imap.StatusRecent:
			status.Recent = uint32(len(messages))
		case imap.StatusUnseen:
			for _, message := range messages {
				if !contains(message.Flags, imap.SeenFlag) {
					status.Unseen++
				}
			}
		case imap.StatusUidNext:
			status.UidNext = uint32(len(messages) + 1)
		case imap.StatusUidValidity:
			status.UidValidity = 1
		}
	}
	return status, nil
}

func (m *mailbox) SetSubscribed(bool) error { return nil }
func (m *mailbox) Check() error             { return nil }

func (m *mailbox) ListMessages(uid bool, seqset *imap.SeqSet, items []imap.FetchItem, ch chan<- *imap.Message) error {
	defer close(ch)
	messages, err := m.messages()
	if err != nil {
		return err
	}
	for index, stored := range messages {
		seq := uint32(index + 1)
		if (uid && !seqset.Contains(stored.UID)) || (!uid && !seqset.Contains(seq)) {
			continue
		}
		message := &imap.Message{SeqNum: seq, Uid: stored.UID, Flags: stored.Flags, InternalDate: stored.InternalDate, Size: uint32(len(stored.Raw)), Items: map[imap.FetchItem]interface{}{}, Body: map[*imap.BodySectionName]imap.Literal{}}
		for _, item := range items {
			switch item {
			case imap.FetchFlags:
				message.Items[item] = stored.Flags
			case imap.FetchUid:
				message.Items[item] = stored.UID
			case imap.FetchInternalDate:
				message.Items[item] = stored.InternalDate
			case imap.FetchRFC822Size:
				message.Items[item] = uint32(len(stored.Raw))
			default:
				if strings.HasPrefix(string(item), "BODY") || item == imap.FetchRFC822 {
					message.Body[&imap.BodySectionName{}] = literal{Reader: bytes.NewReader(stored.Raw), length: len(stored.Raw)}
				}
			}
		}
		ch <- message
	}
	return nil
}

func (m *mailbox) SearchMessages(uid bool, criteria *imap.SearchCriteria) ([]uint32, error) {
	messages, err := m.messages()
	if err != nil {
		return nil, err
	}
	result := make([]uint32, 0, len(messages))
	for index, message := range messages {
		seq := uint32(index + 1)
		if criteria != nil && criteria.Not != nil {
			continue
		}
		if uid {
			result = append(result, message.UID)
		} else {
			result = append(result, seq)
		}
	}
	return result, nil
}

func (m *mailbox) CreateMessage(flags []string, date time.Time, body imap.Literal) error {
	raw, err := io.ReadAll(io.LimitReader(body, 16*1024+1))
	if err != nil {
		return err
	}
	if len(raw) > 16*1024 {
		return errors.New("message exceeds 16 KiB")
	}
	return m.user.repository.AppendMailboxMessage(context.Background(), m.user.account.MailboxID, m.name, raw, flags, date)
}
func (m *mailbox) UpdateMessagesFlags(bool, *imap.SeqSet, imap.FlagsOp, []string) error {
	return errors.New("message flags are not implemented yet")
}
func (m *mailbox) CopyMessages(bool, *imap.SeqSet, string) error {
	return errors.New("message copy is not implemented yet")
}
func (m *mailbox) Expunge() error { return errors.New("message expunge is not implemented yet") }

type literal struct {
	io.Reader
	length int
}

func (l literal) Len() int { return l.length }
func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
