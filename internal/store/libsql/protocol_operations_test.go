package libsql

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/protocol/imapserver"
	"github.com/limao/mailcrate/internal/store"
)

func TestListMailboxMessagesLoadsOnlyRequestedFields(t *testing.T) {
	db := openTestStore(t)
	now := time.Now().UTC()
	mailboxID, batchID := insertProtocolFixture(t, db, now)
	raw := []byte("Subject: hello\r\n\r\nbody")
	insertProtocolMessage(t, db, "message-1", batchID, "first@mail.test", raw, now)
	insertMailboxMessage(t, db, mailboxID, "message-1", "INBOX", 7, "", now)

	light, err := db.ListMailboxMessages(context.Background(), mailboxID, "INBOX", imapserver.MessageFields{UID: true, Flags: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(light) != 1 || light[0].UID != 7 {
		t.Fatalf("light list = %#v, want one message with uid 7", light)
	}
	if len(light[0].Raw) != 0 {
		t.Fatalf("light list loaded raw message: %q", light[0].Raw)
	}

	full, err := db.ListMailboxMessages(context.Background(), mailboxID, "INBOX", imapserver.MessageFields{
		UID: true, Flags: true, InternalDate: true, Size: true, Raw: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(full) != 1 {
		t.Fatalf("full list = %d messages, want 1", len(full))
	}
	message := full[0]
	if string(message.Raw) != string(raw) || message.Size != uint32(len(raw)) {
		t.Fatalf("full message raw/size = %q/%d, want %q/%d", message.Raw, message.Size, raw, len(raw))
	}
	if message.InternalDate.IsZero() {
		t.Fatal("full message internal date missing")
	}
}

func insertProtocolFixture(t *testing.T, db *Store, now time.Time) (mailboxID, batchID string) {
	t.Helper()
	user := insertUser(t, db, domain.RoleUser)
	createdAt := now.Add(-time.Hour)
	batchID = "batch-1"
	if err := db.exec(context.Background(), `
		INSERT INTO batches (id, user_id, kind, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)
	`, batchID, user.ID, domain.BatchTrial, createdAt, createdAt.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	mailboxID = "mailbox-1"
	insertProtocolMailbox(t, db, mailboxID, batchID, "first@mail.test", createdAt)
	return mailboxID, batchID
}

func insertExpiredProtocolFixture(t *testing.T, db *Store, now time.Time) (mailboxID, batchID string) {
	t.Helper()
	user := insertUser(t, db, domain.RoleUser)
	createdAt := now.Add(-48 * time.Hour)
	batchID = "batch-expired"
	if err := db.exec(context.Background(), `
		INSERT INTO batches (id, user_id, kind, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)
	`, batchID, user.ID, domain.BatchTrial, createdAt, createdAt.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	mailboxID = "mailbox-expired"
	insertProtocolMailbox(t, db, mailboxID, batchID, "expired@mail.test", createdAt)
	return mailboxID, batchID
}

func insertProtocolMailbox(t *testing.T, db *Store, id, batchID, address string, createdAt time.Time) {
	t.Helper()
	if err := db.exec(context.Background(), `
		INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, id, batchID, strings.Split(address, "@")[0], address, "hash", createdAt); err != nil {
		t.Fatal(err)
	}
}

func insertProtocolMessage(t *testing.T, db *Store, messageID, batchID, sender string, raw []byte, createdAt time.Time) {
	t.Helper()
	if err := db.exec(context.Background(), `
		INSERT INTO messages (id, batch_id, sender_address, raw_message, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, messageID, batchID, sender, raw, unixNano(createdAt)); err != nil {
		t.Fatal(err)
	}
}

func insertMailboxMessage(t *testing.T, db *Store, mailboxID, messageID, folder string, uid uint32, flags string, internalDate time.Time) {
	t.Helper()
	if err := db.exec(context.Background(), `
		INSERT INTO mailbox_messages (mailbox_id, message_id, folder, uid, flags, internal_date)
		VALUES (?, ?, ?, ?, ?, ?)
	`, mailboxID, messageID, folder, uid, flags, unixNano(internalDate)); err != nil {
		t.Fatal(err)
	}
}

func mailboxMessageFlags(t *testing.T, db *Store, mailboxID, folder string, uid uint32) string {
	t.Helper()
	var flags string
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COALESCE(flags, '') FROM mailbox_messages WHERE mailbox_id = ? AND folder = ? AND uid = ?
	`, mailboxID, folder, uid).Scan(&flags); err != nil {
		t.Fatal(err)
	}
	return flags
}

func TestUpdateMailboxMessageFlagsAppliesOperations(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC)
	mailboxID, batchID := insertProtocolFixture(t, db, now)
	insertProtocolMessage(t, db, "message-1", batchID, "sender@mail.test", []byte("Subject: a\r\n\r\nbody"), now)
	insertProtocolMessage(t, db, "message-2", batchID, "sender@mail.test", []byte("Subject: b\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailboxID, "message-1", "INBOX", 1, "", now)
	insertMailboxMessage(t, db, mailboxID, "message-2", "INBOX", 2, "\\Seen", now)

	ctx := context.Background()
	if err := db.UpdateMailboxMessageFlags(ctx, mailboxID, "INBOX", []uint32{1, 2}, imapserver.FlagsOpAdd, []string{"\\Flagged"}, now); err != nil {
		t.Fatal(err)
	}
	if got := mailboxMessageFlags(t, db, mailboxID, "INBOX", 1); got != "\\Flagged" {
		t.Fatalf("uid 1 flags = %q, want \\Flagged", got)
	}
	if got := mailboxMessageFlags(t, db, mailboxID, "INBOX", 2); got != "\\Seen \\Flagged" {
		t.Fatalf("uid 2 flags = %q, want \\Seen \\Flagged", got)
	}

	if err := db.UpdateMailboxMessageFlags(ctx, mailboxID, "INBOX", []uint32{1, 2}, imapserver.FlagsOpDel, []string{"\\Flagged"}, now); err != nil {
		t.Fatal(err)
	}
	if got := mailboxMessageFlags(t, db, mailboxID, "INBOX", 1); got != "" {
		t.Fatalf("uid 1 flags after remove = %q, want empty", got)
	}
	if got := mailboxMessageFlags(t, db, mailboxID, "INBOX", 2); got != "\\Seen" {
		t.Fatalf("uid 2 flags after remove = %q, want \\Seen", got)
	}

	if err := db.UpdateMailboxMessageFlags(ctx, mailboxID, "INBOX", []uint32{1, 2}, imapserver.FlagsOpSet, []string{"\\Deleted"}, now); err != nil {
		t.Fatal(err)
	}
	if got := mailboxMessageFlags(t, db, mailboxID, "INBOX", 1); got != "\\Deleted" {
		t.Fatalf("uid 1 flags after set = %q, want \\Deleted", got)
	}
	if got := mailboxMessageFlags(t, db, mailboxID, "INBOX", 2); got != "\\Deleted" {
		t.Fatalf("uid 2 flags after set = %q, want \\Deleted", got)
	}
}

func TestCopyMailboxMessagesPreservesMetadata(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC)
	mailboxID, batchID := insertProtocolFixture(t, db, now)
	internalDate := now.Add(-30 * time.Minute)
	insertProtocolMessage(t, db, "message-1", batchID, "sender@mail.test", []byte("Subject: a\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailboxID, "message-1", "INBOX", 1, "\\Seen", internalDate)

	if _, err := db.CopyMailboxMessages(context.Background(), mailboxID, "INBOX", []uint32{1}, "Sent", now); err != nil {
		t.Fatal(err)
	}
	var messageID, flags string
	var uid uint32
	var storedDate int64
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT message_id, uid, flags, internal_date FROM mailbox_messages WHERE mailbox_id = ? AND folder = 'Sent'
	`, mailboxID).Scan(&messageID, &uid, &flags, &storedDate); err != nil {
		t.Fatal(err)
	}
	if messageID != "message-1" || uid != 1 || flags != "\\Seen" || storedDate != unixNano(internalDate) {
		t.Fatalf("copied row = message %q uid %d flags %q date %d", messageID, uid, flags, storedDate)
	}
	var sourceCount int
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM mailbox_messages WHERE mailbox_id = ? AND folder = 'INBOX'
	`, mailboxID).Scan(&sourceCount); err != nil {
		t.Fatal(err)
	}
	if sourceCount != 1 {
		t.Fatalf("source INBOX rows = %d, want 1", sourceCount)
	}
}

func TestMoveMailboxMessagesRemovesSource(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC)
	mailboxID, batchID := insertProtocolFixture(t, db, now)
	insertProtocolMessage(t, db, "message-1", batchID, "sender@mail.test", []byte("Subject: a\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailboxID, "message-1", "INBOX", 1, "", now)

	if _, err := db.MoveMailboxMessages(context.Background(), mailboxID, "INBOX", []uint32{1}, "Trash", now); err != nil {
		t.Fatal(err)
	}
	var trashCount, inboxCount int
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM mailbox_messages WHERE mailbox_id = ? AND folder = 'Trash'
	`, mailboxID).Scan(&trashCount); err != nil {
		t.Fatal(err)
	}
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM mailbox_messages WHERE mailbox_id = ? AND folder = 'INBOX'
	`, mailboxID).Scan(&inboxCount); err != nil {
		t.Fatal(err)
	}
	if trashCount != 1 || inboxCount != 0 {
		t.Fatalf("after move trash=%d inbox=%d, want 1/0", trashCount, inboxCount)
	}
	var messageCount int
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM messages WHERE id = 'message-1'
	`).Scan(&messageCount); err != nil {
		t.Fatal(err)
	}
	if messageCount != 1 {
		t.Fatalf("message rows = %d, want 1", messageCount)
	}
}

func TestExpungeMailboxMessagesRemovesDeletedMessagesAndOrphans(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC)
	mailbox1, batchID := insertProtocolFixture(t, db, now)
	insertProtocolMailbox(t, db, "mailbox-2", batchID, "second@mail.test", now.Add(-time.Hour))

	insertProtocolMessage(t, db, "message-a", batchID, "sender@mail.test", []byte("Subject: a\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailbox1, "message-a", "INBOX", 1, "\\Deleted", now)
	insertProtocolMessage(t, db, "message-b", batchID, "sender@mail.test", []byte("Subject: b\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailbox1, "message-b", "INBOX", 2, "", now)
	insertProtocolMessage(t, db, "message-c", batchID, "sender@mail.test", []byte("Subject: c\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailbox1, "message-c", "INBOX", 3, "\\Deleted", now)
	insertMailboxMessage(t, db, "mailbox-2", "message-c", "INBOX", 1, "", now)

	if err := db.ExpungeMailboxMessages(context.Background(), mailbox1, "INBOX", nil, now); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM mailbox_messages
	`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 2 {
		t.Fatalf("mailbox_messages rows = %d, want 2", remaining)
	}
	var messageRows []string
	rows, err := db.db.QueryContext(context.Background(), `SELECT id FROM messages ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		messageRows = append(messageRows, id)
	}
	if len(messageRows) != 2 || messageRows[0] != "message-b" || messageRows[1] != "message-c" {
		t.Fatalf("message rows = %v, want [message-b message-c]", messageRows)
	}
}

func TestProtocolMutationsRejectExpiredBatch(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC)
	mailboxID, batchID := insertExpiredProtocolFixture(t, db, now)
	insertProtocolMessage(t, db, "message-1", batchID, "sender@mail.test", []byte("Subject: a\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailboxID, "message-1", "INBOX", 1, "", now)

	ctx := context.Background()
	if err := db.UpdateMailboxMessageFlags(ctx, mailboxID, "INBOX", []uint32{1}, imapserver.FlagsOpAdd, []string{"\\Seen"}, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateMailboxMessageFlags error = %v, want ErrNotFound", err)
	}
	if _, err := db.CopyMailboxMessages(ctx, mailboxID, "INBOX", []uint32{1}, "Sent", now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("CopyMailboxMessages error = %v, want ErrNotFound", err)
	}
	if _, err := db.MoveMailboxMessages(ctx, mailboxID, "INBOX", []uint32{1}, "Trash", now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("MoveMailboxMessages error = %v, want ErrNotFound", err)
	}
	if err := db.ExpungeMailboxMessages(ctx, mailboxID, "INBOX", nil, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ExpungeMailboxMessages error = %v, want ErrNotFound", err)
	}
}

func TestExpungeMailboxMessagesHonorsUIDFilter(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC)
	mailboxID, batchID := insertProtocolFixture(t, db, now)
	insertProtocolMessage(t, db, "message-1", batchID, "sender@mail.test", []byte("Subject: a\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailboxID, "message-1", "INBOX", 1, "\\Deleted", now)
	insertProtocolMessage(t, db, "message-2", batchID, "sender@mail.test", []byte("Subject: b\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailboxID, "message-2", "INBOX", 2, "\\Deleted", now)

	if err := db.ExpungeMailboxMessages(context.Background(), mailboxID, "INBOX", []uint32{1}, now); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM mailbox_messages WHERE mailbox_id = ? AND folder = 'INBOX'
	`, mailboxID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining rows = %d, want 1 (uid 2 kept)", remaining)
	}
	var keptUID uint32
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT uid FROM mailbox_messages WHERE mailbox_id = ? AND folder = 'INBOX'
	`, mailboxID).Scan(&keptUID); err != nil {
		t.Fatal(err)
	}
	if keptUID != 2 {
		t.Fatalf("kept uid = %d, want 2", keptUID)
	}
}

func TestAppendMailboxMessageReturnsAllocatedUID(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC)
	mailboxID, batchID := insertProtocolFixture(t, db, now)
	insertProtocolMessage(t, db, "message-1", batchID, "sender@mail.test", []byte("Subject: a\r\n\r\nbody"), now)
	insertMailboxMessage(t, db, mailboxID, "message-1", "INBOX", 1, "", now)

	uid, err := db.AppendMailboxMessage(context.Background(), mailboxID, "Sent", []byte("Subject: appended\r\n\r\nbody"), []string{"\\Seen"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if uid != 1 {
		t.Fatalf("appended uid = %d, want 1 (first message in Sent)", uid)
	}
	second, err := db.AppendMailboxMessage(context.Background(), mailboxID, "Sent", []byte("Subject: second\r\n\r\nbody"), nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if second != 2 {
		t.Fatalf("second appended uid = %d, want 2", second)
	}
}
