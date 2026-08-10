package libsql

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

func openDatabaseAtVersion009(t *testing.T) *sql.DB {
	t.Helper()
	database := openRawTestDatabase(t, "file:"+filepath.Join(t.TempDir(), "version-009.db"))
	ctx := context.Background()
	if _, err := database.ExecContext(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:9] {
		for _, statement := range strings.Split(migration.sql, ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := database.ExecContext(ctx, statement); err != nil {
				t.Fatalf("apply %s: %v", migration.version, err)
			}
		}
		if _, err := database.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, 0)`, migration.version); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func TestMigration010MergesMailboxIdentityWithLocalPart(t *testing.T) {
	database := openDatabaseAtVersion009(t)
	ctx := context.Background()
	createdAt := time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC)
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users (id, username, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?)`,
			[]any{"user-1", "user-1", "hash", domain.RoleUser, unixNano(createdAt)}},
		{`INSERT INTO batches (id, user_id, kind, created_at, expires_at) VALUES (?, ?, ?, ?, ?)`,
			[]any{"batch-1", "user-1", domain.BatchTrial, unixNano(createdAt), unixNano(createdAt.Add(24 * time.Hour))}},
		{`INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			[]any{"box-1", "batch-1", "box-local-1", "box-local-1@mail.test", "hash", "plain", unixNano(createdAt)}},
	}
	for _, statement := range statements {
		if _, err := database.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatalf("seed %q: %v", statement.query, err)
		}
	}
	if err := Migrate(ctx, database, true); err != nil {
		t.Fatal(err)
	}
	var id, nickname string
	if err := database.QueryRowContext(ctx, `SELECT id, nickname FROM mailboxes WHERE address = 'box-local-1@mail.test'`).Scan(&id, &nickname); err != nil {
		t.Fatal(err)
	}
	if id != "box-local-1" || nickname != "" {
		t.Fatalf("migrated mailbox = id %q nickname %q, want box-local-1 / empty", id, nickname)
	}
}

func TestMailboxNicknameRoundTrips(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchTrial)
	now := time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC)
	plaintext := "plain-password"
	mailbox := domain.Mailbox{
		ID: "mailbox-1", BatchID: "batch-1", LocalPart: "mailbox-1",
		Address: "mailbox-1@mail.test", PasswordHash: "hash",
		PasswordPlaintext: &plaintext, Nickname: "工作邮箱", CreatedAt: now,
	}
	ctx := context.Background()
	if err := db.WithTx(ctx, func(tx store.Tx) error {
		return tx.InsertMailbox(ctx, mailbox)
	}); err != nil {
		t.Fatal(err)
	}
	var listed []domain.Mailbox
	if err := db.WithTx(ctx, func(tx store.Tx) error {
		var err error
		listed, err = tx.ListMailboxes(ctx, "batch-1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Nickname != "工作邮箱" {
		t.Fatalf("ListMailboxes = %#v", listed)
	}
	var fetched domain.Mailbox
	if err := db.WithTx(ctx, func(tx store.Tx) error {
		var err error
		fetched, err = tx.GetMailboxForUpdate(ctx, user.ID, "mailbox-1", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if fetched.Nickname != "工作邮箱" || fetched.ID != "mailbox-1" {
		t.Fatalf("GetMailboxForUpdate = %#v", fetched)
	}
}
