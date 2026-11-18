// Package service 实现控制面业务流程。
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/authgate"
	"github.com/limao/mailcrate/internal/cache"
	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

var (
	// ErrInvalidCredentials 刻意同时覆盖未知用户与错误密码，使调用方无法
	// 枚举账号。
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrUnauthenticated 表示会话缺失、已过期或已失效。
	ErrUnauthenticated = errors.New("authentication required")
	// ErrUserNotFound 供 UserStore 实现与测试使用。
	ErrUserNotFound = store.ErrNotFound
)

const sessionTokenBytes = 32

// UserStore 是认证与 bootstrap 服务使用的账号持久化边界。
type UserStore interface {
	GetUserByUsername(context.Context, string) (domain.User, error)
	GetUserByID(context.Context, string) (domain.User, error)
	CreateUserIfAbsent(context.Context, domain.User) (domain.User, bool, error)
	GetUserByExternalIdentity(context.Context, string, string) (domain.User, error)
	LinkExternalIdentity(context.Context, string, string, domain.User) (domain.User, error)
}

// Session 返回给 HTTP 边界。Token 只能写入安全会话 Cookie。
type Session struct {
	Token     string
	ExpiresAt time.Time
}

// AuthService 认证密码并管理不透明的服务端会话。
type AuthService struct {
	users             UserStore
	sessions          cache.Cache
	clock             clock.Clock
	sessionTTL        time.Duration
	dummyPasswordHash string
	totps             *TOTPService
	audit             *AuditService
	authGate          *authgate.Gate
}

// NewAuthService 构造认证服务，并为未知用户的登录尝试准备相同成本的伪
// 密码哈希。
func NewAuthService(users UserStore, sessions cache.Cache, timeSource clock.Clock, sessionTTL time.Duration, gates ...*authgate.Gate) (*AuthService, error) {
	if users == nil || sessions == nil || timeSource == nil {
		return nil, fmt.Errorf("authentication dependencies are required")
	}
	if sessionTTL <= 0 {
		return nil, fmt.Errorf("session TTL must be positive")
	}
	if len(gates) > 1 {
		return nil, fmt.Errorf("authentication accepts at most one password gate")
	}
	gate := authgate.New(authgate.DefaultLimit)
	if len(gates) == 1 && gates[0] != nil {
		gate = gates[0]
	}
	dummyHash, err := domain.Hash("mailcrate-invalid-login-dummy")
	if err != nil {
		return nil, fmt.Errorf("create dummy password hash: %w", err)
	}
	return &AuthService{
		users: users, sessions: sessions, clock: timeSource,
		sessionTTL: sessionTTL, dummyPasswordHash: dummyHash, authGate: gate,
	}, nil
}

// WithTOTP 启用登录的双因素校验。
func (s *AuthService) WithTOTP(totps *TOTPService) *AuthService {
	s.totps = totps
	return s
}

// WithAudit 启用尽力而为的安全事件记录。
func (s *AuthService) WithAudit(audit *AuditService) *AuthService {
	s.audit = audit
	return s
}

// Login 校验规范化用户名与可选的二因素码，并且只在会话缓存中存储新随机
// 令牌的 SHA-256 哈希。
func (s *AuthService) Login(ctx context.Context, username, password, code string) (Session, error) {
	user, err := s.users.GetUserByUsername(ctx, normalizeUsername(username))
	if errors.Is(err, store.ErrNotFound) {
		if _, verifyErr := s.verifyPassword(ctx, s.dummyPasswordHash, password); verifyErr != nil {
			return Session{}, verifyErr
		}
		s.recordLoginFailure(ctx, "", username)
		return Session{}, ErrInvalidCredentials
	}
	if err != nil {
		return Session{}, fmt.Errorf("find login user: %w", err)
	}
	valid, err := s.verifyPassword(ctx, user.PasswordHash, password)
	if err != nil {
		return Session{}, err
	}
	if !valid {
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
	session, err := s.createSession(ctx, user.ID)
	if err != nil {
		return Session{}, err
	}
	s.record(ctx, user.ID, "login", "user", user.ID, nil)
	return session, nil
}

func (s *AuthService) verifyPassword(ctx context.Context, encoded, password string) (bool, error) {
	return s.authGate.Run(ctx, func() bool { return domain.Verify(encoded, password) })
}

// LoginWithGithub 登录（或创建）与联邦身份绑定的账号。首次访问的 GitHub
// 用户会获得以其 GitHub 登录名命名的普通用户账号；当该用户名已被占用时
// 追加后缀，保证身份绑定唯一。
func (s *AuthService) LoginWithGithub(ctx context.Context, provider, subject, suggestedUsername string) (Session, error) {
	user, err := s.users.GetUserByExternalIdentity(ctx, provider, subject)
	if err == nil {
		session, sessionErr := s.createSession(ctx, user.ID)
		if sessionErr != nil {
			return Session{}, sessionErr
		}
		s.record(ctx, user.ID, "login", "user", user.ID, map[string]string{"provider": provider})
		return session, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return Session{}, fmt.Errorf("find external identity: %w", err)
	}
	username := uniqueUsername(ctx, s.users, suggestedUsername)
	id, err := domain.Generate(18)
	if err != nil {
		return Session{}, fmt.Errorf("generate external user id: %w", err)
	}
	user, err = s.users.LinkExternalIdentity(ctx, provider, subject, domain.User{
		ID: id, Username: username, Role: domain.RoleUser, CreatedAt: s.clock.Now(),
	})
	if err != nil {
		return Session{}, fmt.Errorf("link external identity: %w", err)
	}
	session, err := s.createSession(ctx, user.ID)
	if err != nil {
		return Session{}, err
	}
	s.record(ctx, user.ID, "login", "user", user.ID, map[string]string{"provider": provider})
	return session, nil
}

func (s *AuthService) createSession(ctx context.Context, userID string) (Session, error) {
	rawToken, err := domain.Generate(sessionTokenBytes)
	if err != nil {
		return Session{}, fmt.Errorf("generate session token: %w", err)
	}
	if err := s.sessions.PutSession(ctx, hashToken(rawToken), userID, s.sessionTTL); err != nil {
		return Session{}, fmt.Errorf("store session: %w", err)
	}
	return Session{Token: rawToken, ExpiresAt: s.clock.Now().Add(s.sessionTTL)}, nil
}

// uniqueUsername 在建议用户名空闲时直接返回，否则追加能避开现有账号的
// 最小后缀。
func uniqueUsername(ctx context.Context, users UserStore, suggested string) string {
	base := sanitizeUsername(suggested)
	if base == "" {
		base = "user"
	}
	for suffix := 2; suffix <= 99; suffix++ {
		if _, err := users.GetUserByUsername(ctx, base); errors.Is(err, store.ErrNotFound) {
			return base
		} else if err != nil {
			return base
		}
		base = fmt.Sprintf("%s-%d", sanitizeUsername(suggested), suffix)
	}
	return base
}

// sanitizeUsername 转小写并只保留控制面用户名安全字符，将连续分隔符折叠
// 为单个短横线。
func sanitizeUsername(raw string) string {
	var builder strings.Builder
	previousDash := false
	for _, char := range strings.ToLower(strings.TrimSpace(raw)) {
		if char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-' {
			if char == '-' {
				if previousDash {
					continue
				}
				previousDash = true
			} else {
				previousDash = false
			}
			builder.WriteRune(char)
		}
	}
	return strings.Trim(builder.String(), "-")
}

// Authenticate 将原始 Cookie 令牌解析为当前用户。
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

// Logout 使与原始令牌关联的服务端会话失效。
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
