package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
	"github.com/limao/mailcrate/internal/totp"
)

var (
	// ErrTOTPRequired 表示账号已启用双因素认证，登录必须提供验证码。
	ErrTOTPRequired = errors.New("two-factor authentication required")
	// ErrTOTPInvalid 覆盖缺失、待确认或错误的双因素验证码。
	ErrTOTPInvalid = errors.New("two-factor authentication code invalid")
	// ErrTOTPForbidden 表示只有管理员可以管理绑定。
	ErrTOTPForbidden = errors.New("two-factor authentication forbidden")
)

const totpIssuer = "mailcrate.dev"

// TOTPStore 持久化管理员双因素绑定。
type TOTPStore interface {
	SetTOTPSecret(context.Context, string, string, bool, time.Time) error
	GetTOTPSecret(context.Context, string) (string, bool, error)
	DeleteTOTPSecret(context.Context, string) error
}

// TOTPService 管理管理员双因素认证。
type TOTPService struct {
	users UserStore
	totps TOTPStore
	clock clock.Clock
	audit *AuditService
}

// NewTOTPService 构造双因素工作流。
func NewTOTPService(users UserStore, totps TOTPStore, timeSource clock.Clock) (*TOTPService, error) {
	if users == nil || totps == nil || timeSource == nil {
		return nil, fmt.Errorf("totp dependencies are required")
	}
	return &TOTPService{users: users, totps: totps, clock: timeSource}, nil
}

// WithAudit 启用尽力而为的安全事件记录。
func (s *TOTPService) WithAudit(audit *AuditService) *TOTPService {
	s.audit = audit
	return s
}

// Enroll 为管理员生成新密钥，并先存为待确认绑定，直到有效验证码确认。
func (s *TOTPService) Enroll(ctx context.Context, userID string) (string, string, error) {
	user, err := s.adminUser(ctx, userID)
	if err != nil {
		return "", "", err
	}
	secret, err := totp.NewSecret()
	if err != nil {
		return "", "", err
	}
	if err := s.totps.SetTOTPSecret(ctx, userID, secret, false, s.clock.Now()); err != nil {
		return "", "", fmt.Errorf("store totp enrollment: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, userID, "totp_enrolled", "user", userID, nil)
	}
	return secret, totp.URI(totpIssuer, user.Username, secret), nil
}

// Confirm 在验证码有效后激活待确认的绑定。
func (s *TOTPService) Confirm(ctx context.Context, userID, code string) error {
	if _, err := s.adminUser(ctx, userID); err != nil {
		return err
	}
	secret, confirmed, err := s.totps.GetTOTPSecret(ctx, userID)
	if errors.Is(err, store.ErrNotFound) || confirmed {
		return ErrTOTPInvalid
	}
	if err != nil {
		return fmt.Errorf("read totp enrollment: %w", err)
	}
	ok, err := totp.Verify(secret, code, s.clock.Now(), 1)
	if err != nil || !ok {
		return ErrTOTPInvalid
	}
	if err := s.totps.SetTOTPSecret(ctx, userID, secret, true, s.clock.Now()); err != nil {
		return fmt.Errorf("confirm totp enrollment: %w", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, userID, "totp_confirmed", "user", userID, nil)
	}
	return nil
}

// Disable 移除管理员的绑定。
func (s *TOTPService) Disable(ctx context.Context, userID string) error {
	if _, err := s.adminUser(ctx, userID); err != nil {
		return err
	}
	if err := s.totps.DeleteTOTPSecret(ctx, userID); err != nil {
		return err
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, userID, "totp_disabled", "user", userID, nil)
	}
	return nil
}

// Status 报告用户是否存在已激活的绑定。
func (s *TOTPService) Status(ctx context.Context, userID string) (bool, error) {
	_, confirmed, err := s.totps.GetTOTPSecret(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read totp status: %w", err)
	}
	return confirmed, nil
}

// RequiresTOTP 报告登录是否必须提供验证码。
func (s *TOTPService) RequiresTOTP(ctx context.Context, userID string) (bool, error) {
	return s.Status(ctx, userID)
}

// Verify 校验登录验证码是否与已激活绑定匹配。
func (s *TOTPService) Verify(ctx context.Context, userID, code string) error {
	secret, confirmed, err := s.totps.GetTOTPSecret(ctx, userID)
	if errors.Is(err, store.ErrNotFound) || !confirmed {
		return ErrTOTPInvalid
	}
	if err != nil {
		return fmt.Errorf("read totp enrollment: %w", err)
	}
	ok, err := totp.Verify(secret, code, s.clock.Now(), 1)
	if err != nil || !ok {
		return ErrTOTPInvalid
	}
	return nil
}

func (s *TOTPService) adminUser(ctx context.Context, userID string) (domain.User, error) {
	user, err := s.users.GetUserByID(ctx, userID)
	if err != nil {
		return domain.User{}, fmt.Errorf("find totp user: %w", err)
	}
	if user.Role != domain.RoleAdmin {
		return domain.User{}, ErrTOTPForbidden
	}
	return user, nil
}
