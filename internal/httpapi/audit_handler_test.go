package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/service"
)

type httpMemoryAuditStore struct {
	mu     sync.Mutex
	events []domain.AuditEvent
}

func (s *httpMemoryAuditStore) InsertAuditEvent(_ context.Context, event domain.AuditEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	return nil
}

func (s *httpMemoryAuditStore) ListAuditEvents(_ context.Context, limit, offset int) ([]domain.AuditEvent, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sorted := append([]domain.AuditEvent(nil), s.events...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].CreatedAt.After(sorted[j].CreatedAt) })
	if offset > len(sorted) {
		return nil, len(sorted), nil
	}
	end := offset + limit
	if end > len(sorted) {
		end = len(sorted)
	}
	return sorted[offset:end], len(sorted), nil
}

func newAuditTestHarness(t *testing.T) (http.Handler, *httpMemoryAuditStore) {
	t.Helper()
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	passwordHash, err := domain.Hash("correct password")
	if err != nil {
		t.Fatal(err)
	}
	users := &httpMemoryUsers{
		byID: map[string]domain.User{
			"admin-1": {ID: "admin-1", Username: "admin", PasswordHash: passwordHash, Role: domain.RoleAdmin},
			"user-1":  {ID: "user-1", Username: "known-user", PasswordHash: passwordHash, Role: domain.RoleUser},
		},
		byUsername: map[string]string{"admin": "admin-1", "known-user": "user-1"},
	}
	sessions := &httpMemorySessions{values: make(map[string]string), counters: make(map[string]int64)}
	auditStore := &httpMemoryAuditStore{}
	audit, err := service.NewAuditService(auditStore, users, clock.Fixed{Value: now})
	if err != nil {
		t.Fatal(err)
	}
	auth, err := service.NewAuthService(users, sessions, clock.Fixed{Value: now}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(auth, nil, nil, nil, nil, sessions, Config{
		AppEnv:        "development",
		PublicOrigin:  testOrigin,
		SessionSecret: "test-session-session-secret-with-enough-entropy",
		MaxBodyBytes:  1024,
		Audit:         audit,
	})
	return router, auditStore
}

func loginForAudit(t *testing.T, router http.Handler, username string) *http.Cookie {
	t.Helper()
	login := performLogin(t, router, username, "correct password")
	return cookieNamed(t, login.Result().Cookies(), SessionCookieName)
}

func TestAuditEventsRequireAdmin(t *testing.T) {
	router, _ := newAuditTestHarness(t)
	session := loginForAudit(t, router, "known-user")
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-events", nil)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, request)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin audit status = %d body = %s", rr.Code, rr.Body.String())
	}
}

func TestAuditEventsListsNewestFirstWithPagination(t *testing.T) {
	router, store := newAuditTestHarness(t)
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
	session := loginForAudit(t, router, "admin")

	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-events?limit=2", nil)
	request.AddCookie(session)
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, request)
	if rr.Code != http.StatusOK {
		t.Fatalf("audit status = %d body = %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, `"has_more":true`) || !strings.Contains(body, `"event-3"`) || !strings.Contains(body, `"event-2"`) {
		t.Fatalf("audit page body = %s", body)
	}
}
