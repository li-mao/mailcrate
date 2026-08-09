package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

var (
	ErrBatchForbidden  = errors.New("mailbox batches are unavailable to administrators")
	ErrBatchNotFound   = errors.New("active mailbox batch not found")
	ErrMailboxNotFound = errors.New("active mailbox not found")
)

const (
	trialMailboxCount    = 2
	trialLifetime        = 24 * time.Hour
	mailboxPasswordBytes = 18
)

// BatchStore is the persistence boundary for user-scoped mailbox lifecycle operations.
type BatchStore interface {
	GetUserByID(context.Context, string) (domain.User, error)
	WithTx(context.Context, func(store.Tx) error) error
}

// MailboxView is the owner-scoped mailbox management representation.
type MailboxView struct {
	ID       string  `json:"id"`
	Address  string  `json:"address"`
	Nickname string  `json:"nickname"`
	Password *string `json:"password,omitempty"`
}

// QuotaSummary describes the limits associated with a batch kind. A zero
// value means that limit does not apply to that kind.
type QuotaSummary struct {
	MailboxHourlyLimit int `json:"mailbox_hourly_limit"`
	BatchLifetimeLimit int `json:"batch_lifetime_limit"`
	BatchDailyLimit    int `json:"batch_daily_limit"`
}

type CapacitySummary struct {
	MailboxUnits    int `json:"mailbox_units"`
	MaxMailboxUnits int `json:"max_mailbox_units"`
}

type DailyQuotaView struct {
	Date               ShanghaiDate `json:"date"`
	MailboxUnits       int          `json:"mailbox_units"`
	SendingUnits       int          `json:"sending_units"`
	MailboxHourlyLimit int          `json:"mailbox_hourly_limit"`
	BatchDailyLimit    int          `json:"batch_daily_limit"`
}

// ThunderbirdConfig contains the application-wide protocol connection settings.
type ThunderbirdConfig struct {
	SMTPHostname   string `json:"smtp_hostname"`
	SMTPPort       int    `json:"smtp_port"`
	SMTPEncryption string `json:"smtp_encryption"`
	IMAPHostname   string `json:"imap_hostname"`
	IMAPPort       int    `json:"imap_port"`
	IMAPEncryption string `json:"imap_encryption"`
}

// BatchView is the complete mailbox-management representation of a live batch.
type BatchView struct {
	ID          string            `json:"id"`
	Kind        domain.BatchKind  `json:"kind"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	Mailboxes   []MailboxView     `json:"mailboxes"`
	Quota       QuotaSummary      `json:"quota"`
	Capacity    *CapacitySummary  `json:"capacity,omitempty"`
	Daily       []DailyQuotaView  `json:"daily,omitempty"`
	Thunderbird ThunderbirdConfig `json:"thunderbird"`
}

// CurrentMailboxCredential is returned when rotating a mailbox password.
type CurrentMailboxCredential struct {
	MailboxID string `json:"mailbox_id"`
	Address   string `json:"address"`
	Password  string `json:"password"`
}

// BatchService owns trial lifecycle and mailbox credential rotation.
type BatchService struct {
	batches    BatchStore
	clock      clock.Clock
	mailDomain string
	protocol   ProtocolConfig
	policy     domain.QuotaPolicy
	audit      *AuditService
}

// WithAudit enables best-effort security event recording.
func (s *BatchService) WithAudit(audit *AuditService) *BatchService {
	s.audit = audit
	return s
}

func NewBatchService(batches BatchStore, timeSource clock.Clock, mailDomain string, policy domain.QuotaPolicy, protocol ProtocolConfig) (*BatchService, error) {
	if batches == nil || timeSource == nil {
		return nil, fmt.Errorf("batch service dependencies are required")
	}
	if policy.MailboxHourlyBase <= 0 {
		policy.MailboxHourlyBase = 15
	}
	if policy.MailboxDailyUnitBase <= 0 {
		policy.MailboxDailyUnitBase = 100
	}
	if policy.MaxSendingMultiplier <= 0 {
		policy.MaxSendingMultiplier = 3
	}
	mailDomain = strings.ToLower(strings.TrimSpace(mailDomain))
	if mailDomain == "" {
		mailDomain = "mail.test"
	}
	if !validProtocolHostname(mailDomain) {
		return nil, fmt.Errorf("mail domain is invalid")
	}
	if !validProtocolConfig(protocol) {
		return nil, fmt.Errorf("protocol hostnames are invalid")
	}
	return &BatchService{batches: batches, clock: timeSource, mailDomain: mailDomain, protocol: protocol, policy: policy}, nil
}

// EnsureTrial returns the current live batch, creating a trial only when none exists.
func (s *BatchService) EnsureTrial(ctx context.Context, userID string) (BatchView, error) {
	user, err := s.batches.GetUserByID(ctx, userID)
	if err != nil {
		return BatchView{}, fmt.Errorf("find batch user: %w", err)
	}
	if user.Role != domain.RoleUser {
		return BatchView{}, ErrBatchForbidden
	}
	now := s.clock.Now().UTC()
	var view BatchView
	err = s.batches.WithTx(ctx, func(tx store.Tx) error {
		lockedUser, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if lockedUser.Role != domain.RoleUser {
			return ErrBatchForbidden
		}
		batch, err := tx.GetUncleanedBatch(ctx, userID)
		if err != nil {
			return err
		}
		if batch != nil && !batch.ExpiresAt.After(now) {
			if err := tx.DeleteBatchData(ctx, batch.ID); err != nil {
				return err
			}
			batch = nil
		}
		if batch != nil {
			mailboxes, err := tx.ListMailboxes(ctx, batch.ID)
			if err != nil {
				return err
			}
			redemptions, err := tx.ListRedemptions(ctx, batch.ID)
			if err != nil {
				return err
			}
			view, err = batchView(*batch, lockedUser, mailboxes, redemptions, s.policy, now, s.protocol)
			return err
		}

		created, mailboxes, err := s.createTrial(ctx, tx, lockedUser, now)
		if err != nil {
			return err
		}
		view, err = batchView(created, lockedUser, mailboxes, nil, s.policy, now, s.protocol)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return BatchView{}, fmt.Errorf("ensure trial batch: %w", err)
	}
	return view, nil
}

// Current returns the current live batch without creating one.
func (s *BatchService) Current(ctx context.Context, userID string) (BatchView, error) {
	user, err := s.batches.GetUserByID(ctx, userID)
	if err != nil {
		return BatchView{}, fmt.Errorf("find batch user: %w", err)
	}
	if user.Role != domain.RoleUser {
		return BatchView{}, ErrBatchForbidden
	}
	now := s.clock.Now().UTC()
	var view BatchView
	err = s.batches.WithTx(ctx, func(tx store.Tx) error {
		batch, err := tx.GetActiveBatch(ctx, userID, now)
		if err != nil {
			return err
		}
		if batch == nil {
			return ErrBatchNotFound
		}
		mailboxes, err := tx.ListMailboxes(ctx, batch.ID)
		if err != nil {
			return err
		}
		redemptions, err := tx.ListRedemptions(ctx, batch.ID)
		if err != nil {
			return err
		}
		view, err = batchView(*batch, user, mailboxes, redemptions, s.policy, now, s.protocol)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrBatchForbidden) || errors.Is(err, ErrBatchNotFound) {
			return BatchView{}, err
		}
		return BatchView{}, fmt.Errorf("get current batch: %w", err)
	}
	return view, nil
}

// ResetMailboxPassword rotates one mailbox credential without changing any
// mailbox or batch metadata.
func (s *BatchService) ResetMailboxPassword(ctx context.Context, userID, mailboxID string) (CurrentMailboxCredential, error) {
	now := s.clock.Now().UTC()
	var credential CurrentMailboxCredential
	err := s.batches.WithTx(ctx, func(tx store.Tx) error {
		user, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if user.Role != domain.RoleUser {
			return ErrBatchForbidden
		}
		mailbox, err := tx.GetMailboxForUpdate(ctx, userID, mailboxID, now)
		if errors.Is(err, store.ErrNotFound) {
			return ErrMailboxNotFound
		}
		if err != nil {
			return err
		}
		password, err := domain.Generate(mailboxPasswordBytes)
		if err != nil {
			return err
		}
		passwordHash, err := domain.Hash(password)
		if err != nil {
			return err
		}
		if err := tx.UpdateMailboxPassword(ctx, mailbox.ID, passwordHash, password); err != nil {
			return err
		}
		credential = CurrentMailboxCredential{MailboxID: mailbox.ID, Address: mailbox.Address, Password: password}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrBatchForbidden) || errors.Is(err, ErrMailboxNotFound) {
			return CurrentMailboxCredential{}, err
		}
		return CurrentMailboxCredential{}, fmt.Errorf("reset mailbox password: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, userID, "mailbox_password_reset", "mailbox", mailboxID, nil)
	}
	return credential, nil
}

func (s *BatchService) createTrial(ctx context.Context, tx store.Tx, user domain.User, now time.Time) (domain.Batch, []domain.Mailbox, error) {
	batchID, err := randomUUID()
	if err != nil {
		return domain.Batch{}, nil, err
	}
	batch := domain.Batch{
		ID: batchID, UserID: user.ID, Kind: domain.BatchTrial,
		CreatedAt: now, ExpiresAt: now.Add(trialLifetime),
	}
	if err := tx.InsertBatch(ctx, batch); err != nil {
		return domain.Batch{}, nil, err
	}
	mailboxes := make([]domain.Mailbox, 0, trialMailboxCount)
	for range trialMailboxCount {
		mailboxID, err := randomUUID()
		if err != nil {
			return domain.Batch{}, nil, err
		}
		password, err := domain.Generate(mailboxPasswordBytes)
		if err != nil {
			return domain.Batch{}, nil, err
		}
		passwordHash, err := domain.Hash(password)
		if err != nil {
			return domain.Batch{}, nil, err
		}
		mailbox := domain.Mailbox{
			ID: mailboxID, BatchID: batch.ID, LocalPart: mailboxID,
			Address: mailboxID + "@" + s.mailDomain, PasswordHash: passwordHash, PasswordPlaintext: &password, CreatedAt: now,
			ExpiresAt: batch.ExpiresAt,
		}
		if err := tx.InsertMailbox(ctx, mailbox); err != nil {
			return domain.Batch{}, nil, err
		}
		mailboxes = append(mailboxes, mailbox)
	}
	return batch, mailboxes, nil
}

func randomUUID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("generate UUID: %w", err)
	}
	return id.String(), nil
}

func batchView(batch domain.Batch, user domain.User, mailboxes []domain.Mailbox, redemptions []domain.UnitRedemption, policy domain.QuotaPolicy, now time.Time, protocol ProtocolConfig) (BatchView, error) {
	if batch.UserID != user.ID {
		return BatchView{}, fmt.Errorf("batch ownership metadata is inconsistent")
	}
	mailboxViews := make([]MailboxView, 0, len(mailboxes))
	for _, mailbox := range mailboxes {
		if mailbox.BatchID != batch.ID {
			return BatchView{}, fmt.Errorf("mailbox ownership metadata is inconsistent")
		}
		if !mailbox.ExpiresAt.IsZero() && !mailbox.ExpiresAt.After(now) {
			continue
		}
		view := MailboxView{ID: mailbox.ID, Address: mailbox.Address, Nickname: mailbox.Nickname}
		if mailbox.PasswordPlaintext != nil {
			if strings.TrimSpace(*mailbox.PasswordPlaintext) == "" {
				return BatchView{}, fmt.Errorf("mailbox password plaintext is invalid")
			}
			password := *mailbox.PasswordPlaintext
			view.Password = &password
		}
		mailboxViews = append(mailboxViews, view)
	}
	sort.Slice(mailboxViews, func(i, j int) bool { return mailboxViews[i].Address < mailboxViews[j].Address })
	view := BatchView{
		ID: batch.ID, Kind: batch.Kind, CreatedAt: batch.CreatedAt.UTC(), ExpiresAt: batch.ExpiresAt.UTC(),
		Mailboxes: mailboxViews, Quota: quotaFor(batch.Kind),
		Thunderbird: ThunderbirdConfig{
			SMTPHostname: protocol.SMTPHostname, SMTPPort: protocolPort(protocol.SMTPPort, 587), SMTPEncryption: "starttls",
			IMAPHostname: protocol.IMAPHostname, IMAPPort: protocolPort(protocol.IMAPPort, 993), IMAPEncryption: "tls",
		},
	}
	if batch.Kind == domain.BatchFormal {
		view.Capacity = &CapacitySummary{
			MailboxUnits:    currentMailboxUnits(redemptions, now),
			MaxMailboxUnits: maxMailboxUnits,
		}
		view.Daily = dailyQuotas(batch, redemptions, policy)
	}
	return view, nil
}

// currentMailboxUnits returns the mailbox units active today: the base unit
// plus every redeemed mailbox group whose window covers today.
func currentMailboxUnits(redemptions []domain.UnitRedemption, now time.Time) int {
	today := shanghaiDate(now)
	units := 1
	seen := make(map[string]bool)
	for _, redemption := range redemptions {
		if redemption.Purpose != domain.UnitPurposeMailbox || redemption.StartDate == nil || redemption.EndDate == nil {
			continue
		}
		if seen[redemption.RedemptionGroup] {
			continue
		}
		seen[redemption.RedemptionGroup] = true
		start, err1 := parseShanghaiDate(*redemption.StartDate)
		end, err2 := parseShanghaiDate(*redemption.EndDate)
		day, err3 := parseShanghaiDate(string(today))
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		if !day.Before(start) && day.Before(end) {
			units += redemption.Units
		}
	}
	return units
}

// dailyQuotas derives one row per Shanghai calendar day from batch creation to
// batch expiry, using the active mailbox and sending units of each day.
func dailyQuotas(batch domain.Batch, redemptions []domain.UnitRedemption, policy domain.QuotaPolicy) []DailyQuotaView {
	firstDate := shanghaiDate(batch.CreatedAt)
	firstMidnight, _ := parseShanghaiDate(string(firstDate))
	expiryDate, _ := parseShanghaiDate(string(shanghaiDate(batch.ExpiresAt)))
	if expiryDate.Before(firstMidnight) || expiryDate.Equal(firstMidnight) {
		return nil
	}
	dayCount := int(expiryDate.Sub(firstMidnight).Hours() / 24)
	dates := make([]ShanghaiDate, dayCount)
	for index := range dates {
		dates[index] = shanghaiDate(firstMidnight.AddDate(0, 0, index))
	}
	mailboxUnits, sendingUnits := perDayUnits(redemptions, dates)
	daily := make([]DailyQuotaView, dayCount)
	for index, date := range dates {
		units := mailboxUnits[date]
		sending := sendingUnits[date]
		multiplier := 1 + sending
		if multiplier > policy.MaxSendingMultiplier {
			multiplier = policy.MaxSendingMultiplier
		}
		daily[index] = DailyQuotaView{
			Date: date, MailboxUnits: units, SendingUnits: sending,
			MailboxHourlyLimit: policy.MailboxHourlyBase * multiplier,
			BatchDailyLimit:    policy.MailboxDailyUnitBase * units * multiplier,
		}
	}
	return daily
}

func quotaFor(kind domain.BatchKind) QuotaSummary {
	if kind == domain.BatchFormal {
		return QuotaSummary{MailboxHourlyLimit: 15, BatchDailyLimit: 100}
	}
	return QuotaSummary{MailboxHourlyLimit: 5, BatchLifetimeLimit: 20}
}

func protocolPort(configured, fallback int) int {
	if configured > 0 {
		return configured
	}
	return fallback
}
