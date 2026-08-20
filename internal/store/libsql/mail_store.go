package libsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/limao/mailcrate/internal/domain"
	mailservice "github.com/limao/mailcrate/internal/mail"
	"github.com/limao/mailcrate/internal/protocol/imapserver"
	"github.com/limao/mailcrate/internal/shanghai"
	"github.com/limao/mailcrate/internal/store"
)

// LookupMailbox 仅为活跃批次中的邮箱返回协议凭据。已过期或已清理的批次
// 永远不能用于协议登录。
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

// StoreDelivery 在一个事务内持久化一条消息，并为每个收件人在 INBOX 中写入
// 一份副本。协议层已完成策略校验；事务内重复校验批次，避免并发到期导致
// 邮件泄漏。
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

func (s *Store) AppendMailboxMessage(ctx context.Context, mailboxID, folder string, raw []byte, flags []string, date time.Time) (uint32, error) {
	var allocated uint32
	err := s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		uid, err := databaseTx.appendMailboxMessage(ctx, mailboxID, folder, raw, flags, date)
		if err != nil {
			return err
		}
		allocated = uid
		return nil
	})
	return allocated, err
}

func (t transaction) appendMailboxMessage(ctx context.Context, mailboxID, folder string, raw []byte, flags []string, date time.Time) (uint32, error) {
	var batchID, address string
	if err := t.tx.QueryRowContext(ctx, `SELECT batch_id, address FROM mailboxes WHERE id = ?`, mailboxID).Scan(&batchID, &address); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, store.ErrNotFound
		}
		return 0, err
	}
	messageID := uuid.NewString()
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO messages (id, batch_id, sender_address, raw_message, created_at) VALUES (?, ?, ?, ?, ?)`, messageID, batchID, address, raw, unixNano(date)); err != nil {
		return 0, err
	}
	var uid int64
	if err := t.tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(uid), 0) + 1 FROM mailbox_messages WHERE mailbox_id = ? AND folder = ?`, mailboxID, folder).Scan(&uid); err != nil {
		return 0, err
	}
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO mailbox_messages (mailbox_id, message_id, folder, uid, flags, internal_date) VALUES (?, ?, ?, ?, ?, ?)`, mailboxID, messageID, folder, uid, strings.Join(flags, " "), unixNano(date)); err != nil {
		return 0, err
	}
	return uint32(uid), nil
}

// UpdateMailboxMessageFlags 对指定文件夹中选中的消息应用一次 flags 操作。
// 批次必须仍然有效，否则操作失败且不修改任何行。
func (s *Store) UpdateMailboxMessageFlags(ctx context.Context, mailboxID, folder string, uids []uint32, op imapserver.FlagsOp, flags []string, now time.Time) error {
	return s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		return databaseTx.updateMailboxMessageFlags(ctx, mailboxID, folder, uids, op, flags, now)
	})
}

func (t transaction) updateMailboxMessageFlags(ctx context.Context, mailboxID, folder string, uids []uint32, op imapserver.FlagsOp, flags []string, now time.Time) error {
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

func applyFlagsOperation(current string, op imapserver.FlagsOp, flags []string) string {
	existing := strings.Fields(current)
	switch op {
	case imapserver.FlagsOpSet:
		existing = nil
		for _, flag := range flags {
			if !slices.Contains(existing, flag) {
				existing = append(existing, flag)
			}
		}
	case imapserver.FlagsOpAdd:
		for _, flag := range flags {
			if !slices.Contains(existing, flag) {
				existing = append(existing, flag)
			}
		}
	case imapserver.FlagsOpDel:
		filtered := existing[:0]
		for _, flag := range existing {
			if !slices.Contains(flags, flag) {
				filtered = append(filtered, flag)
			}
		}
		existing = filtered
	}
	return strings.Join(existing, " ")
}

// CopyMailboxMessages 将选中的消息复制到目标文件夹末尾，保留 flags 与内部
// 日期，并为副本分配新的 UID。批次必须仍然有效。
func (s *Store) CopyMailboxMessages(ctx context.Context, mailboxID, sourceFolder string, uids []uint32, destinationFolder string, now time.Time) ([]uint32, error) {
	var allocated []uint32
	err := s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		newUIDs, err := databaseTx.copyMailboxMessages(ctx, mailboxID, sourceFolder, uids, destinationFolder, now, false)
		if err != nil {
			return err
		}
		allocated = newUIDs
		return nil
	})
	return allocated, err
}

// MoveMailboxMessages 在一个事务内将选中的消息复制到目标文件夹，并从源
// 文件夹删除。
func (s *Store) MoveMailboxMessages(ctx context.Context, mailboxID, sourceFolder string, uids []uint32, destinationFolder string, now time.Time) ([]uint32, error) {
	var allocated []uint32
	err := s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		newUIDs, err := databaseTx.copyMailboxMessages(ctx, mailboxID, sourceFolder, uids, destinationFolder, now, true)
		if err != nil {
			return err
		}
		allocated = newUIDs
		return nil
	})
	return allocated, err
}

func (t transaction) copyMailboxMessages(ctx context.Context, mailboxID, sourceFolder string, uids []uint32, destinationFolder string, now time.Time, removeSource bool) ([]uint32, error) {
	if _, err := t.protocolBatchID(ctx, mailboxID, now); err != nil {
		return nil, err
	}
	if len(uids) == 0 {
		return nil, nil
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
		return nil, fmt.Errorf("read protocol source messages: %w", err)
	}
	for rows.Next() {
		var source sourceMessage
		if err := rows.Scan(&source.messageID, &source.flags, &source.internalDate); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan protocol source message: %w", err)
		}
		sources = append(sources, source)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate protocol source messages: %w", err)
	}
	var maxUID int64
	if err := t.tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(uid), 0) FROM mailbox_messages WHERE mailbox_id = ? AND folder = ?
	`, mailboxID, destinationFolder).Scan(&maxUID); err != nil {
		return nil, fmt.Errorf("allocate protocol destination uid: %w", err)
	}
	nextUID := maxUID + 1
	allocated := make([]uint32, 0, len(sources))
	for _, source := range sources {
		if _, err := t.tx.ExecContext(ctx, `
			INSERT INTO mailbox_messages (mailbox_id, message_id, folder, uid, flags, internal_date)
			VALUES (?, ?, ?, ?, ?, ?)
		`, mailboxID, source.messageID, destinationFolder, nextUID, source.flags, source.internalDate); err != nil {
			return nil, fmt.Errorf("insert protocol destination message: %w", err)
		}
		allocated = append(allocated, uint32(nextUID))
		nextUID++
	}
	if removeSource {
		if _, err := t.tx.ExecContext(ctx, `
			DELETE FROM mailbox_messages WHERE mailbox_id = ? AND folder = ? AND uid IN (`+placeholders+`)
		`, sourceArgs...); err != nil {
			return nil, fmt.Errorf("delete protocol source messages: %w", err)
		}
	}
	return allocated, nil
}

// ExpungeMailboxMessages 永久删除文件夹中带有 \Deleted 标志的消息，然后
// 删除同一批次内已无任何文件夹引用的原始消息行。批次必须仍然有效。
func (s *Store) ExpungeMailboxMessages(ctx context.Context, mailboxID, folder string, uids []uint32, now time.Time) error {
	return s.WithTx(ctx, func(tx store.Tx) error {
		databaseTx := tx.(transaction)
		return databaseTx.expungeMailboxMessages(ctx, mailboxID, folder, uids, now)
	})
}

// BatchQuota 返回邮件投递策略所需的批次配额状态。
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
	redemptions, err := s.ListRedemptions(ctx, batchID)
	if err != nil {
		return mailservice.BatchQuota{}, fmt.Errorf("load batch quota redemptions: %w", err)
	}
	today := shanghai.Date(now)
	quota.MailboxUnits = 1 + activeUnits(redemptions, today, domain.UnitPurposeMailbox)
	quota.SendingUnits = activeUnits(redemptions, today, domain.UnitPurposeSending)
	return quota, nil
}

// activeUnits 汇总窗口覆盖指定上海日历日的、去重后的 redemption 组的单元
// 数。日历字符串按字典序比较，因此无需逐行做时区转换。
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

// ListLiveBatches 返回所有未过期且未清理批次的配额状态。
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

// QuotaUsage 统计一个批次成功投递的数量：整个批次生命周期内以及自
// dayStart 起的 INBOX 副本数。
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

// CleanupExpiredBatches 删除已过期且未清理的批次及其级联数据，返回清理
// 数量。删除声明按批次原子执行，并发应用实例不会重复清理。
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

// CleanupExpiredMailboxes 删除仍处于活跃批次中、租期已结束的邮箱。消息行
// 随邮箱级联删除。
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

func (t transaction) expungeMailboxMessages(ctx context.Context, mailboxID, folder string, uids []uint32, now time.Time) error {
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
	selected := make([]uint32, 0)
	for rows.Next() {
		var uid uint32
		var flags string
		if err := rows.Scan(&uid, &flags); err != nil {
			rows.Close()
			return fmt.Errorf("scan protocol expunge candidate: %w", err)
		}
		if !slices.Contains(strings.Fields(flags), "\\Deleted") {
			continue
		}
		if uids == nil || slices.Contains(uids, uid) {
			selected = append(selected, uid)
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close protocol expunge candidates: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate protocol expunge candidates: %w", err)
	}
	if len(selected) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(selected)), ",")
	args := make([]any, 0, len(selected)+2)
	args = append(args, mailboxID, folder)
	for _, uid := range selected {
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

// protocolBatchID 返回邮箱所属的活跃批次；当邮箱不存在或其批次已过期/已
// 清理时返回 ErrNotFound。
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
