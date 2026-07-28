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

// MailboxView intentionally contains no protocol secret or message data.
type MailboxView struct {
	ID      string `json:"id"`
	Address string `json:"address"`
}

// QuotaSummary describes the limits associated with a batch kind. A zero
// value means that limit does not apply to that kind.
type QuotaSummary struct {
	MailboxHourlyLimit int `json:"mailbox_hourly_limit"`
	BatchLifetimeLimit int `json:"batch_lifetime_limit"`
	BatchDailyLimit    int `json:"batch_daily_limit"`
}

// ThunderbirdConfig contains only the node-specific connection settings.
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
	ID             string            `json:"id"`
	Kind           domain.BatchKind  `json:"kind"`
	CreatedAt      time.Time         `json:"created_at"`
	ExpiresAt      time.Time         `json:"expires_at"`
	ExtensionCount int               `json:"extension_count"`
	Mailboxes      []MailboxView     `json:"mailboxes"`
	Quota          QuotaSummary      `json:"quota"`
	Thunderbird    ThunderbirdConfig `json:"thunderbird"`
}

// OneTimeCredential is returned only from a successful creation or reset.
type OneTimeCredential struct {
	MailboxID string `json:"mailbox_id"`
	Address   string `json:"address"`
	Password  string `json:"password"`
}

// BatchService owns trial lifecycle and mailbox credential rotation.
type BatchService struct {
	batches    BatchStore
	nodes      *NodeService
	clock      clock.Clock
	mailDomain string
}

func NewBatchService(batches BatchStore, nodes *NodeService, timeSource clock.Clock, mailDomain string) (*BatchService, error) {
	if batches == nil || nodes == nil || timeSource == nil {
		return nil, fmt.Errorf("batch service dependencies are required")
	}
	mailDomain = strings.ToLower(strings.TrimSpace(mailDomain))
	if mailDomain == "" {
		mailDomain = "mail.test"
	}
	if !validProtocolHostname(mailDomain) {
		return nil, fmt.Errorf("mail domain is invalid")
	}
	return &BatchService{batches: batches, nodes: nodes, clock: timeSource, mailDomain: mailDomain}, nil
}

// EnsureTrial returns the current live batch, creating a trial only when none
// exists. Plaintext mailbox credentials are returned only by the transaction
// that creates the batch.
func (s *BatchService) EnsureTrial(ctx context.Context, userID string) (BatchView, []OneTimeCredential, error) {
	user, err := s.batches.GetUserByID(ctx, userID)
	if err != nil {
		return BatchView{}, nil, fmt.Errorf("find batch user: %w", err)
	}
	if user.Role != domain.RoleUser {
		return BatchView{}, nil, ErrBatchForbidden
	}
	if _, err := s.nodes.AssignHomeNode(ctx, userID); err != nil {
		return BatchView{}, nil, fmt.Errorf("assign batch home node: %w", err)
	}

	now := s.clock.Now().UTC()
	var view BatchView
	var credentials []OneTimeCredential
	err = s.batches.WithTx(ctx, func(tx store.Tx) error {
		lockedUser, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if lockedUser.Role != domain.RoleUser {
			return ErrBatchForbidden
		}
		if lockedUser.HomeNodeID == "" {
			return fmt.Errorf("batch user has no home node")
		}
		node, err := tx.GetNode(ctx, lockedUser.HomeNodeID)
		if err != nil {
			return err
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
			view, err = batchView(*batch, lockedUser, node, mailboxes)
			return err
		}

		created, createdCredentials, mailboxes, err := s.createTrial(ctx, tx, lockedUser, now)
		if err != nil {
			return err
		}
		view, err = batchView(created, lockedUser, node, mailboxes)
		if err != nil {
			return err
		}
		credentials = createdCredentials
		return nil
	})
	if err != nil {
		return BatchView{}, nil, fmt.Errorf("ensure trial batch: %w", err)
	}
	return view, credentials, nil
}

// Current returns the current live batch without creating one.
func (s *BatchService) Current(ctx context.Context, userID string) (BatchView, error) {
	now := s.clock.Now().UTC()
	var view BatchView
	cleanedExpired := false
	err := s.batches.WithTx(ctx, func(tx store.Tx) error {
		user, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if user.Role != domain.RoleUser {
			return ErrBatchForbidden
		}
		batch, err := tx.GetUncleanedBatch(ctx, userID)
		if err != nil {
			return err
		}
		if batch == nil {
			return ErrBatchNotFound
		}
		if !batch.ExpiresAt.After(now) {
			if err := tx.DeleteBatchData(ctx, batch.ID); err != nil {
				return err
			}
			cleanedExpired = true
			return nil
		}
		node, err := tx.GetNode(ctx, batch.NodeID)
		if err != nil {
			return err
		}
		mailboxes, err := tx.ListMailboxes(ctx, batch.ID)
		if err != nil {
			return err
		}
		view, err = batchView(*batch, user, node, mailboxes)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrBatchForbidden) || errors.Is(err, ErrBatchNotFound) {
			return BatchView{}, err
		}
		return BatchView{}, fmt.Errorf("get current batch: %w", err)
	}
	if cleanedExpired {
		return BatchView{}, ErrBatchNotFound
	}
	return view, nil
}

// ResetMailboxPassword rotates one mailbox credential without changing any
// mailbox or batch metadata.
func (s *BatchService) ResetMailboxPassword(ctx context.Context, userID, mailboxID string) (OneTimeCredential, error) {
	now := s.clock.Now().UTC()
	var credential OneTimeCredential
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
		if err := tx.UpdateMailboxPassword(ctx, mailbox.ID, passwordHash); err != nil {
			return err
		}
		credential = OneTimeCredential{MailboxID: mailbox.ID, Address: mailbox.Address, Password: password}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrBatchForbidden) || errors.Is(err, ErrMailboxNotFound) {
			return OneTimeCredential{}, err
		}
		return OneTimeCredential{}, fmt.Errorf("reset mailbox password: %w", err)
	}
	return credential, nil
}

func (s *BatchService) createTrial(ctx context.Context, tx store.Tx, user domain.User, now time.Time) (domain.Batch, []OneTimeCredential, []domain.Mailbox, error) {
	batchID, err := randomUUID()
	if err != nil {
		return domain.Batch{}, nil, nil, err
	}
	batch := domain.Batch{
		ID: batchID, UserID: user.ID, NodeID: user.HomeNodeID, Kind: domain.BatchTrial,
		CreatedAt: now, ExpiresAt: now.Add(trialLifetime),
	}
	if err := tx.InsertBatch(ctx, batch); err != nil {
		return domain.Batch{}, nil, nil, err
	}
	mailboxes := make([]domain.Mailbox, 0, trialMailboxCount)
	credentials := make([]OneTimeCredential, 0, trialMailboxCount)
	for range trialMailboxCount {
		localPart, err := randomUUID()
		if err != nil {
			return domain.Batch{}, nil, nil, err
		}
		mailboxID, err := randomUUID()
		if err != nil {
			return domain.Batch{}, nil, nil, err
		}
		password, err := domain.Generate(mailboxPasswordBytes)
		if err != nil {
			return domain.Batch{}, nil, nil, err
		}
		passwordHash, err := domain.Hash(password)
		if err != nil {
			return domain.Batch{}, nil, nil, err
		}
		mailbox := domain.Mailbox{
			ID: mailboxID, BatchID: batch.ID, NodeID: batch.NodeID, LocalPart: localPart,
			Address: localPart + "@" + s.mailDomain, PasswordHash: passwordHash, CreatedAt: now,
		}
		if err := tx.InsertMailbox(ctx, mailbox); err != nil {
			return domain.Batch{}, nil, nil, err
		}
		mailboxes = append(mailboxes, mailbox)
		credentials = append(credentials, OneTimeCredential{MailboxID: mailbox.ID, Address: mailbox.Address, Password: password})
	}
	return batch, credentials, mailboxes, nil
}

func randomUUID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("generate UUID: %w", err)
	}
	return id.String(), nil
}

func batchView(batch domain.Batch, user domain.User, node domain.Node, mailboxes []domain.Mailbox) (BatchView, error) {
	if batch.UserID != user.ID || batch.NodeID != user.HomeNodeID || batch.NodeID != node.ID {
		return BatchView{}, fmt.Errorf("batch ownership metadata is inconsistent")
	}
	mailboxViews := make([]MailboxView, len(mailboxes))
	for index, mailbox := range mailboxes {
		if mailbox.BatchID != batch.ID || mailbox.NodeID != batch.NodeID {
			return BatchView{}, fmt.Errorf("mailbox ownership metadata is inconsistent")
		}
		mailboxViews[index] = MailboxView{ID: mailbox.ID, Address: mailbox.Address}
	}
	sort.Slice(mailboxViews, func(i, j int) bool { return mailboxViews[i].Address < mailboxViews[j].Address })
	return BatchView{
		ID: batch.ID, Kind: batch.Kind, CreatedAt: batch.CreatedAt.UTC(), ExpiresAt: batch.ExpiresAt.UTC(),
		ExtensionCount: batch.ExtensionCount, Mailboxes: mailboxViews, Quota: quotaFor(batch.Kind),
		Thunderbird: ThunderbirdConfig{
			SMTPHostname: node.SMTPHostname, SMTPPort: 587, SMTPEncryption: "starttls",
			IMAPHostname: node.IMAPHostname, IMAPPort: 993, IMAPEncryption: "tls",
		},
	}, nil
}

func quotaFor(kind domain.BatchKind) QuotaSummary {
	if kind == domain.BatchFormal {
		return QuotaSummary{MailboxHourlyLimit: 15, BatchDailyLimit: 100}
	}
	return QuotaSummary{MailboxHourlyLimit: 5, BatchLifetimeLimit: 20}
}
