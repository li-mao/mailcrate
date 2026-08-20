package mail

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/shanghai"
)

var (
	ErrInvalidCredentials  = errors.New("mail: invalid credentials")
	ErrSenderMismatch      = errors.New("mail: envelope sender does not match authenticated mailbox")
	ErrRecipientNotAllowed = errors.New("mail: recipient is not in the authenticated batch")
	ErrInvalidMessage      = errors.New("mail: invalid message")
	ErrQuotaUnavailable    = errors.New("mail: quota service unavailable")
	ErrQuotaExceeded       = errors.New("mail: delivery quota exceeded")
)

const (
	// trialHourlyLimit 与 trialLifetimeLimit 是试用批次的固定 SMTP 投递
	// 配额：每邮箱每小时与整个批次生命周期。
	trialHourlyLimit   = 5
	trialLifetimeLimit = 20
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

// BatchQuota 是有效批次的配额相关状态。
type BatchQuota struct {
	ID           string
	Kind         domain.BatchKind
	MailboxCount int
	MailboxUnits int
	SendingUnits int
	ExpiresAt    time.Time
}

// QuotaStore 原子地预留与释放投递配额计数器。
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

// ReconcileQuota 将每个有效批次的 Redis 计数器降低到数据库记录的用量，
// 修复崩溃后从未补偿的预留。它从不调高计数器，因此真实用量不会被免除。
func (s *Service) ReconcileQuota(ctx context.Context) error {
	if s.quota == nil {
		return ErrQuotaUnavailable
	}
	now := s.now().UTC()
	batches, err := s.repository.ListLiveBatches(ctx, now)
	if err != nil {
		return fmt.Errorf("list live batches for quota reconciliation: %w", err)
	}
	dayStart := shanghai.DayStart(now)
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
			dayLabel := shanghai.Date(now)
			ttl := shanghai.DayStart(now).AddDate(0, 0, 1).Sub(now)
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

// quotaPlan 按已文档化的试用与正式配额公式，为一次投递构建 Redis 计数器、
// 上限与 TTL。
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
			[]int64{trialHourlyLimit, trialLifetimeLimit},
			[]time.Duration{hourTTL, quota.ExpiresAt.Sub(now)},
			nil
	case domain.BatchFormal:
		day := shanghai.Date(now)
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
			[]time.Duration{hourTTL, shanghai.DayStart(now).AddDate(0, 0, 1).Sub(now)},
			nil
	default:
		return nil, nil, nil, ErrInvalidMessage
	}
}

func normalizeAddress(address string) string { return strings.ToLower(strings.TrimSpace(address)) }
