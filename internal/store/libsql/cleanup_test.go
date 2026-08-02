package libsql

import (
	"context"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
)

func insertCleanupUser(t *testing.T, db *Store, id string) {
	t.Helper()
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	if err := db.exec(context.Background(), `
		INSERT INTO users (id, username, password_hash, role, created_at)
		VALUES (?, ?, 'hash', ?, ?)
	`, id, id, domain.RoleUser, createdAt); err != nil {
		t.Fatal(err)
	}
}

func insertCleanupBatch(t *testing.T, db *Store, id string, userID string, createdAt, expiresAt time.Time, cleanedAt *time.Time) {
	t.Helper()
	var cleaned any
	if cleanedAt != nil {
		cleaned = unixNano(*cleanedAt)
	}
	if err := db.exec(context.Background(), `
		INSERT INTO batches (id, user_id, kind, created_at, expires_at, cleaned_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, id, userID, domain.BatchTrial, createdAt, expiresAt, cleaned); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupExpiredBatchesDeletesExpiredData(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	insertCleanupUser(t, db, "user-live")
	insertCleanupUser(t, db, "user-expired")
	insertCleanupUser(t, db, "user-cleaned")

	liveCreated := now.Add(-time.Hour)
	insertCleanupBatch(t, db, "batch-live", "user-live", liveCreated, liveCreated.Add(48*time.Hour), nil)
	insertProtocolMailbox(t, db, "mailbox-live", "batch-live", "live@mail.test", liveCreated)

	expiredCreated := now.Add(-48 * time.Hour)
	insertCleanupBatch(t, db, "batch-expired", "user-expired", expiredCreated, expiredCreated.Add(24*time.Hour), nil)
	insertProtocolMailbox(t, db, "mailbox-expired", "batch-expired", "expired@mail.test", expiredCreated)
	insertProtocolMessage(t, db, "message-expired", "batch-expired", "sender@mail.test", []byte("Subject: x\r\n\r\nbody"), expiredCreated)
	insertMailboxMessage(t, db, "mailbox-expired", "message-expired", "INBOX", 1, "", now)
	if err := db.exec(context.Background(), `
		INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at)
		VALUES ('code-1', X'0102', 'unit', 0, ?)
	`, expiredCreated); err != nil {
		t.Fatal(err)
	}
	if err := db.exec(context.Background(), `
		INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, redeemed_at)
		VALUES ('code-1', ?, 'batch-expired', 'mailbox', ?)
	`, "user-expired", expiredCreated); err != nil {
		t.Fatal(err)
	}

	cleanedAt := now.Add(-24 * time.Hour)
	cleanedCreated := now.Add(-96 * time.Hour)
	insertCleanupBatch(t, db, "batch-cleaned", "user-cleaned", cleanedCreated, cleanedCreated.Add(24*time.Hour), &cleanedAt)

	cleaned, err := db.CleanupExpiredBatches(context.Background(), now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if cleaned != 1 {
		t.Fatalf("cleaned = %d, want 1", cleaned)
	}
	assertions := []struct {
		name  string
		query string
	}{
		{name: "batches", query: "SELECT COUNT(*) FROM batches WHERE id = 'batch-expired'"},
		{name: "mailboxes", query: "SELECT COUNT(*) FROM mailboxes WHERE batch_id = 'batch-expired'"},
		{name: "messages", query: "SELECT COUNT(*) FROM messages WHERE batch_id = 'batch-expired'"},
		{name: "mailbox_messages", query: "SELECT COUNT(*) FROM mailbox_messages mm JOIN mailboxes mb ON mb.id = mm.mailbox_id WHERE mb.batch_id = 'batch-expired'"},
		{name: "unit_redemptions", query: "SELECT COUNT(*) FROM unit_redemptions WHERE batch_id = 'batch-expired'"},
	}
	for _, assertion := range assertions {
		var count int
		if err := db.db.QueryRowContext(context.Background(), assertion.query).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s rows for expired batch = %d, want 0", assertion.name, count)
		}
	}
	var liveCount, cleanedCount int
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM batches WHERE id = 'batch-live'
	`).Scan(&liveCount); err != nil {
		t.Fatal(err)
	}
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM batches WHERE id = 'batch-cleaned'
	`).Scan(&cleanedCount); err != nil {
		t.Fatal(err)
	}
	if liveCount != 1 || cleanedCount != 1 {
		t.Fatalf("live/cleaned batches = %d/%d, want 1/1", liveCount, cleanedCount)
	}
}

func TestCleanupExpiredBatchesIsIdempotent(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	insertCleanupUser(t, db, "user-expired-2")
	created := now.Add(-48 * time.Hour)
	insertCleanupBatch(t, db, "batch-expired", "user-expired-2", created, created.Add(24*time.Hour), nil)

	if cleaned, err := db.CleanupExpiredBatches(context.Background(), now, 10); err != nil || cleaned != 1 {
		t.Fatalf("first cleanup = %d, %v", cleaned, err)
	}
	if cleaned, err := db.CleanupExpiredBatches(context.Background(), now, 10); err != nil || cleaned != 0 {
		t.Fatalf("second cleanup = %d, %v, want 0", cleaned, err)
	}
}

func TestCleanupExpiredBatchesHonorsLimit(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	for index := 1; index <= 3; index++ {
		userID := "user-limit-" + string(rune('0'+index))
		insertCleanupUser(t, db, userID)
		created := now.Add(-48 * time.Hour)
		insertCleanupBatch(t, db, "batch-"+string(rune('0'+index)), userID, created, created.Add(24*time.Hour), nil)
	}
	if cleaned, err := db.CleanupExpiredBatches(context.Background(), now, 2); err != nil || cleaned != 2 {
		t.Fatalf("limited cleanup = %d, %v, want 2", cleaned, err)
	}
}
