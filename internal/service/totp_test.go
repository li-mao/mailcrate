package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/clock"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
	"github.com/limao/mailsendbox/internal/totp"
)

type totpRecord struct {
	secret    string
	confirmed bool
}

type memoryTOTPStore struct {
	mu      sync.Mutex
	records map[string]totpRecord
}

func newMemoryTOTPStore(records map[string]totpRecord) *memoryTOTPStore {
	return &memoryTOTPStore{records: records}
}

func (s *memoryTOTPStore) SetTOTPSecret(_ context.Context, userID, secret string, confirmed bool, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[userID] = totpRecord{secret: secret, confirmed: confirmed}
	return nil
}

func (s *memoryTOTPStore) GetTOTPSecret(_ context.Context, userID string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[userID]
	if !ok {
		return "", false, store.ErrNotFound
	}
	return record.secret, record.confirmed, nil
}

func (s *memoryTOTPStore) DeleteTOTPSecret(_ context.Context, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, userID)
	return nil
}

func newTOTPService(users *memoryUsers, records map[string]totpRecord) (*TOTPService, error) {
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	return NewTOTPService(users, newMemoryTOTPStore(records), clock.Fixed{Value: now})
}

func TestEnrollStoresPendingSecretForAdmin(t *testing.T) {
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", Role: domain.RoleAdmin})
	service, err := newTOTPService(users, map[string]totpRecord{})
	if err != nil {
		t.Fatal(err)
	}

	secret, uri, err := service.Enroll(context.Background(), "admin-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) != 32 || !strings.Contains(uri, "otpauth://totp/") {
		t.Fatalf("secret = %q uri = %q", secret, uri)
	}
	enabled, err := service.Status(context.Background(), "admin-1")
	if err != nil || enabled {
		t.Fatalf("status after enroll = %t, %v, want false", enabled, err)
	}
}

func TestEnrollRejectsNonAdmin(t *testing.T) {
	users := newMemoryUsers(domain.User{ID: "user-1", Username: "user", Role: domain.RoleUser})
	service, err := newTOTPService(users, map[string]totpRecord{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Enroll(context.Background(), "user-1"); !errors.Is(err, ErrTOTPForbidden) {
		t.Fatalf("Enroll error = %v, want forbidden", err)
	}
}

func TestConfirmActivatesEnrollmentWithValidCode(t *testing.T) {
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", Role: domain.RoleAdmin})
	service, err := newTOTPService(users, map[string]totpRecord{})
	if err != nil {
		t.Fatal(err)
	}
	secret, _, err := service.Enroll(context.Background(), "admin-1")
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.Code(secret, time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Confirm(context.Background(), "admin-1", code); err != nil {
		t.Fatal(err)
	}
	enabled, err := service.Status(context.Background(), "admin-1")
	if err != nil || !enabled {
		t.Fatalf("status after confirm = %t, %v, want true", enabled, err)
	}
}

func TestConfirmRejectsWrongCode(t *testing.T) {
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", Role: domain.RoleAdmin})
	service, err := newTOTPService(users, map[string]totpRecord{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.Enroll(context.Background(), "admin-1"); err != nil {
		t.Fatal(err)
	}
	if err := service.Confirm(context.Background(), "admin-1", "000000"); !errors.Is(err, ErrTOTPInvalid) {
		t.Fatalf("Confirm error = %v, want invalid code", err)
	}
}

func TestDisableRemovesEnrollment(t *testing.T) {
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", Role: domain.RoleAdmin})
	records := map[string]totpRecord{"admin-1": {secret: "SECRET", confirmed: true}}
	service, err := newTOTPService(users, records)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Disable(context.Background(), "admin-1"); err != nil {
		t.Fatal(err)
	}
	enabled, err := service.Status(context.Background(), "admin-1")
	if err != nil || enabled {
		t.Fatalf("status after disable = %t, %v, want false", enabled, err)
	}
}

func TestVerifyRequiresActiveConfirmedEnrollment(t *testing.T) {
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	secret, err := totp.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.Code(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", Role: domain.RoleAdmin})
	records := map[string]totpRecord{"admin-1": {secret: secret, confirmed: true}}
	service, err := newTOTPService(users, records)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Verify(context.Background(), "admin-1", code); err != nil {
		t.Fatalf("Verify valid code = %v", err)
	}
	if err := service.Verify(context.Background(), "admin-1", "000000"); !errors.Is(err, ErrTOTPInvalid) {
		t.Fatalf("Verify wrong code = %v, want invalid", err)
	}
	records["admin-1"] = totpRecord{secret: secret, confirmed: false}
	if err := service.Verify(context.Background(), "admin-1", code); !errors.Is(err, ErrTOTPInvalid) {
		t.Fatalf("Verify pending enrollment = %v, want invalid", err)
	}
}
