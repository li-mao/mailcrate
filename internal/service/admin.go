package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

var ErrAdminForbidden = errors.New("administrator access required")

type AdminStore interface {
	GetUserByID(context.Context, string) (domain.User, error)
	ListAdminUsers(context.Context, time.Time, int, int, string) ([]store.AdminUserMetadata, bool, int, error)
}

type AdminBatchView struct {
	Kind         domain.BatchKind   `json:"kind"`
	CreatedAt    time.Time          `json:"created_at"`
	ExpiresAt    time.Time          `json:"expires_at"`
	MailboxCount int                `json:"mailbox_count"`
	Quota        QuotaSummary       `json:"quota"`
	Capacity     *AdminCapacityView `json:"capacity,omitempty"`
}

type AdminCapacityView struct {
	MailboxUnits    int `json:"mailbox_units"`
	MaxMailboxUnits int `json:"max_mailbox_units"`
	SendingUnits    int `json:"sending_units"`
}

type AdminUserView struct {
	ID        string          `json:"id"`
	Username  string          `json:"username"`
	Role      domain.Role     `json:"role"`
	CreatedAt time.Time       `json:"created_at"`
	Batch     *AdminBatchView `json:"batch"`
}

type AdminService struct {
	store  AdminStore
	clock  clock.Clock
	policy domain.QuotaPolicy
}

func NewAdminService(repository AdminStore, timeSource clock.Clock, policies ...domain.QuotaPolicy) (*AdminService, error) {
	if repository == nil || timeSource == nil {
		return nil, fmt.Errorf("admin service dependencies are required")
	}
	if len(policies) > 1 {
		return nil, fmt.Errorf("admin service accepts at most one quota policy")
	}
	policy := domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 2}
	if len(policies) == 1 {
		policy = policies[0]
	}
	if policy.MailboxHourlyBase <= 0 {
		policy.MailboxHourlyBase = 15
	}
	if policy.MailboxDailyUnitBase <= 0 {
		policy.MailboxDailyUnitBase = 100
	}
	if policy.MaxSendingMultiplier < 1 || policy.MaxSendingMultiplier > 2 {
		policy.MaxSendingMultiplier = 2
	}
	return &AdminService{store: repository, clock: timeSource, policy: policy}, nil
}

func (s *AdminService) ListUsers(ctx context.Context, actorID string, limit, offset int, query string) ([]AdminUserView, bool, int, error) {
	actor, err := s.store.GetUserByID(ctx, actorID)
	if err != nil {
		return nil, false, 0, fmt.Errorf("find admin actor: %w", err)
	}
	if actor.Role != domain.RoleAdmin {
		return nil, false, 0, ErrAdminForbidden
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	metadata, hasMore, total, err := s.store.ListAdminUsers(ctx, s.clock.Now().UTC(), limit, offset, query)
	if err != nil {
		return nil, false, 0, fmt.Errorf("list admin users: %w", err)
	}
	result := make([]AdminUserView, len(metadata))
	for index, user := range metadata {
		result[index] = AdminUserView{
			ID: user.ID, Username: user.Username, Role: user.Role,
			CreatedAt: user.CreatedAt.UTC(),
		}
		if user.Batch != nil {
			batchView := &AdminBatchView{
				Kind: user.Batch.Kind, CreatedAt: user.Batch.CreatedAt.UTC(), ExpiresAt: user.Batch.ExpiresAt.UTC(),
				MailboxCount: user.Batch.MailboxCount,
				Quota:        quotaSummary(user.Batch.Kind, user.Batch.MailboxUnits, user.Batch.SendingUnits, s.policy),
			}
			if user.Batch.Kind == domain.BatchFormal || user.Batch.Kind == domain.BatchCustom {
				batchView.Capacity = &AdminCapacityView{
					MailboxUnits: user.Batch.MailboxUnits, MaxMailboxUnits: maxMailboxUnits,
					SendingUnits: user.Batch.SendingUnits,
				}
			}
			result[index].Batch = batchView
		}
	}
	return result, hasMore, total, nil
}
