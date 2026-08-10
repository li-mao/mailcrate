package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

type memoryAuditStore struct {
	mu     sync.Mutex
	events []domain.AuditEvent
}

func (s *memoryAuditStore) InsertAuditEvent(_ context.Context, event domain.AuditEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	return nil
}

func (s *memoryAuditStore) ListAuditEvents(_ context.Context, limit, offset int) ([]domain.AuditEvent, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if offset > len(s.events) {
		return nil, len(s.events), nil
	}
	end := offset + limit
	if end > len(s.events) {
		end = len(s.events)
	}
	return s.events[offset:end], len(s.events), nil
}

func newAuditService(events *memoryAuditStore, users *memoryUsers) (*AuditService, error) {
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	return NewAuditService(events, users, clock.Fixed{Value: now})
}

func TestAuditRecordPersistsEventWithActor(t *testing.T) {
	store := &memoryAuditStore{}
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", Role: domain.RoleAdmin})
	service, err := newAuditService(store, users)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Record(context.Background(), "admin-1", "login", "user", "admin-1", map[string]string{"detail": "ok"}); err != nil {
		t.Fatal(err)
	}
	events := store.events
	if len(events) != 1 || events[0].Action != "login" || events[0].ActorUserID != "admin-1" || events[0].ID == "" || events[0].Metadata["detail"] != "ok" {
		t.Fatalf("event = %#v", events)
	}
}

func TestAuditListRequiresAdmin(t *testing.T) {
	store := &memoryAuditStore{}
	users := newMemoryUsers(domain.User{ID: "user-1", Username: "user", Role: domain.RoleUser})
	service, err := newAuditService(store, users)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := service.List(context.Background(), "user-1", 20, 0); !errors.Is(err, ErrAdminForbidden) {
		t.Fatalf("List error = %v, want admin forbidden", err)
	}
}

func TestAuditListReportsHasMore(t *testing.T) {
	store := &memoryAuditStore{}
	users := newMemoryUsers(domain.User{ID: "admin-1", Username: "admin", Role: domain.RoleAdmin})
	service, err := newAuditService(store, users)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	for index := 1; index <= 3; index++ {
		if err := store.InsertAuditEvent(context.Background(), domain.AuditEvent{
			ID: "event-" + string(rune('0'+index)), Action: "login", ActorUserID: "admin-1",
			SubjectType: "user", SubjectID: "admin-1",
			CreatedAt: now.Add(time.Duration(index) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	events, hasMore, total, err := service.List(context.Background(), "admin-1", 2, 0)
	if err != nil || !hasMore || len(events) != 2 {
		t.Fatalf("List = %d events, hasMore %t, %v", len(events), hasMore, err)
	}
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	events, hasMore, _, err = service.List(context.Background(), "admin-1", 2, 2)
	if err != nil || hasMore || len(events) != 1 || events[0].ActorUsername != "admin" {
		t.Fatalf("second page = %d events, hasMore %t, %v", len(events), hasMore, err)
	}
}

func TestAuditServiceRejectsNilDependencies(t *testing.T) {
	if _, err := NewAuditService(nil, nil, nil); err == nil {
		t.Fatal("expected dependency error")
	}
	if _, err := NewAuditService(&memoryAuditStore{}, nil, clock.System{}); err == nil {
		t.Fatal("expected missing user store error")
	}
	if _, err := NewAuditService(&memoryAuditStore{}, newMemoryUsers(), nil); err == nil {
		t.Fatal("expected missing clock error")
	}
	_ = store.ErrNotFound
}
