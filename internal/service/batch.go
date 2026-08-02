package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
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
	MailboxUnits           int          `json:"mailbox_units"`
	MaxMailboxUnits        int          `json:"max_mailbox_units"`
	EarliestRedeemableDate ShanghaiDate `json:"earliest_redeemable_date"`
}

type DailyQuotaView struct {
	Date               ShanghaiDate `json:"date"`
	AddedLayers        int          `json:"added_layers"`
	MailMultiplier     int          `json:"mail_multiplier"`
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
	audit      *AuditService
}

// WithAudit enables best-effort security event recording.
func (s *BatchService) WithAudit(audit *AuditService) *BatchService {
	s.audit = audit
	return s
}

func NewBatchService(batches BatchStore, timeSource clock.Clock, mailDomain string, protocol ProtocolConfig) (*BatchService, error) {
	if batches == nil || timeSource == nil {
		return nil, fmt.Errorf("batch service dependencies are required")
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
	return &BatchService{batches: batches, clock: timeSource, mailDomain: mailDomain, protocol: protocol}, nil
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
			mailboxUnits, layers, err := capacityState(ctx, tx, *batch)
			if err != nil {
				return err
			}
			view, err = batchView(*batch, lockedUser, mailboxes, mailboxUnits, layers, now, s.protocol)
			return err
		}

		created, mailboxes, err := s.createTrial(ctx, tx, lockedUser, now)
		if err != nil {
			return err
		}
		view, err = batchView(created, lockedUser, mailboxes, 0, nil, now, s.protocol)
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
		mailboxUnits, layers, err := capacityState(ctx, tx, *batch)
		if err != nil {
			return err
		}
		view, err = batchView(*batch, user, mailboxes, mailboxUnits, layers, now, s.protocol)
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
		localPart, err := randomUUID()
		if err != nil {
			return domain.Batch{}, nil, err
		}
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
			ID: mailboxID, BatchID: batch.ID, LocalPart: localPart,
			Address: localPart + "@" + s.mailDomain, PasswordHash: passwordHash, PasswordPlaintext: &password, CreatedAt: now,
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

func batchView(batch domain.Batch, user domain.User, mailboxes []domain.Mailbox, mailboxUnits int, layers map[string]int, now time.Time, protocol ProtocolConfig) (BatchView, error) {
	if batch.UserID != user.ID {
		return BatchView{}, fmt.Errorf("batch ownership metadata is inconsistent")
	}
	mailboxViews := make([]MailboxView, len(mailboxes))
	for index, mailbox := range mailboxes {
		if mailbox.BatchID != batch.ID {
			return BatchView{}, fmt.Errorf("mailbox ownership metadata is inconsistent")
		}
		view := MailboxView{ID: mailbox.ID, Address: mailbox.Address}
		if mailbox.PasswordPlaintext != nil {
			if strings.TrimSpace(*mailbox.PasswordPlaintext) == "" {
				return BatchView{}, fmt.Errorf("mailbox password plaintext is invalid")
			}
			password := *mailbox.PasswordPlaintext
			view.Password = &password
		}
		mailboxViews[index] = view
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
		earliestRedeemableDate := shanghaiDate(now)
		batchStartDate := shanghaiDate(batch.CreatedAt)
		if earliestRedeemableDate < batchStartDate {
			earliestRedeemableDate = batchStartDate
		}
		view.Capacity = &CapacitySummary{
			MailboxUnits: mailboxUnits, MaxMailboxUnits: maxMailboxUnits,
			EarliestRedeemableDate: earliestRedeemableDate,
		}
		view.Daily = formalDailyQuotas(batch, len(mailboxes), layers)
	}
	return view, nil
}

func capacityState(ctx context.Context, tx store.Tx, batch domain.Batch) (int, map[string]int, error) {
	if batch.Kind != domain.BatchFormal {
		return 0, nil, nil
	}
	mailboxUnits, err := tx.CountMailboxUnits(ctx, batch.ID)
	if err != nil {
		return 0, nil, err
	}
	layers, err := tx.SendingLayers(ctx, batch.ID)
	if err != nil {
		return 0, nil, err
	}
	return mailboxUnits, layers, nil
}

func formalDailyQuotas(batch domain.Batch, mailboxCount int, layers map[string]int) []DailyQuotaView {
	firstDate := shanghaiDate(batch.CreatedAt)
	firstMidnight, _ := parseShanghaiDate(string(firstDate))
	mailboxShares := mailboxCount / formalMailboxCount
	daily := make([]DailyQuotaView, 7)
	for index := range daily {
		date := shanghaiDate(firstMidnight.AddDate(0, 0, index))
		addedLayers := layers[string(date)]
		multiplier := 1 + addedLayers
		daily[index] = DailyQuotaView{
			Date: date, AddedLayers: addedLayers, MailMultiplier: multiplier,
			MailboxHourlyLimit: 15 * multiplier,
			BatchDailyLimit:    100 * mailboxShares * multiplier,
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
