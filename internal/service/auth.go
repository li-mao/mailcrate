// Package service implements control-plane business workflows.
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/limao/mailsendbox/internal/cache"
	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
)

var (
	// ErrInvalidCredentials intentionally covers both unknown users and wrong
	// passwords so callers cannot enumerate accounts.
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrUnauthenticated means the session is missing, expired, or orphaned.
	ErrUnauthenticated = errors.New("authentication required")
	// ErrUserNotFound is exposed for UserStore implementations and tests.
	ErrUserNotFound = store.ErrNotFound
)

const sessionTokenBytes = 32

// UserStore is the account persistence boundary used by authentication and
// bootstrap services.
type UserStore interface {
	GetUserByUsername(context.Context, string) (domain.User, error)
	GetUserByID(context.Context, string) (domain.User, error)
	CreateUserIfAbsent(context.Context, domain.User) (domain.User, bool, error)
}

// Session is returned to the HTTP boundary. Token must only be written to the
// secure session cookie.
type Session struct {
	Token     string
	ExpiresAt time.Time
}

// AuthService authenticates passwords and manages opaque server-side
// sessions.
type AuthService struct {
	users             UserStore
	sessions          cache.Cache
	clock             clock.Clock
	sessionTTL        time.Duration
	dummyPasswordHash string
	totps             *TOTPService
	audit             *AuditService
}

// NewAuthService constructs authentication with a same-cost dummy password
// hash for unknown-user login attempts.
func NewAuthService(users UserStore, sessions cache.Cache, timeSource clock.Clock, sessionTTL time.Duration) (*AuthService, error) {
	if users == nil || sessions == nil || timeSource == nil {
		return nil, fmt.Errorf("authentication dependencies are required")
	}
	if sessionTTL <= 0 {
		return nil, fmt.Errorf("session TTL must be positive")
	}
	dummyHash, err := domain.Hash("mailsendbox-invalid-login-dummy")
	if err != nil {
		return nil, fmt.Errorf("create dummy password hash: %w", err)
	}
	return &AuthService{
		users: users, sessions: sessions, clock: timeSource,
		sessionTTL: sessionTTL, dummyPasswordHash: dummyHash,
	}, nil
}

// WithTOTP enables two-factor enforcement for logins.
func (s *AuthService) WithTOTP(totps *TOTPService) *AuthService {
	s.totps = totps
	return s
}

// WithAudit enables best-effort security event recording.
func (s *AuthService) WithAudit(audit *AuditService) *AuthService {
	s.audit = audit
	return s
}

// Login verifies a normalized username, an optional two-factor code, and
// stores only the SHA-256 hash of a new random token in the session cache.
func (s *AuthService) Login(ctx context.Context, username, password, code string) (Session, error) {
	user, err := s.users.GetUserByUsername(ctx, normalizeUsername(username))
	if errors.Is(err, store.ErrNotFound) {
		domain.Verify(s.dummyPasswordHash, password)
		s.recordLoginFailure(ctx, "", username)
		return Session{}, ErrInvalidCredentials
	}
	if err != nil {
		return Session{}, fmt.Errorf("find login user: %w", err)
	}
	if !domain.Verify(user.PasswordHash, password) {
		s.recordLoginFailure(ctx, user.ID, user.Username)
		return Session{}, ErrInvalidCredentials
	}
	if s.totps != nil {
		required, err := s.totps.RequiresTOTP(ctx, user.ID)
		if err != nil {
			return Session{}, fmt.Errorf("read two-factor status: %w", err)
		}
		if required {
			if code == "" {
				return Session{}, ErrTOTPRequired
			}
			if err := s.totps.Verify(ctx, user.ID, code); err != nil {
				return Session{}, ErrInvalidCredentials
			}
		}
	}
	rawToken, err := domain.Generate(sessionTokenBytes)
	if err != nil {
		return Session{}, fmt.Errorf("generate session token: %w", err)
	}
	if err := s.sessions.PutSession(ctx, hashToken(rawToken), user.ID, s.sessionTTL); err != nil {
		return Session{}, fmt.Errorf("store session: %w", err)
	}
	s.record(ctx, user.ID, "login", "user", user.ID, nil)
	return Session{Token: rawToken, ExpiresAt: s.clock.Now().Add(s.sessionTTL)}, nil
}

// Authenticate resolves a raw cookie token to its current user.
func (s *AuthService) Authenticate(ctx context.Context, rawToken string) (domain.User, error) {
	if rawToken == "" {
		return domain.User{}, ErrUnauthenticated
	}
	userID, err := s.sessions.GetSession(ctx, hashToken(rawToken))
	if errors.Is(err, cache.ErrNotFound) {
		return domain.User{}, ErrUnauthenticated
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("read session: %w", err)
	}
	user, err := s.users.GetUserByID(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.User{}, ErrUnauthenticated
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("find session user: %w", err)
	}
	return user, nil
}

// Logout invalidates the server-side session associated with a raw token.
func (s *AuthService) Logout(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	if s.audit != nil {
		if user, err := s.Authenticate(ctx, rawToken); err == nil {
			s.record(ctx, user.ID, "logout", "user", user.ID, nil)
		}
	}
	if err := s.sessions.DeleteSession(ctx, hashToken(rawToken)); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *AuthService) recordLoginFailure(ctx context.Context, userID, username string) {
	s.record(ctx, userID, "login_failed", "user", userID, map[string]string{"username": username})
}

func (s *AuthService) record(ctx context.Context, actorID, action, subjectType, subjectID string, metadata map[string]string) {
	if s.audit != nil {
		_ = s.audit.Record(ctx, actorID, action, subjectType, subjectID, metadata)
	}
}

func hashToken(rawToken string) string {
	digest := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(digest[:])
}

func normalizeUsername(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}
