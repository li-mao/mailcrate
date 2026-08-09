package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

var (
	ErrActivationCodeCountInvalid   = errors.New("activation code count must be between 1 and 100")
	ErrActivationCodeKindInvalid    = errors.New("activation code kind must be formal or unit")
	ErrActivationCodeNotDisableable = errors.New("activation code cannot be disabled")
	ErrActivationForbidden          = errors.New("activation operation is forbidden")
	ErrActivationRejected           = errors.New("formal activation was rejected")
)

const (
	activationCodeRandomBytes = 16
	formalMailboxCount        = 5
)

var activationCodeEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// CodeStore is the persistence boundary for activation-code generation and
// formal batch replacement.
type CodeStore interface {
	GetUserByID(context.Context, string) (domain.User, error)
	WithTx(context.Context, func(store.Tx) error) error
}

// PlainCode is returned only by the generation call that creates its digest.
type PlainCode struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"`
	CreatedAt time.Time `json:"created_at"`
}

// CodeService owns formal activation-code generation and atomic redemption.
type CodeService struct {
	codes      CodeStore
	clock      clock.Clock
	mailDomain string
	pepper     []byte
	protocol   ProtocolConfig
	policy     domain.QuotaPolicy
	audit      *AuditService
}

// WithAudit enables best-effort security event recording.
func (s *CodeService) WithAudit(audit *AuditService) *CodeService {
	s.audit = audit
	return s
}

func NewCodeService(codes CodeStore, timeSource clock.Clock, mailDomain, pepper string, policy domain.QuotaPolicy, protocol ProtocolConfig) (*CodeService, error) {
	if codes == nil || timeSource == nil {
		return nil, fmt.Errorf("activation code service dependencies are required")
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
	if strings.TrimSpace(pepper) == "" {
		return nil, fmt.Errorf("activation code pepper is required")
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
	return &CodeService{
		codes: codes, clock: timeSource, mailDomain: mailDomain,
		pepper: append([]byte(nil), pepper...), protocol: protocol, policy: policy,
	}, nil
}

// GenerateActivationCodes creates between one and one hundred codes of the
// explicitly selected kind.
// The returned plaintext values cannot be recovered from persistence.
func (s *CodeService) GenerateActivationCodes(ctx context.Context, adminID string, kind domain.ActivationCodeKind, count int) ([]PlainCode, error) {
	if count < 1 || count > 100 {
		return nil, ErrActivationCodeCountInvalid
	}
	if kind != domain.ActivationCodeFormal && kind != domain.ActivationCodeUnit {
		return nil, ErrActivationCodeKindInvalid
	}
	admin, err := s.codes.GetUserByID(ctx, adminID)
	if err != nil {
		return nil, fmt.Errorf("find activation-code administrator: %w", err)
	}
	if admin.Role != domain.RoleAdmin {
		return nil, ErrActivationForbidden
	}

	now := s.clock.Now().UTC()
	plainCodes := make([]PlainCode, 0, count)
	persistedCodes := make([]domain.ActivationCode, 0, count)
	for range count {
		id, err := randomUUID()
		if err != nil {
			return nil, err
		}
		plain, err := generateActivationCode()
		if err != nil {
			return nil, err
		}
		persistedCodes = append(persistedCodes, domain.ActivationCode{
			ID: id, CodeHash: s.digest(plain), Kind: kind,
			CreatedAt: now,
		})
		plainCodes = append(plainCodes, PlainCode{ID: id, Code: plain, CreatedAt: now})
	}
	if err := s.codes.WithTx(ctx, func(tx store.Tx) error {
		for _, code := range persistedCodes {
			if err := tx.InsertActivationCode(ctx, code); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("persist activation codes: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, adminID, "activation_code_generated", "activation_codes", adminID,
			map[string]string{"kind": string(kind), "count": strconv.Itoa(count)})
	}
	return plainCodes, nil
}

// DisableActivationCode irreversibly disables one unused code. Missing,
// already-disabled, and redeemed IDs share one service error.
func (s *CodeService) DisableActivationCode(ctx context.Context, adminID, codeID string) error {
	err := s.codes.WithTx(ctx, func(tx store.Tx) error {
		admin, err := tx.GetUserForUpdate(ctx, adminID)
		if err != nil {
			return err
		}
		if admin.Role != domain.RoleAdmin {
			return ErrActivationForbidden
		}
		if err := tx.DisableActivationCode(ctx, codeID); errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
			return ErrActivationCodeNotDisableable
		} else {
			return err
		}
	})
	if errors.Is(err, ErrActivationForbidden) || errors.Is(err, ErrActivationCodeNotDisableable) {
		return err
	}
	if err != nil {
		return fmt.Errorf("disable activation code: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, adminID, "activation_code_disabled", "activation_codes", codeID, nil)
	}
	return nil
}

// ActivateFormal atomically consumes a formal code and replaces the current
// live trial with a seven-day, five-mailbox formal batch.
func (s *CodeService) ActivateFormal(ctx context.Context, userID, plainCode string) (BatchView, error) {
	canonicalCode, ok := canonicalActivationCode(plainCode)
	if !ok {
		return BatchView{}, ErrActivationRejected
	}
	now := s.clock.Now().UTC()
	codeHash := s.digest(canonicalCode)
	var pendingView BatchView
	err := s.codes.WithTx(ctx, func(tx store.Tx) error {
		user, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if user.Role != domain.RoleUser {
			return ErrActivationForbidden
		}
		if _, err := tx.ConsumeActivationCode(ctx, codeHash, userID, now); errors.Is(err, store.ErrNotFound) {
			return ErrActivationRejected
		} else if err != nil {
			return err
		}
		batch, mailboxes, err := s.replaceTrialWithFormal(ctx, tx, user, now)
		if err != nil {
			return err
		}
		view, err := batchView(batch, user, mailboxes, nil, s.policy, now, s.protocol)
		if err != nil {
			return err
		}
		pendingView = view
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrActivationForbidden) || errors.Is(err, ErrActivationRejected) {
			return BatchView{}, err
		}
		return BatchView{}, fmt.Errorf("activate formal batch: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, userID, "formal_activated", "user", userID, nil)
	}
	return pendingView, nil
}

// UpgradeToFormal replaces the current live trial with a formal batch without
// requiring an activation code. It is free and repeatable whenever a live
// trial exists; the formal expiry window stays fixed.
func (s *CodeService) UpgradeToFormal(ctx context.Context, userID string) (BatchView, error) {
	now := s.clock.Now().UTC()
	var pendingView BatchView
	err := s.codes.WithTx(ctx, func(tx store.Tx) error {
		user, err := tx.GetUserForUpdate(ctx, userID)
		if err != nil {
			return err
		}
		if user.Role != domain.RoleUser {
			return ErrActivationForbidden
		}
		batch, mailboxes, err := s.replaceTrialWithFormal(ctx, tx, user, now)
		if err != nil {
			return err
		}
		view, err := batchView(batch, user, mailboxes, nil, s.policy, now, s.protocol)
		if err != nil {
			return err
		}
		pendingView = view
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrActivationForbidden) || errors.Is(err, ErrActivationRejected) {
			return BatchView{}, err
		}
		return BatchView{}, fmt.Errorf("upgrade to formal batch: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, userID, "formal_activated", "user", userID, nil)
	}
	return pendingView, nil
}

// replaceTrialWithFormal deletes the user's live trial batch and creates the
// fixed seven-day formal batch with five mailboxes.
func (s *CodeService) replaceTrialWithFormal(ctx context.Context, tx store.Tx, user domain.User, now time.Time) (domain.Batch, []domain.Mailbox, error) {
	trial, err := tx.GetActiveBatch(ctx, user.ID, now)
	if err != nil {
		return domain.Batch{}, nil, err
	}
	if trial == nil || trial.Kind != domain.BatchTrial {
		return domain.Batch{}, nil, ErrActivationRejected
	}
	if trial.UserID != user.ID {
		return domain.Batch{}, nil, fmt.Errorf("trial ownership metadata is inconsistent")
	}
	if err := tx.DeleteBatchData(ctx, trial.ID); err != nil {
		return domain.Batch{}, nil, err
	}
	return s.createFormal(ctx, tx, user, now)
}

func (s *CodeService) createFormal(ctx context.Context, tx store.Tx, user domain.User, now time.Time) (domain.Batch, []domain.Mailbox, error) {
	batchID, err := randomUUID()
	if err != nil {
		return domain.Batch{}, nil, err
	}
	createdAt, expiresAt, _ := formalWindow(now)
	batch := domain.Batch{
		ID: batchID, UserID: user.ID, Kind: domain.BatchFormal,
		CreatedAt: createdAt, ExpiresAt: expiresAt,
	}
	if err := tx.InsertBatch(ctx, batch); err != nil {
		return domain.Batch{}, nil, err
	}
	mailboxes := make([]domain.Mailbox, 0, formalMailboxCount)
	for range formalMailboxCount {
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
			Address: mailboxID + "@" + s.mailDomain, PasswordHash: passwordHash, PasswordPlaintext: &password, CreatedAt: createdAt,
			ExpiresAt: expiresAt,
		}
		if err := tx.InsertMailbox(ctx, mailbox); err != nil {
			return domain.Batch{}, nil, err
		}
		mailboxes = append(mailboxes, mailbox)
	}
	return batch, mailboxes, nil
}

func generateActivationCode() (string, error) {
	randomBytes := make([]byte, activationCodeRandomBytes)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", fmt.Errorf("generate activation code: random source unavailable")
	}
	return formatActivationCode(activationCodeEncoding.EncodeToString(randomBytes)), nil
}

func formatActivationCode(canonical string) string {
	var formatted strings.Builder
	formatted.Grow(len(canonical) + len(canonical)/4)
	for index, character := range canonical {
		if index > 0 && index%4 == 0 {
			formatted.WriteByte('-')
		}
		formatted.WriteRune(character)
	}
	return formatted.String()
}

func canonicalActivationCode(plainCode string) (string, bool) {
	canonical := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(plainCode)), "-", "")
	if len(canonical) != 26 {
		return "", false
	}
	for _, character := range canonical {
		if (character < 'A' || character > 'Z') && (character < '2' || character > '7') {
			return "", false
		}
	}
	return canonical, true
}

func (s *CodeService) digest(plainCode string) []byte {
	canonical, ok := canonicalActivationCode(plainCode)
	if !ok {
		canonical = plainCode
	}
	hash := sha256.New()
	hash.Write(s.pepper)
	hash.Write([]byte{0})
	hash.Write([]byte(canonical))
	return hash.Sum(nil)
}
