package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/limao/mailsendbox/internal/domain"
	"github.com/limao/mailsendbox/internal/store"
)

func TestGenerateActivationCodesUsesExplicitKind(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 0, 0, time.UTC))
	if _, _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	unitCodes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeUnit, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := harness.codes.ActivateFormal(context.Background(), "user-1", unitCodes[0].Code); !errors.Is(err, ErrActivationRejected) {
		t.Fatalf("unit code formal activation error = %v, want ErrActivationRejected", err)
	}
	formalCodes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := harness.codes.ActivateFormal(context.Background(), "user-1", formalCodes[0].Code); err != nil {
		t.Fatal(err)
	}
}

func TestMailboxAndSendingUnitsUseMultiplicativeQuota(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)

	mailboxCodes := generateCapacityCodes(t, harness, 19)
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Purpose: domain.UnitPurposeMailbox,
		Codes:   mailboxCodes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Mailboxes) != 100 || view.Capacity.MailboxUnits != 19 || view.Capacity.MaxMailboxUnits != 99 {
		t.Fatalf("mailbox capacity view = %d mailboxes, %#v", len(view.Mailboxes), view.Capacity)
	}

	startDate := ShanghaiDate("2026-08-01")
	sendingCodes := generateCapacityCodes(t, harness, 6)
	view, err = harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Purpose: domain.UnitPurposeSending,
		Codes:   sendingCodes, StartDate: &startDate, DayCount: 3, LayerCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Daily) != 7 {
		t.Fatalf("daily quotas = %d, want 7", len(view.Daily))
	}
	quota := dailyQuotaForDate(t, view.Daily, startDate)
	if quota.AddedLayers != 2 || quota.MailMultiplier != 3 || quota.MailboxHourlyLimit != 45 || quota.BatchDailyLimit != 6000 {
		t.Fatalf("quota for %s = %#v", startDate, quota)
	}
}

func TestCapacityRejectsMixedWrongKindWithoutBurningValidCode(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	unit := generateCapacityCodes(t, harness, 1)[0]
	formal, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}

	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Purpose: domain.UnitPurposeMailbox, Codes: []string{unit, formal[0].Code},
	})
	if !errors.Is(err, ErrCapacityRejected) || view.ID != "" || len(view.Mailboxes) != 0 {
		t.Fatalf("mixed-kind redemption = %#v, %v", view, err)
	}
	view, err = harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Purpose: domain.UnitPurposeMailbox, Codes: []string{unit},
	})
	if err != nil || len(view.Mailboxes) != 10 {
		t.Fatalf("valid code after rejection = %d mailboxes, %v", len(view.Mailboxes), err)
	}
}

func TestCapacityMailboxFailureRollsBackCodeAndMailboxes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	code := generateCapacityCodes(t, harness, 1)[0]
	failing, err := NewCapacityService(&mailboxFailingStore{Store: harness.database, failAt: 3}, harness.clock, "mail.test", testActivationPepper, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}

	view, err := failing.Redeem(context.Background(), "user-1", CapacityRequest{
		Purpose: domain.UnitPurposeMailbox, Codes: []string{code},
	})
	if err == nil || view.ID != "" || len(view.Mailboxes) != 0 {
		t.Fatalf("failed mailbox redemption = %#v, %v", view, err)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil || len(current.Mailboxes) != 5 || current.Capacity.MailboxUnits != 0 {
		t.Fatalf("batch after injected failure = %#v, %v", current, err)
	}
	view, err = harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Purpose: domain.UnitPurposeMailbox, Codes: []string{code},
	})
	if err != nil || len(view.Mailboxes) != 10 {
		t.Fatalf("code after injected failure = %d mailboxes, %v", len(view.Mailboxes), err)
	}
}

func TestCapacityRejectsMailboxGrowthPastFiveHundredActualMailboxes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	plaintext := "fixture-password"
	if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
		for index := 0; index < 495; index++ {
			localPart := fmt.Sprintf("fixture-%03d", index)
			if err := tx.InsertMailbox(context.Background(), domain.Mailbox{
				ID: localPart, BatchID: current.ID, LocalPart: localPart,
				Address: localPart + "@mail.test", PasswordHash: "fixture-hash",
				PasswordPlaintext: &plaintext, CreatedAt: harness.now,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	code := generateCapacityCodes(t, harness, 1)[0]
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Purpose: domain.UnitPurposeMailbox, Codes: []string{code},
	})
	if !errors.Is(err, ErrCapacityRejected) || view.ID != "" {
		t.Fatalf("growth past 500 = %#v, %v, want ErrCapacityRejected", view, err)
	}
}

func TestConcurrentCapacitySameCodeHasOneWinner(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	code := generateCapacityCodes(t, harness, 1)[0]
	date := ShanghaiDate("2026-07-30")
	request := CapacityRequest{
		Purpose: domain.UnitPurposeSending, Codes: []string{code},
		StartDate: &date, DayCount: 1, LayerCount: 1,
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, err := harness.capacity.Redeem(context.Background(), "user-1", request)
			results <- err
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	var successes, rejected int
	for err := range results {
		if err == nil {
			successes++
		} else if errors.Is(err, ErrCapacityRejected) {
			rejected++
		} else {
			t.Fatalf("concurrent redemption error = %v", err)
		}
	}
	if successes != 1 || rejected != 1 {
		t.Fatalf("concurrent outcomes = %d success, %d rejected", successes, rejected)
	}
}

func TestConcurrentCapacityCannotExceedThreeSendingLayers(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	date := ShanghaiDate("2026-07-30")
	initial := generateCapacityCodes(t, harness, 2)
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Purpose: domain.UnitPurposeSending, Codes: initial,
		StartDate: &date, DayCount: 1, LayerCount: 2,
	}); err != nil {
		t.Fatal(err)
	}
	codes := generateCapacityCodes(t, harness, 2)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, code := range codes {
		go func(code string) {
			<-start
			_, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
				Purpose: domain.UnitPurposeSending, Codes: []string{code},
				StartDate: &date, DayCount: 1, LayerCount: 1,
			})
			results <- err
		}(code)
	}
	close(start)
	var successes, rejected int
	for range 2 {
		err := <-results
		if err == nil {
			successes++
		} else if errors.Is(err, ErrCapacityRejected) {
			rejected++
		} else {
			t.Fatalf("concurrent layer error = %v", err)
		}
	}
	if successes != 1 || rejected != 1 {
		t.Fatalf("layer outcomes = %d success, %d rejected", successes, rejected)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil || dailyQuotaForDate(t, current.Daily, date).AddedLayers != 3 {
		t.Fatalf("current layers = %#v, %v", current.Daily, err)
	}
}

func TestCapacityRejectsTrialAdministratorAndExpiredFormalBatch(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	if _, _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	code := generateCapacityCodes(t, harness, 1)[0]
	request := CapacityRequest{Purpose: domain.UnitPurposeMailbox, Codes: []string{code}}
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", request); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("trial redemption error = %v, want ErrCapacityRejected", err)
	}
	if _, err := harness.capacity.Redeem(context.Background(), "admin-1", request); !errors.Is(err, ErrCapacityForbidden) {
		t.Fatalf("administrator redemption error = %v, want ErrCapacityForbidden", err)
	}
	activateCapacityFormal(t, harness)
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	harness.clock.Set(current.ExpiresAt)
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", request); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("expired formal redemption error = %v, want ErrCapacityRejected", err)
	}
}

func TestCapacityMailboxPasswordsVerifyAndAddressesAreUnique(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{Purpose: domain.UnitPurposeMailbox, Codes: generateCapacityCodes(t, harness, 1)})
	if err != nil {
		t.Fatal(err)
	}
	addresses := make(map[string]struct{}, len(view.Mailboxes))
	for _, mailbox := range view.Mailboxes {
		if _, duplicate := addresses[mailbox.Address]; duplicate {
			t.Fatalf("duplicate mailbox address %q", mailbox.Address)
		}
		addresses[mailbox.Address] = struct{}{}
	}
	if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
		mailboxes, err := tx.ListMailboxes(context.Background(), view.ID)
		if err != nil {
			return err
		}
		for _, mailbox := range mailboxes {
			if mailbox.PasswordPlaintext == nil || !domain.Verify(mailbox.PasswordHash, *mailbox.PasswordPlaintext) {
				return fmt.Errorf("mailbox %q plaintext does not verify", mailbox.ID)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCapacityCurrentRefreshAndOperationOrderProduceSameQuota(t *testing.T) {
	for index, mailboxFirst := range []bool{true, false} {
		harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
		activateCapacityFormal(t, harness)
		date := ShanghaiDate("2026-08-01")
		requests := []CapacityRequest{
			{Purpose: domain.UnitPurposeMailbox, Codes: generateCapacityCodes(t, harness, 2)},
			{Purpose: domain.UnitPurposeSending, Codes: generateCapacityCodes(t, harness, 2), StartDate: &date, DayCount: 1, LayerCount: 2},
		}
		if !mailboxFirst {
			requests[0], requests[1] = requests[1], requests[0]
		}
		for _, request := range requests {
			if _, err := harness.capacity.Redeem(context.Background(), "user-1", request); err != nil {
				t.Fatal(err)
			}
		}
		view, err := harness.batches.Current(context.Background(), "user-1")
		if err != nil {
			t.Fatal(err)
		}
		quota := dailyQuotaForDate(t, view.Daily, date)
		if len(view.Mailboxes) != 15 || view.Capacity.MailboxUnits != 2 || quota.AddedLayers != 2 || quota.MailboxHourlyLimit != 45 || quota.BatchDailyLimit != 900 {
			t.Fatalf("order %d refreshed view = %d mailboxes, %#v, %#v", index, len(view.Mailboxes), view.Capacity, quota)
		}
	}
}

func TestCapacityAllowsExactlyNinetyNineMailboxUnits(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{Purpose: domain.UnitPurposeMailbox, Codes: generateCapacityCodes(t, harness, 99)})
	if err != nil || len(view.Mailboxes) != 500 || view.Capacity.MailboxUnits != 99 {
		t.Fatalf("99-unit redemption = %d mailboxes, %#v, %v", len(view.Mailboxes), view.Capacity, err)
	}
	extra := generateCapacityCodes(t, harness, 1)[0]
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{Purpose: domain.UnitPurposeMailbox, Codes: []string{extra}}); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("100th mailbox-unit error = %v, want ErrCapacityRejected", err)
	}
}

type capacityServiceHarness struct {
	codeServiceHarness
	capacity *CapacityService
}

func newCapacityServiceHarness(t *testing.T, now time.Time) capacityServiceHarness {
	t.Helper()
	codes := newCodeServiceHarness(t, now)
	capacity, err := NewCapacityService(codes.database, codes.clock, "mail.test", testActivationPepper, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}
	return capacityServiceHarness{codeServiceHarness: codes, capacity: capacity}
}

func activateCapacityFormal(t *testing.T, harness capacityServiceHarness) {
	t.Helper()
	if _, _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	formal, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := harness.codes.ActivateFormal(context.Background(), "user-1", formal[0].Code); err != nil {
		t.Fatal(err)
	}
}

func generateCapacityCodes(t *testing.T, harness capacityServiceHarness, count int) []string {
	t.Helper()
	generated, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeUnit, count)
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, len(generated))
	for index := range generated {
		codes[index] = generated[index].Code
	}
	return codes
}

func dailyQuotaForDate(t *testing.T, quotas []DailyQuotaView, date ShanghaiDate) DailyQuotaView {
	t.Helper()
	for _, quota := range quotas {
		if quota.Date == date {
			return quota
		}
	}
	t.Fatalf("daily quota %s not found in %#v", date, quotas)
	return DailyQuotaView{}
}
