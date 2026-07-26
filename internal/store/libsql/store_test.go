package libsql

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
	_ "modernc.org/sqlite"
)

// These tests would fail if the partial active-batch index were removed or if
// the batches extension_count check allowed a third extension.
func TestDatabaseEnforcesOneActiveBatchPerUser(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchTrial)

	err := insertSecondActiveBatch(db, user.ID, domain.BatchFormal)
	if err == nil {
		t.Fatal("expected unique active batch violation")
	}
}

func TestDatabaseRejectsMoreThanTwoExtensions(t *testing.T) {
	db := openTestStore(t)
	if err := insertBatchWithExtensionCount(db, 3); err == nil {
		t.Fatal("expected extension_count constraint")
	}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "control-plane.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func insertUser(t *testing.T, db *Store, role domain.Role) domain.User {
	t.Helper()
	user := domain.User{
		ID:         "user-1",
		Username:   "user-1",
		Role:       role,
		HomeNodeID: "node-01",
		CreatedAt:  time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC),
	}
	if err := db.exec(context.Background(), `
		INSERT INTO nodes (id, smtp_hostname, imap_hostname, mailbox_capacity, accepting_assignments, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, "node-01", "smtp.mail.test", "imap.mail.test", 100, true, user.CreatedAt); err != nil {
		t.Fatal(err)
	}
	if err := db.exec(context.Background(), `
		INSERT INTO users (id, username, password_hash, role, home_node_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, user.ID, user.Username, "hash", user.Role, user.HomeNodeID, user.CreatedAt); err != nil {
		t.Fatal(err)
	}
	return user
}

func insertActiveBatch(t *testing.T, db *Store, userID string, kind domain.BatchKind) {
	t.Helper()
	if err := insertBatch(db, "batch-1", userID, kind, 0); err != nil {
		t.Fatal(err)
	}
}

func insertSecondActiveBatch(db *Store, userID string, kind domain.BatchKind) error {
	return insertBatch(db, "batch-2", userID, kind, 0)
}

func insertBatchWithExtensionCount(db *Store, extensions int) error {
	if err := db.exec(context.Background(), `
		INSERT INTO nodes (id, smtp_hostname, imap_hostname, mailbox_capacity, accepting_assignments, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, "node-01", "smtp.mail.test", "imap.mail.test", 100, true, time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)); err != nil {
		return err
	}
	if err := db.exec(context.Background(), `
		INSERT INTO users (id, username, password_hash, role, home_node_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, "user-1", "user-1", "hash", domain.RoleUser, "node-01", time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)); err != nil {
		return err
	}
	return insertBatch(db, "batch-1", "user-1", domain.BatchFormal, extensions)
}

func insertBatch(db *Store, id, userID string, kind domain.BatchKind, extensions int) error {
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	return db.exec(context.Background(), `
		INSERT INTO batches (id, user_id, node_id, kind, created_at, expires_at, extension_count)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, id, userID, "node-01", kind, createdAt, createdAt.Add(24*time.Hour), extensions)
}
