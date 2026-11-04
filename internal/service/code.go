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
	ErrActivationCodeNotDisableable = errors.New("activation code cannot be disabled")
	ErrActivationForbidden          = errors.New("activation operation is forbidden")
	ErrActivationRejected           = errors.New("formal activation was rejected")
)

const (
	activationCodeRandomBytes = 16
	formalMailboxCount        = 5
)

var activationCodeEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// CodeStore 是单元码生成所需的持久化边界。
type CodeStore interface {
	GetUserByID(context.Context, string) (domain.User, error)
	WithTx(context.Context, func(store.Tx) error) error
}

// PlainCode 仅由创建其摘要的生成调用返回。
type PlainCode struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"`
	CreatedAt time.Time `json:"created_at"`
}

// CodeService 负责单元激活码的生成与禁用。
type CodeService struct {
	codes      CodeStore
	clock      clock.Clock
	mailDomain string
	pepper     []byte
	protocol   ProtocolConfig
	policy     domain.QuotaPolicy
	audit      *AuditService
}

// WithAudit 启用尽力而为的安全事件记录。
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

// GenerateActivationCodes 创建 1 到 100 个单元码。返回的明文值无法从
// 持久化数据中恢复。
func (s *CodeService) GenerateActivationCodes(ctx context.Context, adminID string, count int) ([]PlainCode, error) {
	if count < 1 || count > 100 {
		return nil, ErrActivationCodeCountInvalid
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
			ID: id, CodeHash: s.digest(plain), Kind: domain.ActivationCodeUnit,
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
			map[string]string{"kind": string(domain.ActivationCodeUnit), "count": strconv.Itoa(count)})
	}
	return plainCodes, nil
}

// DisableActivationCode 不可逆地禁用一枚未使用的码。不存在的、已禁用的
// 与已兑换的 ID 统一返回同一个服务错误。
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

// UpgradeToFormal 将当前有效的试用批次替换为正式批次，无需激活码。只要有
// 有效试用批次即可免费重复升级；正式批次的有效期窗口保持固定。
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
		view, err := batchView(batch, user, mailboxes, s.policy, now, s.protocol)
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

// replaceTrialWithFormal 删除用户当前有效的试用批次，并创建固定的七天
// 正式批次（5 个邮箱）。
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
		MailboxUnits: 1, SendingUnits: 1,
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
