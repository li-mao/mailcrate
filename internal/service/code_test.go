package service

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
	"github.com/limao/mailcrate/internal/store/libsql"
	_ "modernc.org/sqlite"
)

const testActivationPepper = "test-only-activation-code-pepper"

var testProtocolConfig = ProtocolConfig{SMTPHostname: "smtp.mail.test", IMAPHostname: "imap.mail.test"}

func TestNewCodeServiceRejectsMissingPepper(t *testing.T) {
	harness := newBatchServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	if service, err := NewCodeService(harness.database, harness.clock, "mail.test", " 	 ", testQuotaPolicy, testProtocolConfig); err == nil || service != nil {
		t.Fatalf("NewCodeService with blank pepper = %#v, %v", service, err)
	}
}

func TestGenerateActivationCodesRequiresAdminAndCountBetweenOneAndOneHundred(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 1, 2, 3, 0, time.UTC))

	for _, count := range []int{0, -1, 101} {
		if codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", count); !errors.Is(err, ErrActivationCodeCountInvalid) || codes != nil {
			t.Fatalf("GenerateActivationCodes count %d = %#v, %v; want nil, ErrActivationCodeCountInvalid", count, codes, err)
		}
	}
	if codes, err := harness.codes.GenerateActivationCodes(context.Background(), "user-1", 1); !errors.Is(err, ErrActivationForbidden) || codes != nil {
		t.Fatalf("normal-user generation = %#v, %v; want nil, ErrActivationForbidden", codes, err)
	}

	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != 100 {
		t.Fatalf("generated code count = %d, want 100", len(codes))
	}
	format := regexp.MustCompile(`^[A-Z2-7]{4}(?:-[A-Z2-7]{4}){5}-[A-Z2-7]{2}$`)
	seen := make(map[string]struct{}, len(codes))
	for _, code := range codes {
		if code.ID == "" || !code.CreatedAt.Equal(harness.now) || !format.MatchString(code.Code) {
			t.Fatalf("generated code = %#v", code)
		}
		if _, duplicate := seen[code.Code]; duplicate {
			t.Fatalf("duplicate plaintext code %q", code.Code)
		}
		seen[code.Code] = struct{}{}
		raw, decodeErr := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ReplaceAll(code.Code, "-", ""))
		if decodeErr != nil || len(raw) != 16 {
			t.Fatalf("code %q decodes to %d bytes, %v; want 16 bytes", code.Code, len(raw), decodeErr)
		}
	}
}

func TestUpgradeToFormalReplacesTrialWithoutCode(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 59, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	view, err := harness.codes.UpgradeToFormal(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if view.Kind != domain.BatchFormal || len(view.Mailboxes) != 5 || view.Mailboxes[0].Password == nil {
		t.Fatalf("upgrade view = %#v", view)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if current.Kind != domain.BatchFormal {
		t.Fatalf("current kind = %q, want formal", current.Kind)
	}
	_, expiresAt, _ := formalWindow(harness.now)
	if !current.ExpiresAt.Equal(expiresAt) {
		t.Fatalf("current expiry = %v, want fixed window %v", current.ExpiresAt, expiresAt)
	}
}

func TestUpgradeToFormalRejectsWithoutLiveTrial(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 59, 0, time.UTC))
	if _, err := harness.codes.UpgradeToFormal(context.Background(), "user-1"); !errors.Is(err, ErrActivationRejected) {
		t.Fatalf("upgrade without trial = %v, want rejected", err)
	}
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.codes.UpgradeToFormal(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.codes.UpgradeToFormal(context.Background(), "user-1"); !errors.Is(err, ErrActivationRejected) {
		t.Fatalf("second upgrade = %v, want rejected", err)
	}
}

func TestUpgradeToFormalIsRepeatableAfterFormalExpiry(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 59, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.codes.UpgradeToFormal(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	harness.clock.Set(harness.now.AddDate(0, 0, 10))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	view, err := harness.codes.UpgradeToFormal(context.Background(), "user-1")
	if err != nil || view.Kind != domain.BatchFormal {
		t.Fatalf("repeat upgrade = %#v, %v", view, err)
	}
}

func TestDisableActivationCodeRequiresAdmin(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "user-1", codes[0].ID); !errors.Is(err, ErrActivationForbidden) {
		t.Fatalf("normal-user disable error = %v, want ErrActivationForbidden", err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", codes[0].ID); err != nil {
		t.Fatalf("admin disable error = %v, want nil", err)
	}
}

func TestDisableActivationCodeMakesCodeUnredeemable(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", codes[0].ID); err != nil {
		t.Fatal(err)
	}
	hash := testActivationDigest(testActivationPepper, codes[0].Code)
	if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
		_, err := tx.ConsumeUnitCodes(context.Background(), [][]byte{hash}, "user-1", "", harness.now)
		return err
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("disabled-code consumption error = %v, want store.ErrNotFound", err)
	}
}

func TestDisableActivationCodeFailureDoesNotChangeAnotherCode(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", "missing-code"); !errors.Is(err, ErrActivationCodeNotDisableable) {
		t.Fatalf("missing-code disable error = %v, want ErrActivationCodeNotDisableable", err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", codes[0].ID); err != nil {
		t.Fatal(err)
	}
	hash := testActivationDigest(testActivationPepper, codes[1].Code)
	if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
		_, err := tx.ConsumeUnitCodes(context.Background(), [][]byte{hash}, "user-1", "", harness.now)
		return err
	}); err != nil {
		t.Fatalf("other code after failed disable = %v, want consumable", err)
	}
}

type codeServiceHarness struct {
	codes    *CodeService
	batches  *BatchService
	database *libsql.Store
	clock    *batchTestClock
	now      time.Time
}

func newCodeServiceHarness(t *testing.T, now time.Time) codeServiceHarness {
	t.Helper()
	database, err := libsql.Open(context.Background(), "file:"+filepath.Join(t.TempDir(), "activation.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	timeSource := &batchTestClock{value: now}
	createBatchUser(t, database, "user-1", domain.RoleUser)
	createBatchUser(t, database, "admin-1", domain.RoleAdmin)
	batches, err := NewBatchService(database, timeSource, "mail.test", testQuotaPolicy, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}
	codes, err := NewCodeService(database, timeSource, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}
	return codeServiceHarness{codes: codes, batches: batches, database: database, clock: timeSource, now: now.UTC()}
}

func insertActivationCode(t *testing.T, database *libsql.Store, code domain.ActivationCode) {
	t.Helper()
	if err := database.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertActivationCode(context.Background(), code)
	}); err != nil {
		t.Fatal(err)
	}
}

func testActivationDigest(pepper, plainCode string) []byte {
	digest := sha256.New()
	digest.Write([]byte(pepper))
	digest.Write([]byte{0})
	digest.Write([]byte(strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(plainCode)), "-", "")))
	return digest.Sum(nil)
}

func timePointer(value time.Time) *time.Time {
	value = value.UTC()
	return &value
}

type mailboxFailingStore struct {
	*libsql.Store
	failAt int
}

func (s *mailboxFailingStore) WithTx(ctx context.Context, fn func(store.Tx) error) error {
	return s.Store.WithTx(ctx, func(tx store.Tx) error {
		return fn(&mailboxFailingTx{Tx: tx, failAt: s.failAt})
	})
}

type mailboxFailingTx struct {
	store.Tx
	failAt int
	count  int
}

func (tx *mailboxFailingTx) InsertMailbox(ctx context.Context, mailbox domain.Mailbox) error {
	tx.count++
	if tx.count == tx.failAt {
		return errors.New("injected mailbox insert failure")
	}
	return tx.Tx.InsertMailbox(ctx, mailbox)
}
