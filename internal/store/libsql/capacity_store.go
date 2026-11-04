package libsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

func (t transaction) InsertActivationCode(ctx context.Context, code domain.ActivationCode) error {
	var expiresAt any
	if code.ExpiresAt != nil {
		expiresAt = unixNano(*code.ExpiresAt)
	}
	_, err := t.tx.ExecContext(ctx, `
		INSERT INTO activation_codes (
			id, code_hash, kind, disabled, created_at, expires_at,
			redeemed_by_user_id, redeemed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, code.ID, code.CodeHash, code.Kind, code.Disabled, unixNano(code.CreatedAt), expiresAt,
		optionalString(code.RedeemedByUserID), optionalTime(code.RedeemedAt))
	if err != nil {
		return fmt.Errorf("insert activation code: %w", err)
	}
	return nil
}

func (t transaction) DisableActivationCode(ctx context.Context, codeID string) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE activation_codes SET disabled = 1
		WHERE id = ? AND disabled = 0 AND redeemed_at IS NULL
	`, codeID)
	if err != nil {
		return fmt.Errorf("disable activation code: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read activation code disable result: %w", err)
	}
	if changed == 1 {
		return nil
	}

	var disabled bool
	var redeemedAt sql.NullInt64
	err = t.tx.QueryRowContext(ctx, `
		SELECT disabled, redeemed_at FROM activation_codes WHERE id = ?
	`, codeID).Scan(&disabled, &redeemedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read activation code state: %w", err)
	}
	if disabled || redeemedAt.Valid {
		return store.ErrConflict
	}
	return fmt.Errorf("disable activation code changed no rows")
}

func (t transaction) ConsumeUnitCodes(ctx context.Context, hashes [][]byte, userID, batchID string, now time.Time) ([]domain.ActivationCode, error) {
	return t.ConsumeCodes(ctx, hashes, domain.ActivationCodeUnit, userID, batchID, now)
}

// maxCodesPerConsumption 限制单次兑换请求的码数。自定义版单次最多
// 99 × 2 × 30 = 5,940 个码。
const maxCodesPerConsumption = 6000

// ConsumeCodes 兑换请求中的所有码并按输入顺序返回。即使调用方处理拒绝后
// 继续外层事务，savepoint 也能保证操作原子性。
func (t transaction) ConsumeCodes(ctx context.Context, hashes [][]byte, kind domain.ActivationCodeKind, userID, batchID string, now time.Time) ([]domain.ActivationCode, error) {
	if len(hashes) == 0 || len(hashes) > maxCodesPerConsumption {
		return nil, store.ErrConflict
	}
	seen := make(map[string]struct{}, len(hashes))
	for _, hash := range hashes {
		key := string(hash)
		if _, duplicate := seen[key]; duplicate {
			return nil, store.ErrConflict
		}
		seen[key] = struct{}{}
	}
	if _, err := t.tx.ExecContext(ctx, `SAVEPOINT consume_codes`); err != nil {
		return nil, fmt.Errorf("begin consume activation codes savepoint: %w", err)
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(hashes)), ",")
	args := make([]any, 0, len(hashes)+5)
	args = append(args, userID, unixNano(now), batchID)
	for _, hash := range hashes {
		args = append(args, hash)
	}
	args = append(args, kind, unixNano(now))
	result, err := t.tx.ExecContext(ctx, `
		UPDATE activation_codes
		SET redeemed_by_user_id = ?, redeemed_at = ?, redeemed_batch_id = NULLIF(?, '')
		WHERE code_hash IN (`+placeholders+`) AND kind = ? AND disabled = 0 AND redeemed_at IS NULL
		  AND (expires_at IS NULL OR expires_at > ?)
	`, args...)
	if err != nil {
		return nil, t.rollbackConsumeCodes(ctx, fmt.Errorf("consume activation codes: %w", err))
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return nil, t.rollbackConsumeCodes(ctx, fmt.Errorf("read activation result: %w", err))
	}
	if changed != int64(len(hashes)) {
		return nil, t.rollbackConsumeCodes(ctx, store.ErrNotFound)
	}

	codes := make([]domain.ActivationCode, 0, len(hashes))
	for _, hash := range hashes {
		var code domain.ActivationCode
		var createdAt int64
		var expiresAt sql.NullInt64
		var redeemedAt int64
		if err := t.tx.QueryRowContext(ctx, `
			SELECT id, code_hash, kind, disabled, created_at, expires_at, redeemed_at
			FROM activation_codes
			WHERE code_hash = ? AND kind = ? AND redeemed_by_user_id = ? AND redeemed_at = ?
		`, hash, kind, userID, unixNano(now)).Scan(
			&code.ID, &code.CodeHash, &code.Kind, &code.Disabled, &createdAt,
			&expiresAt, &redeemedAt,
		); err != nil {
			return nil, t.rollbackConsumeCodes(ctx, fmt.Errorf("read consumed activation code: %w", err))
		}
		code.CreatedAt = fromUnixNano(createdAt)
		if expiresAt.Valid {
			value := fromUnixNano(expiresAt.Int64)
			code.ExpiresAt = &value
		}
		redeemedBy := userID
		code.RedeemedByUserID = &redeemedBy
		redeemedAtValue := fromUnixNano(redeemedAt)
		code.RedeemedAt = &redeemedAtValue
		codes = append(codes, code)
	}
	if _, err := t.tx.ExecContext(ctx, `RELEASE SAVEPOINT consume_codes`); err != nil {
		return nil, t.rollbackConsumeCodes(ctx, fmt.Errorf("release consume activation codes savepoint: %w", err))
	}
	return codes, nil
}

func (t transaction) rollbackConsumeCodes(ctx context.Context, cause error) error {
	var rollbackErr error
	if _, err := t.tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT consume_codes`); err != nil {
		rollbackErr = fmt.Errorf("rollback consume activation codes savepoint: %w", err)
	}
	var releaseErr error
	if _, err := t.tx.ExecContext(ctx, `RELEASE SAVEPOINT consume_codes`); err != nil {
		releaseErr = fmt.Errorf("release consume activation codes savepoint after rollback: %w", err)
	}
	return errors.Join(cause, rollbackErr, releaseErr)
}

func optionalTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return unixNano(*value)
}
