package mail

import (
	"bytes"
	"context"
	"errors"
	"mime"
	netmail "net/mail"
	"strings"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
)

var (
	ErrInvalidCredentials  = errors.New("mail: invalid credentials")
	ErrSenderMismatch      = errors.New("mail: envelope sender does not match authenticated mailbox")
	ErrRecipientNotAllowed = errors.New("mail: recipient is not in the authenticated batch")
	ErrInvalidMessage      = errors.New("mail: invalid message")
)

type Account struct {
	MailboxID    string
	BatchID      string
	Address      string
	PasswordHash string
}

type Delivery struct {
	BatchID    string
	Sender     string
	Recipients []string
	Raw        []byte
	CreatedAt  time.Time
}

type Repository interface {
	LookupMailbox(context.Context, string, time.Time) (Account, error)
	StoreDelivery(context.Context, Delivery) error
}

type Service struct {
	repository Repository
	now        func() time.Time
}

func NewService(repository Repository, now func() time.Time) *Service {
	return &Service{repository: repository, now: now}
}

func (s *Service) Authenticate(ctx context.Context, address, password string) (Account, error) {
	account, err := s.repository.LookupMailbox(ctx, normalizeAddress(address), s.now().UTC())
	if err != nil || !domain.Verify(account.PasswordHash, password) {
		return Account{}, ErrInvalidCredentials
	}
	return account, nil
}

func (s *Service) Deliver(ctx context.Context, authenticated Account, from string, recipients []string, raw []byte) error {
	if normalizeAddress(from) != normalizeAddress(authenticated.Address) {
		return ErrSenderMismatch
	}
	if len(recipients) == 0 || len(recipients) > 4 || len(raw) == 0 || len(raw) > 16*1024 {
		return ErrInvalidMessage
	}
	if !validMIME(raw) {
		return ErrInvalidMessage
	}
	resolved := make([]string, 0, len(recipients))
	seen := make(map[string]struct{}, len(recipients))
	for _, recipient := range recipients {
		address := normalizeAddress(recipient)
		if _, duplicate := seen[address]; duplicate {
			continue
		}
		account, err := s.repository.LookupMailbox(ctx, address, s.now().UTC())
		if err != nil || account.BatchID != authenticated.BatchID {
			return ErrRecipientNotAllowed
		}
		seen[address] = struct{}{}
		resolved = append(resolved, account.Address)
	}
	return s.repository.StoreDelivery(ctx, Delivery{
		BatchID: authenticated.BatchID, Sender: authenticated.Address,
		Recipients: resolved, Raw: append([]byte(nil), raw...), CreatedAt: s.now().UTC(),
	})
}

func normalizeAddress(address string) string { return strings.ToLower(strings.TrimSpace(address)) }

func validMIME(raw []byte) bool {
	message, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return false
	}
	contentType := strings.TrimSpace(message.Header.Get("Content-Type"))
	if contentType == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return mediaType == "text/plain" || mediaType == "text/html"
}
