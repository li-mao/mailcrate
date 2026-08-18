package libsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/emersion/go-imap"
	"github.com/google/uuid"
	"github.com/limao/mailcrate/internal/domain"
	mailservice "github.com/limao/mailcrate/internal/mail"
	"github.com/limao/mailcrate/internal/protocol/imapserver"
	"github.com/limao/mailcrate/internal/shanghai"
	"github.com/limao/mailcrate/internal/store"
)

func (s *Store) LookupMailbox(ctx context.Context, address string, now time.Time) (mailservice.Account, error) {
	var account mailservice.Account
	var normalizedAddress string
	err := s.db.QueryRowContext(ctx, `
		SELECT m.id, b.id, m.address, m.password_hash
		FROM mailboxes m
		JOIN batches b ON b.id = m.batch_id
		WHERE lower(m.address) = lower(?) AND b.cleaned_at IS NULL AND b.expires_at > ? AND m.expires_at > ?
	`, address, unixNano(now), unixNano(now)).Scan(&account.MailboxID, &account.BatchID, &normalizedAddress, &account.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return mailservice.Account{}, store.ErrNotFound
	}
	if err != nil {
		return mailservice.Account{}, fmt.Errorf("lookup protocol mailbox: %w", err)
	}
	account.Address = normalizedAddress
	return account, nil
}

// StoreDelivery persists one message and one INBOX copy per recipient in one
// transaction. The protocol service has already applied policy checks; the
// transaction repeats the batch lookup so concurrent expiry cannot leak mail.
func (s *Store) StoreDelivery(ctx context.Context, delivery mailservice.Delivery) error {
	return s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx, ok := tx.(transaction)
		if !ok {
			return errors.New("protocol delivery requires libsql transaction")
		}
		return databaseTx.storeDelivery(ctx, delivery)
	})
}

func (t transaction) storeDelivery(ctx context.Context, delivery mailservice.Delivery) error {
	if len(delivery.Recipients) == 0 {
		return errors.New("protocol delivery has no recipients")
	}
	var senderID string
	var senderBatch string
	if err := t.tx.QueryRowContext(ctx, `
		SELECT m.id, b.id FROM mailboxes m JOIN batches b ON b.id = m.batch_id
		WHERE lower(m.address) = lower(?) AND b.id = ? AND b.cleaned_at IS NULL AND b.expires_at > ?
	`, delivery.Sender, delivery.BatchID, unixNano(delivery.CreatedAt)).Scan(&senderID, &senderBatch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		return fmt.Errorf("validate protocol sender: %w", err)
	}
	messageID := uuid.NewString()
	if _, err := t.tx.ExecContext(ctx, `
		INSERT INTO messages (id, batch_id, sender_address, raw_message, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, messageID, senderBatch, delivery.Sender, delivery.Raw, unixNano(delivery.CreatedAt)); err != nil {
		return fmt.Errorf("insert protocol message: %w", err)
	}
	for _, recipient := range delivery.Recipients {
		var mailboxID string
		if err := t.tx.QueryRowContext(ctx, `
			SELECT m.id FROM mailboxes m JOIN batches b ON b.id = m.batch_id
			WHERE lower(m.address) = lower(?) AND b.id = ? AND b.cleaned_at IS NULL AND b.expires_at > ?
		`, recipient, delivery.BatchID, unixNano(delivery.CreatedAt)).Scan(&mailboxID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return fmt.Errorf("validate protocol recipient: %w", err)
		}
		var uid int64
		if err := t.tx.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(uid), 0) + 1 FROM mailbox_messages WHERE mailbox_id = ? AND folder = 'INBOX'
		`, mailboxID).Scan(&uid); err != nil {
			return fmt.Errorf("allocate protocol message uid: %w", err)
		}
		if _, err := t.tx.ExecContext(ctx, `
			INSERT INTO mailbox_messages (mailbox_id, message_id, folder, uid, internal_date)
			VALUES (?, ?, 'INBOX', ?, ?)
		`, mailboxID, messageID, uid, unixNano(delivery.CreatedAt)); err != nil {
			return fmt.Errorf("insert protocol mailbox message: %w", err)
		}
	}
	return nil
}

func (s *Store) ListMailboxMessages(ctx context.Context, mailboxID, folder string, fields imapserver.MessageFields) ([]imapserver.Message, error) {
	selects := []string{"mm.uid"}
	args := []any{mailboxID, folder}
	var uid uint32
	scan := []any{&uid}
	var flags string
	var internalDate int64
	var size int64
	var raw []byte
	if fields.Flags {
		selects = append(selects, "COALESCE(mm.flags, '')")
		scan = append(scan, &flags)
	}
	if fields.InternalDate {
		selects = append(selects, "mm.internal_date")
		scan = append(scan, &internalDate)
	}
	from := "mailbox_messages mm"
	if fields.Size {
		selects = append(selects, "LENGTH(m.raw_message)")
		scan = append(scan, &size)
	}
	if fields.Raw {
		selects = append(selects, "m.raw_message")
		scan = append(scan, &raw)
	}
	if fields.Size || fields.Raw {
		from += " JOIN messages m ON m.id = mm.message_id"
	}
	query := fmt.Sprintf(
		"SELECT %s FROM %s WHERE mm.mailbox_id = ? AND mm.folder = ? ORDER BY mm.uid",
		strings.Join(selects, ", "), from,
	)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list protocol messages: %w", err)
	}
	defer rows.Close()
	result := make([]imapserver.Message, 0)
	for rows.Next() {
		var message imapserver.Message
		values := append([]any{&message.UID}, scan[1:]...)
		if err := rows.Scan(values...); err != nil {
			return nil, fmt.Errorf("scan protocol message: %w", err)
		}
		if fields.Flags && flags != "" {
			message.Flags = strings.Split(flags, " ")
		}
		if fields.InternalDate {
			message.InternalDate = fromUnixNano(internalDate)
		}
		if fields.Size {
			message.Size = uint32(size)
		}
		if fields.Raw {
			message.Raw = raw
		}
		result = append(result, message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate protocol messages: %w", err)
	}
	return result, nil
}

func (s *Store) AppendMailboxMessage(ctx context.Context, mailboxID, folder string, raw []byte, flags []string, date time.Time) error {
	return s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		var batchID, address string
		if err := databaseTx.tx.QueryRowContext(ctx, `SELECT batch_id, address FROM mailboxes WHERE id = ?`, mailboxID).Scan(&batchID, &address); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return store.ErrNotFound
			}
			return err
		}
		messageID := uuid.NewString()
		if _, err := databaseTx.tx.ExecContext(ctx, `INSERT INTO messages (id, batch_id, sender_address, raw_message, created_at) VALUES (?, ?, ?, ?, ?)`, messageID, batchID, address, raw, unixNano(date)); err != nil {
			return err
		}
		var uid int64
		if err := databaseTx.tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(uid), 0) + 1 FROM mailbox_messages WHERE mailbox_id = ? AND folder = ?`, mailboxID, folder).Scan(&uid); err != nil {
			return err
		}
		_, err := databaseTx.tx.ExecContext(ctx, `INSERT INTO mailbox_messages (mailbox_id, message_id, folder, uid, flags, internal_date) VALUES (?, ?, ?, ?, ?, ?)`, mailboxID, messageID, folder, uid, strings.Join(flags, " "), unixNano(date))
		return err
	})
}

// UpdateMailboxMessageFlags applies a flags operation to the selected messages
// of one folder. The batch must still be live or the operation fails without
// changing any rows.
func (s *Store) UpdateMailboxMessageFlags(ctx context.Context, mailboxID, folder string, uids []uint32, op imap.FlagsOp, flags []string, now time.Time) error {
	return s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		return databaseTx.updateMailboxMessageFlags(ctx, mailboxID, folder, uids, op, flags, now)
	})
}

func (t transaction) updateMailboxMessageFlags(ctx context.Context, mailboxID, folder string, uids []uint32, op imap.FlagsOp, flags []string, now time.Time) error {
	if _, err := t.protocolBatchID(ctx, mailboxID, now); err != nil {
		return err
	}
	for _, uid := range uids {
		var current string
		err := t.tx.QueryRowContext(ctx, `
			SELECT COALESCE(flags, '') FROM mailbox_messages WHERE mailbox_id = ? AND folder = ? AND uid = ?
		`, mailboxID, folder, uid).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read protocol flags: %w", err)
		}
		if _, err := t.tx.ExecContext(ctx, `
			UPDATE mailbox_messages SET flags = ? WHERE mailbox_id = ? AND folder = ? AND uid = ?
		`, applyFlagsOperation(current, op, flags), mailboxID, folder, uid); err != nil {
			return fmt.Errorf("update protocol flags: %w", err)
		}
	}
	return nil
}

func applyFlagsOperation(current string, op imap.FlagsOp, flags []string) string {
	existing := strings.Fields(current)
	switch op {
	case imap.SetFlags:
		existing = nil
		for _, flag := range flags {
			existing = appendUnique(existing, flag)
		}
	case imap.AddFlags:
		for _, flag := range flags {
			existing = appendUnique(existing, flag)
		}
	case imap.RemoveFlags:
		filtered := existing[:0]
		for _, flag := range existing {
			if !containsString(flags, flag) {
				filtered = append(filtered, flag)
			}
		}
		existing = filtered
	}
	return strings.Join(existing, " ")
}

func appendUnique(values []string, candidate string) []string {
	for _, value := range values {
		if value == candidate {
			return values
		}
	}
	return append(values, candidate)
}

func containsString(values []string, candidate string) bool {
	for _, value := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

// CopyMailboxMessages copies the selected messages to the end of the
// destination folder, preserving flags and internal dates and allocating new
// UIDs. The batch must still be live.
func (s *Store) CopyMailboxMessages(ctx context.Context, mailboxID, sourceFolder string, uids []uint32, destinationFolder string, now time.Time) error {
	return s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		return databaseTx.copyMailboxMessages(ctx, mailboxID, sourceFolder, uids, destinationFolder, now, false)
	})
}

// MoveMailboxMessages copies the selected messages to the destination folder
// and removes them from the source folder in one transaction.
func (s *Store) MoveMailboxMessages(ctx context.Context, mailboxID, sourceFolder string, uids []uint32, destinationFolder string, now time.Time) error {
	return s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		return databaseTx.copyMailboxMessages(ctx, mailboxID, sourceFolder, uids, destinationFolder, now, true)
	})
}

func (t transaction) copyMailboxMessages(ctx context.Context, mailboxID, sourceFolder string, uids []uint32, destinationFolder string, now time.Time, removeSource bool) error {
	if _, err := t.protocolBatchID(ctx, mailboxID, now); err != nil {
		return err
	}
	if len(uids) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(uids)), ",")
	sourceArgs := make([]any, 0, len(uids)+2)
	sourceArgs = append(sourceArgs, mailboxID, sourceFolder)
	for _, uid := range uids {
		sourceArgs = append(sourceArgs, uid)
	}
	type sourceMessage struct {
		messageID    string
		flags        string
		internalDate int64
	}
	var sources []sourceMessage
	rows, err := t.tx.QueryContext(ctx, `
		SELECT message_id, COALESCE(flags, ''), internal_date
		FROM mailbox_messages
		WHERE mailbox_id = ? AND folder = ? AND uid IN (`+placeholders+`)
		ORDER BY uid
	`, sourceArgs...)
	if err != nil {
		return fmt.Errorf("read protocol source messages: %w", err)
	}
	for rows.Next() {
		var source sourceMessage
		if err := rows.Scan(&source.messageID, &source.flags, &source.internalDate); err != nil {
			rows.Close()
			return fmt.Errorf("scan protocol source message: %w", err)
		}
		sources = append(sources, source)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate protocol source messages: %w", err)
	}
	var maxUID int64
	if err := t.tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(uid), 0) FROM mailbox_messages WHERE mailbox_id = ? AND folder = ?
	`, mailboxID, destinationFolder).Scan(&maxUID); err != nil {
		return fmt.Errorf("allocate protocol destination uid: %w", err)
	}
	nextUID := maxUID + 1
	for _, source := range sources {
		if _, err := t.tx.ExecContext(ctx, `
			INSERT INTO mailbox_messages (mailbox_id, message_id, folder, uid, flags, internal_date)
			VALUES (?, ?, ?, ?, ?, ?)
		`, mailboxID, source.messageID, destinationFolder, nextUID, source.flags, source.internalDate); err != nil {
			return fmt.Errorf("insert protocol destination message: %w", err)
		}
		nextUID++
	}
	if removeSource {
		if _, err := t.tx.ExecContext(ctx, `
			DELETE FROM mailbox_messages WHERE mailbox_id = ? AND folder = ? AND uid IN (`+placeholders+`)
		`, sourceArgs...); err != nil {
			return fmt.Errorf("delete protocol source messages: %w", err)
		}
	}
	return nil
}

// ExpungeMailboxMessages permanently removes every message carrying the
// \Deleted flag from the folder, then deletes raw message rows that no longer
// have any folder reference in the same batch. The batch must still be live.
func (s *Store) ExpungeMailboxMessages(ctx context.Context, mailboxID, folder string, now time.Time) error {
	return s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		return databaseTx.expungeMailboxMessages(ctx, mailboxID, folder, now)
	})
}

// BatchQuota returns the quota-relevant state of a batch for the mail
// delivery policy.
func (s *Store) BatchQuota(ctx context.Context, batchID string, now time.Time) (mailservice.BatchQuota, error) {
	var quota mailservice.BatchQuota
	var kind string
	var expiresAt int64
	var mailboxCount int
	err := s.db.QueryRowContext(ctx, `
		SELECT b.kind, b.expires_at,
			SUM(CASE WHEN m.expires_at > ? THEN 1 ELSE 0 END)
		FROM batches b LEFT JOIN mailboxes m ON m.batch_id = b.id
		WHERE b.id = ?
		GROUP BY b.id
	`, unixNano(now), batchID).Scan(&kind, &expiresAt, &mailboxCount)
	if errors.Is(err, sql.ErrNoRows) {
		return mailservice.BatchQuota{}, store.ErrNotFound
	}
	if err != nil {
		return mailservice.BatchQuota{}, fmt.Errorf("load batch quota: %w", err)
	}
	quota.Kind = domain.BatchKind(kind)
	quota.MailboxCount = mailboxCount
	quota.ExpiresAt = fromUnixNano(expiresAt)
	if err := s.WithTx(ctx, func(tx store.Tx) error {
		redemptions, err := tx.ListRedemptions(ctx, batchID)
		if err != nil {
			return err
		}
		today := shanghai.Date(now)
		quota.MailboxUnits = 1 + activeUnits(redemptions, today, domain.UnitPurposeMailbox)
		quota.SendingUnits = activeUnits(redemptions, today, domain.UnitPurposeSending)
		return nil
	}); err != nil {
		return mailservice.BatchQuota{}, fmt.Errorf("load batch quota redemptions: %w", err)
	}
	return quota, nil
}

// activeUnits sums the units of distinct redemption groups whose window
// covers the given Shanghai calendar day. Calendar strings compare
// lexicographically, so no timezone conversion is needed per row.
func activeUnits(redemptions []domain.UnitRedemption, today string, purpose domain.UnitPurpose) int {
	units := 0
	seen := make(map[string]bool)
	for _, redemption := range redemptions {
		if redemption.Purpose != purpose || redemption.StartDate == nil || redemption.EndDate == nil ||
			seen[redemption.RedemptionGroup] {
			continue
		}
		seen[redemption.RedemptionGroup] = true
		if shanghai.Covers(today, *redemption.StartDate, *redemption.EndDate) {
			units += redemption.Units
		}
	}
	return units
}

// ListLiveBatches returns the quota-relevant state of every batch that is not
// expired and not cleaned.
func (s *Store) ListLiveBatches(ctx context.Context, now time.Time) ([]mailservice.BatchQuota, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, kind, expires_at FROM batches
		WHERE cleaned_at IS NULL AND expires_at > ?
	`, unixNano(now))
	if err != nil {
		return nil, fmt.Errorf("list live batches: %w", err)
	}
	defer rows.Close()
	batches := make([]mailservice.BatchQuota, 0)
	for rows.Next() {
		var quota mailservice.BatchQuota
		var kind string
		var expiresAt int64
		if err := rows.Scan(&quota.ID, &kind, &expiresAt); err != nil {
			return nil, fmt.Errorf("scan live batch: %w", err)
		}
		quota.Kind = domain.BatchKind(kind)
		quota.ExpiresAt = fromUnixNano(expiresAt)
		batches = append(batches, quota)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate live batches: %w", err)
	}
	return batches, nil
}

// QuotaUsage counts successful deliveries for a batch: INBOX copies over the
// whole batch lifetime and since dayStart.
func (s *Store) QuotaUsage(ctx context.Context, batchID string, dayStart time.Time) (int, int, error) {
	var lifetime, day int
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COUNT(*) AS lifetime,
			COALESCE(SUM(CASE WHEN m.created_at >= ? THEN 1 ELSE 0 END), 0) AS day
		FROM mailbox_messages mm
		JOIN messages m ON m.id = mm.message_id
		JOIN mailboxes mb ON mb.id = mm.mailbox_id
		WHERE mb.batch_id = ? AND mm.folder = 'INBOX'
	`, unixNano(dayStart), batchID).Scan(&lifetime, &day)
	if err != nil {
		return 0, 0, fmt.Errorf("count batch quota usage: %w", err)
	}
	return lifetime, day, nil
}

// CleanupExpiredBatches deletes expired and uncleaned batches and their
// cascade data, returning the number cleaned. The delete claim is atomic per
// batch, so concurrent application instances cannot double-clean.
func (s *Store) CleanupExpiredBatches(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM batches WHERE cleaned_at IS NULL AND expires_at <= ?
		ORDER BY expires_at LIMIT ?
	`, unixNano(now), limit)
	if err != nil {
		return 0, fmt.Errorf("list expired batches: %w", err)
	}
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan expired batch: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close expired batch list: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate expired batches: %w", err)
	}
	cleaned := 0
	for _, id := range ids {
		err := s.WithTx(ctx, func(tx store.Tx) error {
			databaseTx := tx.(transaction)
			result, err := databaseTx.tx.ExecContext(ctx, `
				DELETE FROM batches WHERE id = ? AND cleaned_at IS NULL AND expires_at <= ?
			`, id, unixNano(now))
			if err != nil {
				return fmt.Errorf("claim expired batch: %w", err)
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return fmt.Errorf("read claim result: %w", err)
			}
			if changed == 0 {
				return store.ErrNotFound
			}
			return nil
		})
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return cleaned, err
		}
		cleaned++
	}
	return cleaned, nil
}

// CleanupExpiredMailboxes deletes mailboxes whose rental window has ended in
// batches that are still live. Message rows cascade with the mailbox.
func (s *Store) CleanupExpiredMailboxes(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id FROM mailboxes m
		JOIN batches b ON b.id = m.batch_id
		WHERE b.cleaned_at IS NULL AND m.expires_at <= ?
		ORDER BY m.expires_at LIMIT ?
	`, unixNano(now), limit)
	if err != nil {
		return 0, fmt.Errorf("list expired mailboxes: %w", err)
	}
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan expired mailbox: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close expired mailbox list: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate expired mailboxes: %w", err)
	}
	cleaned := 0
	for _, id := range ids {
		err := s.WithTx(ctx, func(tx store.Tx) error {
			databaseTx := tx.(transaction)
			if _, err := databaseTx.tx.ExecContext(ctx, `DELETE FROM mailboxes WHERE id = ?`, id); err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			return cleaned, fmt.Errorf("cleanup expired mailbox %s: %w", id, err)
		}
		cleaned++
	}
	return cleaned, nil
}

func (t transaction) expungeMailboxMessages(ctx context.Context, mailboxID, folder string, now time.Time) error {
	batchID, err := t.protocolBatchID(ctx, mailboxID, now)
	if err != nil {
		return err
	}
	rows, err := t.tx.QueryContext(ctx, `
		SELECT uid, COALESCE(flags, '') FROM mailbox_messages WHERE mailbox_id = ? AND folder = ?
	`, mailboxID, folder)
	if err != nil {
		return fmt.Errorf("list protocol expunge candidates: %w", err)
	}
	uids := make([]uint32, 0)
	for rows.Next() {
		var uid uint32
		var flags string
		if err := rows.Scan(&uid, &flags); err != nil {
			rows.Close()
			return fmt.Errorf("scan protocol expunge candidate: %w", err)
		}
		if containsString(strings.Fields(flags), "\\Deleted") {
			uids = append(uids, uid)
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close protocol expunge candidates: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate protocol expunge candidates: %w", err)
	}
	if len(uids) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(uids)), ",")
	args := make([]any, 0, len(uids)+2)
	args = append(args, mailboxID, folder)
	for _, uid := range uids {
		args = append(args, uid)
	}
	if _, err := t.tx.ExecContext(ctx, fmt.Sprintf(`
		DELETE FROM mailbox_messages WHERE mailbox_id = ? AND folder = ? AND uid IN (%s)
	`, placeholders), args...); err != nil {
		return fmt.Errorf("expunge protocol messages: %w", err)
	}
	if _, err := t.tx.ExecContext(ctx, `
		DELETE FROM messages
		WHERE batch_id = ? AND id NOT IN (
			SELECT mm.message_id FROM mailbox_messages mm
			JOIN mailboxes mb ON mb.id = mm.mailbox_id
			WHERE mb.batch_id = ?
		)
	`, batchID, batchID); err != nil {
		return fmt.Errorf("expunge orphaned protocol messages: %w", err)
	}
	return nil
}

// protocolBatchID returns the live batch of the mailbox or ErrNotFound when
// the mailbox is missing or its batch is expired or already cleaned.
func (t transaction) protocolBatchID(ctx context.Context, mailboxID string, now time.Time) (string, error) {
	var batchID string
	err := t.tx.QueryRowContext(ctx, `
		SELECT b.id FROM mailboxes m JOIN batches b ON b.id = m.batch_id
		WHERE m.id = ? AND b.cleaned_at IS NULL AND b.expires_at > ?
	`, mailboxID, unixNano(now)).Scan(&batchID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("lookup protocol batch: %w", err)
	}
	return batchID, nil
}

// Ping checks that the local libSQL or remote Turso dependency can execute a
// request. The returned error deliberately excludes endpoint details.
