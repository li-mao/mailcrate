package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
)

var ErrAdminForbidden = errors.New("administrator access required")

type AdminStore interface {
	GetUserByID(context.Context, string) (domain.User, error)
	ListAdminUsers(context.Context) ([]store.AdminUserMetadata, error)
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
	SendingDays     int `json:"sending_days"`
	SendingLayers   int `json:"sending_layers"`
}

type AdminUserView struct {
	ID        string          `json:"id"`
	Username  string          `json:"username"`
	Role      domain.Role     `json:"role"`
	CreatedAt time.Time       `json:"created_at"`
	Batch     *AdminBatchView `json:"batch"`
}

type AdminService struct {
	store AdminStore
}

func NewAdminService(repository AdminStore) (*AdminService, error) {
	if repository == nil {
		return nil, fmt.Errorf("admin service dependencies are required")
	}
	return &AdminService{store: repository}, nil
}

func (s *AdminService) ListUsers(ctx context.Context, actorID string) ([]AdminUserView, error) {
	actor, err := s.store.GetUserByID(ctx, actorID)
	if err != nil {
		return nil, fmt.Errorf("find admin actor: %w", err)
	}
	if actor.Role != domain.RoleAdmin {
		return nil, ErrAdminForbidden
	}
	metadata, err := s.store.ListAdminUsers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list admin users: %w", err)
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
				MailboxCount: user.Batch.MailboxCount, Quota: quotaFor(user.Batch.Kind),
			}
			if user.Batch.Kind == domain.BatchFormal {
				batchView.Capacity = &AdminCapacityView{
					MailboxUnits: user.Batch.MailboxUnits, MaxMailboxUnits: maxMailboxUnits,
					SendingDays: user.Batch.SendingDays, SendingLayers: user.Batch.SendingLayers,
				}
			}
			result[index].Batch = batchView
		}
	}
	return result, nil
}
