package service

import (
	"context"
	"fmt"
	"time"

	"github.com/limao/mailcrate/internal/clock"
	"github.com/limao/mailcrate/internal/domain"
)

// AuditStore persists security-relevant control-plane events.
type AuditStore interface {
	InsertAuditEvent(context.Context, domain.AuditEvent) error
	ListAuditEvents(context.Context, int, int) ([]domain.AuditEvent, int, error)
}

// AuditEventView is the non-secret shape exposed to the administrator console.
type AuditEventView struct {
	ID            string            `json:"id"`
	ActorUserID   string            `json:"actor_user_id"`
	ActorUsername string            `json:"actor_username,omitempty"`
	Action        string            `json:"action"`
	SubjectType   string            `json:"subject_type"`
	SubjectID     string            `json:"subject_id"`
	Metadata      map[string]string `json:"metadata,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
}

// AuditService records and queries security events. Metadata must never
// contain credentials, plaintext codes, or message content.
type AuditService struct {
	store AuditStore
	users UserStore
	clock clock.Clock
}

// NewAuditService constructs the audit workflow.
func NewAuditService(store AuditStore, users UserStore, timeSource clock.Clock) (*AuditService, error) {
	if store == nil || users == nil || timeSource == nil {
		return nil, fmt.Errorf("audit dependencies are required")
	}
	return &AuditService{store: store, users: users, clock: timeSource}, nil
}

// Record appends one event. A zero actorID records an anonymous action.
func (s *AuditService) Record(ctx context.Context, actorID, action, subjectType, subjectID string, metadata map[string]string) error {
	id, err := domain.Generate(16)
	if err != nil {
		return fmt.Errorf("generate audit event id: %w", err)
	}
	event := domain.AuditEvent{
		ID: id, ActorUserID: actorID, Action: action,
		SubjectType: subjectType, SubjectID: subjectID,
		Metadata: metadata, CreatedAt: s.clock.Now().UTC(),
	}
	if err := s.store.InsertAuditEvent(ctx, event); err != nil {
		return fmt.Errorf("record audit event: %w", err)
	}
	return nil
}

// List returns the newest events for an administrator with a hasMore flag.
func (s *AuditService) List(ctx context.Context, actorID string, limit, offset int) ([]AuditEventView, bool, int, error) {
	actor, err := s.users.GetUserByID(ctx, actorID)
	if err != nil {
		return nil, false, 0, fmt.Errorf("find audit actor: %w", err)
	}
	if actor.Role != domain.RoleAdmin {
		return nil, false, 0, ErrAdminForbidden
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	events, total, err := s.store.ListAuditEvents(ctx, limit+1, offset)
	if err != nil {
		return nil, false, 0, fmt.Errorf("list audit events: %w", err)
	}
	hasMore := len(events) > limit
	if hasMore {
		events = events[:limit]
	}
	views := make([]AuditEventView, len(events))
	for index, event := range events {
		views[index] = AuditEventView{
			ID: event.ID, ActorUserID: event.ActorUserID, Action: event.Action,
			SubjectType: event.SubjectType, SubjectID: event.SubjectID,
			Metadata: event.Metadata, CreatedAt: event.CreatedAt.UTC(),
		}
		if event.ActorUserID != "" {
			if actor, err := s.users.GetUserByID(ctx, event.ActorUserID); err == nil {
				views[index].ActorUsername = actor.Username
			}
		}
	}
	return views, hasMore, total, nil
}
