package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

func TestAdminListUsersRequiresAdministratorAndMapsQuotaLimits(t *testing.T) {
	repository := adminMemoryStore{
		users: map[string]domain.User{
			"admin-1": {ID: "admin-1", Role: domain.RoleAdmin},
			"user-1":  {ID: "user-1", Role: domain.RoleUser},
		},
		metadata: []store.AdminUserMetadata{{
			ID: "user-1", Username: "user", Role: domain.RoleUser,
			Batch: &store.AdminBatchMetadata{
				Kind: domain.BatchFormal, MailboxCount: 12, MailboxUnits: 2,
				SendingUnits: 3,
			},
		}},
	}
	service, err := NewAdminService(repository, clock.System{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := service.ListUsers(context.Background(), "user-1", 0, 0, ""); !errors.Is(err, ErrAdminForbidden) {
		t.Fatalf("user list error = %v, want ErrAdminForbidden", err)
	}
	users, hasMore, total, err := service.ListUsers(context.Background(), "admin-1", 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if hasMore {
		t.Fatal("hasMore = true, want false")
	}
	if total != 1 {
		t.Fatalf("total = %d, want 1", total)
	}
	if len(users) != 1 || users[0].Batch == nil {
		t.Fatalf("users = %#v", users)
	}
	if quota := users[0].Batch.Quota; quota.MailboxHourlyLimit != 15 || quota.BatchLifetimeLimit != 0 || quota.BatchDailyLimit != 100 {
		t.Fatalf("formal quota = %#v", quota)
	}
	if users[0].Batch.MailboxCount != 12 || users[0].Batch.Capacity == nil ||
		users[0].Batch.Capacity.MailboxUnits != 2 || users[0].Batch.Capacity.MaxMailboxUnits != 99 ||
		users[0].Batch.Capacity.SendingUnits != 3 {
		t.Fatalf("formal aggregate view = %#v", users[0].Batch)
	}
	encoded, err := json.Marshal(users)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"password", "address", "mailboxes", "code_hash", "subject", "body", "raw"} {
		if strings.Contains(strings.ToLower(string(encoded)), forbidden) {
			t.Fatalf("admin service JSON exposes forbidden field %q: %s", forbidden, encoded)
		}
	}
}

type adminMemoryStore struct {
	users    map[string]domain.User
	metadata []store.AdminUserMetadata
}

func (m adminMemoryStore) GetUserByID(_ context.Context, id string) (domain.User, error) {
	user, ok := m.users[id]
	if !ok {
		return domain.User{}, store.ErrNotFound
	}
	return user, nil
}

func (m adminMemoryStore) ListAdminUsers(context.Context, time.Time, int, int, string) ([]store.AdminUserMetadata, bool, int, error) {
	return m.metadata, false, len(m.metadata), nil
}
