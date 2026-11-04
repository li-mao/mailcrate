package libsql

import (
	"context"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
)

func TestListQuotaTargetsAggregatesInboxDeliveries(t *testing.T) {
	db := openTestStore(t)
	dayStart := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	now := dayStart.Add(10 * time.Hour)
	mailbox1, batchID := insertProtocolFixture(t, db, now)
	insertProtocolMailbox(t, db, "mailbox-2", batchID, "second@mail.test", now.Add(-time.Hour))

	before := dayStart.Add(-time.Hour)
	after := dayStart.Add(time.Hour)
	insertProtocolMessage(t, db, "message-a", batchID, "sender@mail.test", []byte("Subject: a\r\n\r\nbody"), before)
	insertMailboxMessage(t, db, mailbox1, "message-a", "INBOX", 1, "", before)
	insertMailboxMessage(t, db, mailbox1, "message-a", "Sent", 1, "\\Seen", before)
	insertProtocolMessage(t, db, "message-b", batchID, "sender@mail.test", []byte("Subject: b\r\n\r\nbody"), before)
	insertMailboxMessage(t, db, mailbox1, "message-b", "INBOX", 2, "", before)
	insertProtocolMessage(t, db, "message-c", batchID, "sender@mail.test", []byte("Subject: c\r\n\r\nbody"), after)
	insertMailboxMessage(t, db, mailbox1, "message-c", "INBOX", 3, "", after)
	insertProtocolMessage(t, db, "message-d", batchID, "sender@mail.test", []byte("Subject: d\r\n\r\nbody"), after)
	insertMailboxMessage(t, db, "mailbox-2", "message-d", "INBOX", 1, "", after)

	targets, err := db.ListQuotaTargets(context.Background(), now, dayStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 {
		t.Fatalf("targets = %#v, want one", targets)
	}
	target := targets[0]
	if target.BatchID != batchID || target.Kind != domain.BatchTrial || target.Lifetime != 4 || target.Day != 2 {
		t.Fatalf("target = %#v, want batch=%s trial lifetime=4 day=2", target, batchID)
	}
}

func TestListQuotaTargetsExcludesExpiredAndCleaned(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 2, 10, 0, 0, 0, time.UTC)
	dayStart := now.Truncate(24 * time.Hour)
	insertCleanupUser(t, db, "user-live")
	insertCleanupUser(t, db, "user-expired")
	insertCleanupUser(t, db, "user-cleaned")

	insertCleanupBatch(t, db, "batch-live", "user-live", now.Add(-time.Hour), now.Add(48*time.Hour), nil)
	insertCleanupBatch(t, db, "batch-expired", "user-expired", now.Add(-48*time.Hour), now.Add(-24*time.Hour), nil)
	cleanedAt := now.Add(-time.Hour)
	insertCleanupBatch(t, db, "batch-cleaned", "user-cleaned", now.Add(-time.Hour), now.Add(48*time.Hour), &cleanedAt)

	targets, err := db.ListQuotaTargets(context.Background(), now, dayStart)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].BatchID != "batch-live" || targets[0].Kind != domain.BatchTrial {
		t.Fatalf("targets = %#v", targets)
	}
	if targets[0].Lifetime != 0 || targets[0].Day != 0 {
		t.Fatalf("empty target usage = %#v, want 0/0", targets[0])
	}
}

func TestBatchQuotaReadsBatchCapacityAndActiveMailboxes(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 2, 10, 0, 0, 0, time.UTC)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	insertProtocolMailbox(t, db, "mailbox-1", "batch-1", "one@mail.test", now.Add(-time.Hour))
	insertProtocolMailbox(t, db, "mailbox-2", "batch-1", "two@mail.test", now.Add(-time.Hour))
	insertProtocolMailbox(t, db, "mailbox-expired", "batch-1", "expired@mail.test", now.Add(-48*time.Hour))
	for _, mailbox := range []struct {
		id        string
		expiresAt time.Time
	}{
		{"mailbox-1", now.Add(48 * time.Hour)},
		{"mailbox-2", now.Add(48 * time.Hour)},
		{"mailbox-expired", now.Add(-time.Hour)},
	} {
		if err := db.exec(context.Background(), `
			UPDATE mailboxes SET expires_at = ? WHERE id = ?
		`, unixNano(mailbox.expiresAt), mailbox.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.exec(context.Background(), `
		UPDATE batches SET kind = 'formal', custom = 1, mailbox_units = 3, sending_units = 2
		WHERE id = 'batch-1'
	`); err != nil {
		t.Fatal(err)
	}

	quota, err := db.BatchQuota(context.Background(), "batch-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if quota.Kind != domain.BatchCustom || quota.MailboxCount != 2 ||
		quota.MailboxUnits != 3 || quota.SendingUnits != 2 {
		t.Fatalf("BatchQuota = kind=%s mailboxes=%d units=%d/%d, want custom/2/3/2",
			quota.Kind, quota.MailboxCount, quota.MailboxUnits, quota.SendingUnits)
	}
	if !quota.ExpiresAt.Equal(time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)) {
		t.Fatalf("quota expiry = %v, want batch expiry", quota.ExpiresAt)
	}
}
