package libsql

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

// InsertAuditEvent 记录一条安全相关动作。元数据不得包含凭据、明文码或
// 消息内容。
func (s *Store) InsertAuditEvent(ctx context.Context, event domain.AuditEvent) error {
	if event.ID == "" || event.Action == "" || event.SubjectType == "" || event.SubjectID == "" {
		return store.ErrConflict
	}
	metadata := "{}"
	if len(event.Metadata) > 0 {
		encoded, err := json.Marshal(event.Metadata)
		if err != nil {
			return fmt.Errorf("encode audit metadata: %w", err)
		}
		metadata = string(encoded)
	}
	var actor any
	if event.ActorUserID != "" {
		actor = event.ActorUserID
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_events (id, actor_user_id, action, subject_type, subject_id, metadata_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, event.ID, actor, event.Action, event.SubjectType, event.SubjectID, metadata, unixNano(event.CreatedAt)); err != nil {
		return fmt.Errorf("insert audit event: %w", err)
	}
	return nil
}

// ListAuditEvents 返回最近的事件，按时间倒序并支持分页。
func (s *Store) ListAuditEvents(ctx context.Context, limit, offset int) ([]domain.AuditEvent, int, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count audit events: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, COALESCE(actor_user_id, ''), action, subject_type, subject_id, metadata_json, created_at
		FROM audit_events
		ORDER BY created_at DESC, id DESC
		LIMIT ? OFFSET ?
	`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list audit events: %w", err)
	}
	defer rows.Close()
	events := make([]domain.AuditEvent, 0)
	for rows.Next() {
		var event domain.AuditEvent
		var metadata string
		var createdAt int64
		if err := rows.Scan(&event.ID, &event.ActorUserID, &event.Action, &event.SubjectType, &event.SubjectID, &metadata, &createdAt); err != nil {
			return nil, 0, fmt.Errorf("scan audit event: %w", err)
		}
		if metadata != "" && metadata != "{}" {
			_ = json.Unmarshal([]byte(metadata), &event.Metadata)
		}
		event.CreatedAt = fromUnixNano(createdAt)
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate audit events: %w", err)
	}
	return events, total, nil
}

// PruneAuditEvents 删除创建时间早于截止时间的事件，返回删除数量。
func (s *Store) PruneAuditEvents(ctx context.Context, before time.Time) (int, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM audit_events WHERE created_at < ?`, unixNano(before))
	if err != nil {
		return 0, fmt.Errorf("prune audit events: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("read audit prune result: %w", err)
	}
	return int(changed), nil
}
