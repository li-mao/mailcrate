package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/cache"
	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/totp"
)

func TestLoginNormalizesUsernameAndStoresOnlyHashedToken(t *testing.T) {
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	users := newMemoryUsers(domain.User{ID: "user-1", Username: "known-user", PasswordHash: passwordHash, Role: domain.RoleUser})
	sessions := newMemorySessions()
	now := time.Date(2026, time.July, 27, 12, 0, 0, 0, time.UTC)
	auth, err := NewAuthService(users, sessions, clock.Fixed{Value: now}, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	session, err := auth.Login(context.Background(), " Known-User ", "correct password", "")
	if err != nil {
		t.Fatal(err)
	}
	if session.Token == "" {
		t.Fatal("Login returned an empty token")
	}
	if !session.ExpiresAt.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("ExpiresAt = %v, want %v", session.ExpiresAt, now.Add(24*time.Hour))
	}
	if sessions.lastTokenHash == session.Token {
		t.Fatal("cache received the raw session token")
	}
	if len(sessions.lastTokenHash) != 64 {
		t.Fatalf("cached token hash length = %d, want 64 hex characters", len(sessions.lastTokenHash))
	}
	if sessions.lastUserID != "user-1" {
		t.Fatalf("cached user ID = %q, want user-1", sessions.lastUserID)
	}
	if sessions.contains("correct password") {
		t.Fatal("cache contains the raw password")
	}

	got, err := auth.Authenticate(context.Background(), session.Token)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "user-1" || got.Role != domain.RoleUser {
		t.Fatalf("Authenticate user = %#v, want user-1 with user role", got)
	}
}

func TestInvalidLoginDoesNotRevealAccountExistence(t *testing.T) {
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	users := newMemoryUsers(domain.User{ID: "user-1", Username: "known-user", PasswordHash: passwordHash, Role: domain.RoleUser})
	auth, err := NewAuthService(users, newMemorySessions(), clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	_, knownErr := auth.Login(context.Background(), "known-user", "wrong", "")
	_, unknownErr := auth.Login(context.Background(), "unknown-user", "wrong", "")
	if !errors.Is(knownErr, ErrInvalidCredentials) || !errors.Is(unknownErr, ErrInvalidCredentials) {
		t.Fatalf("login errors = %v and %v, want ErrInvalidCredentials", knownErr, unknownErr)
	}
	if knownErr.Error() != unknownErr.Error() {
		t.Fatalf("account enumeration: %q != %q", knownErr, unknownErr)
	}
}

func TestLogoutInvalidatesSession(t *testing.T) {
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	sessions := newMemorySessions()
	auth, err := NewAuthService(newMemoryUsers(domain.User{ID: "user-1", Username: "user", PasswordHash: passwordHash}), sessions, clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	session, err := auth.Login(context.Background(), "user", "correct password", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := auth.Logout(context.Background(), session.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Authenticate(context.Background(), session.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("Authenticate after logout error = %v, want ErrUnauthenticated", err)
	}
}

func TestLoginWithGithubCreatesUserAndLinksIdentity(t *testing.T) {
	users := newMemoryUsers()
	sessions := newMemorySessions()
	now := time.Date(2026, time.August, 10, 12, 0, 0, 0, time.UTC)
	auth, err := NewAuthService(users, sessions, clock.Fixed{Value: now}, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	first, err := auth.LoginWithGithub(context.Background(), "github", "12345", "octocat")
	if err != nil {
		t.Fatal(err)
	}
	user, err := auth.Authenticate(context.Background(), first.Token)
	if err != nil {
		t.Fatal(err)
	}
	if user.Role != domain.RoleUser || user.Username != "octocat" {
		t.Fatalf("created user = %#v, want role user with github login", user)
	}
	if domain.Verify(user.PasswordHash, "anything") {
		t.Fatal("GitHub-created account accepts a password")
	}

	second, err := auth.LoginWithGithub(context.Background(), "github", "12345", "octocat")
	if err != nil {
		t.Fatal(err)
	}
	secondUser, err := auth.Authenticate(context.Background(), second.Token)
	if err != nil {
		t.Fatal(err)
	}
	if secondUser.ID != user.ID {
		t.Fatalf("second login resolved to %q, want same user %q", secondUser.ID, user.ID)
	}
	if len(users.byID) != 1 {
		t.Fatalf("user count = %d, want 1", len(users.byID))
	}
}

func TestLoginWithGithubSuffixesConflictingUsername(t *testing.T) {
	existingHash, err := domain.Hash("bootstrap password")
	if err != nil {
		t.Fatal(err)
	}
	users := newMemoryUsers(domain.User{
		ID: "bootstrap-admin", Username: "admin", PasswordHash: existingHash, Role: domain.RoleAdmin,
	})
	auth, err := NewAuthService(users, newMemorySessions(), clock.System{}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	session, err := auth.LoginWithGithub(context.Background(), "github", "999", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	user, err := auth.Authenticate(context.Background(), session.Token)
	if err != nil {
		t.Fatal(err)
	}
	if user.Username != "admin-2" {
		t.Fatalf("conflicted username = %q, want admin-2", user.Username)
	}
	if user.Role != domain.RoleUser {
		t.Fatalf("GitHub user role = %q, want user", user.Role)
	}
}

func TestBootstrapCreatesExactlyFourNormalizedAccountsIdempotently(t *testing.T) {
	users := newMemoryUsers()
	now := time.Date(2026, time.July, 27, 12, 0, 0, 0, time.UTC)
	configuration := BootstrapConfig{
		Admin: BootstrapCredential{Username: " Admin ", Password: "admin password"},
		Users: []BootstrapCredential{
			{Username: " User-1 ", Password: "user one password"},
			{Username: "USER-2", Password: "user two password"},
			{Username: "user-3", Password: "user three password"},
		},
	}

	if err := Bootstrap(context.Background(), users, configuration, clock.Fixed{Value: now}); err != nil {
		t.Fatal(err)
	}
	if err := Bootstrap(context.Background(), users, configuration, clock.Fixed{Value: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if len(users.byID) != 4 {
		t.Fatalf("bootstrap user count = %d, want 4", len(users.byID))
	}
	admin, err := users.GetUserByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if admin.Role != domain.RoleAdmin || !domain.Verify(admin.PasswordHash, "admin password") {
		t.Fatalf("admin account has wrong role or password")
	}
	for _, username := range []string{"user-1", "user-2", "user-3"} {
		user, err := users.GetUserByUsername(context.Background(), username)
		if err != nil {
			t.Fatal(err)
		}
		if user.Role != domain.RoleUser {
			t.Fatalf("%s role = %q, want user", username, user.Role)
		}
	}
}

func TestBootstrapDoesNotModifyExistingRoleOrPassword(t *testing.T) {
	existingHash, err := domain.Hash("original password")
	if err != nil {
		t.Fatal(err)
	}
	users := newMemoryUsers(domain.User{
		ID: "existing", Username: "admin", PasswordHash: existingHash, Role: domain.RoleUser,
		CreatedAt: time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC),
	})
	configuration := BootstrapConfig{
		Admin: BootstrapCredential{Username: "ADMIN", Password: "replacement password"},
		Users: []BootstrapCredential{
			{Username: "user-1", Password: "password-1"},
			{Username: "user-2", Password: "password-2"},
			{Username: "user-3", Password: "password-3"},
		},
	}
	if err := Bootstrap(context.Background(), users, configuration, clock.System{}); err != nil {
		t.Fatal(err)
	}
	got, err := users.GetUserByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if got.Role != domain.RoleUser {
		t.Fatalf("existing role changed to %q", got.Role)
	}
	if !domain.Verify(got.PasswordHash, "original password") {
		t.Fatal("existing password was changed")
	}
}

func TestBootstrapRejectsWrongAccountCountAndDuplicateNames(t *testing.T) {
	validAdmin := BootstrapCredential{Username: "admin", Password: "admin password"}
	for _, test := range []struct {
		name   string
		config BootstrapConfig
	}{
		{
			name: "not three users",
			config: BootstrapConfig{Admin: validAdmin, Users: []BootstrapCredential{
				{Username: "user-1", Password: "password-1"},
				{Username: "user-2", Password: "password-2"},
			}},
		},
		{
			name: "duplicate normalized username",
			config: BootstrapConfig{Admin: validAdmin, Users: []BootstrapCredential{
				{Username: " ADMIN ", Password: "password-1"},
				{Username: "user-2", Password: "password-2"},
				{Username: "user-3", Password: "password-3"},
			}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := Bootstrap(context.Background(), newMemoryUsers(), test.config, clock.System{}); err == nil {
				t.Fatal("Bootstrap succeeded with invalid account configuration")
			}
		})
	}
}

type memoryUsers struct {
	mu         sync.Mutex
	byID       map[string]domain.User
	byUsername map[string]string
	identities map[string]string
}

func newMemoryUsers(initial ...domain.User) *memoryUsers {
	users := &memoryUsers{byID: make(map[string]domain.User), byUsername: make(map[string]string), identities: make(map[string]string)}
	for _, user := range initial {
		users.byID[user.ID] = user
		users.byUsername[user.Username] = user.ID
	}
	return users
}

func (m *memoryUsers) GetUserByUsername(_ context.Context, username string) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byUsername[username]
	if !ok {
		return domain.User{}, ErrUserNotFound
	}
	return m.byID[id], nil
}

func (m *memoryUsers) GetUserByID(_ context.Context, id string) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	user, ok := m.byID[id]
	if !ok {
		return domain.User{}, ErrUserNotFound
	}
	return user, nil
}

func (m *memoryUsers) CreateUserIfAbsent(_ context.Context, user domain.User) (domain.User, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, ok := m.byUsername[user.Username]; ok {
		return m.byID[id], false, nil
	}
	m.byID[user.ID] = user
	m.byUsername[user.Username] = user.ID
	return user, true, nil
}

func (m *memoryUsers) GetUserByExternalIdentity(_ context.Context, provider, subject string) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.identities[identityKey(provider, subject)]
	if !ok {
		return domain.User{}, ErrUserNotFound
	}
	return m.byID[id], nil
}

func (m *memoryUsers) LinkExternalIdentity(_ context.Context, provider, subject string, user domain.User) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := identityKey(provider, subject)
	if id, ok := m.identities[key]; ok {
		return m.byID[id], nil
	}
	if id, ok := m.byUsername[user.Username]; ok {
		m.identities[key] = id
		return m.byID[id], nil
	}
	m.byID[user.ID] = user
	m.byUsername[user.Username] = user.ID
	m.identities[key] = user.ID
	return user, nil
}

func identityKey(provider, subject string) string { return provider + "\x00" + subject }

type memorySessions struct {
	mu            sync.Mutex
	values        map[string]string
	lastTokenHash string
	lastUserID    string
}

func newMemorySessions() *memorySessions {
	return &memorySessions{values: make(map[string]string)}
}

func (m *memorySessions) PutSession(_ context.Context, tokenHash, userID string, _ time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[tokenHash] = userID
	m.lastTokenHash = tokenHash
	m.lastUserID = userID
	return nil
}

func (m *memorySessions) GetSession(_ context.Context, tokenHash string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	userID, ok := m.values[tokenHash]
	if !ok {
		return "", cache.ErrNotFound
	}
	return userID, nil
}

func (m *memorySessions) DeleteSession(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, tokenHash)
	return nil
}

func (m *memorySessions) Increment(context.Context, string, time.Duration) (int64, error) {
	return 1, nil
}

func (m *memorySessions) contains(value string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, userID := range m.values {
		if key == value || userID == value {
			return true
		}
	}
	return false
}

func TestLoginRequiresTOTPCodeWhenEnrolled(t *testing.T) {
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", PasswordHash: passwordHash, Role: domain.RoleAdmin})
	secret, err := totp.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	records := map[string]totpRecord{"admin-1": {secret: secret, confirmed: true}}
	auth, err := NewAuthService(users, newMemorySessions(), clock.Fixed{Value: now}, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	totps, err := NewTOTPService(users, newMemoryTOTPStore(records), clock.Fixed{Value: now})
	if err != nil {
		t.Fatal(err)
	}
	auth.WithTOTP(totps)

	if _, err := auth.Login(context.Background(), "admin", "correct password", ""); !errors.Is(err, ErrTOTPRequired) {
		t.Fatalf("Login without code = %v, want TOTP required", err)
	}
	code, err := totp.Code(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	session, err := auth.Login(context.Background(), "admin", "correct password", code)
	if err != nil || session.Token == "" {
		t.Fatalf("Login with code = %v, token empty %t", err, session.Token == "")
	}
	if _, err := auth.Login(context.Background(), "admin", "correct password", "000000"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login with wrong code = %v, want invalid credentials", err)
	}
}

func TestLoginIgnoresTOTPWhenNotEnrolled(t *testing.T) {
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", PasswordHash: passwordHash, Role: domain.RoleAdmin})
	auth, err := NewAuthService(users, newMemorySessions(), clock.Fixed{Value: now}, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	totps, err := NewTOTPService(users, newMemoryTOTPStore(map[string]totpRecord{}), clock.Fixed{Value: now})
	if err != nil {
		t.Fatal(err)
	}
	auth.WithTOTP(totps)

	session, err := auth.Login(context.Background(), "admin", "correct password", "")
	if err != nil || session.Token == "" {
		t.Fatalf("Login without enrollment = %v, token empty %t", err, session.Token == "")
	}
}

func TestLoginRecordsAuditEvents(t *testing.T) {
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", PasswordHash: passwordHash, Role: domain.RoleAdmin})
	auditStore := &memoryAuditStore{}
	audit, err := NewAuditService(auditStore, users, clock.Fixed{Value: now})
	if err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuthService(users, newMemorySessions(), clock.Fixed{Value: now}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	auth.WithAudit(audit)

	if _, err := auth.Login(context.Background(), "admin", "correct password", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.Login(context.Background(), "admin", "wrong", ""); err == nil {
		t.Fatal("wrong password login unexpectedly succeeded")
	}
	if len(auditStore.events) != 2 || auditStore.events[0].Action != "login" || auditStore.events[1].Action != "login_failed" {
		t.Fatalf("audit events = %#v", auditStore.events)
	}
}
