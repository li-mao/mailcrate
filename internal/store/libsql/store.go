// Package libsql implements the store contract for Turso and local SQLite.
package libsql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap"
	"github.com/google/uuid"
	"github.com/limao/mailcrate/internal/domain"
	mailservice "github.com/limao/mailcrate/internal/mail"
	"github.com/limao/mailcrate/internal/protocol/imapserver"
	"github.com/limao/mailcrate/internal/shanghai"
	"github.com/limao/mailcrate/internal/store"
	client "github.com/tursodatabase/libsql-client-go/libsql"
	_ "modernc.org/sqlite"
)

// Store uses the official libSQL connector for remote Turso URLs and, in
// tests, a registered pure-Go SQLite driver for file: URLs.
type Store struct {
	db *sql.DB
}

var _ store.Store = (*Store)(nil)

// Open connects to databaseURL, applies all migrations, and returns a store.
// authToken is used only for remote Turso URLs; local file URLs use no token.
func Open(ctx context.Context, databaseURL, authToken string) (*Store, error) {
	options := make([]client.Option, 0, 1)
	if authToken != "" {
		options = append(options, client.WithAuthToken(authToken))
	}
	connector, err := client.NewConnector(databaseURL, options...)
	if err != nil {
		return nil, fmt.Errorf("create libsql connector: %w", err)
	}
	local := strings.HasPrefix(databaseURL, "file:")
	db := sql.OpenDB(foreignKeyConnector{Connector: connector, local: local})
	if err := Migrate(ctx, db, local); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close releases database resources.
func (s *Store) Close() error {
	return s.db.Close()
}

// LookupMailbox returns protocol credentials only for a mailbox in a live
// batch. Expired and cleaned batches are never eligible for protocol login.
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
func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		if contextError := ctx.Err(); contextError != nil {
			return contextError
		}
		return errors.New("libsql readiness failed")
	}
	return nil
}

// WithTx runs fn atomically. A returned callback error always rolls back.
func (s *Store) WithTx(ctx context.Context, fn func(store.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()
	if err := fn(transaction{tx: tx}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// GetUserByUsername finds an account using SQLite's case-insensitive username
// index. Callers normalize usernames before this boundary as well.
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

func (s *Store) exec(ctx context.Context, query string, args ...any) error {
	_, err := s.db.ExecContext(ctx, query, databaseArgs(args)...)
	return err
}

type transaction struct {
	tx *sql.Tx
}

var _ store.Tx = transaction{}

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

type rowScanner interface {
	Scan(...any) error
}

func scanUser(row rowScanner) (domain.User, error) {
	var user domain.User
	var createdAt int64
	err := row.Scan(&user.ID, &user.Username, &user.PasswordHash, &user.Role, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, store.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("get user: %w", err)
	}
	user.CreatedAt = fromUnixNano(createdAt)
	return user, nil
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

// ListAuditEvents returns recent events, newest first, with pagination.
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

// PruneAuditEvents deletes events created before the cutoff, returning the
// number removed.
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
type foreignKeyConnector struct {
	driver.Connector
	local bool
}

func (c foreignKeyConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := initializeConnection(ctx, conn, c.local); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func initializeConnection(ctx context.Context, conn driver.Conn, local bool) error {
	if !local {
		return nil
	}
	if err := executeDriverStatement(ctx, conn, `PRAGMA busy_timeout = 5000`); err != nil {
		return fmt.Errorf("set busy timeout: %w", err)
	}
	if err := executeDriverStatement(ctx, conn, `PRAGMA foreign_keys = ON`); err != nil {
		return fmt.Errorf("enable foreign keys: %w", err)
	}
	query, ok := conn.(driver.QueryerContext)
	if !ok {
		return fmt.Errorf("driver does not support foreign key verification")
	}
	rows, err := query.QueryContext(ctx, `PRAGMA foreign_keys`, nil)
	if err != nil {
		return fmt.Errorf("verify foreign keys: %w", err)
	}
	defer rows.Close()
	values := make([]driver.Value, 1)
	if err := rows.Next(values); err != nil {
		return fmt.Errorf("read foreign key state: %w", err)
	}
	enabled, err := strconv.ParseInt(fmt.Sprint(values[0]), 10, 64)
	if err != nil || enabled != 1 {
		return fmt.Errorf("foreign keys are disabled")
	}
	return nil
}

func executeDriverStatement(ctx context.Context, conn driver.Conn, statement string) error {
	if executor, ok := conn.(driver.ExecerContext); ok {
		_, err := executor.ExecContext(ctx, statement, nil)
		return err
	}
	statementHandle, err := conn.Prepare(statement)
	if err != nil {
		return err
	}
	defer statementHandle.Close()
	_, err = statementHandle.Exec(nil)
	return err
}

func databaseArgs(args []any) []any {
	converted := make([]any, len(args))
	for i, argument := range args {
		if value, ok := argument.(time.Time); ok {
			converted[i] = unixNano(value)
			continue
		}
		converted[i] = argument
	}
	return converted
}

func unixNano(value time.Time) int64 {
	return value.UTC().UnixNano()
}

func fromUnixNano(value int64) time.Time {
	return time.Unix(0, value).UTC()
}
