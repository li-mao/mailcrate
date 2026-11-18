package libsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

// GetUserByUsername 通过 SQLite 大小写不敏感的用户名索引查找账号。调用方
// 在此边界前同样应规范化用户名。
func (s *Store) GetUserByUsername(ctx context.Context, username string) (domain.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, created_at
		FROM users WHERE username = ?
	`, username))
}

// GetUserByID 查找与已认证会话关联的账号。
func (s *Store) GetUserByID(ctx context.Context, id string) (domain.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, created_at
		FROM users WHERE id = ?
	`, id))
}

// CreateUserIfAbsent 按规范化用户名原子地创建 bootstrap 账号。发生冲突时
// 返回现有账号且不做任何修改。
func (s *Store) CreateUserIfAbsent(ctx context.Context, user domain.User) (domain.User, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.User{}, false, fmt.Errorf("begin bootstrap user transaction: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, username, password_hash, role, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(username) DO NOTHING
	`, user.ID, user.Username, user.PasswordHash, user.Role, unixNano(user.CreatedAt))
	if err != nil {
		return domain.User{}, false, fmt.Errorf("create bootstrap user: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return domain.User{}, false, fmt.Errorf("read bootstrap insert result: %w", err)
	}
	persisted, err := scanUser(tx.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, created_at
		FROM users WHERE username = ?
	`, user.Username))
	if err != nil {
		return domain.User{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return domain.User{}, false, fmt.Errorf("commit bootstrap user: %w", err)
	}
	return persisted, rows == 1, nil
}

// GetUserByExternalIdentity 解析与联邦身份（如 GitHub 账号）绑定的账号。
func (s *Store) GetUserByExternalIdentity(ctx context.Context, provider, subject string) (domain.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.password_hash, u.role, u.created_at
		FROM external_identities e
		JOIN users u ON u.id = e.user_id
		WHERE e.provider = ? AND e.provider_subject = ?
	`, provider, subject))
}

// LinkExternalIdentity 原子地创建建议账号与身份绑定，然后返回身份实际解析
// 到的账号。所有插入均为冲突幂等，因此同一 GitHub 账号的并发调用最终收敛
// 到同一用户；最终读取跟随身份而非建议用户名。
func (s *Store) LinkExternalIdentity(ctx context.Context, provider, subject string, user domain.User) (domain.User, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.User{}, fmt.Errorf("begin external identity transaction: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, username, password_hash, role, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(username) DO NOTHING
	`, user.ID, user.Username, user.PasswordHash, user.Role, unixNano(user.CreatedAt)); err != nil {
		return domain.User{}, fmt.Errorf("create external identity user: %w", err)
	}
	var resolvedUserID string
	if err := tx.QueryRowContext(ctx, `
		SELECT id FROM users WHERE username = ?
	`, user.Username).Scan(&resolvedUserID); err != nil {
		return domain.User{}, fmt.Errorf("resolve external identity user: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO external_identities (id, user_id, provider, provider_subject, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(provider, provider_subject) DO NOTHING
	`, uuid.NewString(), resolvedUserID, provider, subject, unixNano(user.CreatedAt)); err != nil {
		return domain.User{}, fmt.Errorf("link external identity: %w", err)
	}
	persisted, err := scanUser(tx.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.password_hash, u.role, u.created_at
		FROM external_identities e
		JOIN users u ON u.id = e.user_id
		WHERE e.provider = ? AND e.provider_subject = ?
	`, provider, subject))
	if err != nil {
		return domain.User{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.User{}, fmt.Errorf("commit external identity: %w", err)
	}
	return persisted, nil
}

// ListAdminUsers 仅返回账号与当前批次的运行时元数据。
func (s *Store) ListAdminUsers(ctx context.Context, now time.Time, limit, offset int, query string) ([]store.AdminUserMetadata, bool, int, error) {
	if limit < 1 {
		limit = 1
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM users WHERE ? = '' OR instr(lower(username), lower(?)) > 0
	`, query, query).Scan(&total); err != nil {
		return nil, false, 0, fmt.Errorf("count admin users: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT u.id, u.username, u.role, u.created_at,
		       b.id,
		       b.kind, b.custom, b.mailbox_units, b.sending_units, b.created_at, b.expires_at,
		       COALESCE((SELECT COUNT(*) FROM mailboxes m WHERE m.batch_id = b.id), 0)
		FROM users u
		LEFT JOIN batches b ON b.id = (
			SELECT candidate.id FROM batches candidate
			WHERE candidate.user_id = u.id AND candidate.cleaned_at IS NULL
			ORDER BY candidate.created_at DESC LIMIT 1
		)
		WHERE ? = '' OR instr(lower(u.username), lower(?)) > 0
		ORDER BY u.id
		LIMIT ? OFFSET ?
	`, query, query, limit+1, offset)
	if err != nil {
		return nil, false, 0, fmt.Errorf("list admin users: %w", err)
	}
	defer rows.Close()
	result := make([]store.AdminUserMetadata, 0)
	for rows.Next() {
		var metadata store.AdminUserMetadata
		var userCreatedAt int64
		var batchID sql.NullString
		var kind sql.NullString
		var custom sql.NullInt64
		var mailboxUnits, sendingUnits sql.NullInt64
		var batchCreatedAt, expiresAt sql.NullInt64
		var mailboxCount int
		if err := rows.Scan(
			&metadata.ID, &metadata.Username, &metadata.Role, &userCreatedAt,
			&batchID, &kind, &custom, &mailboxUnits, &sendingUnits, &batchCreatedAt, &expiresAt,
			&mailboxCount,
		); err != nil {
			rows.Close()
			return nil, false, 0, fmt.Errorf("scan admin user: %w", err)
		}
		metadata.CreatedAt = fromUnixNano(userCreatedAt)
		if kind.Valid {
			batchKind := domain.BatchKind(kind.String)
			if custom.Int64 == 1 {
				batchKind = domain.BatchCustom
			}
			metadata.Batch = &store.AdminBatchMetadata{
				ID: batchID.String, Kind: batchKind,
				CreatedAt: fromUnixNano(batchCreatedAt.Int64), ExpiresAt: fromUnixNano(expiresAt.Int64),
				MailboxCount: mailboxCount, MailboxUnits: int(mailboxUnits.Int64), SendingUnits: int(sendingUnits.Int64),
			}
		}
		result = append(result, metadata)
	}
	if err := rows.Err(); err != nil {
		return nil, false, 0, fmt.Errorf("list admin users: %w", err)
	}
	hasMore := len(result) > limit
	if hasMore {
		result = result[:limit]
	}
	return result, hasMore, total, nil
}

func optionalString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

// DatabaseStats 统计各主表的行数，并在 SQLite page pragma 可用时报告
// 数据库物理大小。
func (s *Store) DatabaseStats(ctx context.Context) (store.DatabaseStats, error) {
	var stats store.DatabaseStats
	var pageCount, pageSize int64
	counts := []struct {
		query string
		dest  *int64
	}{
		{`SELECT COUNT(*) FROM users`, &stats.Users},
		{`SELECT COUNT(*) FROM users WHERE role = 'admin'`, &stats.Admins},
		{`SELECT COUNT(*) FROM batches`, &stats.Batches},
		{`SELECT COUNT(*) FROM batches WHERE kind = 'formal' AND custom = 0`, &stats.FormalBatches},
		{`SELECT COUNT(*) FROM batches WHERE kind = 'trial'`, &stats.TrialBatches},
		{`SELECT COUNT(*) FROM batches WHERE custom = 1`, &stats.CustomBatches},
		{`SELECT COUNT(*) FROM mailboxes`, &stats.Mailboxes},
		{`SELECT COUNT(*) FROM messages`, &stats.Messages},
		{`SELECT COUNT(*) FROM activation_codes`, &stats.ActivationCodes},
		{`SELECT COUNT(*) FROM activation_codes WHERE redeemed_at IS NOT NULL`, &stats.RedeemedCodes},
		{`SELECT COUNT(*) FROM audit_events`, &stats.AuditEvents},
	}
	for _, entry := range counts {
		if err := s.db.QueryRowContext(ctx, entry.query).Scan(entry.dest); err != nil {
			return store.DatabaseStats{}, fmt.Errorf("count database stats: %w", err)
		}
	}
	if err := s.db.QueryRowContext(ctx, `SELECT page_count, page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&pageCount, &pageSize); err == nil {
		stats.SizeBytes = pageCount * pageSize
	}
	pool := s.db.Stats()
	stats.MaxOpenConnections = int64(pool.MaxOpenConnections)
	stats.OpenConnections = int64(pool.OpenConnections)
	stats.InUseConnections = int64(pool.InUse)
	stats.IdleConnections = int64(pool.Idle)
	stats.WaitCount = pool.WaitCount
	stats.WaitDurationMS = pool.WaitDuration.Milliseconds()
	return stats, nil
}

// SetTOTPSecret 新增或更新用户的 TOTP 绑定。
func (s *Store) SetTOTPSecret(ctx context.Context, userID, secret string, confirmed bool, createdAt time.Time) error {
	confirmedValue := 0
	if confirmed {
		confirmedValue = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_totp (user_id, secret, confirmed, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			secret = excluded.secret,
			confirmed = excluded.confirmed,
			created_at = excluded.created_at
	`, userID, secret, confirmedValue, unixNano(createdAt))
	if err != nil {
		return fmt.Errorf("set totp secret: %w", err)
	}
	return nil
}

// GetTOTPSecret 返回用户的绑定与确认状态。
func (s *Store) GetTOTPSecret(ctx context.Context, userID string) (string, bool, error) {
	var secret string
	var confirmed int
	err := s.db.QueryRowContext(ctx, `
		SELECT secret, confirmed FROM user_totp WHERE user_id = ?
	`, userID).Scan(&secret, &confirmed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, store.ErrNotFound
	}
	if err != nil {
		return "", false, fmt.Errorf("get totp secret: %w", err)
	}
	return secret, confirmed == 1, nil
}

// DeleteTOTPSecret 关闭用户的双因素认证。
func (s *Store) DeleteTOTPSecret(ctx context.Context, userID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_totp WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete totp secret: %w", err)
	}
	return nil
}
