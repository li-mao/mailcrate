// Package imapserver adapts the mailbox repository to go-imap's server API.
package imapserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	"github.com/emersion/go-imap/backend/backendutil"
	goimapserver "github.com/emersion/go-imap/server"
	"github.com/emersion/go-message/textproto"
	"github.com/limao/mailcrate/internal/mail"
)

type Message struct {
	UID          uint32
	Raw          []byte
	Flags        []string
	InternalDate time.Time
	Size         uint32
}

// MessageFields selects which columns ListMailboxMessages must load. UID is
// always included; Raw should only be requested when the caller needs the
// message body or headers.
type MessageFields struct {
	UID          bool
	Flags        bool
	InternalDate bool
	Size         bool
	Raw          bool
}

type Repository interface {
	ListMailboxMessages(context.Context, string, string, MessageFields) ([]Message, error)
	AppendMailboxMessage(context.Context, string, string, []byte, []string, time.Time) error
	UpdateMailboxMessageFlags(context.Context, string, string, []uint32, imap.FlagsOp, []string, time.Time) error
	CopyMailboxMessages(context.Context, string, string, []uint32, string, time.Time) error
	MoveMailboxMessages(context.Context, string, string, []uint32, string, time.Time) error
	ExpungeMailboxMessages(context.Context, string, string, time.Time) error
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

func (m *mailbox) messages(fields MessageFields) ([]Message, error) {
	return m.user.repository.ListMailboxMessages(context.Background(), m.user.account.MailboxID, m.name, fields)
}

func (m *mailbox) Status(items []imap.StatusItem) (*imap.MailboxStatus, error) {
	status := imap.NewMailboxStatus(m.name, items)
	status.Flags = []string{}
	status.PermanentFlags = []string{imap.SeenFlag, imap.DeletedFlag}
	needsMessages := false
	for _, item := range items {
		switch item {
		case imap.StatusMessages, imap.StatusRecent, imap.StatusUnseen, imap.StatusUidNext:
			needsMessages = true
		}
	}
	var messages []Message
	if needsMessages {
		var err error
		messages, err = m.messages(MessageFields{UID: true, Flags: true})
		if err != nil {
			return nil, err
		}
	}
	maxUID := uint32(0)
	for _, message := range messages {
		if message.UID > maxUID {
			maxUID = message.UID
		}
	}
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
			status.UidNext = maxUID + 1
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
	fields := MessageFields{UID: true}
	for _, item := range items {
		switch item {
		case imap.FetchFlags:
			fields.Flags = true
		case imap.FetchInternalDate:
			fields.InternalDate = true
		case imap.FetchRFC822Size:
			fields.Size = true
		case imap.FetchEnvelope, imap.FetchBody, imap.FetchBodyStructure, imap.FetchRFC822:
			fields.Raw = true
		default:
			if _, err := imap.ParseBodySectionName(item); err == nil {
				fields.Raw = true
			}
		}
	}
	messages, err := m.messages(fields)
	if err != nil {
		return err
	}
	for index, stored := range messages {
		seq := uint32(index + 1)
		if (uid && !seqset.Contains(stored.UID)) || (!uid && !seqset.Contains(seq)) {
			continue
		}
		message, err := fetchMessage(seq, stored, items)
		if err != nil {
			return err
		}
		ch <- message
	}
	return nil
}

// fetchMessage converts one stored message into the go-imap response for the
// requested fetch items, mirroring the upstream memory backend so clients
// receive envelopes, body structures and exactly the body sections they asked
// for.
func fetchMessage(seq uint32, stored Message, items []imap.FetchItem) (*imap.Message, error) {
	fetched := imap.NewMessage(seq, items)
	for _, item := range items {
		switch item {
		case imap.FetchEnvelope:
			if len(stored.Raw) == 0 {
				return nil, errors.New("raw message not loaded for envelope fetch")
			}
			hdr, _, err := headerAndBody(stored.Raw)
			if err != nil {
				return nil, err
			}
			fetched.Envelope, _ = backendutil.FetchEnvelope(hdr)
		case imap.FetchBody, imap.FetchBodyStructure:
			if len(stored.Raw) == 0 {
				return nil, errors.New("raw message not loaded for body fetch")
			}
			hdr, body, err := headerAndBody(stored.Raw)
			if err != nil {
				return nil, err
			}
			fetched.BodyStructure, _ = backendutil.FetchBodyStructure(hdr, body, item == imap.FetchBodyStructure)
		case imap.FetchFlags:
			fetched.Flags = stored.Flags
		case imap.FetchInternalDate:
			fetched.InternalDate = stored.InternalDate
		case imap.FetchRFC822Size:
			fetched.Size = stored.Size
			if fetched.Size == 0 {
				fetched.Size = uint32(len(stored.Raw))
			}
		case imap.FetchUid:
			fetched.Uid = stored.UID
		default:
			section, err := imap.ParseBodySectionName(item)
			if err != nil {
				break
			}
			if len(stored.Raw) == 0 {
				return nil, errors.New("raw message not loaded for body section fetch")
			}
			hdr, body, err := headerAndBody(stored.Raw)
			if err != nil {
				return nil, err
			}
			literal, err := backendutil.FetchBodySection(hdr, body, section)
			if err != nil {
				return nil, err
			}
			fetched.Body[section] = literal
		}
	}
	return fetched, nil
}

func headerAndBody(raw []byte) (textproto.Header, io.Reader, error) {
	body := bufio.NewReader(bytes.NewReader(raw))
	hdr, err := textproto.ReadHeader(body)
	return hdr, body, err
}

func (m *mailbox) SearchMessages(uid bool, criteria *imap.SearchCriteria) ([]uint32, error) {
	messages, err := m.messages(MessageFields{UID: true, Flags: true})
	if err != nil {
		return nil, err
	}
	result := make([]uint32, 0, len(messages))
	for index, message := range messages {
		seq := uint32(index + 1)
		if criteria != nil {
			if criteria.SeqNum != nil && !criteria.SeqNum.Contains(seq) {
				continue
			}
			if criteria.Uid != nil && !criteria.Uid.Contains(message.UID) {
				continue
			}
			if !matchFlags(message, criteria) {
				continue
			}
		}
		if uid {
			result = append(result, message.UID)
		} else {
			result = append(result, seq)
		}
	}
	return result, nil
}

// matchFlags applies the flag-related and boolean parts of a search criteria.
// Header, body, date and size searches are intentionally unsupported and
// treated as matches.
func matchFlags(message Message, criteria *imap.SearchCriteria) bool {
	for _, flag := range criteria.WithFlags {
		if !contains(message.Flags, flag) {
			return false
		}
	}
	for _, flag := range criteria.WithoutFlags {
		if contains(message.Flags, flag) {
			return false
		}
	}
	for _, not := range criteria.Not {
		if matchFlags(message, not) {
			return false
		}
	}
	for _, pair := range criteria.Or {
		if !matchFlags(message, pair[0]) && !matchFlags(message, pair[1]) {
			return false
		}
	}
	return true
}

func (m *mailbox) CreateMessage(flags []string, date time.Time, body imap.Literal) error {
	raw, err := io.ReadAll(io.LimitReader(body, 16*1024+1))
	if err != nil {
		return err
	}
	if len(raw) > 16*1024 {
		return errors.New("message exceeds 16 KiB")
	}
	if date.IsZero() {
		date = time.Now().UTC()
	}
	return m.user.repository.AppendMailboxMessage(context.Background(), m.user.account.MailboxID, m.name, raw, flags, date)
}

func (m *mailbox) UpdateMessagesFlags(uid bool, seqset *imap.SeqSet, operation imap.FlagsOp, flags []string) error {
	uids, err := m.resolveUIDs(uid, seqset)
	if err != nil {
		return err
	}
	if len(uids) == 0 {
		return nil
	}
	return m.user.repository.UpdateMailboxMessageFlags(context.Background(), m.user.account.MailboxID, m.name, uids, operation, flags, time.Now().UTC())
}

func (m *mailbox) CopyMessages(uid bool, seqset *imap.SeqSet, dest string) error {
	if _, err := m.user.GetMailbox(dest); err != nil {
		return err
	}
	uids, err := m.resolveUIDs(uid, seqset)
	if err != nil {
		return err
	}
	if len(uids) == 0 {
		return nil
	}
	return m.user.repository.CopyMailboxMessages(context.Background(), m.user.account.MailboxID, m.name, uids, dest, time.Now().UTC())
}

func (m *mailbox) MoveMessages(uid bool, seqset *imap.SeqSet, dest string) error {
	if _, err := m.user.GetMailbox(dest); err != nil {
		return err
	}
	uids, err := m.resolveUIDs(uid, seqset)
	if err != nil {
		return err
	}
	if len(uids) == 0 {
		return nil
	}
	return m.user.repository.MoveMailboxMessages(context.Background(), m.user.account.MailboxID, m.name, uids, dest, time.Now().UTC())
}

func (m *mailbox) Expunge() error {
	return m.user.repository.ExpungeMailboxMessages(context.Background(), m.user.account.MailboxID, m.name, time.Now().UTC())
}

// resolveUIDs maps a sequence set to the stored message UIDs of this mailbox,
// interpreting the set as UIDs or sequence numbers as requested.
func (m *mailbox) resolveUIDs(uid bool, seqset *imap.SeqSet) ([]uint32, error) {
	messages, err := m.messages(MessageFields{UID: true})
	if err != nil {
		return nil, err
	}
	uids := make([]uint32, 0, len(messages))
	for index, message := range messages {
		seq := uint32(index + 1)
		if (uid && seqset.Contains(message.UID)) || (!uid && seqset.Contains(seq)) {
			uids = append(uids, message.UID)
		}
	}
	return uids, nil
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
