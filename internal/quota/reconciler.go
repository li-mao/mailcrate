// Package quota 独立负责 Redis 配额计数器的周期对账，不参与 SMTP/IMAP
// 发信路径或批次业务。
package quota

import (
	"context"
	"fmt"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/shanghai"
)

// Target 是一次对账所需的批次状态与数据库实际用量。
type Target struct {
	BatchID   string
	Kind      domain.BatchKind
	ExpiresAt time.Time
	// Lifetime 与 Day 都是 INBOX 副本数：前者是整个批次，后者是当前上海日。
	Lifetime int
	Day      int
}

// Repair 描述一次只降不升的计数器修复。
type Repair struct {
	Key      string
	Expected int64
	TTL      time.Duration
}

// Store 在一次查询中返回所有有效批次的配额状态。
type Store interface {
	ListQuotaTargets(context.Context, time.Time, time.Time) ([]Target, error)
}

// Repairer 在一次调用中完成所有计数器的修复。
type Repairer interface {
	RepairQuotas(context.Context, []Repair) error
}

// Reconciler 把数据库实际用量同步到 Redis 配额计数器。
type Reconciler struct {
	store    Store
	repairer Repairer
	now      func() time.Time
}

// NewReconciler 构造独立的配额对账器。now 为空时使用 time.Now。
func NewReconciler(store Store, repairer Repairer, now func() time.Time) (*Reconciler, error) {
	if store == nil || repairer == nil {
		return nil, fmt.Errorf("quota reconciler dependencies are required")
	}
	if now == nil {
		now = time.Now
	}
	return &Reconciler{store: store, repairer: repairer, now: now}, nil
}

// ReconcileQuota 查询一次全部有效批次，再一次性修复所有 Redis 计数器。
// 修复永远只降低计数，不会提高实际用量。
func (r *Reconciler) ReconcileQuota(ctx context.Context) error {
	now := r.now().UTC()
	dayStart := shanghai.DayStart(now)
	targets, err := r.store.ListQuotaTargets(ctx, now, dayStart)
	if err != nil {
		return fmt.Errorf("list quota targets: %w", err)
	}
	dayLabel := shanghai.Date(now)
	repairs := make([]Repair, 0, len(targets))
	for _, target := range targets {
		switch target.Kind {
		case domain.BatchTrial:
			ttl := target.ExpiresAt.Sub(now)
			if ttl <= 0 {
				continue
			}
			repairs = append(repairs, Repair{
				Key:      fmt.Sprintf("quota:batch:%s:lifetime", target.BatchID),
				Expected: int64(target.Lifetime),
				TTL:      ttl,
			})
		case domain.BatchFormal:
			ttl := dayStart.AddDate(0, 0, 1).Sub(now)
			if ttl <= 0 {
				continue
			}
			repairs = append(repairs, Repair{
				Key:      fmt.Sprintf("quota:batch:%s:day:%s", target.BatchID, dayLabel),
				Expected: int64(target.Day),
				TTL:      ttl,
			})
		}
	}
	if len(repairs) == 0 {
		return nil
	}
	if err := r.repairer.RepairQuotas(ctx, repairs); err != nil {
		return fmt.Errorf("repair quota counters: %w", err)
	}
	return nil
}
