package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	netmail "net/mail"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/limao/mailsendbox/internal/domain"
)

var (
	ErrInvalidCredentials  = errors.New("mail: invalid credentials")
	ErrSenderMismatch      = errors.New("mail: envelope sender does not match authenticated mailbox")
	ErrRecipientNotAllowed = errors.New("mail: recipient is not in the authenticated batch")
	ErrInvalidMessage      = errors.New("mail: invalid message")
	ErrQuotaUnavailable    = errors.New("mail: quota service unavailable")
	ErrQuotaExceeded       = errors.New("mail: delivery quota exceeded")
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

// BatchQuota is the quota-relevant state of a live batch.
type BatchQuota struct {
	Kind         domain.BatchKind
	MailboxCount int
	ExpiresAt    time.Time
	Layers       map[string]int
}

// QuotaStore atomically reserves and releases delivery quota counters.
type QuotaStore interface {
	ReserveQuota(context.Context, []string, []int64, int64, []time.Duration) (bool, error)
	ReleaseQuota(context.Context, []string, int64) error
}

type Repository interface {
	LookupMailbox(context.Context, string, time.Time) (Account, error)
	StoreDelivery(context.Context, Delivery) error
	BatchQuota(context.Context, string) (BatchQuota, error)
}

type Service struct {
	repository Repository
	quota      QuotaStore
	now        func() time.Time
}

func NewService(repository Repository, quota QuotaStore, now func() time.Time) *Service {
	return &Service{repository: repository, quota: quota, now: now}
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
	units := int64(len(resolved))
	keys, limits, ttls, err := s.quotaPlan(ctx, authenticated, units)
	if err != nil {
		return err
	}
	reserved, err := s.quota.ReserveQuota(ctx, keys, limits, units, ttls)
	if err != nil {
		return ErrQuotaUnavailable
	}
	if !reserved {
		return ErrQuotaExceeded
	}
	if err := s.repository.StoreDelivery(ctx, Delivery{
		BatchID: authenticated.BatchID, Sender: authenticated.Address,
		Recipients: resolved, Raw: append([]byte(nil), raw...), CreatedAt: s.now().UTC(),
	}); err != nil {
		_ = s.quota.ReleaseQuota(ctx, keys, units)
		return err
	}
	return nil
}

// quotaPlan builds the Redis counters, limits and TTLs for one delivery,
// following the documented trial and formal quota formulas.
func (s *Service) quotaPlan(ctx context.Context, account Account, units int64) ([]string, []int64, []time.Duration, error) {
	if s.quota == nil {
		return nil, nil, nil, ErrQuotaUnavailable
	}
	quota, err := s.repository.BatchQuota(ctx, account.BatchID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load batch quota: %w", err)
	}
	now := s.now().UTC()
	hourKey := fmt.Sprintf("quota:mailbox:%s:hour:%s", account.MailboxID, now.Format("2006010215"))
	hourTTL := time.Until(now.Add(time.Hour).Truncate(time.Hour)) + time.Second
	switch quota.Kind {
	case domain.BatchTrial:
		return []string{
				hourKey,
				fmt.Sprintf("quota:batch:%s:lifetime", account.BatchID),
			},
			[]int64{5, 20},
			[]time.Duration{hourTTL, time.Until(quota.ExpiresAt)},
			nil
	case domain.BatchFormal:
		day := shanghaiDate(now)
		multiplier := int64(1 + quota.Layers[day])
		mailboxUnits := int64(quota.MailboxCount / 5)
		return []string{
				hourKey,
				fmt.Sprintf("quota:batch:%s:day:%s", account.BatchID, day),
			},
			[]int64{15 * multiplier, 100 * mailboxUnits * multiplier},
			[]time.Duration{hourTTL, time.Until(shanghaiDayEnd(now))},
			nil
	default:
		return nil, nil, nil, ErrInvalidMessage
	}
}

var shanghaiLocation = mustLoadShanghaiLocation()

func mustLoadShanghaiLocation() *time.Location {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(fmt.Sprintf("load required Asia/Shanghai timezone: %v", err))
	}
	return location
}

func shanghaiDate(instant time.Time) string {
	return instant.In(shanghaiLocation).Format("2006-01-02")
}

func shanghaiDayEnd(instant time.Time) time.Time {
	local := instant.In(shanghaiLocation)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, shanghaiLocation)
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
