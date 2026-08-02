package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
	"github.com/limao/mailsendbox/internal/totp"
)

var (
	// ErrTOTPRequired means the account has two-factor authentication enabled
	// and the login must supply a code.
	ErrTOTPRequired = errors.New("two-factor authentication required")
	// ErrTOTPInvalid covers missing, pending, or wrong two-factor codes.
	ErrTOTPInvalid = errors.New("two-factor authentication code invalid")
	// ErrTOTPForbidden means only administrators can manage enrollments.
	ErrTOTPForbidden = errors.New("two-factor authentication forbidden")
)

const totpIssuer = "mailcrate.dev"

// TOTPStore persists administrator two-factor enrollments.
type TOTPStore interface {
	SetTOTPSecret(context.Context, string, string, bool, time.Time) error
	GetTOTPSecret(context.Context, string) (string, bool, error)
	DeleteTOTPSecret(context.Context, string) error
}

// TOTPService manages administrator two-factor authentication.
type TOTPService struct {
	users UserStore
	totps TOTPStore
	clock clock.Clock
	audit *AuditService
}

// NewTOTPService constructs the two-factor workflow.
func NewTOTPService(users UserStore, totps TOTPStore, timeSource clock.Clock) (*TOTPService, error) {
	if users == nil || totps == nil || timeSource == nil {
		return nil, fmt.Errorf("totp dependencies are required")
	}
	return &TOTPService{users: users, totps: totps, clock: timeSource}, nil
}

// WithAudit enables best-effort security event recording.
func (s *TOTPService) WithAudit(audit *AuditService) *TOTPService {
	s.audit = audit
	return s
}

// Enroll generates a new secret for an administrator and stores it as a
// pending enrollment until a valid code confirms it.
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

// Confirm activates the pending enrollment after a valid code.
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

// Disable removes the enrollment for an administrator.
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

// Status reports whether an active enrollment exists for the user.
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

// RequiresTOTP reports whether a login must supply a code.
func (s *TOTPService) RequiresTOTP(ctx context.Context, userID string) (bool, error) {
	return s.Status(ctx, userID)
}

// Verify checks a login code against an active enrollment.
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
