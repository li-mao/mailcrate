package libsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

func (t transaction) GetUserForUpdate(ctx context.Context, id string) (domain.User, error) {
	result, err := t.tx.ExecContext(ctx, `UPDATE users SET id = id WHERE id = ?`, id)
	if err != nil {
		return domain.User{}, fmt.Errorf("lock user: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return domain.User{}, fmt.Errorf("read user lock result: %w", err)
	}
	if changed == 0 {
		return domain.User{}, store.ErrNotFound
	}
	return scanUser(t.tx.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, created_at
		FROM users WHERE id = ?
	`, id))
}

func (t transaction) GetUncleanedBatch(ctx context.Context, userID string) (*domain.Batch, error) {
	return scanOptionalBatch(t.tx.QueryRowContext(ctx, `
		SELECT id, user_id, kind, created_at, expires_at
		FROM batches
		WHERE user_id = ? AND cleaned_at IS NULL
		ORDER BY created_at DESC LIMIT 1
	`, userID), "get uncleaned batch")
}

func (t transaction) GetActiveBatch(ctx context.Context, userID string, now time.Time) (*domain.Batch, error) {
	return scanOptionalBatch(t.tx.QueryRowContext(ctx, `
		SELECT id, user_id, kind, created_at, expires_at
		FROM batches
		WHERE user_id = ? AND cleaned_at IS NULL AND expires_at > ?
		ORDER BY created_at DESC LIMIT 1
	`, userID, unixNano(now)), "get active batch")
}

func scanOptionalBatch(row rowScanner, operation string) (*domain.Batch, error) {
	var batch domain.Batch
	var createdAt, expiresAt int64
	err := row.Scan(&batch.ID, &batch.UserID, &batch.Kind, &createdAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	batch.CreatedAt = fromUnixNano(createdAt)
	batch.ExpiresAt = fromUnixNano(expiresAt)
	return &batch, nil
}

func (t transaction) InsertBatch(ctx context.Context, batch domain.Batch) error {
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO batches (id, user_id, kind, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)
	`, batch.ID, batch.UserID, batch.Kind, unixNano(batch.CreatedAt), unixNano(batch.ExpiresAt))
	if err != nil {
		return fmt.Errorf("insert batch: %w", err)
	}
	return nil
}

func (t transaction) ExpireBatch(ctx context.Context, batchID string, expiredAt time.Time) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE batches SET expires_at = ? WHERE id = ? AND cleaned_at IS NULL
	`, unixNano(expiredAt), batchID)
	if err != nil {
		return fmt.Errorf("expire batch: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read expire result: %w", err)
	}
	if changed == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t transaction) InsertMailbox(ctx context.Context, mailbox domain.Mailbox) error {
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO mailboxes (
			id, batch_id, local_part, address, password_hash,
			password_plaintext, nickname, created_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, 0), (SELECT expires_at FROM batches WHERE id = ?)))
	`, mailbox.ID, mailbox.BatchID, mailbox.LocalPart, mailbox.Address,
		mailbox.PasswordHash, optionalString(mailbox.PasswordPlaintext), mailbox.Nickname, unixNano(mailbox.CreatedAt),
		unixNano(mailbox.ExpiresAt), mailbox.BatchID)
	if err != nil {
		return fmt.Errorf("insert mailbox: %w", err)
	}
	return nil
}

func (t transaction) ListMailboxes(ctx context.Context, batchID string) ([]domain.Mailbox, error) {
	rows, err := t.tx.QueryContext(ctx, `
		SELECT id, batch_id, local_part, address, password_hash, password_plaintext, nickname, created_at
		FROM mailboxes WHERE batch_id = ? ORDER BY address, id
	`, batchID)
	if err != nil {
		return nil, fmt.Errorf("list mailboxes: %w", err)
	}
	defer rows.Close()
	mailboxes := make([]domain.Mailbox, 0)
	for rows.Next() {
		mailbox, err := scanMailbox(rows)
		if err != nil {
			return nil, err
		}
		mailboxes = append(mailboxes, mailbox)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list mailboxes: %w", err)
	}
	return mailboxes, nil
}

func (t transaction) GetMailboxForUpdate(ctx context.Context, userID, mailboxID string, now time.Time) (domain.Mailbox, error) {
	return scanMailbox(t.tx.QueryRowContext(ctx, `
		SELECT m.id, m.batch_id, m.local_part, m.address, m.password_hash,
		       m.password_plaintext, m.nickname, m.created_at
		FROM mailboxes m
		JOIN batches b ON b.id = m.batch_id
		WHERE m.id = ? AND b.user_id = ? AND b.cleaned_at IS NULL AND b.expires_at > ?
	`, mailboxID, userID, unixNano(now)))
}

func (t transaction) UpdateMailboxPassword(ctx context.Context, mailboxID, passwordHash, passwordPlaintext string) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE mailboxes SET password_hash = ?, password_plaintext = ? WHERE id = ?
	`, passwordHash, passwordPlaintext, mailboxID)
	if err != nil {
		return fmt.Errorf("update mailbox password: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read mailbox password update result: %w", err)
	}
	if changed == 0 {
		return store.ErrNotFound
	}
	return nil
}

// InsertAuditEvent records one security-relevant action. Metadata must not
// contain credentials, plaintext codes, or message content.
func scanMailbox(row rowScanner) (domain.Mailbox, error) {
	var mailbox domain.Mailbox
	var createdAt int64
	err := row.Scan(
		&mailbox.ID, &mailbox.BatchID, &mailbox.LocalPart, &mailbox.Address,
		&mailbox.PasswordHash, &mailbox.PasswordPlaintext, &mailbox.Nickname, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Mailbox{}, store.ErrNotFound
	}
	if err != nil {
		return domain.Mailbox{}, fmt.Errorf("get mailbox: %w", err)
	}
	mailbox.CreatedAt = fromUnixNano(createdAt)
	return mailbox, nil
}

func (t transaction) DeleteBatchData(ctx context.Context, batchID string) error {
	_, err := t.tx.ExecContext(ctx, `DELETE FROM batches WHERE id = ?`, batchID)
	if err != nil {
		return fmt.Errorf("delete batch data: %w", err)
	}
	return nil
}

func (t transaction) UpdateBatchExpiry(ctx context.Context, batchID string, expiresAt time.Time) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE batches SET expires_at = ? WHERE id = ? AND cleaned_at IS NULL
	`, unixNano(expiresAt), batchID)
	if err != nil {
		return fmt.Errorf("update batch expiry: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read update batch expiry result: %w", err)
	}
	if changed == 0 {
		return store.ErrNotFound
	}
	return nil
}

func canonicalTargetDate(value *string) bool {
	if value == nil {
		return false
	}
	parsed, err := time.Parse("2006-01-02", *value)
	return err == nil && parsed.Format("2006-01-02") == *value
}
