package libsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/shanghai"
	"github.com/limao/mailcrate/internal/store"
)

func (s *Store) GetUserByUsername(ctx context.Context, username string) (domain.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, created_at
		FROM users WHERE username = ?
	`, username))
}

// GetUserByID finds the account associated with an authenticated session.
func (s *Store) GetUserByID(ctx context.Context, id string) (domain.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, created_at
		FROM users WHERE id = ?
	`, id))
}

// CreateUserIfAbsent atomically creates a bootstrap account by normalized
// username. A conflict returns the existing account without changing it.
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

// GetUserByExternalIdentity resolves the account linked to a federated
// identity such as a GitHub account.
func (s *Store) GetUserByExternalIdentity(ctx context.Context, provider, subject string) (domain.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.password_hash, u.role, u.created_at
		FROM external_identities e
		JOIN users u ON u.id = e.user_id
		WHERE e.provider = ? AND e.provider_subject = ?
	`, provider, subject))
}

// LinkExternalIdentity atomically creates the suggested account and the
// identity binding, then returns whichever account the identity resolves to.
// Every insert is conflict-idempotent, so concurrent callers for the same
// GitHub account converge on one user; the final read follows the identity,
// never the suggested username.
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

// ListAdminUsers returns only account and current batch runtime metadata.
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
		       b.kind, b.created_at, b.expires_at,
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
		var batchCreatedAt, expiresAt sql.NullInt64
		var mailboxCount int
		if err := rows.Scan(
			&metadata.ID, &metadata.Username, &metadata.Role, &userCreatedAt,
			&batchID, &kind, &batchCreatedAt, &expiresAt,
			&mailboxCount,
		); err != nil {
			rows.Close()
			return nil, false, 0, fmt.Errorf("scan admin user: %w", err)
		}
		metadata.CreatedAt = fromUnixNano(userCreatedAt)
		if kind.Valid {
			metadata.Batch = &store.AdminBatchMetadata{
				ID: batchID.String, Kind: domain.BatchKind(kind.String),
				CreatedAt: fromUnixNano(batchCreatedAt.Int64), ExpiresAt: fromUnixNano(expiresAt.Int64),
				MailboxCount: mailboxCount,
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
	today := shanghai.Date(now)
	if err := s.WithTx(ctx, func(tx store.Tx) error {
		for index := range result {
			batch := result[index].Batch
			if batch == nil {
				continue
			}
			redemptions, err := tx.ListRedemptions(ctx, batch.ID)
			if err != nil {
				return err
			}
			batch.MailboxUnits = 1 + activeUnits(redemptions, today, domain.UnitPurposeMailbox)
			batch.SendingUnits = activeUnits(redemptions, today, domain.UnitPurposeSending)
		}
		return nil
	}); err != nil {
		return nil, false, 0, fmt.Errorf("list admin batch capacity: %w", err)
	}
	return result, hasMore, total, nil
}

func optionalString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

// DatabaseStats counts rows across the main tables and reports the physical
// database size when the SQLite page pragmas are available.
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
		{`SELECT COUNT(*) FROM batches WHERE kind = 'formal'`, &stats.FormalBatches},
		{`SELECT COUNT(*) FROM batches WHERE kind = 'trial'`, &stats.TrialBatches},
		{`SELECT COUNT(*) FROM mailboxes`, &stats.Mailboxes},
		{`SELECT COUNT(*) FROM messages`, &stats.Messages},
		{`SELECT COUNT(*) FROM activation_codes`, &stats.ActivationCodes},
		{`SELECT COUNT(*) FROM activation_codes WHERE redeemed_at IS NOT NULL`, &stats.RedeemedCodes},
		{`SELECT COUNT(*) FROM unit_redemptions`, &stats.UnitRedemptions},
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
	return stats, nil
}

// SetTOTPSecret upserts the TOTP enrollment for a user.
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

// GetTOTPSecret returns the enrollment and confirmation state of a user.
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

// DeleteTOTPSecret disables two-factor authentication for a user.
func (s *Store) DeleteTOTPSecret(ctx context.Context, userID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_totp WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete totp secret: %w", err)
	}
	return nil
}
