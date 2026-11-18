package mail

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/limao/mailcrate/internal/authgate"
	"github.com/limao/mailcrate/internal/deliveryqueue"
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
	ErrDuplicateDelivery   = errors.New("mail: delivery already stored")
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
	ID         string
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
}

type Repository interface {
	LookupMailbox(context.Context, string, time.Time) (Account, error)
	StoreDelivery(context.Context, Delivery) error
	BatchQuota(context.Context, string, time.Time) (BatchQuota, error)
}

type Service struct {
	repository    Repository
	quota         QuotaStore
	now           func() time.Time
	policy        domain.QuotaPolicy
	authGate      *authgate.Gate
	deliveryQueue deliveryqueue.Queue

	// deliveryMu serializes message writes within this process. Turso/libSQL
	// permits one writer; queueing here prevents concurrent SMTP clients from
	// receiving "database is locked" errors. Multi-instance deployments still
	// rely on StoreDelivery's bounded busy retry.
	deliveryMu sync.Mutex
}

func NewService(repository Repository, quota QuotaStore, now func() time.Time, policy domain.QuotaPolicy, gates ...*authgate.Gate) *Service {
	gate := authgate.New(authgate.DefaultLimit)
	if len(gates) == 1 && gates[0] != nil {
		gate = gates[0]
	}
	if policy.MailboxHourlyBase <= 0 {
		policy.MailboxHourlyBase = 15
	}
	if policy.MailboxDailyUnitBase <= 0 {
		policy.MailboxDailyUnitBase = 100
	}
	if policy.MaxSendingMultiplier <= 0 {
		policy.MaxSendingMultiplier = 2
	}
	return &Service{repository: repository, quota: quota, now: now, policy: policy, authGate: gate}
}

// WithDeliveryQueue enables asynchronous SMTP delivery through the durable
// Redis queue. A nil queue keeps the original synchronous behavior.
func (s *Service) WithDeliveryQueue(queue deliveryqueue.Queue) *Service {
	s.deliveryQueue = queue
	return s
}

func (s *Service) Authenticate(ctx context.Context, address, password string) (Account, error) {
	account, err := s.repository.LookupMailbox(ctx, normalizeAddress(address), s.now().UTC())
	if err != nil {
		return Account{}, ErrInvalidCredentials
	}
	valid, err := s.authGate.Run(ctx, func() bool { return domain.Verify(account.PasswordHash, password) })
	if err != nil {
		return Account{}, err
	}
	if !valid {
		return Account{}, ErrInvalidCredentials
	}
	return account, nil
}

func (s *Service) Deliver(ctx context.Context, authenticated Account, from string, recipients []string, raw []byte) error {
	if normalizeAddress(from) != normalizeAddress(authenticated.Address) {
		return ErrSenderMismatch
	}
	if len(recipients) == 0 || len(raw) == 0 || len(raw) > 16*1024 {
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
	now := s.now().UTC()
	delivery := Delivery{
		BatchID: authenticated.BatchID, Sender: authenticated.Address,
		Recipients: resolved, Raw: append([]byte(nil), raw...), CreatedAt: now,
	}
	if s.deliveryQueue != nil {
		job := deliveryqueue.Job{
			ID: uuid.NewString(), BatchID: delivery.BatchID, Sender: delivery.Sender,
			Recipients: delivery.Recipients, Raw: delivery.Raw, QuotaKeys: keys,
			QuotaAmount: units, CreatedAt: now,
		}
		if err := s.deliveryQueue.Enqueue(ctx, job); err != nil {
			_ = s.quota.ReleaseQuota(ctx, keys, units)
			return fmt.Errorf("enqueue delivery: %w", err)
		}
		return nil
	}
	s.deliveryMu.Lock()
	err = s.repository.StoreDelivery(ctx, delivery)
	s.deliveryMu.Unlock()
	if err != nil {
		_ = s.quota.ReleaseQuota(ctx, keys, units)
		return err
	}
	return nil
}

// ProcessQueuedDelivery is the worker side of the asynchronous path. The
// delivery ID makes a redelivery after a successful commit idempotent.
func (s *Service) ProcessQueuedDelivery(ctx context.Context, job deliveryqueue.Job) error {
	s.deliveryMu.Lock()
	err := s.repository.StoreDelivery(ctx, Delivery{
		ID: job.ID, BatchID: job.BatchID, Sender: job.Sender,
		Recipients: job.Recipients, Raw: job.Raw, CreatedAt: job.CreatedAt,
	})
	s.deliveryMu.Unlock()
	if errors.Is(err, ErrDuplicateDelivery) {
		return nil
	}
	if err != nil && job.Attempts >= deliveryqueue.MaxRetries {
		_ = s.quota.ReleaseQuota(ctx, append([]string(nil), job.QuotaKeys...), job.QuotaAmount)
	}
	return err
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
	case domain.BatchFormal, domain.BatchCustom:
		day := shanghai.Date(now)
		multiplier := int64(quota.SendingUnits)
		if multiplier < 1 {
			multiplier = 1
		}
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
