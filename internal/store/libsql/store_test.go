package libsql

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/shanghai"
	"github.com/limao/mailcrate/internal/store"
	client "github.com/tursodatabase/libsql-client-go/libsql"
	_ "modernc.org/sqlite"
)

// This fails if the partial active-batch index is removed.
func TestDatabaseEnforcesOneActiveBatchPerUser(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchTrial)

	err := insertSecondActiveBatch(db, user.ID, domain.BatchFormal)
	if err == nil {
		t.Fatal("expected unique active batch violation")
	}
}

func TestDatabaseRejectsBatchExpiryPastThirtySevenDays(t *testing.T) {
	db := openTestStore(t)
	if err := insertBatchWithLifetime(db, 37*24*time.Hour+time.Nanosecond); err == nil {
		t.Fatal("expected 37-day lifetime constraint")
	}
}

func TestDatabaseRejectsDuplicateMailboxAddress(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchTrial)
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	if err := db.exec(context.Background(), `
		INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, "mailbox-1", "batch-1", "uuid-1", "uuid@mail.test", "hash", createdAt); err != nil {
		t.Fatal(err)
	}
	if err := db.exec(context.Background(), `
		INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, "mailbox-2", "batch-1", "uuid-2", "UUID@mail.test", "hash", createdAt); err == nil {
		t.Fatal("expected duplicate mailbox address violation")
	}
}

func TestMigrationCreatesProtocolMessageSchema(t *testing.T) {
	db := openTestStore(t)
	for _, table := range []string{"messages", "mailbox_messages"} {
		var found string
		err := db.db.QueryRowContext(context.Background(), `
			SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?
		`, table).Scan(&found)
		if err != nil {
			t.Fatalf("protocol table %q: %v", table, err)
		}
	}
}

func TestListAdminUsersReturnsOnlyRuntimeMetadataInStableOrder(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	createdAt := time.Date(2026, time.July, 26, 1, 0, 0, 0, time.UTC)
	for index, address := range []string{"secret-one@mail.test", "secret-two@mail.test"} {
		if err := db.exec(context.Background(), `
			INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, password_plaintext, created_at)
			VALUES (?, 'batch-1', ?, ?, ?, ?, ?)
		`, fmt.Sprintf("mailbox-%d", index+1), fmt.Sprintf("secret-%d", index+1), address,
			fmt.Sprintf("secret-hash-%d", index+1), fmt.Sprintf("secret-password-%d", index+1), createdAt); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	start := shanghai.Date(now)
	end := shanghai.Date(now.AddDate(0, 0, 1))
	redemptions := []struct {
		id         string
		purpose    domain.UnitPurpose
		targetDate any
	}{
		{id: "mailbox-unit", purpose: domain.UnitPurposeMailbox},
		{id: "sending-1", purpose: domain.UnitPurposeSending, targetDate: start},
		{id: "sending-2", purpose: domain.UnitPurposeSending, targetDate: start},
		{id: "sending-3", purpose: domain.UnitPurposeSending, targetDate: start},
	}
	for index, redemption := range redemptions {
		if err := db.exec(context.Background(), `
			INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at)
			VALUES (?, ?, 'unit', 0, ?)
		`, redemption.id, []byte{byte(index + 1)}, createdAt); err != nil {
			t.Fatal(err)
		}
		if err := db.exec(context.Background(), `
			INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, target_date, redemption_group, start_date, end_date, units, redeemed_at)
			VALUES (?, ?, 'batch-1', ?, ?, ?, ?, ?, 1, ?)
		`, redemption.id, user.ID, redemption.purpose, redemption.targetDate,
			"group-"+redemption.id, start, end, createdAt); err != nil {
			t.Fatal(err)
		}
	}
	if _, created, err := db.CreateUserIfAbsent(context.Background(), domain.User{
		ID: "admin-1", Username: "admin", PasswordHash: "admin-secret-hash", Role: domain.RoleAdmin,
		CreatedAt: time.Date(2026, time.July, 25, 0, 0, 0, 0, time.UTC),
	}); err != nil || !created {
		t.Fatalf("create admin = %t, %v", created, err)
	}

	users, hasMore, total, err := db.ListAdminUsers(context.Background(), now, 10, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if hasMore {
		t.Fatal("hasMore = true, want false")
	}
	if total != 2 {
		t.Fatalf("total = %d, want 2", total)
	}
	if len(users) != 2 || users[0].ID != "admin-1" || users[1].ID != "user-1" {
		t.Fatalf("admin users = %#v", users)
	}
	if users[0].Batch != nil {
		t.Fatalf("admin batch = %#v, want nil", users[0].Batch)
	}
	batch := users[1].Batch
	if batch == nil || batch.Kind != domain.BatchFormal {
		t.Fatalf("user batch = %#v", batch)
	}
	if batch.MailboxCount != 2 || batch.MailboxUnits != 2 || batch.SendingUnits != 3 {
		t.Fatalf("user aggregate metadata = %#v, want 2 mailboxes, 2 mailbox units, 3 sending units", batch)
	}
	if users[1].Username != "user-1" || users[1].Role != domain.RoleUser {
		t.Fatalf("user runtime metadata = %#v", users[1])
	}

	paged, pagedMore, pagedTotal, err := db.ListAdminUsers(context.Background(), now, 1, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(paged) != 1 || !pagedMore || paged[0].ID != "admin-1" || pagedTotal != 2 {
		t.Fatalf("paged users = %#v, hasMore = %v, total = %d", paged, pagedMore, pagedTotal)
	}
	filtered, filteredMore, filteredTotal, err := db.ListAdminUsers(context.Background(), now, 10, 0, "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filteredMore || filtered[0].Username != "user-1" || filteredTotal != 1 {
		t.Fatalf("filtered users = %#v, hasMore = %v, total = %d", filtered, filteredMore, filteredTotal)
	}
	empty, emptyMore, emptyTotal, err := db.ListAdminUsers(context.Background(), now, 10, 0, "no-such-user")
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 || emptyMore || emptyTotal != 0 {
		t.Fatalf("empty filter users = %#v, hasMore = %v, total = %d", empty, emptyMore, emptyTotal)
	}
}

func TestWithTxRollsBackBatchInsertion(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	rollback := errors.New("rollback")
	err := db.WithTx(context.Background(), func(tx store.Tx) error {
		if err := tx.InsertBatch(context.Background(), domain.Batch{
			ID: "batch-1", UserID: user.ID, Kind: domain.BatchTrial,
			CreatedAt: createdAt, ExpiresAt: createdAt.Add(24 * time.Hour),
		}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("WithTx error = %v, want rollback sentinel", err)
	}
	var count int
	if err := db.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM batches WHERE user_id = ?`, user.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rolled back batch count = %d, want 0", count)
	}
}

// This fails if GetUserForUpdate regresses to a read-only SELECT: a second
// transaction would enter before the first transaction releases the user lock.
func TestGetUserForUpdateSerializesConcurrentTransactions(t *testing.T) {
	db := openTestStore(t)
	db.db.SetMaxOpenConns(2)
	insertUser(t, db, domain.RoleUser)

	firstLocked := make(chan struct{})
	releaseFirst := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- db.WithTx(context.Background(), func(tx store.Tx) error {
			if _, err := tx.GetUserForUpdate(context.Background(), "user-1"); err != nil {
				return err
			}
			close(firstLocked)
			<-releaseFirst
			return nil
		})
	}()
	<-firstLocked

	secondLocked := make(chan struct{})
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- db.WithTx(context.Background(), func(tx store.Tx) error {
			if _, err := tx.GetUserForUpdate(context.Background(), "user-1"); err != nil {
				return err
			}
			close(secondLocked)
			return nil
		})
	}()

	select {
	case <-secondLocked:
		t.Fatal("second transaction acquired user before first transaction committed")
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseFirst)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
}

func TestMigrateIsSafeWhenStoresStartConcurrently(t *testing.T) {
	path := "file:" + filepath.Join(t.TempDir(), "concurrent-migrate.db")
	first := openRawTestDatabase(t, path)
	second := openRawTestDatabase(t, path)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var workers sync.WaitGroup
	for _, database := range []*sql.DB{first, second} {
		workers.Add(1)
		go func(database *sql.DB) {
			defer workers.Done()
			<-start
			errs <- Migrate(context.Background(), database, true)
		}(database)
	}
	close(start)
	workers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Migrate error: %v", err)
		}
	}
	var versions int
	if err := first.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, initialMigrationVersion).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 1 {
		t.Fatalf("migration ledger rows = %d, want 1", versions)
	}
	if err := first.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM schema_migrations`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != len(migrations) {
		t.Fatalf("total migration ledger rows = %d, want %d", versions, len(migrations))
	}
}

func TestFormalActivationMigrationsRepairLegacyDatabaseWithoutLifetimeIndex(t *testing.T) {
	database := openRawTestDatabase(t, "file:"+filepath.Join(t.TempDir(), "legacy-activation.db"))
	ctx := context.Background()
	if _, err := database.ExecContext(ctx, `
		CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)
	`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:3] {
		for _, statement := range strings.Split(migration.sql, ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := database.ExecContext(ctx, statement); err != nil {
				t.Fatalf("apply legacy migration %s: %v", migration.version, err)
			}
		}
		if _, err := database.ExecContext(ctx, `
			INSERT INTO schema_migrations (version, applied_at) VALUES (?, 0)
		`, migration.version); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.ExecContext(ctx, `DROP TABLE activation_codes`); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(ctx, database, true); err != nil {
		t.Fatal(err)
	}
	var tableCount, indexCount int
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'activation_codes'
	`).Scan(&tableCount); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index' AND name = 'activation_codes_one_formal_per_user'
	`).Scan(&indexCount); err != nil {
		t.Fatal(err)
	}
	if tableCount != 1 || indexCount != 0 {
		t.Fatalf("repaired activation schema = %d tables, %d lifetime indexes; want 1, 0", tableCount, indexCount)
	}
}

func TestMigrationDropsFormalLifetimeIndexFromVersion004Database(t *testing.T) {
	database := openRawTestDatabase(t, "file:"+filepath.Join(t.TempDir(), "version-004.db"))
	ctx := context.Background()
	if _, err := database.ExecContext(ctx, `
		CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)
	`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:4] {
		for _, statement := range strings.Split(migration.sql, ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := database.ExecContext(ctx, statement); err != nil {
				t.Fatalf("apply pre-upgrade %s: %v", migration.version, err)
			}
		}
		if _, err := database.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES (?, 0)`, migration.version); err != nil {
			t.Fatal(err)
		}
	}
	var indexCount int
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index' AND name = 'activation_codes_one_formal_per_user'
	`).Scan(&indexCount); err != nil {
		t.Fatal(err)
	}
	if indexCount != 1 {
		t.Fatalf("pre-upgrade lifetime indexes = %d, want 1", indexCount)
	}

	if err := Migrate(ctx, database, true); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'index' AND name = 'activation_codes_one_formal_per_user'
	`).Scan(&indexCount); err != nil {
		t.Fatal(err)
	}
	if indexCount != 0 {
		t.Fatalf("post-upgrade lifetime indexes = %d, want 0", indexCount)
	}
	var migrationCount int
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = '005_allow_repeat_formal_activation'`).Scan(&migrationCount); err != nil {
		t.Fatal(err)
	}
	if migrationCount != 1 {
		t.Fatalf("version 005 ledger rows = %d, want 1", migrationCount)
	}
}

// This checks observable cascade behavior after each statement is forced onto
// a newly opened connection. A connection-local foreign_keys PRAGMA is not
// enough to make this pass.
func TestStoreEnforcesForeignKeysAfterConnectionReplacement(t *testing.T) {
	db := openTestStore(t)
	db.db.SetMaxIdleConns(0)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchTrial)
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	if err := db.exec(context.Background(), `
		INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, "mailbox-1", "batch-1", "uuid-1", "uuid-1@mail.test", "hash", createdAt); err != nil {
		t.Fatal(err)
	}
	if err := db.exec(context.Background(), `DELETE FROM batches WHERE id = ?`, "batch-1"); err != nil {
		t.Fatal(err)
	}
	var mailboxes int
	if err := db.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM mailboxes WHERE batch_id = ?`, "batch-1").Scan(&mailboxes); err != nil {
		t.Fatal(err)
	}
	if mailboxes != 0 {
		t.Fatalf("mailboxes left after batch delete = %d, want 0", mailboxes)
	}
}

func TestMigration006RejectsLegacyExtensionWithoutChangingMeaning(t *testing.T) {
	database := openDatabaseAtVersion005(t)
	seedVersion005Lifecycle(t, database, "extension")

	err := Migrate(context.Background(), database, true)
	if err == nil {
		t.Fatal("expected legacy extension migration rejection")
	}
	if strings.Contains(err.Error(), "extension-code-1") || strings.Contains(err.Error(), "010203") {
		t.Fatalf("migration error leaks activation-code data: %v", err)
	}
	var kind string
	if queryErr := database.QueryRowContext(context.Background(), `
		SELECT kind FROM activation_codes WHERE id = 'extension-code-1'
	`).Scan(&kind); queryErr != nil {
		t.Fatal(queryErr)
	}
	if kind != "extension" {
		t.Fatalf("legacy code kind = %q, want extension", kind)
	}
	var applied int
	if queryErr := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM schema_migrations WHERE version = '006_capacity_foundation'
	`).Scan(&applied); queryErr != nil {
		t.Fatal(queryErr)
	}
	if applied != 0 {
		t.Fatalf("migration 006 ledger rows = %d, want 0", applied)
	}
}

func TestMigration007RemovesNodesWithoutLosingVersion006CapacityData(t *testing.T) {
	database := openDatabaseAtVersion006(t)
	ctx := context.Background()
	createdAt := time.Date(2026, time.July, 30, 1, 2, 3, 4, time.UTC)
	expiresAt := createdAt.Add(9*24*time.Hour + 7*time.Minute)
	cleanedBatchCreatedAt := createdAt.Add(-48 * time.Hour)
	cleanedBatchExpiresAt := cleanedBatchCreatedAt.Add(24 * time.Hour)
	cleanedAt := cleanedBatchExpiresAt.Add(5 * time.Minute)
	plaintext := "preserved-plaintext"
	formalRedeemedAt := createdAt.Add(time.Hour)
	unitRedeemedAt := createdAt.Add(2 * time.Hour)
	sendingRedeemedAt := createdAt.Add(3 * time.Hour)
	externalIdentityCreatedAt := createdAt.Add(-time.Hour)
	auditCreatedAt := createdAt.Add(4 * time.Hour)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO nodes (id, smtp_hostname, imap_hostname, user_capacity, accepting_assignments, healthy, created_at)
		  VALUES (?, ?, ?, ?, 1, 1, ?)`, []any{"node-01", "smtp.mail.test", "imap.mail.test", 10, unixNano(createdAt)}},
		{`INSERT INTO users (id, username, password_hash, role, home_node_id, created_at)
		  VALUES (?, ?, ?, ?, ?, ?)`, []any{"user-1", "user-1", "user-hash", domain.RoleUser, "node-01", unixNano(createdAt)}},
		{`INSERT INTO external_identities (id, user_id, provider, provider_subject, created_at)
		  VALUES (?, ?, ?, ?, ?)`, []any{"identity-1", "user-1", "oidc", "subject-1", unixNano(externalIdentityCreatedAt)}},
		{`INSERT INTO batches (id, user_id, node_id, kind, created_at, expires_at, extension_count)
		  VALUES (?, ?, ?, ?, ?, ?, 2)`, []any{"batch-1", "user-1", "node-01", domain.BatchFormal, unixNano(createdAt), unixNano(expiresAt)}},
		{`INSERT INTO batches (id, user_id, node_id, kind, created_at, expires_at, extension_count, cleaned_at)
		  VALUES (?, ?, ?, ?, ?, ?, 1, ?)`, []any{"batch-cleaned", "user-1", "node-01", domain.BatchTrial, unixNano(cleanedBatchCreatedAt), unixNano(cleanedBatchExpiresAt), unixNano(cleanedAt)}},
		{`INSERT INTO mailboxes (id, batch_id, node_id, local_part, address, password_hash, password_plaintext, created_at)
		  VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, []any{"mailbox-1", "batch-1", "node-01", "mailbox-1", "mailbox-1@mail.test", "mailbox-hash", plaintext, unixNano(createdAt)}},
		{`INSERT INTO activation_codes (id, code_hash, kind, created_at, expires_at, redeemed_by_user_id, redeemed_at)
		  VALUES (?, ?, 'formal', ?, ?, ?, ?)`, []any{"formal-code-1", []byte{1, 2, 3}, unixNano(createdAt), unixNano(expiresAt), "user-1", unixNano(formalRedeemedAt)}},
		{`INSERT INTO activation_codes (id, code_hash, kind, created_at, expires_at, redeemed_by_user_id, redeemed_at)
		  VALUES (?, ?, 'unit', ?, ?, ?, ?)`, []any{"unit-code-1", []byte{4, 5, 6}, unixNano(createdAt), unixNano(expiresAt), "user-1", unixNano(unitRedeemedAt)}},
		{`INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at)
		  VALUES (?, ?, 'formal', 1, ?)`, []any{"disabled-code-1", []byte{7, 8, 9}, unixNano(createdAt)}},
		{`INSERT INTO activation_codes (id, code_hash, kind, created_at, expires_at, redeemed_by_user_id, redeemed_at)
		  VALUES (?, ?, 'unit', ?, ?, ?, ?)`, []any{"sending-code-1", []byte{10, 11, 12}, unixNano(createdAt), unixNano(expiresAt), "user-1", unixNano(sendingRedeemedAt)}},
		{`INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, redeemed_at)
		  VALUES (?, ?, ?, 'mailbox', ?)`, []any{"unit-code-1", "user-1", "batch-1", unixNano(unitRedeemedAt)}},
		{`INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, target_date, redeemed_at)
		  VALUES (?, ?, ?, 'sending', ?, ?)`, []any{"sending-code-1", "user-1", "batch-1", "2026-08-01", unixNano(sendingRedeemedAt)}},
		{`INSERT INTO audit_events (id, actor_user_id, action, subject_type, subject_id, metadata_json, created_at)
		  VALUES (?, ?, ?, ?, ?, ?, ?)`, []any{"audit-1", "user-1", "batch.inspect", "batch", "batch-1", `{"source":"migration"}`, unixNano(auditCreatedAt)}},
	} {
		if _, err := database.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}

	if err := Migrate(ctx, database, true); err != nil {
		t.Fatal(err)
	}

	assertTableMissing(t, database, "nodes")
	for table, columns := range map[string][]string{
		"users":     {"home_node_id"},
		"batches":   {"node_id", "extension_count"},
		"mailboxes": {"node_id"},
	} {
		for _, column := range columns {
			assertColumnMissing(t, database, table, column)
		}
	}

	var username, userHash, role string
	var userCreatedAt int64
	if err := database.QueryRowContext(ctx, `SELECT username, password_hash, role, created_at FROM users WHERE id = 'user-1'`).Scan(
		&username, &userHash, &role, &userCreatedAt,
	); err != nil {
		t.Fatal(err)
	}
	if username != "user-1" || userHash != "user-hash" || role != string(domain.RoleUser) || userCreatedAt != unixNano(createdAt) {
		t.Fatalf("preserved user = %q %q %q %d", username, userHash, role, userCreatedAt)
	}

	var batchKind string
	var batchCreatedAt, batchExpiresAt int64
	if err := database.QueryRowContext(ctx, `SELECT kind, created_at, expires_at FROM batches WHERE id = 'batch-1'`).Scan(
		&batchKind, &batchCreatedAt, &batchExpiresAt,
	); err != nil {
		t.Fatal(err)
	}
	if batchKind != string(domain.BatchFormal) || batchCreatedAt != unixNano(createdAt) || batchExpiresAt != unixNano(expiresAt) {
		t.Fatalf("preserved batch = %q %d %d", batchKind, batchCreatedAt, batchExpiresAt)
	}
	var cleanedKind string
	var persistedCleanedCreatedAt, persistedCleanedExpiresAt, persistedCleanedAt int64
	if err := database.QueryRowContext(ctx, `
		SELECT kind, created_at, expires_at, cleaned_at FROM batches WHERE id = 'batch-cleaned'
	`).Scan(&cleanedKind, &persistedCleanedCreatedAt, &persistedCleanedExpiresAt, &persistedCleanedAt); err != nil {
		t.Fatal(err)
	}
	if cleanedKind != string(domain.BatchTrial) || persistedCleanedCreatedAt != unixNano(cleanedBatchCreatedAt) ||
		persistedCleanedExpiresAt != unixNano(cleanedBatchExpiresAt) || persistedCleanedAt != unixNano(cleanedAt) {
		t.Fatalf("preserved cleaned batch = %q %d %d %d", cleanedKind, persistedCleanedCreatedAt, persistedCleanedExpiresAt, persistedCleanedAt)
	}

	var localPart, address, mailboxHash string
	var mailboxPlaintext sql.NullString
	var mailboxCreatedAt int64
	if err := database.QueryRowContext(ctx, `SELECT local_part, address, password_hash, password_plaintext, created_at FROM mailboxes WHERE id = 'mailbox-1'`).Scan(
		&localPart, &address, &mailboxHash, &mailboxPlaintext, &mailboxCreatedAt,
	); err != nil {
		t.Fatal(err)
	}
	if localPart != "mailbox-1" || address != "mailbox-1@mail.test" || mailboxHash != "mailbox-hash" ||
		!mailboxPlaintext.Valid || mailboxPlaintext.String != plaintext || mailboxCreatedAt != unixNano(createdAt) {
		t.Fatalf("preserved mailbox = %q %q %q %#v %d", localPart, address, mailboxHash, mailboxPlaintext, mailboxCreatedAt)
	}

	var formalCount, unitCount, disabledCount, redemptionCount, sendingRedemptionCount int
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM activation_codes
		WHERE id = 'formal-code-1' AND code_hash = ? AND kind = 'formal' AND expires_at = ?
		  AND redeemed_by_user_id = 'user-1' AND redeemed_at = ?
	`, []byte{1, 2, 3}, unixNano(expiresAt), unixNano(formalRedeemedAt)).Scan(&formalCount); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM activation_codes
		WHERE id = 'unit-code-1' AND code_hash = ? AND kind = 'unit' AND expires_at = ?
		  AND redeemed_by_user_id = 'user-1' AND redeemed_at = ?
	`, []byte{4, 5, 6}, unixNano(expiresAt), unixNano(unitRedeemedAt)).Scan(&unitCount); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM activation_codes
		WHERE id = 'disabled-code-1' AND code_hash = ? AND kind = 'formal' AND disabled = 1
		  AND created_at = ? AND expires_at IS NULL AND redeemed_by_user_id IS NULL AND redeemed_at IS NULL
	`, []byte{7, 8, 9}, unixNano(createdAt)).Scan(&disabledCount); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM unit_redemptions
		WHERE code_id = 'unit-code-1' AND user_id = 'user-1' AND batch_id = 'batch-1'
		  AND purpose = 'mailbox' AND target_date IS NULL AND redeemed_at = ?
	`, unixNano(unitRedeemedAt)).Scan(&redemptionCount); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM unit_redemptions
		WHERE code_id = 'sending-code-1' AND user_id = 'user-1' AND batch_id = 'batch-1'
		  AND purpose = 'sending' AND target_date = '2026-08-01' AND redeemed_at = ?
	`, unixNano(sendingRedeemedAt)).Scan(&sendingRedemptionCount); err != nil {
		t.Fatal(err)
	}
	if formalCount != 1 || unitCount != 1 || disabledCount != 1 || redemptionCount != 1 || sendingRedemptionCount != 1 {
		t.Fatalf("preserved codes/redemptions = formal %d, unit %d, disabled %d, mailbox %d, sending %d", formalCount, unitCount, disabledCount, redemptionCount, sendingRedemptionCount)
	}

	var provider, providerSubject string
	var persistedIdentityCreatedAt int64
	if err := database.QueryRowContext(ctx, `
		SELECT provider, provider_subject, created_at FROM external_identities
		WHERE id = 'identity-1' AND user_id = 'user-1'
	`).Scan(&provider, &providerSubject, &persistedIdentityCreatedAt); err != nil {
		t.Fatal(err)
	}
	if provider != "oidc" || providerSubject != "subject-1" || persistedIdentityCreatedAt != unixNano(externalIdentityCreatedAt) {
		t.Fatalf("preserved external identity = %q %q %d", provider, providerSubject, persistedIdentityCreatedAt)
	}

	var actorUserID, action, subjectType, subjectID, metadataJSON string
	var persistedAuditCreatedAt int64
	if err := database.QueryRowContext(ctx, `
		SELECT actor_user_id, action, subject_type, subject_id, metadata_json, created_at
		FROM audit_events WHERE id = 'audit-1'
	`).Scan(&actorUserID, &action, &subjectType, &subjectID, &metadataJSON, &persistedAuditCreatedAt); err != nil {
		t.Fatal(err)
	}
	if actorUserID != "user-1" || action != "batch.inspect" || subjectType != "batch" || subjectID != "batch-1" ||
		metadataJSON != `{"source":"migration"}` || persistedAuditCreatedAt != unixNano(auditCreatedAt) {
		t.Fatalf("preserved audit = %q %q %q %q %q %d", actorUserID, action, subjectType, subjectID, metadataJSON, persistedAuditCreatedAt)
	}

	if _, err := database.ExecContext(ctx, `DELETE FROM batches WHERE id = 'batch-1'`); err != nil {
		t.Fatal(err)
	}
	var mailboxes, redemptions int
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM mailboxes WHERE batch_id = 'batch-1'`).Scan(&mailboxes); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM unit_redemptions WHERE batch_id = 'batch-1'`).Scan(&redemptions); err != nil {
		t.Fatal(err)
	}
	if mailboxes != 0 || redemptions != 0 {
		t.Fatalf("batch cascade left %d mailboxes and %d redemptions", mailboxes, redemptions)
	}
	rows, err := database.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("migration 007 left a foreign key violation")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestMailboxPlaintextRoundTripsNullableAndUpdatesAtomically(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	createdAt := time.Date(2026, time.July, 30, 1, 0, 0, 0, time.UTC)
	plaintext := "current-password"

	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		for _, mailbox := range []domain.Mailbox{
			{
				ID: "mailbox-plain", BatchID: "batch-1", LocalPart: "plain",
				Address: "plain@mail.test", PasswordHash: "plain-hash", PasswordPlaintext: &plaintext, CreatedAt: createdAt,
			},
			{
				ID: "mailbox-migrated", BatchID: "batch-1", LocalPart: "migrated",
				Address: "migrated@mail.test", PasswordHash: "migrated-hash", CreatedAt: createdAt,
			},
		} {
			if err := tx.InsertMailbox(context.Background(), mailbox); err != nil {
				return err
			}
		}
		return tx.UpdateMailboxPassword(context.Background(), "mailbox-plain", "rotated-hash", "rotated-password")
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		mailboxes, err := tx.ListMailboxes(context.Background(), "batch-1")
		if err != nil {
			return err
		}
		if len(mailboxes) != 2 {
			t.Fatalf("mailbox count = %d, want 2", len(mailboxes))
		}
		if mailboxes[0].ID != "mailbox-migrated" || mailboxes[0].PasswordPlaintext != nil {
			t.Fatalf("migrated mailbox = %#v", mailboxes[0])
		}
		if mailboxes[1].ID != "mailbox-plain" || mailboxes[1].PasswordHash != "rotated-hash" ||
			mailboxes[1].PasswordPlaintext == nil || *mailboxes[1].PasswordPlaintext != "rotated-password" {
			t.Fatalf("plaintext mailbox = %#v", mailboxes[1])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUnitRedemptionConsumesAllCodesAtomically(t *testing.T) {
	db := openTestStore(t)
	insertUser(t, db, domain.RoleUser)
	now := time.Date(2026, time.July, 30, 2, 0, 0, 0, time.UTC)
	validHash := bytes.Repeat([]byte{1}, sha256.Size)
	formalHash := bytes.Repeat([]byte{2}, sha256.Size)
	missingHash := bytes.Repeat([]byte{3}, sha256.Size)
	expiredHash := bytes.Repeat([]byte{4}, sha256.Size)
	redeemedHash := bytes.Repeat([]byte{5}, sha256.Size)
	expiredAt := now
	redeemedBy := "user-1"
	redeemedAt := now.Add(-time.Minute)
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		for _, code := range []domain.ActivationCode{
			{ID: "unit-code-1", CodeHash: validHash, Kind: domain.ActivationCodeUnit, CreatedAt: now},
			{ID: "formal-code-1", CodeHash: formalHash, Kind: domain.ActivationCodeFormal, CreatedAt: now},
			{ID: "expired-unit-code", CodeHash: expiredHash, Kind: domain.ActivationCodeUnit, CreatedAt: now.Add(-time.Hour), ExpiresAt: &expiredAt},
			{ID: "redeemed-unit-code", CodeHash: redeemedHash, Kind: domain.ActivationCodeUnit, CreatedAt: now.Add(-time.Hour), RedeemedByUserID: &redeemedBy, RedeemedAt: &redeemedAt},
		} {
			if err := tx.InsertActivationCode(context.Background(), code); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		hashes [][]byte
		want   error
	}{
		{hashes: [][]byte{validHash, missingHash}, want: store.ErrNotFound},
		{hashes: [][]byte{validHash, formalHash}, want: store.ErrNotFound},
		{hashes: [][]byte{validHash, expiredHash}, want: store.ErrNotFound},
		{hashes: [][]byte{validHash, redeemedHash}, want: store.ErrNotFound},
		{hashes: [][]byte{validHash, validHash}, want: store.ErrConflict},
	} {
		err := db.WithTx(context.Background(), func(tx store.Tx) error {
			_, err := tx.ConsumeUnitCodes(context.Background(), test.hashes, "user-1", now)
			return err
		})
		if !errors.Is(err, test.want) {
			t.Fatalf("ConsumeUnitCodes(%d hashes) error = %v, want %v", len(test.hashes), err, test.want)
		}
		var redeemed bool
		if err := db.db.QueryRowContext(context.Background(), `
			SELECT redeemed_at IS NOT NULL FROM activation_codes WHERE id = 'unit-code-1'
		`).Scan(&redeemed); err != nil {
			t.Fatal(err)
		}
		if redeemed {
			t.Fatal("valid unit code was consumed by a rejected operation")
		}
	}

	var consumed []domain.ActivationCode
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		var err error
		consumed, err = tx.ConsumeUnitCodes(context.Background(), [][]byte{validHash}, "user-1", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(consumed) != 1 || consumed[0].ID != "unit-code-1" || consumed[0].RedeemedByUserID == nil ||
		*consumed[0].RedeemedByUserID != "user-1" {
		t.Fatalf("consumed unit codes = %#v", consumed)
	}
}

func TestConsumeUnitCodesRejectsInvalidInputBeforeBuildingSQL(t *testing.T) {
	db := openTestStore(t)
	insertUser(t, db, domain.RoleUser)
	now := time.Date(2026, time.July, 30, 2, 10, 0, 0, time.UTC)

	for _, test := range []struct {
		name   string
		hashes [][]byte
	}{
		{name: "empty"},
		{name: "too many", hashes: make([][]byte, 4001)},
		{name: "duplicate", hashes: [][]byte{bytes.Repeat([]byte{1}, sha256.Size), bytes.Repeat([]byte{1}, sha256.Size)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for index := range test.hashes {
				if test.hashes[index] == nil {
					test.hashes[index] = bytes.Repeat([]byte{byte(index + 1)}, sha256.Size)
				}
			}
			err := db.WithTx(context.Background(), func(tx store.Tx) error {
				_, err := tx.ConsumeUnitCodes(context.Background(), test.hashes, "user-1", now)
				return err
			})
			if !errors.Is(err, store.ErrConflict) {
				t.Fatalf("ConsumeUnitCodes error = %v, want store.ErrConflict", err)
			}
		})
	}
}

func TestConsumeUnitCodesAcceptsOneHundredCodes(t *testing.T) {
	db := openTestStore(t)
	insertUser(t, db, domain.RoleUser)
	now := time.Date(2026, time.July, 30, 2, 15, 0, 0, time.UTC)
	hashes := make([][]byte, 100)
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		for index := range hashes {
			hashes[index] = bytes.Repeat([]byte{byte(index + 1)}, sha256.Size)
			if err := tx.InsertActivationCode(context.Background(), domain.ActivationCode{
				ID: fmt.Sprintf("bounded-unit-%03d", index), CodeHash: hashes[index],
				Kind: domain.ActivationCodeUnit, CreatedAt: now,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		codes, err := tx.ConsumeUnitCodes(context.Background(), hashes, "user-1", now)
		if err != nil {
			return err
		}
		if len(codes) != 100 {
			t.Fatalf("consumed codes = %d, want 100", len(codes))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConsumeUnitCodesRollsBackMismatchWhenCallerCommits(t *testing.T) {
	db := openTestStore(t)
	insertUser(t, db, domain.RoleUser)
	now := time.Date(2026, time.July, 30, 2, 20, 0, 0, time.UTC)
	validHash := bytes.Repeat([]byte{1}, sha256.Size)
	missingHash := bytes.Repeat([]byte{2}, sha256.Size)
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertActivationCode(context.Background(), domain.ActivationCode{
			ID: "savepoint-valid-unit", CodeHash: validHash,
			Kind: domain.ActivationCodeUnit, CreatedAt: now,
		})
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		_, err := tx.ConsumeUnitCodes(context.Background(), [][]byte{validHash, missingHash}, "user-1", now)
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("ConsumeUnitCodes error = %v, want store.ErrNotFound", err)
		}
		return tx.InsertActivationCode(context.Background(), domain.ActivationCode{
			ID: "after-mismatch", CodeHash: bytes.Repeat([]byte{3}, sha256.Size),
			Kind: domain.ActivationCodeUnit, CreatedAt: now,
		})
	}); err != nil {
		t.Fatal(err)
	}

	assertActivationCodeUnredeemed(t, db.db, "savepoint-valid-unit")
	assertActivationCodeUnredeemed(t, db.db, "after-mismatch")
}

func TestConsumeUnitCodesRollsBackReadbackFailureWhenCallerCommits(t *testing.T) {
	db := openTestStore(t)
	insertUser(t, db, domain.RoleUser)
	now := time.Date(2026, time.July, 30, 2, 25, 0, 0, time.UTC)
	hash := bytes.Repeat([]byte{1}, sha256.Size)
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertActivationCode(context.Background(), domain.ActivationCode{
			ID: "readback-unit", CodeHash: hash, Kind: domain.ActivationCodeUnit, CreatedAt: now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.exec(context.Background(), `
		CREATE TRIGGER delete_consumed_code
		AFTER UPDATE OF redeemed_at ON activation_codes
		WHEN NEW.id = 'readback-unit'
		BEGIN
			DELETE FROM activation_codes WHERE id = NEW.id;
		END
	`); err != nil {
		t.Fatal(err)
	}

	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		if _, err := tx.ConsumeUnitCodes(context.Background(), [][]byte{hash}, "user-1", now); err == nil {
			t.Fatal("expected readback failure")
		}
		return tx.InsertActivationCode(context.Background(), domain.ActivationCode{
			ID: "after-readback", CodeHash: bytes.Repeat([]byte{2}, sha256.Size),
			Kind: domain.ActivationCodeUnit, CreatedAt: now,
		})
	}); err != nil {
		t.Fatal(err)
	}

	assertActivationCodeUnredeemed(t, db.db, "readback-unit")
	assertActivationCodeUnredeemed(t, db.db, "after-readback")
}

func TestUnitRedemptionConcurrentConsumptionHasOneWinner(t *testing.T) {
	db := openTestStore(t)
	db.db.SetMaxOpenConns(2)
	insertUser(t, db, domain.RoleUser)
	now := time.Date(2026, time.July, 30, 2, 30, 0, 0, time.UTC)
	hashes := make([][]byte, 32)
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		for index := range hashes {
			hashes[index] = bytes.Repeat([]byte{byte(index + 1)}, sha256.Size)
			if err := tx.InsertActivationCode(context.Background(), domain.ActivationCode{
				ID: fmt.Sprintf("concurrent-unit-%02d", index), CodeHash: hashes[index],
				Kind: domain.ActivationCodeUnit, CreatedAt: now,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- db.WithTx(context.Background(), func(tx store.Tx) error {
				_, err := tx.ConsumeUnitCodes(context.Background(), hashes, "user-1", now)
				return err
			})
		}()
	}
	close(start)

	var successes, rejected int
	for range 2 {
		switch err := <-results; {
		case err == nil:
			successes++
		case errors.Is(err, store.ErrNotFound):
			rejected++
		default:
			t.Fatalf("concurrent ConsumeUnitCodes error = %v, want store.ErrNotFound", err)
		}
	}
	if successes != 1 || rejected != 1 {
		t.Fatalf("concurrent outcomes = %d success, %d rejected; want one each", successes, rejected)
	}

	var redeemed int
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM activation_codes
		WHERE kind = 'unit' AND redeemed_by_user_id = 'user-1' AND redeemed_at = ?
	`, unixNano(now)).Scan(&redeemed); err != nil {
		t.Fatal(err)
	}
	if redeemed != len(hashes) {
		t.Fatalf("redeemed codes = %d, want %d", redeemed, len(hashes))
	}
}

func TestInsertUnitRedemptionRejectsInvalidWindowsAndGroups(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	now := time.Date(2026, time.July, 30, 3, 0, 0, 0, time.UTC)
	start := "2026-07-30"
	end := "2026-08-01"
	redemption := domain.UnitRedemption{
		CodeID: "code-1", UserID: user.ID, BatchID: "batch-1",
		Purpose: domain.UnitPurposeSending, RedemptionGroup: "group-1",
		StartDate: &start, EndDate: &end, Units: 1, RedeemedAt: now,
	}
	for _, mutate := range []func(*domain.UnitRedemption){
		func(r *domain.UnitRedemption) { r.RedemptionGroup = "" },
		func(r *domain.UnitRedemption) { r.Units = 0 },
		func(r *domain.UnitRedemption) { bad := "not-a-date"; r.StartDate = &bad },
		func(r *domain.UnitRedemption) { r.EndDate = nil },
	} {
		broken := redemption
		mutate(&broken)
		err := db.WithTx(context.Background(), func(tx store.Tx) error {
			return tx.InsertUnitRedemption(context.Background(), broken)
		})
		if !errors.Is(err, store.ErrConflict) {
			t.Fatalf("InsertUnitRedemption(%#v) error = %v, want ErrConflict", broken, err)
		}
	}
}

func TestUnitRedemptionRequiresConsumedUnitCode(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	now := time.Date(2026, time.July, 30, 3, 30, 0, 0, time.UTC)
	if err := db.exec(context.Background(), `
		INSERT INTO users (id, username, password_hash, role, created_at)
		VALUES ('user-2', 'user-2', 'hash', 'user', ?)
	`, now); err != nil {
		t.Fatal(err)
	}

	formalHash := bytes.Repeat([]byte{1}, sha256.Size)
	unusedHash := bytes.Repeat([]byte{2}, sha256.Size)
	otherUserHash := bytes.Repeat([]byte{3}, sha256.Size)
	eligibleHash := bytes.Repeat([]byte{4}, sha256.Size)
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		for _, code := range []domain.ActivationCode{
			{ID: "formal-redemption-code", CodeHash: formalHash, Kind: domain.ActivationCodeFormal, CreatedAt: now},
			{ID: "unused-unit-redemption-code", CodeHash: unusedHash, Kind: domain.ActivationCodeUnit, CreatedAt: now},
			{ID: "other-user-redemption-code", CodeHash: otherUserHash, Kind: domain.ActivationCodeUnit, CreatedAt: now},
			{ID: "eligible-redemption-code", CodeHash: eligibleHash, Kind: domain.ActivationCodeUnit, CreatedAt: now},
		} {
			if err := tx.InsertActivationCode(context.Background(), code); err != nil {
				return err
			}
		}
		if _, err := tx.ConsumeActivationCode(context.Background(), formalHash, user.ID, now); err != nil {
			return err
		}
		if _, err := tx.ConsumeUnitCodes(context.Background(), [][]byte{otherUserHash}, "user-2", now); err != nil {
			return err
		}
		_, err := tx.ConsumeUnitCodes(context.Background(), [][]byte{eligibleHash}, user.ID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	start := "2026-07-30"
	end := "2026-08-01"
	for _, test := range []struct {
		name   string
		codeID string
	}{
		{name: "formal", codeID: "formal-redemption-code"},
		{name: "unused unit", codeID: "unused-unit-redemption-code"},
		{name: "other user", codeID: "other-user-redemption-code"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := db.WithTx(context.Background(), func(tx store.Tx) error {
				return tx.InsertUnitRedemption(context.Background(), domain.UnitRedemption{
					CodeID: test.codeID, UserID: user.ID, BatchID: "batch-1",
					Purpose: domain.UnitPurposeMailbox, RedemptionGroup: "group-1",
					StartDate: &start, EndDate: &end, Units: 1, RedeemedAt: now,
				})
			})
			if !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("ineligible %q code %q error = %v, want ErrNotFound", "mailbox", test.codeID, err)
			}
		})
	}

	redemption := domain.UnitRedemption{
		CodeID: "eligible-redemption-code", UserID: user.ID, BatchID: "batch-1",
		Purpose: domain.UnitPurposeMailbox, RedemptionGroup: "group-2",
		StartDate: &start, EndDate: &end, Units: 1, RedeemedAt: now,
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertUnitRedemption(context.Background(), redemption)
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertUnitRedemption(context.Background(), redemption)
	}); err == nil {
		t.Fatal("recorded duplicate unit redemption")
	}
}

func TestInsertUnitRedemptionRejectsNonCanonicalWindows(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	now := time.Date(2026, time.July, 30, 3, 45, 0, 0, time.UTC)
	end := "2026-08-01"
	for index, startDate := range []string{"2026-8-1", "2026-02-30", ""} {
		t.Run(fmt.Sprintf("date_%d", index), func(t *testing.T) {
			err := db.WithTx(context.Background(), func(tx store.Tx) error {
				return tx.InsertUnitRedemption(context.Background(), domain.UnitRedemption{
					CodeID: "unused-code", UserID: user.ID, BatchID: "batch-1",
					Purpose: domain.UnitPurposeSending, RedemptionGroup: "group-1",
					StartDate: &startDate, EndDate: &end, Units: 1, RedeemedAt: now,
				})
			})
			if !errors.Is(err, store.ErrConflict) {
				t.Fatalf("InsertUnitRedemption(%q) error = %v, want store.ErrConflict", startDate, err)
			}
		})
	}
}

func TestConsumeActivationCodeReturnsRedeemedState(t *testing.T) {
	db := openTestStore(t)
	insertUser(t, db, domain.RoleUser)
	now := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	codeHash := []byte("hashed-code")
	if err := db.exec(context.Background(), `
		INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, "code-1", codeHash, domain.ActivationCodeFormal, false, now); err != nil {
		t.Fatal(err)
	}
	var consumed domain.ActivationCode
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		var err error
		consumed, err = tx.ConsumeActivationCode(context.Background(), codeHash, "user-1", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if consumed.RedeemedByUserID == nil || *consumed.RedeemedByUserID != "user-1" {
		t.Fatalf("RedeemedByUserID = %v, want user-1", consumed.RedeemedByUserID)
	}
	if consumed.RedeemedAt == nil || !consumed.RedeemedAt.Equal(now) || consumed.RedeemedAt.Location() != time.UTC {
		t.Fatalf("RedeemedAt = %v, want UTC %v", consumed.RedeemedAt, now)
	}
}

func TestInsertActivationCodePersistsOnlyDigestAndMetadata(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC)
	digest := sha256.Sum256([]byte("pepper and canonical plaintext"))
	code := domain.ActivationCode{
		ID: "code-1", CodeHash: digest[:], Kind: domain.ActivationCodeFormal,
		CreatedAt: now,
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertActivationCode(context.Background(), code)
	}); err != nil {
		t.Fatal(err)
	}

	var storedHash []byte
	var kind domain.ActivationCodeKind
	var createdAt int64
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT code_hash, kind, created_at FROM activation_codes WHERE id = ?
	`, code.ID).Scan(&storedHash, &kind, &createdAt); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(storedHash, digest[:]) || kind != domain.ActivationCodeFormal || fromUnixNano(createdAt) != now {
		t.Fatalf("persisted activation code = %x, %q, %v", storedHash, kind, fromUnixNano(createdAt))
	}
	var plaintextColumns int
	if err := db.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM pragma_table_info('activation_codes')
		WHERE lower(name) IN ('code', 'plain_code', 'plaintext')
	`).Scan(&plaintextColumns); err != nil {
		t.Fatal(err)
	}
	if plaintextColumns != 0 {
		t.Fatalf("activation_codes has %d plaintext-bearing columns", plaintextColumns)
	}
}

func TestConsumeActivationCodeAllowsSeparateFormalCodesForSameUser(t *testing.T) {
	db := openTestStore(t)
	insertUser(t, db, domain.RoleUser)
	if _, created, err := db.CreateUserIfAbsent(context.Background(), domain.User{
		ID: "user-2", Username: "user-2", PasswordHash: "hash", Role: domain.RoleUser,
		CreatedAt: time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC),
	}); err != nil || !created {
		t.Fatalf("create second user = %t, %v", created, err)
	}
	now := time.Date(2026, time.July, 28, 1, 0, 0, 0, time.UTC)
	firstHash := sha256.Sum256([]byte("first"))
	secondHash := sha256.Sum256([]byte("second"))
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		for _, code := range []domain.ActivationCode{
			{ID: "code-1", CodeHash: firstHash[:], Kind: domain.ActivationCodeFormal, CreatedAt: now},
			{ID: "code-2", CodeHash: secondHash[:], Kind: domain.ActivationCodeFormal, CreatedAt: now},
		} {
			if err := tx.InsertActivationCode(context.Background(), code); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		_, err := tx.ConsumeActivationCode(context.Background(), firstHash[:], "user-1", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		_, err := tx.ConsumeActivationCode(context.Background(), secondHash[:], "user-1", now)
		return err
	}); err != nil {
		t.Fatalf("second formal consumption error = %v, want success", err)
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		_, err := tx.ConsumeActivationCode(context.Background(), secondHash[:], "user-2", now)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("reused second code error = %v, want store.ErrNotFound", err)
	}
}

func TestDisableActivationCodeHandlesMissingDisabledAndRedeemedWithoutChangingOtherRows(t *testing.T) {
	db := openTestStore(t)
	insertUser(t, db, domain.RoleUser)
	now := time.Date(2026, time.July, 28, 2, 0, 0, 0, time.UTC)
	hashes := map[string][]byte{
		"active":   bytes.Repeat([]byte{1}, sha256.Size),
		"disabled": bytes.Repeat([]byte{2}, sha256.Size),
		"redeemed": bytes.Repeat([]byte{3}, sha256.Size),
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		for _, code := range []domain.ActivationCode{
			{ID: "active-code", CodeHash: hashes["active"], Kind: domain.ActivationCodeFormal, CreatedAt: now},
			{ID: "disabled-code", CodeHash: hashes["disabled"], Kind: domain.ActivationCodeFormal, Disabled: true, CreatedAt: now},
			{ID: "redeemed-code", CodeHash: hashes["redeemed"], Kind: domain.ActivationCodeFormal, CreatedAt: now},
		} {
			if err := tx.InsertActivationCode(context.Background(), code); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		_, err := tx.ConsumeActivationCode(context.Background(), hashes["redeemed"], "user-1", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name    string
		codeID  string
		wantErr error
	}{
		{name: "missing", codeID: "missing-code", wantErr: store.ErrNotFound},
		{name: "already disabled", codeID: "disabled-code", wantErr: store.ErrConflict},
		{name: "already redeemed", codeID: "redeemed-code", wantErr: store.ErrConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := db.WithTx(context.Background(), func(tx store.Tx) error {
				return tx.DisableActivationCode(context.Background(), test.codeID)
			}); !errors.Is(err, test.wantErr) {
				t.Fatalf("DisableActivationCode(%q) error = %v, want %v", test.codeID, err, test.wantErr)
			}
		})
	}
	if err := db.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.DisableActivationCode(context.Background(), "active-code")
	}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		id           string
		wantDisabled bool
		wantRedeemed bool
	}{
		{id: "active-code", wantDisabled: true},
		{id: "disabled-code", wantDisabled: true},
		{id: "redeemed-code", wantRedeemed: true},
	} {
		var disabled, redeemed bool
		if err := db.db.QueryRowContext(context.Background(), `
			SELECT disabled, redeemed_at IS NOT NULL FROM activation_codes WHERE id = ?
		`, test.id).Scan(&disabled, &redeemed); err != nil {
			t.Fatal(err)
		}
		if disabled != test.wantDisabled || redeemed != test.wantRedeemed {
			t.Fatalf("code %q state = disabled %t, redeemed %t; want %t, %t", test.id, disabled, redeemed, test.wantDisabled, test.wantRedeemed)
		}
	}
}

func TestCreateUserIfAbsentPreservesExistingRoleAndPassword(t *testing.T) {
	db := openTestStore(t)
	createdAt := time.Date(2026, time.July, 27, 0, 0, 0, 0, time.UTC)
	original := domain.User{
		ID: "bootstrap-1", Username: "admin", PasswordHash: "original-hash",
		Role: domain.RoleUser, CreatedAt: createdAt,
	}
	got, created, err := db.CreateUserIfAbsent(context.Background(), original)
	if err != nil {
		t.Fatal(err)
	}
	if !created || got.ID != original.ID {
		t.Fatalf("first create = %#v, %t; want inserted bootstrap-1", got, created)
	}

	replacement := domain.User{
		ID: "bootstrap-2", Username: "ADMIN", PasswordHash: "replacement-hash",
		Role: domain.RoleAdmin, CreatedAt: createdAt.Add(time.Hour),
	}
	got, created, err = db.CreateUserIfAbsent(context.Background(), replacement)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("case-insensitive duplicate bootstrap user was inserted")
	}
	if got.ID != original.ID || got.Role != domain.RoleUser || got.PasswordHash != "original-hash" {
		t.Fatalf("existing bootstrap user was modified: %#v", got)
	}
	byID, err := db.GetUserByID(context.Background(), original.ID)
	if err != nil {
		t.Fatal(err)
	}
	byUsername, err := db.GetUserByUsername(context.Background(), "ADMIN")
	if err != nil {
		t.Fatal(err)
	}
	if byID != byUsername {
		t.Fatalf("user lookup mismatch: %#v != %#v", byID, byUsername)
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

func openRawTestDatabase(t *testing.T, databaseURL string) *sql.DB {
	t.Helper()
	connector, err := client.NewConnector(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(connector)
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func openDatabaseAtVersion005(t *testing.T) *sql.DB {
	t.Helper()
	database := openRawTestDatabase(t, "file:"+filepath.Join(t.TempDir(), "version-005.db"))
	ctx := context.Background()
	if _, err := database.ExecContext(ctx, `
		CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)
	`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:5] {
		for _, statement := range strings.Split(migration.sql, ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := database.ExecContext(ctx, statement); err != nil {
				t.Fatalf("apply version-005 fixture migration %s: %v", migration.version, err)
			}
		}
		if _, err := database.ExecContext(ctx, `
			INSERT INTO schema_migrations (version, applied_at) VALUES (?, 0)
		`, migration.version); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func openDatabaseAtVersion006(t *testing.T) *sql.DB {
	t.Helper()
	database := openRawTestDatabase(t, "file:"+filepath.Join(t.TempDir(), "version-006.db"))
	ctx := context.Background()
	if _, err := database.ExecContext(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:6] {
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

func seedVersion005Lifecycle(t *testing.T, database *sql.DB, codeKind string) {
	t.Helper()
	ctx := context.Background()
	createdAt := time.Date(2026, time.July, 29, 0, 0, 0, 0, time.UTC)
	codeID := "formal-code-1"
	if codeKind == "extension" {
		codeID = "extension-code-1"
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO nodes (id, smtp_hostname, imap_hostname, user_capacity, accepting_assignments, healthy, secret_hash, created_at)
		  VALUES (?, ?, ?, ?, 1, 1, ?, ?)`, []any{"node-01", "smtp.mail.test", "imap.mail.test", 100, []byte("node-secret-hash"), unixNano(createdAt)}},
		{`INSERT INTO users (id, username, password_hash, role, home_node_id, created_at)
		  VALUES (?, ?, ?, ?, ?, ?)`, []any{"user-1", "user-1", "user-password-hash", domain.RoleUser, "node-01", unixNano(createdAt)}},
		{`INSERT INTO batches (id, user_id, node_id, kind, created_at, expires_at, extension_count)
		  VALUES (?, ?, ?, ?, ?, ?, 0)`, []any{"batch-1", "user-1", "node-01", domain.BatchFormal, unixNano(createdAt), unixNano(createdAt.Add(7 * 24 * time.Hour))}},
		{`INSERT INTO mailboxes (id, batch_id, node_id, local_part, address, password_hash, created_at)
		  VALUES (?, ?, ?, ?, ?, ?, ?)`, []any{"mailbox-1", "batch-1", "node-01", "mailbox-1", "mailbox-1@mail.test", "mailbox-password-hash", unixNano(createdAt)}},
		{`INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at)
		  VALUES (?, x'010203', ?, 0, ?)`, []any{codeID, codeKind, unixNano(createdAt)}},
	} {
		if _, err := database.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func assertTableExists(t *testing.T, database *sql.DB, table string) {
	t.Helper()
	var count int
	if err := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?
	`, table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("table %q count = %d, want 1", table, count)
	}
}

func assertTableMissing(t *testing.T, database *sql.DB, table string) {
	t.Helper()
	var count int
	if err := database.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?
	`, table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("table %s still exists", table)
	}
}

func assertColumnExists(t *testing.T, database *sql.DB, table, column string) {
	t.Helper()
	rows, err := database.QueryContext(context.Background(), `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		found = found || name == column
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("column %q.%q does not exist", table, column)
	}
}

func assertColumnMissing(t *testing.T, database *sql.DB, table, column string) {
	t.Helper()
	rows, err := database.QueryContext(context.Background(), `PRAGMA table_info(`+table+`)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, dataType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			t.Fatal(err)
		}
		if name == column {
			t.Fatalf("column %s.%s still exists", table, column)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func assertActivationKinds(t *testing.T, database *sql.DB) {
	t.Helper()
	ctx := context.Background()
	for _, test := range []struct {
		id   string
		kind domain.ActivationCodeKind
	}{
		{id: "new-formal-code", kind: domain.ActivationCodeFormal},
		{id: "new-unit-code", kind: domain.ActivationCodeUnit},
	} {
		if _, err := database.ExecContext(ctx, `
			INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at)
			VALUES (?, ?, ?, 0, 0)
		`, test.id, []byte(test.id), test.kind); err != nil {
			t.Fatalf("insert %q activation code: %v", test.kind, err)
		}
	}
	if _, err := database.ExecContext(ctx, `
		INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at)
		VALUES ('invalid-kind-code', x'04', 'invalid', 0, 0)
	`); err == nil {
		t.Fatal("expected invalid activation code kind rejection")
	}
}

func assertActivationCodeUnredeemed(t *testing.T, database *sql.DB, codeID string) {
	t.Helper()
	var unredeemed bool
	if err := database.QueryRowContext(context.Background(), `
		SELECT redeemed_at IS NULL FROM activation_codes WHERE id = ?
	`, codeID).Scan(&unredeemed); err != nil {
		t.Fatal(err)
	}
	if !unredeemed {
		t.Fatalf("activation code %q was redeemed", codeID)
	}
}

func insertUser(t *testing.T, db *Store, role domain.Role) domain.User {
	t.Helper()
	user := domain.User{
		ID: "user-1", Username: "user-1", Role: role,
		CreatedAt: time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC),
	}
	if err := db.exec(context.Background(), `
		INSERT INTO users (id, username, password_hash, role, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, user.ID, user.Username, "hash", user.Role, user.CreatedAt); err != nil {
		t.Fatal(err)
	}
	return user
}

func insertActiveBatch(t *testing.T, db *Store, userID string, kind domain.BatchKind) {
	t.Helper()
	if err := insertBatch(db, "batch-1", userID, kind); err != nil {
		t.Fatal(err)
	}
}

func insertSecondActiveBatch(db *Store, userID string, kind domain.BatchKind) error {
	return insertBatch(db, "batch-2", userID, kind)
}

func insertBatchWithLifetime(db *Store, lifetime time.Duration) error {
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	if err := db.exec(context.Background(), `
		INSERT INTO users (id, username, password_hash, role, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, "user-1", "user-1", "hash", domain.RoleUser, createdAt); err != nil {
		return err
	}
	return db.exec(context.Background(), `
		INSERT INTO batches (id, user_id, kind, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)
	`, "batch-1", "user-1", domain.BatchFormal, createdAt, createdAt.Add(lifetime))
}

func insertBatch(db *Store, id, userID string, kind domain.BatchKind) error {
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	return db.exec(context.Background(), `
		INSERT INTO batches (id, user_id, kind, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)
	`, id, userID, kind, createdAt, createdAt.Add(24*time.Hour))
}

func TestInsertAndListRedemptions(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	if err := db.exec(context.Background(), `
		INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at, redeemed_by_user_id, redeemed_at)
		VALUES ('code-1', x'01', 'unit', 0, ?, ?, ?)
	`, time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC), user.ID,
		time.Date(2026, time.July, 26, 1, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	start := "2026-08-10"
	end := "2026-08-12"
	group := "group-1"
	redemption := domain.UnitRedemption{
		CodeID: "code-1", UserID: user.ID, BatchID: "batch-1",
		Purpose: domain.UnitPurposeSending, RedemptionGroup: group,
		StartDate: &start, EndDate: &end, Units: 1,
		RedeemedAt: time.Date(2026, time.July, 26, 1, 0, 0, 0, time.UTC),
	}
	err := db.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertUnitRedemption(context.Background(), redemption)
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []domain.UnitRedemption
	err = db.WithTx(context.Background(), func(tx store.Tx) error {
		var listErr error
		got, listErr = tx.ListRedemptions(context.Background(), "batch-1")
		return listErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RedemptionGroup != group || got[0].Units != 1 {
		t.Fatalf("redemptions = %#v", got)
	}
}

func TestLookupMailboxRejectsExpiredMailbox(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		id        string
		address   string
		expiresAt time.Time
	}{
		{"mailbox-expired", "expired@mail.test", time.Date(2026, time.July, 26, 10, 0, 0, 0, time.UTC)},
		{"mailbox-live", "live@mail.test", time.Date(2026, time.July, 26, 20, 0, 0, 0, time.UTC)},
	} {
		if err := db.exec(context.Background(), `
			INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, created_at, expires_at)
			VALUES (?, 'batch-1', ?, ?, 'hash', ?, ?)
		`, row.id, row.id, row.address, createdAt, row.expiresAt); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC)
	if _, err := db.LookupMailbox(context.Background(), "live@mail.test", now); err != nil {
		t.Fatalf("live mailbox lookup = %v", err)
	}
	if _, err := db.LookupMailbox(context.Background(), "expired@mail.test", now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired mailbox lookup = %v, want ErrNotFound", err)
	}
}

func TestCleanupExpiredMailboxes(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		id        string
		address   string
		expiresAt time.Time
	}{
		{"mailbox-expired", "expired@mail.test", time.Date(2026, time.July, 26, 10, 0, 0, 0, time.UTC)},
		{"mailbox-live", "live@mail.test", time.Date(2026, time.July, 26, 20, 0, 0, 0, time.UTC)},
	} {
		if err := db.exec(context.Background(), `
			INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, created_at, expires_at)
			VALUES (?, 'batch-1', ?, ?, 'hash', ?, ?)
		`, row.id, row.id, row.address, createdAt, row.expiresAt); err != nil {
			t.Fatal(err)
		}
	}
	cleaned, err := db.CleanupExpiredMailboxes(context.Background(), time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC), 10)
	if err != nil {
		t.Fatal(err)
	}
	if cleaned != 1 {
		t.Fatalf("cleaned = %d, want 1", cleaned)
	}
	var remaining int
	if err := db.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM mailboxes`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining mailboxes = %d, want 1", remaining)
	}
}

func TestDatabaseStatsCountsRowsAndReportsSize(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)

	stats, err := db.DatabaseStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Users != 1 || stats.Admins != 0 || stats.Batches != 1 || stats.FormalBatches != 1 || stats.TrialBatches != 0 {
		t.Fatalf("user/batch counts = %#v", stats)
	}
	if stats.Mailboxes != 0 || stats.Messages != 0 || stats.ActivationCodes != 0 || stats.RedeemedCodes != 0 || stats.UnitRedemptions != 0 || stats.AuditEvents != 0 {
		t.Fatalf("unexpected non-zero counts = %#v", stats)
	}
	if stats.SizeBytes <= 0 {
		t.Fatalf("database size = %d, want positive", stats.SizeBytes)
	}
}
