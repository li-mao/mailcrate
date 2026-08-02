package libsql

import (
	"context"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
)

func TestQuotaUsageCountsInboxDeliveriesOnly(t *testing.T) {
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

	lifetime, day, err := db.QuotaUsage(context.Background(), batchID, dayStart)
	if err != nil {
		t.Fatal(err)
	}
	if lifetime != 4 || day != 2 {
		t.Fatalf("quota usage = lifetime %d day %d, want 4/2", lifetime, day)
	}
}

func TestListLiveBatchesExcludesExpiredAndCleaned(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 2, 10, 0, 0, 0, time.UTC)
	insertCleanupUser(t, db, "user-live")
	insertCleanupUser(t, db, "user-expired")
	insertCleanupUser(t, db, "user-cleaned")

	insertCleanupBatch(t, db, "batch-live", "user-live", now.Add(-time.Hour), now.Add(48*time.Hour), nil)
	insertCleanupBatch(t, db, "batch-expired", "user-expired", now.Add(-48*time.Hour), now.Add(-24*time.Hour), nil)
	cleanedAt := now.Add(-time.Hour)
	insertCleanupBatch(t, db, "batch-cleaned", "user-cleaned", now.Add(-time.Hour), now.Add(48*time.Hour), &cleanedAt)

	batches, err := db.ListLiveBatches(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0].ID != "batch-live" || batches[0].Kind != domain.BatchTrial {
		t.Fatalf("live batches = %#v", batches)
	}
}
