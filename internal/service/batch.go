package service

import (
	"context"
	"errors"
	"fmt"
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
