package service

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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
		if codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, count); !errors.Is(err, ErrActivationCodeCountInvalid) || codes != nil {
			t.Fatalf("GenerateActivationCodes count %d = %#v, %v; want nil, ErrActivationCodeCountInvalid", count, codes, err)
		}
	}
	if codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeKind("wrong"), 1); !errors.Is(err, ErrActivationCodeKindInvalid) || codes != nil {
		t.Fatalf("invalid kind generation = %#v, %v; want nil, ErrActivationCodeKindInvalid", codes, err)
	}
	if codes, err := harness.codes.GenerateActivationCodes(context.Background(), "user-1", domain.ActivationCodeFormal, 1); !errors.Is(err, ErrActivationForbidden) || codes != nil {
		t.Fatalf("normal-user generation = %#v, %v; want nil, ErrActivationForbidden", codes, err)
	}

	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 100)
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

func TestActivationAtomicallyReplacesTrialWithFiveFormalMailboxes(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 59, 0, time.UTC))
	trial, err := harness.batches.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}

	view, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[0].Code)
	if err != nil {
		t.Fatal(err)
	}
	if view.Kind != domain.BatchFormal || len(view.Mailboxes) != 5 || view.Mailboxes[0].Password == nil {
		t.Fatalf("formal activation = %#v", view)
	}
	wantExpiresAt := time.Date(2026, time.August, 5, 16, 0, 0, 0, time.UTC)
	if !view.CreatedAt.Equal(harness.now) || view.CreatedAt.Location() != time.UTC ||
		!view.ExpiresAt.Equal(wantExpiresAt) || view.ExpiresAt.Location() != time.UTC {
		t.Fatalf("formal lifetime = created %v, expires %v", view.CreatedAt, view.ExpiresAt)
	}
	if view.Thunderbird.SMTPHostname != "smtp.mail.test" || view.Thunderbird.IMAPHostname != "imap.mail.test" {
		t.Fatalf("formal batch protocol configuration = %#v", view.Thunderbird)
	}
	for _, oldMailbox := range trial.Mailboxes {
		if _, err := harness.batches.ResetMailboxPassword(context.Background(), "user-1", oldMailbox.ID); !errors.Is(err, ErrMailboxNotFound) {
			t.Fatalf("deleted trial mailbox %q reset error = %v, want ErrMailboxNotFound", oldMailbox.ID, err)
		}
	}
	for _, mailbox := range view.Mailboxes {
		password := mailboxPassword(t, mailbox)
		persisted := persistedMailbox(t, harness.database, "user-1", mailbox.ID, harness.now)
		if password == nil || *password == "" || persisted.PasswordPlaintext == nil || *persisted.PasswordPlaintext != *password ||
			persisted.PasswordHash == *password || !strings.HasPrefix(persisted.PasswordHash, "$argon2id$") || !domain.Verify(persisted.PasswordHash, *password) {
			t.Fatalf("mailbox %q did not persist a matching Argon2id password", mailbox.ID)
		}
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil || current.ID != view.ID {
		t.Fatalf("current batch = %#v, %v; want formal %q", current, err, view.ID)
	}
	for _, mailbox := range view.Mailboxes {
		currentMailbox := mailboxViewForID(t, current.Mailboxes, mailbox.ID)
		if mailboxPassword(t, currentMailbox) == nil || mailboxPassword(t, mailbox) == nil || *mailboxPassword(t, currentMailbox) != *mailboxPassword(t, mailbox) {
			t.Fatalf("current formal mailbox %q password = %#v, want %#v", mailbox.ID, mailboxPassword(t, currentMailbox), mailboxPassword(t, mailbox))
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

func TestActivationCodeCanBeConsumedOnlyOnceConcurrently(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	for index := 2; index <= 6; index++ {
		userID := "user-" + string(rune('0'+index))
		createBatchUser(t, harness.database, userID, domain.RoleUser)
		if _, err := harness.batches.EnsureTrial(context.Background(), userID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	results := make(chan error, 6)
	var workers sync.WaitGroup
	for index := 1; index <= 6; index++ {
		userID := "user-" + string(rune('0'+index))
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, activationErr := harness.codes.ActivateFormal(context.Background(), userID, codes[0].Code)
			results <- activationErr
		}()
	}
	close(start)
	workers.Wait()
	close(results)

	successes := 0
	rejections := 0
	for result := range results {
		switch {
		case result == nil:
			successes++
		case errors.Is(result, ErrActivationRejected):
			rejections++
		default:
			t.Fatalf("concurrent activation error = %v", result)
		}
	}
	if successes != 1 || rejections != 5 {
		t.Fatalf("concurrent activations = %d successes, %d rejections; want 1 and 5", successes, rejections)
	}
}

func TestConcurrentCodesCreateOnlyOneFormalBatchForAUser(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 2)
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	type activationResult struct {
		code string
		err  error
	}
	results := make(chan activationResult, 2)
	var workers sync.WaitGroup
	for _, code := range codes {
		code := code.Code
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, activationErr := harness.codes.ActivateFormal(context.Background(), "user-1", code)
			results <- activationResult{code: code, err: activationErr}
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	successes := 0
	rejectedCode := ""
	for result := range results {
		if result.err == nil {
			successes++
		} else if errors.Is(result.err, ErrActivationRejected) {
			rejectedCode = result.code
		} else {
			t.Fatalf("concurrent same-user activation error = %v", result.err)
		}
	}
	if successes != 1 || rejectedCode == "" {
		t.Fatalf("same-user concurrent results = %d successes, rejected code %q; want one of each", successes, rejectedCode)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil || current.Kind != domain.BatchFormal || len(current.Mailboxes) != 5 {
		t.Fatalf("current formal batch = %#v, %v", current, err)
	}
	createBatchUser(t, harness.database, "user-2", domain.RoleUser)
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-2"); err != nil {
		t.Fatal(err)
	}
	if view, err := harness.codes.ActivateFormal(context.Background(), "user-2", rejectedCode); err != nil || len(view.Mailboxes) != 5 || view.Mailboxes[0].Password == nil {
		t.Fatalf("code rejected by same-user concurrency = %#v, %v; want reusable", view, err)
	}
}

func TestRejectedActivationNeverChangesOrConsumesTrial(t *testing.T) {
	for _, test := range []struct {
		name string
		code domain.ActivationCode
	}{
		{name: "invalid"},
		{name: "expired", code: domain.ActivationCode{ID: "expired-code", Kind: domain.ActivationCodeFormal, ExpiresAt: timePointer(time.Date(2026, time.July, 27, 23, 59, 59, 0, time.UTC))}},
		{name: "disabled", code: domain.ActivationCode{ID: "disabled-code", Kind: domain.ActivationCodeFormal, Disabled: true}},
		{name: "unit kind", code: domain.ActivationCode{ID: "unit-code", Kind: domain.ActivationCodeUnit}},
	} {
		t.Run(test.name, func(t *testing.T) {
			harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
			trial, err := harness.batches.EnsureTrial(context.Background(), "user-1")
			if err != nil {
				t.Fatal(err)
			}
			plainCode := "AAAA-AAAA-AAAA-AAAA-AAAA-AAAA-AA"
			if test.code.ID != "" {
				test.code.CodeHash = testActivationDigest(testActivationPepper, plainCode)
				test.code.CreatedAt = harness.now.Add(-time.Hour)
				insertActivationCode(t, harness.database, test.code)
			} else {
				plainCode = "invalid-activation-code"
			}

			view, err := harness.codes.ActivateFormal(context.Background(), "user-1", plainCode)
			if !errors.Is(err, ErrActivationRejected) || view.ID != "" || len(view.Mailboxes) != 0 {
				t.Fatalf("rejected activation = %#v, %v", view, err)
			}
			current, currentErr := harness.batches.Current(context.Background(), "user-1")
			if currentErr != nil || current.ID != trial.ID || current.Kind != domain.BatchTrial || len(current.Mailboxes) != 2 {
				t.Fatalf("trial after rejection = %#v, %v; want unchanged %#v", current, currentErr, trial)
			}
		})
	}
}

func TestActivationRequiresLiveTrialAndDoesNotConsumeCodeOnEligibilityFailure(t *testing.T) {
	for _, state := range []string{"missing", "expired", "formal"} {
		t.Run(state, func(t *testing.T) {
			harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
			if state != "missing" {
				trial, err := harness.batches.EnsureTrial(context.Background(), "user-1")
				if err != nil {
					t.Fatal(err)
				}
				if state == "expired" {
					harness.clock.Set(trial.ExpiresAt)
				}
				if state == "formal" {
					first, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := harness.codes.ActivateFormal(context.Background(), "user-1", first[0].Code); err != nil {
						t.Fatal(err)
					}
				}
			}
			codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[0].Code); !errors.Is(err, ErrActivationRejected) {
				t.Fatalf("%s-batch activation error = %v, want ErrActivationRejected", state, err)
			}

			createBatchUser(t, harness.database, "eligible-user", domain.RoleUser)
			if _, err := harness.batches.EnsureTrial(context.Background(), "eligible-user"); err != nil {
				t.Fatal(err)
			}
			if view, err := harness.codes.ActivateFormal(context.Background(), "eligible-user", codes[0].Code); err != nil || len(view.Mailboxes) != 5 || view.Mailboxes[0].Password == nil {
				t.Fatalf("code after %s rejection = %#v, %v; want reusable", state, view, err)
			}
		})
	}
}

func TestUserCanActivateASecondFormalAfterFirstExpiresAndTrialIsRegenerated(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 59, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 2)
	if err != nil {
		t.Fatal(err)
	}
	formal, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[0].Code)
	if err != nil {
		t.Fatal(err)
	}
	wantFirstExpiry := time.Date(2026, time.August, 5, 16, 0, 0, 0, time.UTC)
	if !formal.ExpiresAt.Equal(wantFirstExpiry) {
		t.Fatalf("first formal expiry = %v, want %v", formal.ExpiresAt, wantFirstExpiry)
	}
	harness.clock.Set(formal.ExpiresAt.Add(-time.Nanosecond))
	if current, err := harness.batches.Current(context.Background(), "user-1"); err != nil || current.ID != formal.ID {
		t.Fatalf("formal immediately before expiry = %#v, %v; want %q", current, err, formal.ID)
	}
	harness.clock.Set(formal.ExpiresAt)
	if current, err := harness.batches.Current(context.Background(), "user-1"); !errors.Is(err, ErrBatchNotFound) || current.ID != "" {
		t.Fatalf("formal at exclusive expiry = %#v, %v; want ErrBatchNotFound", current, err)
	}
	trial, err := harness.batches.EnsureTrial(context.Background(), "user-1")
	if err != nil || trial.Kind != domain.BatchTrial {
		t.Fatalf("post-formal trial = %#v, %v", trial, err)
	}
	if !trial.CreatedAt.Equal(wantFirstExpiry) || !trial.ExpiresAt.Equal(wantFirstExpiry.Add(24*time.Hour)) {
		t.Fatalf("fallback trial window = %v to %v, want %v to %v", trial.CreatedAt, trial.ExpiresAt, wantFirstExpiry, wantFirstExpiry.Add(24*time.Hour))
	}

	secondFormal, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[1].Code)
	if err != nil {
		t.Fatal(err)
	}
	if secondFormal.Kind != domain.BatchFormal || secondFormal.ID == formal.ID || secondFormal.ID == trial.ID || len(secondFormal.Mailboxes) != 5 || secondFormal.Mailboxes[0].Password == nil {
		t.Fatalf("second formal = %#v", secondFormal)
	}
	wantSecondExpiry := time.Date(2026, time.August, 12, 16, 0, 0, 0, time.UTC)
	if !secondFormal.CreatedAt.Equal(wantFirstExpiry) || !secondFormal.ExpiresAt.Equal(wantSecondExpiry) {
		t.Fatalf("second formal window = %v to %v, want %v to %v", secondFormal.CreatedAt, secondFormal.ExpiresAt, wantFirstExpiry, wantSecondExpiry)
	}
	if _, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[1].Code); !errors.Is(err, ErrActivationRejected) {
		t.Fatalf("reused second code error = %v, want ErrActivationRejected", err)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil || current.ID != secondFormal.ID || current.Kind != domain.BatchFormal {
		t.Fatalf("current batch after second activation = %#v, %v", current, err)
	}
}

func TestActivationFailureRollsBackCodeAndTrialWithoutReturningPasswords(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	trial, err := harness.batches.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}
	failingStore := &mailboxFailingStore{Store: harness.database, failAt: 3}
	failingService, err := NewCodeService(failingStore, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}

	view, err := failingService.ActivateFormal(context.Background(), "user-1", codes[0].Code)
	if err == nil || view.ID != "" || len(view.Mailboxes) != 0 {
		t.Fatalf("failed activation = %#v, %v; want no result", view, err)
	}
	current, currentErr := harness.batches.Current(context.Background(), "user-1")
	if currentErr != nil || current.ID != trial.ID || current.Kind != domain.BatchTrial || len(current.Mailboxes) != 2 {
		t.Fatalf("trial after rollback = %#v, %v; want unchanged %#v", current, currentErr, trial)
	}
	if view, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[0].Code); err != nil || len(view.Mailboxes) != 5 || view.Mailboxes[0].Password == nil {
		t.Fatalf("rolled-back code reuse = %#v, %v", view, err)
	}
}

func TestDisableActivationCodeRequiresAdminWithoutChangingCode(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}

	if err := harness.codes.DisableActivationCode(context.Background(), "user-1", codes[0].ID); !errors.Is(err, ErrActivationForbidden) {
		t.Fatalf("normal-user disable error = %v, want ErrActivationForbidden", err)
	}
	if view, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[0].Code); err != nil || len(view.Mailboxes) != 5 || view.Mailboxes[0].Password == nil {
		t.Fatalf("code after unauthorized disable = %#v, %v; want active", view, err)
	}
}

func TestDisableActivationCodeMakesCodeUnredeemableWithoutChangingTrial(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	trial, err := harness.batches.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", codes[0].ID); err != nil {
		t.Fatal(err)
	}

	if _, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[0].Code); !errors.Is(err, ErrActivationRejected) {
		t.Fatalf("disabled-code activation = %v; want rejection", err)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil || current.ID != trial.ID || current.Kind != domain.BatchTrial || len(current.Mailboxes) != 2 {
		t.Fatalf("trial after disabled-code activation = %#v, %v; want %#v", current, err, trial)
	}
}

func TestDisableActivationCodeFailureDoesNotChangeAnotherCode(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 28, 0, 0, 0, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", "missing-code"); !errors.Is(err, ErrActivationCodeNotDisableable) {
		t.Fatalf("missing-code disable error = %v, want ErrActivationCodeNotDisableable", err)
	}
	if view, err := harness.codes.ActivateFormal(context.Background(), "user-1", codes[0].Code); err != nil || len(view.Mailboxes) != 5 || view.Mailboxes[0].Password == nil {
		t.Fatalf("other code after failed disable = %#v, %v; want active", view, err)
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
