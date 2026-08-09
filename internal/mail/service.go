package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	netmail "net/mail"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/limao/mailcrate/internal/domain"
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
	ID           string
	Kind         domain.BatchKind
	MailboxCount int
	MailboxUnits int
	SendingUnits int
	ExpiresAt    time.Time
}

// QuotaStore atomically reserves and releases delivery quota counters.
type QuotaStore interface {
	ReserveQuota(context.Context, []string, []int64, int64, []time.Duration) (bool, error)
	ReleaseQuota(context.Context, []string, int64) error
	RepairQuota(context.Context, string, int64, time.Duration) error
}

type Repository interface {
	LookupMailbox(context.Context, string, time.Time) (Account, error)
	StoreDelivery(context.Context, Delivery) error
	BatchQuota(context.Context, string, time.Time) (BatchQuota, error)
	ListLiveBatches(context.Context, time.Time) ([]BatchQuota, error)
	QuotaUsage(context.Context, string, time.Time) (int, int, error)
}

type Service struct {
	repository Repository
	quota      QuotaStore
	now        func() time.Time
	policy     domain.QuotaPolicy
}

func NewService(repository Repository, quota QuotaStore, now func() time.Time, policy domain.QuotaPolicy) *Service {
	if policy.MailboxHourlyBase <= 0 {
		policy.MailboxHourlyBase = 15
	}
	if policy.MailboxDailyUnitBase <= 0 {
		policy.MailboxDailyUnitBase = 100
	}
	if policy.MaxSendingMultiplier <= 0 {
		policy.MaxSendingMultiplier = 3
	}
	return &Service{repository: repository, quota: quota, now: now, policy: policy}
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

// ReconcileQuota lowers each live batch's Redis counters to the usage recorded
// in the database, repairing reservations that were never compensated after a
// crash. It never raises a counter, so real usage is never forgiven.
func (s *Service) ReconcileQuota(ctx context.Context) error {
	if s.quota == nil {
		return ErrQuotaUnavailable
	}
	now := s.now().UTC()
	batches, err := s.repository.ListLiveBatches(ctx, now)
	if err != nil {
		return fmt.Errorf("list live batches for quota reconciliation: %w", err)
	}
	dayStart := shanghaiDayStart(now)
	for _, batch := range batches {
		lifetime, usageDay, err := s.repository.QuotaUsage(ctx, batch.ID, dayStart)
		if err != nil {
			return fmt.Errorf("load quota usage for batch %s: %w", batch.ID, err)
		}
		switch batch.Kind {
		case domain.BatchTrial:
			ttl := batch.ExpiresAt.Sub(now)
			if ttl <= 0 {
				continue
			}
			if err := s.quota.RepairQuota(ctx, fmt.Sprintf("quota:batch:%s:lifetime", batch.ID), int64(lifetime), ttl); err != nil {
				return fmt.Errorf("repair lifetime quota for batch %s: %w", batch.ID, err)
			}
		case domain.BatchFormal:
			dayLabel := shanghaiDate(now)
			ttl := shanghaiDayEnd(now).Sub(now)
			if ttl <= 0 {
				continue
			}
			if err := s.quota.RepairQuota(ctx, fmt.Sprintf("quota:batch:%s:day:%s", batch.ID, dayLabel), int64(usageDay), ttl); err != nil {
				return fmt.Errorf("repair day quota for batch %s: %w", batch.ID, err)
			}
		}
	}
	return nil
}

// quotaPlan builds the Redis counters, limits and TTLs for one delivery,
// following the documented trial and formal quota formulas.
func (s *Service) quotaPlan(ctx context.Context, account Account, units int64) ([]string, []int64, []time.Duration, error) {
	if s.quota == nil {
		return nil, nil, nil, ErrQuotaUnavailable
	}
	now := s.now().UTC()
	quota, err := s.repository.BatchQuota(ctx, account.BatchID, now)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("load batch quota: %w", err)
	}
	hourKey := fmt.Sprintf("quota:mailbox:%s:hour:%s", account.MailboxID, now.Format("2006010215"))
	hourTTL := now.Add(time.Hour).Truncate(time.Hour).Sub(now) + time.Second
	switch quota.Kind {
	case domain.BatchTrial:
		return []string{
				hourKey,
				fmt.Sprintf("quota:batch:%s:lifetime", account.BatchID),
			},
			[]int64{5, 20},
			[]time.Duration{hourTTL, quota.ExpiresAt.Sub(now)},
			nil
	case domain.BatchFormal:
		day := shanghaiDate(now)
		multiplier := int64(1 + quota.SendingUnits)
		if multiplier > int64(s.policy.MaxSendingMultiplier) {
			multiplier = int64(s.policy.MaxSendingMultiplier)
		}
		return []string{
				hourKey,
				fmt.Sprintf("quota:batch:%s:day:%s", account.BatchID, day),
			},
			[]int64{int64(s.policy.MailboxHourlyBase) * multiplier,
				int64(s.policy.MailboxDailyUnitBase) * int64(quota.MailboxUnits) * multiplier},
			[]time.Duration{hourTTL, shanghaiDayEnd(now).Sub(now)},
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

func shanghaiDayStart(instant time.Time) time.Time {
	local := instant.In(shanghaiLocation)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, shanghaiLocation)
}

func shanghaiDayEnd(instant time.Time) time.Time {
	return shanghaiDayStart(instant).AddDate(0, 0, 1)
}

func normalizeAddress(address string) string { return strings.ToLower(strings.TrimSpace(address)) }

func validMIME(raw []byte) bool {
	message, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return false
	}
	return !hasAttachment(message.Header, message.Body)
}

// headerReader is satisfied by both net/mail.Header and textproto.MIMEHeader.
type headerReader interface {
	Get(string) string
}

// hasAttachment reports whether the MIME tree contains an attachment: a part
// with an attachment disposition or a filename/name parameter. The message
// structure itself is not restricted; any multipart nesting is allowed as long
// as no part is an attachment.
func hasAttachment(header headerReader, body io.Reader) bool {
	if isAttachmentHeader(header) {
		return true
	}
	mediaType, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		return false
	}
	boundary := params["boundary"]
	if boundary == "" {
		return true
	}
	reader := multipart.NewReader(body, boundary)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return false
		}
		if err != nil {
			return true
		}
		if hasAttachment(part.Header, part) {
			return true
		}
	}
}

func isAttachmentHeader(header headerReader) bool {
	disposition := strings.ToLower(strings.TrimSpace(header.Get("Content-Disposition")))
	if disposition == "attachment" || strings.HasPrefix(disposition, "attachment;") {
		return true
	}
	if _, params, err := mime.ParseMediaType(disposition); err == nil {
		if _, ok := params["filename"]; ok {
			return true
		}
	}
	_, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil {
		return false
	}
	if _, ok := params["filename"]; ok {
		return true
	}
	if _, ok := params["name"]; ok {
		return true
	}
	return false
}
