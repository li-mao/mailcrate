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

func (t transaction) ConsumeUnitCodes(ctx context.Context, hashes [][]byte, userID string, now time.Time) ([]domain.ActivationCode, error) {
	return t.ConsumeCodes(ctx, hashes, domain.ActivationCodeUnit, userID, now)
}

// maxCodesPerConsumption bounds one redemption request. The unit-day model
// allows up to (99 mailbox + 2 sending) units over 30 days, so the legacy
// 100-code cap would reject valid redemptions.
const maxCodesPerConsumption = 4000

// ConsumeCodes redeems every requested code and returns them in input order.
// A savepoint keeps the operation atomic even when its caller handles a
// rejection and continues the surrounding transaction.
func (t transaction) ConsumeCodes(ctx context.Context, hashes [][]byte, kind domain.ActivationCodeKind, userID string, now time.Time) ([]domain.ActivationCode, error) {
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
	args := make([]any, 0, len(hashes)+4)
	args = append(args, userID, unixNano(now))
	for _, hash := range hashes {
		args = append(args, hash)
	}
	args = append(args, kind, unixNano(now))
	result, err := t.tx.ExecContext(ctx, `
		UPDATE activation_codes
		SET redeemed_by_user_id = ?, redeemed_at = ?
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

// InsertUnitRedemption records one consumed unit code for a redemption group.
// The row's window and units describe the rented capacity; every code of one
// redemption action shares the same group and window.
func (t transaction) InsertUnitRedemption(ctx context.Context, redemption domain.UnitRedemption) error {
	if redemption.RedemptionGroup == "" || redemption.Units < 1 ||
		redemption.StartDate == nil || redemption.EndDate == nil ||
		!canonicalTargetDate(redemption.StartDate) || !canonicalTargetDate(redemption.EndDate) {
		return store.ErrConflict
	}
	targetDate := optionalString(redemption.StartDate)
	if redemption.Purpose == domain.UnitPurposeMailbox {
		targetDate = nil
	}
	result, err := t.tx.ExecContext(ctx, `
		INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, target_date, redemption_group, start_date, end_date, units, redeemed_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		FROM activation_codes
		WHERE id = ? AND kind = 'unit' AND redeemed_by_user_id = ? AND redeemed_at IS NOT NULL
	`, redemption.CodeID, redemption.UserID, redemption.BatchID, redemption.Purpose,
		targetDate, redemption.RedemptionGroup, *redemption.StartDate, *redemption.EndDate,
		redemption.Units, unixNano(redemption.RedeemedAt),
		redemption.CodeID, redemption.UserID)
	if err != nil {
		return fmt.Errorf("insert unit redemption: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read insert unit redemption result: %w", err)
	}
	if changed != 1 {
		return store.ErrNotFound
	}
	return nil
}

func (t transaction) ListRedemptions(ctx context.Context, batchID string) ([]domain.UnitRedemption, error) {
	rows, err := t.tx.QueryContext(ctx, `
		SELECT code_id, user_id, batch_id, purpose, redemption_group, start_date, end_date, units, redeemed_at
		FROM unit_redemptions WHERE batch_id = ? ORDER BY redeemed_at, code_id
	`, batchID)
	if err != nil {
		return nil, fmt.Errorf("list unit redemptions: %w", err)
	}
	defer rows.Close()
	return scanUnitRedemptions(rows)
}

// ListRedemptions returns the unit-code redemptions of one batch outside a
// transaction, used by read-only quota lookups on the SMTP delivery path.
func (s *Store) ListRedemptions(ctx context.Context, batchID string) ([]domain.UnitRedemption, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT code_id, user_id, batch_id, purpose, redemption_group, start_date, end_date, units, redeemed_at
		FROM unit_redemptions WHERE batch_id = ? ORDER BY redeemed_at, code_id
	`, batchID)
	if err != nil {
		return nil, fmt.Errorf("list unit redemptions: %w", err)
	}
	defer rows.Close()
	return scanUnitRedemptions(rows)
}

func scanUnitRedemptions(rows *sql.Rows) ([]domain.UnitRedemption, error) {
	redemptions := make([]domain.UnitRedemption, 0)
	for rows.Next() {
		var redemption domain.UnitRedemption
		var startDate, endDate string
		var redeemedAt int64
		if err := rows.Scan(&redemption.CodeID, &redemption.UserID, &redemption.BatchID,
			&redemption.Purpose, &redemption.RedemptionGroup, &startDate, &endDate,
			&redemption.Units, &redeemedAt); err != nil {
			return nil, fmt.Errorf("scan unit redemption: %w", err)
		}
		redemption.StartDate = &startDate
		redemption.EndDate = &endDate
		redemption.RedeemedAt = fromUnixNano(redeemedAt)
		redemptions = append(redemptions, redemption)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate unit redemptions: %w", err)
	}
	return redemptions, nil
}

func optionalTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return unixNano(*value)
}

// foreignKeyConnector initializes every newly opened physical connection.
// Turso's driver exposes a database/sql driver.Connector, so this wrapper is
// the connection hook that makes the SQLite PRAGMA connection-scoped rather
// than relying on one pooled connection remaining alive.
