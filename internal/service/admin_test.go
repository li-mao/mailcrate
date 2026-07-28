package service

import (
	"context"
	"errors"
	"testing"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
)

func TestAdminListUsersRequiresAdministratorAndMapsQuotaLimits(t *testing.T) {
	repository := adminMemoryStore{
		users: map[string]domain.User{
			"admin-1": {ID: "admin-1", Role: domain.RoleAdmin},
			"user-1":  {ID: "user-1", Role: domain.RoleUser},
		},
		metadata: []store.AdminUserMetadata{{
			ID: "user-1", Username: "user", Role: domain.RoleUser,
			Batch: &store.AdminBatchMetadata{Kind: domain.BatchFormal, ExtensionCount: 1},
		}},
	}
	service, err := NewAdminService(repository)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ListUsers(context.Background(), "user-1"); !errors.Is(err, ErrAdminForbidden) {
		t.Fatalf("user list error = %v, want ErrAdminForbidden", err)
	}
	users, err := service.ListUsers(context.Background(), "admin-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 || users[0].Batch == nil {
		t.Fatalf("users = %#v", users)
	}
	if quota := users[0].Batch.Quota; quota.MailboxHourlyLimit != 15 || quota.BatchLifetimeLimit != 0 || quota.BatchDailyLimit != 100 {
		t.Fatalf("formal quota = %#v", quota)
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

func (m adminMemoryStore) ListAdminUsers(context.Context) ([]store.AdminUserMetadata, error) {
	return m.metadata, nil
}
