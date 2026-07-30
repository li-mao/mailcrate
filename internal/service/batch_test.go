package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
	"github.com/limao/mailsendbox/internal/store/libsql"
	_ "modernc.org/sqlite"
)

func TestTrialUsesGlobalProtocolConfigurationWithoutNode(t *testing.T) {
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "stateless-trial.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	createBatchUser(t, database, "user-1", domain.RoleUser)
	timeSource := &batchTestClock{value: time.Date(2026, time.July, 30, 6, 0, 0, 0, time.UTC)}
	service, err := NewBatchService(database, timeSource, "mail.test", ProtocolConfig{
		SMTPHostname: "smtp.global.test",
		IMAPHostname: "imap.global.test",
	})
	if err != nil {
		t.Fatal(err)
	}

	view, credentials, err := service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(credentials) != 2 || view.Thunderbird.SMTPHostname != "smtp.global.test" || view.Thunderbird.IMAPHostname != "imap.global.test" {
		t.Fatalf("stateless trial = %#v, credentials = %d", view, len(credentials))
	}
}

func TestEnsureTrialCreatesExactlyTwoMailboxes(t *testing.T) {
	now := time.Date(2026, time.July, 26, 8, 30, 0, 0, time.FixedZone("test", 8*60*60))
	harness := newBatchServiceHarness(t, now)

	view, credentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	wantCreatedAt := time.Date(2026, time.July, 26, 0, 30, 0, 0, time.UTC)
	if view.Kind != domain.BatchTrial || len(view.Mailboxes) != 2 || len(credentials) != 2 {
		t.Fatalf("trial = %#v, credentials = %#v", view, credentials)
	}
	if view.ID == "" || !view.CreatedAt.Equal(wantCreatedAt) || view.CreatedAt.Location() != time.UTC {
		t.Fatalf("trial creation = %q %v, want nonempty ID and UTC %v", view.ID, view.CreatedAt, wantCreatedAt)
	}
	if !view.ExpiresAt.Equal(wantCreatedAt.Add(24*time.Hour)) || view.ExpiresAt.Location() != time.UTC {
		t.Fatalf("trial expiry = %v, want UTC %v", view.ExpiresAt, wantCreatedAt.Add(24*time.Hour))
	}
	if view.Quota.MailboxHourlyLimit != 5 || view.Quota.BatchLifetimeLimit != 20 || view.Quota.BatchDailyLimit != 0 {
		t.Fatalf("trial quota = %#v", view.Quota)
	}
	if view.Thunderbird.SMTPHostname != "smtp.mail.test" || view.Thunderbird.SMTPPort != 587 ||
		view.Thunderbird.SMTPEncryption != "starttls" || view.Thunderbird.IMAPHostname != "imap.mail.test" ||
		view.Thunderbird.IMAPPort != 993 || view.Thunderbird.IMAPEncryption != "tls" {
		t.Fatalf("Thunderbird config = %#v", view.Thunderbird)
	}

	addresses := make(map[string]struct{}, 2)
	for index, mailbox := range view.Mailboxes {
		parsed, parseErr := uuid.Parse(mailbox.Address[:strings.LastIndexByte(mailbox.Address, '@')])
		if parseErr != nil || parsed.String() != mailbox.Address[:strings.LastIndexByte(mailbox.Address, '@')] {
			t.Fatalf("mailbox %d address %q does not use a canonical UUID local part", index, mailbox.Address)
		}
		if !strings.HasSuffix(mailbox.Address, "@mail.test") {
			t.Fatalf("mailbox %d address = %q", index, mailbox.Address)
		}
		if _, duplicate := addresses[mailbox.Address]; duplicate {
			t.Fatalf("duplicate mailbox address %q", mailbox.Address)
		}
		addresses[mailbox.Address] = struct{}{}
		credential := credentialForMailbox(t, credentials, mailbox.ID)
		if credential.Address != mailbox.Address || credential.Password == "" {
			t.Fatalf("credential = %#v, mailbox = %#v", credential, mailbox)
		}
		persisted := persistedMailbox(t, harness.database, "user-1", mailbox.ID, wantCreatedAt)
		if persisted.PasswordHash == credential.Password || !strings.HasPrefix(persisted.PasswordHash, "$argon2id$") || !domain.Verify(persisted.PasswordHash, credential.Password) {
			t.Fatal("mailbox password was not persisted as a matching Argon2id hash")
		}
		if persisted.PasswordPlaintext == nil || *persisted.PasswordPlaintext != credential.Password {
			t.Fatalf("mailbox plaintext = %#v, want creation credential", persisted.PasswordPlaintext)
		}
	}
}

func TestCurrentReturnsPersistedMailboxPasswordsToOwner(t *testing.T) {
	harness := newBatchServiceHarness(t, time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC))

	created, credentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	current, err := harness.service.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(created.Mailboxes) != len(current.Mailboxes) || len(credentials) != len(created.Mailboxes) {
		t.Fatalf("created/current mailboxes = %d/%d, credentials = %d", len(created.Mailboxes), len(current.Mailboxes), len(credentials))
	}
	for _, mailbox := range created.Mailboxes {
		createdPassword := mailboxPassword(t, mailbox)
		if createdPassword == nil || *createdPassword == "" {
			t.Fatalf("created mailbox password = %#v, want current password", createdPassword)
		}
		currentMailbox := mailboxViewForID(t, current.Mailboxes, mailbox.ID)
		currentPassword := mailboxPassword(t, currentMailbox)
		if currentPassword == nil || *currentPassword != *createdPassword {
			t.Fatalf("current password = %#v, want %q", currentPassword, *createdPassword)
		}
		credential := credentialForMailbox(t, credentials, mailbox.ID)
		persisted := persistedMailbox(t, harness.database, "user-1", mailbox.ID, harness.clock.Now())
		if credential.Password != *createdPassword || !domain.Verify(persisted.PasswordHash, *currentPassword) {
			t.Fatalf("persisted credential mismatch for mailbox %q", mailbox.ID)
		}
	}
}

func TestCurrentOmitsPasswordForMigratedHashOnlyMailbox(t *testing.T) {
	now := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	harness := newBatchServiceHarness(t, now)
	passwordHash, err := domain.Hash("migrated-password")
	if err != nil {
		t.Fatal(err)
	}
	seedLiveMailbox(t, harness.database, now, domain.Mailbox{
		ID: "migrated-mailbox", BatchID: "migrated-batch", LocalPart: "migrated",
		Address: "migrated@mail.test", PasswordHash: passwordHash, CreatedAt: now,
	})

	current, err := harness.service.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(current.Mailboxes) != 1 || mailboxPassword(t, current.Mailboxes[0]) != nil {
		t.Fatalf("migrated current view = %#v, want password omitted", current)
	}
	encoded, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "password") {
		t.Fatalf("migrated current JSON leaked password field: %s", encoded)
	}
}

func TestCurrentRejectsBlankPersistedMailboxPassword(t *testing.T) {
	now := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	harness := newBatchServiceHarness(t, now)
	passwordHash, err := domain.Hash("valid-password")
	if err != nil {
		t.Fatal(err)
	}
	blank := " \t "
	seedLiveMailbox(t, harness.database, now, domain.Mailbox{
		ID: "corrupt-mailbox", BatchID: "corrupt-batch", LocalPart: "corrupt",
		Address: "corrupt@mail.test", PasswordHash: passwordHash, PasswordPlaintext: &blank, CreatedAt: now,
	})

	current, err := harness.service.Current(context.Background(), "user-1")
	if err == nil || current.ID != "" || len(current.Mailboxes) != 0 {
		t.Fatalf("corrupt current = %#v, %v; want no view and an error", current, err)
	}
}

func TestEnsureTrialDoesNotRegenerateLiveBatchOrLeakPasswords(t *testing.T) {
	harness := newBatchServiceHarness(t, time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC))
	first, firstCredentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	second, credentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID || first.CreatedAt != second.CreatedAt || first.ExpiresAt != second.ExpiresAt {
		t.Fatalf("live batch regenerated: first=%#v second=%#v", first, second)
	}
	if len(firstCredentials) != 2 || len(credentials) != 0 {
		t.Fatalf("credential counts = first %d, refresh %d; want 2 then 0", len(firstCredentials), len(credentials))
	}
}

func TestEnsureTrialRollsBackMailboxWritesOnInsertFailure(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		t.Run(fmt.Sprintf("mailbox %d", failAt), func(t *testing.T) {
			now := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
			harness := newBatchServiceHarness(t, now)
			failingStore := &mailboxWriteFailingStore{Store: harness.database, failInsertAt: failAt}
			failingService, err := NewBatchService(failingStore, harness.clock, "mail.test", testProtocolConfig)
			if err != nil {
				t.Fatal(err)
			}

			view, credentials, err := failingService.EnsureTrial(context.Background(), "user-1")
			if err == nil || view.ID != "" || len(view.Mailboxes) != 0 || len(credentials) != 0 {
				t.Fatalf("failed trial = %#v, %#v, %v; want empty result and error", view, credentials, err)
			}
			if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
				batch, err := tx.GetUncleanedBatch(context.Background(), "user-1")
				if err != nil {
					return err
				}
				if batch != nil {
					t.Fatalf("failed trial left batch %#v", batch)
				}
				mailboxes, err := tx.ListMailboxes(context.Background(), failingStore.failedBatchID)
				if err != nil {
					return err
				}
				if len(mailboxes) != 0 {
					t.Fatalf("failed trial left mailboxes %#v", mailboxes)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEnsureTrialRejectsAdministrator(t *testing.T) {
	harness := newBatchServiceHarnessForRole(t, time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC), domain.RoleAdmin)

	if _, _, err := harness.service.EnsureTrial(context.Background(), "user-1"); !errors.Is(err, ErrBatchForbidden) {
		t.Fatalf("administrator EnsureTrial error = %v, want ErrBatchForbidden", err)
	}
}

func TestEnsureTrialReplacesExpiredBatchAndKeepsGlobalProtocolConfiguration(t *testing.T) {
	now := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	harness := newBatchServiceHarness(t, now)
	first, firstCredentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	oldMailboxID := first.Mailboxes[0].ID
	oldAddress := first.Mailboxes[0].Address
	harness.clock.Set(now.Add(24 * time.Hour))

	second, secondCredentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID || len(firstCredentials) != 2 || len(secondCredentials) != 2 {
		t.Fatalf("expired replacement = first %q/%d credentials, second %q/%d credentials", first.ID, len(firstCredentials), second.ID, len(secondCredentials))
	}
	if second.Thunderbird != first.Thunderbird {
		t.Fatalf("global protocol configuration changed: first=%#v second=%#v", first.Thunderbird, second.Thunderbird)
	}
	for _, mailbox := range second.Mailboxes {
		if mailbox.ID == oldMailboxID || mailbox.Address == oldAddress {
			t.Fatalf("expired mailbox was reused: %#v", mailbox)
		}
	}
	if _, err := harness.service.ResetMailboxPassword(context.Background(), "user-1", oldMailboxID); !errors.Is(err, ErrMailboxNotFound) {
		t.Fatalf("expired mailbox reset error = %v, want ErrMailboxNotFound", err)
	}
}

func TestConcurrentEnsureTrialCreatesOneBatchAndReturnsPasswordsOnce(t *testing.T) {
	harness := newBatchServiceHarness(t, time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC))
	const workers = 6
	start := make(chan struct{})
	results := make(chan struct {
		view        BatchView
		credentials []MailboxCredential
		err         error
	}, workers)
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			view, credentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
			results <- struct {
				view        BatchView
				credentials []MailboxCredential
				err         error
			}{view: view, credentials: credentials, err: err}
		}()
	}
	close(start)
	group.Wait()
	close(results)

	batchID := ""
	totalCredentials := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if batchID == "" {
			batchID = result.view.ID
		}
		if result.view.ID != batchID || len(result.view.Mailboxes) != 2 {
			t.Fatalf("concurrent view = %#v, want batch %q with two mailboxes", result.view, batchID)
		}
		totalCredentials += len(result.credentials)
	}
	if totalCredentials != 2 {
		t.Fatalf("concurrent calls returned %d credentials, want exactly 2", totalCredentials)
	}
}

func TestCurrentReturnsLiveBatchAndDoesNotCreate(t *testing.T) {
	now := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	harness := newBatchServiceHarness(t, now)
	if _, err := harness.service.Current(context.Background(), "user-1"); !errors.Is(err, ErrBatchNotFound) {
		t.Fatalf("Current without a batch error = %v, want ErrBatchNotFound", err)
	}
	created, _, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	current, err := harness.service.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if current.ID != created.ID || len(current.Mailboxes) != 2 {
		t.Fatalf("Current = %#v, want created batch %q", current, created.ID)
	}
	encoded, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"hash", "subject", "body", "sender", "recipient"} {
		if strings.Contains(strings.ToLower(string(encoded)), forbidden) {
			t.Fatalf("Current JSON exposes forbidden field %q: %s", forbidden, encoded)
		}
	}
	harness.clock.Set(now.Add(24 * time.Hour))
	if _, err := harness.service.Current(context.Background(), "user-1"); !errors.Is(err, ErrBatchNotFound) {
		t.Fatalf("Current at expiry error = %v, want ErrBatchNotFound", err)
	}
	if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
		batch, err := tx.GetUncleanedBatch(context.Background(), "user-1")
		if err != nil {
			return err
		}
		if batch == nil || batch.ID != created.ID {
			t.Fatalf("read-only Current changed expired batch: got %#v, want %q", batch, created.ID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestResetMailboxPasswordChangesOnlyOwnedLiveMailboxCredential(t *testing.T) {
	now := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	harness := newBatchServiceHarness(t, now)
	view, credentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	mailbox := view.Mailboxes[0]
	oldCredential := credentialForMailbox(t, credentials, mailbox.ID)

	reset, err := harness.service.ResetMailboxPassword(context.Background(), "user-1", mailbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reset.MailboxID != mailbox.ID || reset.Address != mailbox.Address || reset.Password == "" || reset.Password == oldCredential.Password {
		t.Fatalf("reset credential = %#v, old = %#v", reset, oldCredential)
	}
	persisted := persistedMailbox(t, harness.database, "user-1", mailbox.ID, now)
	if domain.Verify(persisted.PasswordHash, oldCredential.Password) || !domain.Verify(persisted.PasswordHash, reset.Password) {
		t.Fatal("password reset did not replace the stored Argon2id hash")
	}
	current, err := harness.service.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	currentMailbox := mailboxViewForID(t, current.Mailboxes, mailbox.ID)
	if current.ID != view.ID || current.CreatedAt != view.CreatedAt || current.ExpiresAt != view.ExpiresAt ||
		currentMailbox.ID != mailbox.ID || currentMailbox.Address != mailbox.Address ||
		mailboxPassword(t, currentMailbox) == nil || *mailboxPassword(t, currentMailbox) != reset.Password {
		t.Fatalf("password reset changed batch or mailbox metadata: before=%#v after=%#v", view, current)
	}

	createBatchUser(t, harness.database, "user-2", domain.RoleUser)
	_, _, err = harness.service.EnsureTrial(context.Background(), "user-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := harness.service.ResetMailboxPassword(context.Background(), "user-2", mailbox.ID); !errors.Is(err, ErrMailboxNotFound) {
		t.Fatalf("cross-user reset error = %v, want ErrMailboxNotFound", err)
	}
	if _, err := harness.service.ResetMailboxPassword(context.Background(), "user-1", "missing-mailbox"); !errors.Is(err, ErrMailboxNotFound) {
		t.Fatalf("missing reset error = %v, want ErrMailboxNotFound", err)
	}

	harness.clock.Set(now.Add(24 * time.Hour))
	if _, err := harness.service.ResetMailboxPassword(context.Background(), "user-1", mailbox.ID); !errors.Is(err, ErrMailboxNotFound) {
		t.Fatalf("expired reset error = %v, want ErrMailboxNotFound", err)
	}
}

func TestResetMailboxPasswordRollsBackWhenPasswordUpdateFails(t *testing.T) {
	now := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	harness := newBatchServiceHarness(t, now)
	view, credentials, err := harness.service.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	mailbox := view.Mailboxes[0]
	oldCredential := credentialForMailbox(t, credentials, mailbox.ID)
	before := persistedMailbox(t, harness.database, "user-1", mailbox.ID, now)
	if before.PasswordPlaintext == nil {
		t.Fatal("created mailbox has nil plaintext")
	}
	oldPlaintext := *before.PasswordPlaintext

	failingStore := &mailboxWriteFailingStore{Store: harness.database, failPasswordUpdate: true}
	failingService, err := NewBatchService(failingStore, harness.clock, "mail.test", testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := failingService.ResetMailboxPassword(context.Background(), "user-1", mailbox.ID)
	if err == nil || credential != (MailboxCredential{}) {
		t.Fatalf("failed reset = %#v, %v; want empty credential and error", credential, err)
	}
	after := persistedMailbox(t, harness.database, "user-1", mailbox.ID, now)
	if after.PasswordPlaintext == nil || after.PasswordHash != before.PasswordHash || *after.PasswordPlaintext != oldPlaintext ||
		!domain.Verify(after.PasswordHash, oldCredential.Password) {
		t.Fatalf("failed reset changed persisted password: before=%#v after=%#v", before, after)
	}
}

type batchTestClock struct {
	mu    sync.RWMutex
	value time.Time
}

func (c *batchTestClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.value.UTC()
}

func (c *batchTestClock) Set(value time.Time) {
	c.mu.Lock()
	c.value = value
	c.mu.Unlock()
}

type batchServiceHarness struct {
	service  *BatchService
	database *libsql.Store
	clock    *batchTestClock
}

func newBatchServiceHarness(t *testing.T, now time.Time) batchServiceHarness {
	t.Helper()
	return newBatchServiceHarnessForRole(t, now, domain.RoleUser)
}

func newBatchServiceHarnessForRole(t *testing.T, now time.Time, role domain.Role) batchServiceHarness {
	t.Helper()
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "batches.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	timeSource := &batchTestClock{value: now}
	createBatchUser(t, database, "user-1", role)
	batchService, err := NewBatchService(database, timeSource, "mail.test", ProtocolConfig{
		SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return batchServiceHarness{service: batchService, database: database, clock: timeSource}
}

func createBatchUser(t *testing.T, database *libsql.Store, id string, role domain.Role) {
	t.Helper()
	_, created, err := database.CreateUserIfAbsent(context.Background(), domain.User{
		ID: id, Username: id, PasswordHash: "hash", Role: role,
		CreatedAt: time.Date(2026, time.July, 25, 0, 0, 0, 0, time.UTC),
	})
	if err != nil || !created {
		t.Fatalf("create batch user %q = %t, %v", id, created, err)
	}
}

func credentialForMailbox(t *testing.T, credentials []MailboxCredential, mailboxID string) MailboxCredential {
	t.Helper()
	for _, credential := range credentials {
		if credential.MailboxID == mailboxID {
			return credential
		}
	}
	t.Fatalf("credential for mailbox %q not found in %#v", mailboxID, credentials)
	return MailboxCredential{}
}

func persistedMailbox(t *testing.T, database *libsql.Store, userID, mailboxID string, now time.Time) domain.Mailbox {
	t.Helper()
	var mailbox domain.Mailbox
	if err := database.WithTx(context.Background(), func(tx store.Tx) error {
		var err error
		mailbox, err = tx.GetMailboxForUpdate(context.Background(), userID, mailboxID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return mailbox
}

func mailboxViewForID(t *testing.T, mailboxes []MailboxView, mailboxID string) MailboxView {
	t.Helper()
	for _, mailbox := range mailboxes {
		if mailbox.ID == mailboxID {
			return mailbox
		}
	}
	t.Fatalf("mailbox view %q not found in %#v", mailboxID, mailboxes)
	return MailboxView{}
}

func mailboxPassword(t *testing.T, mailbox MailboxView) *string {
	t.Helper()
	encoded, err := json.Marshal(mailbox)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		Password *string `json:"password"`
	}
	if err := json.Unmarshal(encoded, &view); err != nil {
		t.Fatal(err)
	}
	return view.Password
}

func seedLiveMailbox(t *testing.T, database *libsql.Store, now time.Time, mailbox domain.Mailbox) {
	t.Helper()
	if err := database.WithTx(context.Background(), func(tx store.Tx) error {
		if err := tx.InsertBatch(context.Background(), domain.Batch{
			ID: mailbox.BatchID, UserID: "user-1", Kind: domain.BatchTrial,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}); err != nil {
			return err
		}
		return tx.InsertMailbox(context.Background(), mailbox)
	}); err != nil {
		t.Fatal(err)
	}
}

type mailboxWriteFailingStore struct {
	*libsql.Store
	failInsertAt       int
	failPasswordUpdate bool
	failedBatchID      string
}

func (s *mailboxWriteFailingStore) WithTx(ctx context.Context, fn func(store.Tx) error) error {
	return s.Store.WithTx(ctx, func(tx store.Tx) error {
		return fn(&mailboxWriteFailingTx{Tx: tx, store: s})
	})
}

type mailboxWriteFailingTx struct {
	store.Tx
	store       *mailboxWriteFailingStore
	insertCount int
}

func (tx *mailboxWriteFailingTx) InsertMailbox(ctx context.Context, mailbox domain.Mailbox) error {
	tx.insertCount++
	if tx.store.failInsertAt == tx.insertCount {
		tx.store.failedBatchID = mailbox.BatchID
		return errors.New("injected mailbox insert failure")
	}
	return tx.Tx.InsertMailbox(ctx, mailbox)
}

func (tx *mailboxWriteFailingTx) UpdateMailboxPassword(ctx context.Context, mailboxID, passwordHash, passwordPlaintext string) error {
	if tx.store.failPasswordUpdate {
		return errors.New("injected mailbox password update failure")
	}
	return tx.Tx.UpdateMailboxPassword(ctx, mailboxID, passwordHash, passwordPlaintext)
}
