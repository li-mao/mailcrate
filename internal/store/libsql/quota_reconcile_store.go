package libsql

import (
	"context"
	"fmt"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/quota"
)

// ListQuotaTargets 用一条聚合查询返回所有有效批次的配额状态。它独立于
// 发信路径，只供配额对账 worker 使用。
func (s *Store) ListQuotaTargets(ctx context.Context, now, dayStart time.Time) ([]quota.Target, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT b.id, b.kind, b.expires_at,
		       COUNT(mm.message_id) AS lifetime,
		       COALESCE(SUM(CASE WHEN m.created_at >= ? THEN 1 ELSE 0 END), 0) AS day
		FROM batches b
		LEFT JOIN mailboxes mb ON mb.batch_id = b.id
		LEFT JOIN mailbox_messages mm ON mm.mailbox_id = mb.id AND mm.folder = 'INBOX'
		LEFT JOIN messages m ON m.id = mm.message_id
		WHERE b.cleaned_at IS NULL AND b.expires_at > ?
		GROUP BY b.id, b.kind, b.expires_at
		ORDER BY b.id
	`, unixNano(dayStart), unixNano(now))
	if err != nil {
		return nil, fmt.Errorf("list quota targets: %w", err)
	}
	defer rows.Close()

	targets := make([]quota.Target, 0)
	for rows.Next() {
		var target quota.Target
		var kind string
		var expiresAt int64
		var lifetime, day int64
		if err := rows.Scan(&target.BatchID, &kind, &expiresAt, &lifetime, &day); err != nil {
			return nil, fmt.Errorf("scan quota target: %w", err)
		}
		target.Kind = domain.BatchKind(kind)
		target.ExpiresAt = fromUnixNano(expiresAt)
		target.Lifetime = int(lifetime)
		target.Day = int(day)
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate quota targets: %w", err)
	}
	return targets, nil
}
