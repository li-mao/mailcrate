package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/shanghai"
	"github.com/limao/mailcrate/internal/store"
)

var testQuotaPolicy = domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 3}

func TestBatchViewJSONOmitsFormalCapacityFromTrial(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	trial, err := harness.batches.EnsureTrial(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(trial)
	if err != nil {
		t.Fatal(err)
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &shape); err != nil {
		t.Fatal(err)
	}
	if _, exists := shape["capacity"]; exists {
		t.Fatalf("trial JSON contains capacity: %s", encoded)
	}
	if _, exists := shape["daily"]; exists {
		t.Fatalf("trial JSON contains daily: %s", encoded)
	}

	activateCapacityFormal(t, harness)
	formal, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(formal)
	if err != nil {
		t.Fatal(err)
	}
	shape = nil
	if err := json.Unmarshal(encoded, &shape); err != nil {
		t.Fatal(err)
	}
	if string(shape["capacity"]) == "null" || len(formal.Daily) != 7 || shape["daily"] == nil {
		t.Fatalf("formal JSON missing capacity or seven daily entries: %s", encoded)
	}
}

func TestCapacityPreflightRejectsTrialBeforePreparingMailboxes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	preparer := &countingMailboxPreparer{}
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, preparer)
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, 99)
	for index := range codes {
		raw := make([]byte, activationCodeRandomBytes)
		raw[len(raw)-1] = byte(index + 1)
		codes[index] = formatActivationCode(activationCodeEncoding.EncodeToString(raw))
	}
	if _, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 99, Codes: codes}); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("trial fake-code redemption error = %v, want ErrCapacityRejected", err)
	}
	if got := preparer.calls.Load(); got != 0 {
		t.Fatalf("preparer calls = %d, want 0", got)
	}
}

func TestCapacityPreflightRejectsNinetyNineNonexistentCodesBeforePreparingMailboxes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	preparer := &countingMailboxPreparer{}
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, preparer)
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, 99)
	for index := range codes {
		raw := make([]byte, activationCodeRandomBytes)
		raw[len(raw)-1] = byte(index + 1)
		codes[index] = formatActivationCode(activationCodeEncoding.EncodeToString(raw))
	}
	if _, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 99, Codes: codes}); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("nonexistent-code redemption error = %v, want ErrCapacityRejected", err)
	}
	if got := preparer.calls.Load(); got != 0 {
		t.Fatalf("preparer calls = %d, want 0", got)
	}
}

func TestCapacityRejectsMalformedAndDuplicateCodesAsInvalidRequests(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	valid := generateCapacityCodes(t, harness, 1)[0]
	for _, test := range []struct {
		name  string
		codes []string
	}{
		{name: "malformed", codes: []string{"not-a-code"}},
		{name: "duplicate canonical", codes: []string{valid, strings.ToLower(strings.ReplaceAll(valid, "-", ""))}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: len(test.codes), Codes: test.codes}); !errors.Is(err, ErrCapacityRequestInvalid) {
				t.Fatalf("error = %v, want ErrCapacityRequestInvalid", err)
			}
		})
	}
}

func TestCapacityUniformlyRejectsDisabledExpiredAndReplayedCodes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	disabled, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeUnit, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", disabled[0].ID); err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, activationCodeRandomBytes)
	raw[len(raw)-1] = 222
	expiredPlain := formatActivationCode(activationCodeEncoding.EncodeToString(raw))
	expiry := harness.now.Add(-time.Second)
	if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertActivationCode(context.Background(), domain.ActivationCode{
			ID: "expired-unit", CodeHash: harness.codes.digest(strings.ReplaceAll(expiredPlain, "-", "")),
			Kind: domain.ActivationCodeUnit, CreatedAt: harness.now.Add(-time.Hour), ExpiresAt: &expiry,
		})
	}); err != nil {
		t.Fatal(err)
	}
	replayed := generateCapacityCodes(t, harness, 1)[0]
	request := func(code string) CapacityRequest {
		return CapacityRequest{Days: 1, MailboxUnits: 1, Codes: []string{code}}
	}
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", request(replayed)); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{disabled[0].Code, expiredPlain, replayed} {
		if _, err := harness.capacity.Redeem(context.Background(), "user-1", request(code)); !errors.Is(err, ErrCapacityRejected) {
			t.Fatalf("code %q error = %v, want ErrCapacityRejected", code, err)
		}
	}
}

func TestCapacityAcceptsEveryOneThroughSevenDayBoundary(t *testing.T) {
	for dayCount := 1; dayCount <= 7; dayCount++ {
		t.Run(fmt.Sprintf("%d days", dayCount), func(t *testing.T) {
			harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
			activateCapacityFormal(t, harness)
			view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
				Days: dayCount, SendingUnits: 1, Codes: generateCapacityCodes(t, harness, dayCount),
			})
			if err != nil {
				t.Fatal(err)
			}
			for index := 0; index < dayCount; index++ {
				date := ShanghaiDate(time.Date(2026, time.July, 30+index, 0, 0, 0, 0, shanghai.Location).Format(shanghai.DateLayout))
				if dailyQuotaForDate(t, view.Daily, date).SendingUnits != 1 {
					t.Fatalf("date %s missing sending unit", date)
				}
			}
		})
	}
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 31, SendingUnits: 1, Codes: generateCapacityCodes(t, harness, 31),
	}); !errors.Is(err, ErrCapacityRequestInvalid) {
		t.Fatalf("31-day redemption error = %v, want ErrCapacityRequestInvalid", err)
	}
}

func TestCapacityPreparationIsBoundedToTwoWorkers(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	preparer := &concurrencyMailboxPreparer{delay: 10 * time.Millisecond}
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, preparer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 1, Codes: generateCapacityCodes(t, harness, 1)}); err != nil {
		t.Fatal(err)
	}
	if maximum := preparer.maximum.Load(); maximum != 2 {
		t.Fatalf("maximum concurrent preparation = %d, want 2", maximum)
	}
}

func TestCapacityCancellationStopsPreparationWithoutCommit(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	code := generateCapacityCodes(t, harness, 1)[0]
	preparer := &cancelingMailboxPreparer{started: make(chan struct{}, 2)}
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, preparer)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := capacity.Redeem(ctx, "user-1", CapacityRequest{Days: 1, MailboxUnits: 1, Codes: []string{code}})
		result <- err
	}()
	<-preparer.started
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled redemption error = %v, want context.Canceled", err)
	}
	if calls := preparer.calls.Load(); calls > 2 {
		t.Fatalf("preparer calls after cancellation = %d, want at most 2", calls)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil || len(current.Mailboxes) != 5 || current.Capacity.MailboxUnits != 1 {
		t.Fatalf("current after cancellation = %#v, %v", current, err)
	}
	fast, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, &countingMailboxPreparer{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fast.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 1, Codes: []string{code}}); err != nil {
		t.Fatalf("code burned by canceled preparation: %v", err)
	}
}

type countingMailboxPreparer struct {
	calls atomic.Int32
}

type concurrencyMailboxPreparer struct {
	active  atomic.Int32
	maximum atomic.Int32
	calls   atomic.Int32
	delay   time.Duration
}

func (p *concurrencyMailboxPreparer) Prepare(ctx context.Context, mailDomain string, now time.Time) (domain.Mailbox, error) {
	active := p.active.Add(1)
	defer p.active.Add(-1)
	for {
		maximum := p.maximum.Load()
		if active <= maximum || p.maximum.CompareAndSwap(maximum, active) {
			break
		}
	}
	select {
	case <-time.After(p.delay):
	case <-ctx.Done():
		return domain.Mailbox{}, ctx.Err()
	}
	index := p.calls.Add(1)
	plaintext := "fast-test-password"
	return domain.Mailbox{
		ID: fmt.Sprintf("bounded-%d", index), LocalPart: fmt.Sprintf("bounded-%d", index),
		Address: fmt.Sprintf("bounded-%d@%s", index, mailDomain), PasswordHash: "fast-test-hash",
		PasswordPlaintext: &plaintext, CreatedAt: now,
	}, nil
}

type cancelingMailboxPreparer struct {
	calls   atomic.Int32
	started chan struct{}
}

func (p *cancelingMailboxPreparer) Prepare(ctx context.Context, _ string, _ time.Time) (domain.Mailbox, error) {
	p.calls.Add(1)
	select {
	case p.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return domain.Mailbox{}, ctx.Err()
}

func (p *countingMailboxPreparer) Prepare(ctx context.Context, mailDomain string, now time.Time) (domain.Mailbox, error) {
	index := p.calls.Add(1)
	plaintext := "fast-test-password"
	return domain.Mailbox{
		ID: fmt.Sprintf("prepared-%d", index), LocalPart: fmt.Sprintf("prepared-%d", index),
		Address: fmt.Sprintf("prepared-%d@%s", index, mailDomain), PasswordHash: "fast-test-hash",
		PasswordPlaintext: &plaintext, CreatedAt: now,
	}, nil
}

func TestGenerateActivationCodesUsesExplicitKind(t *testing.T) {
	harness := newCodeServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 0, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	unitCodes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeUnit, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := harness.codes.ActivateFormal(context.Background(), "user-1", unitCodes[0].Code); !errors.Is(err, ErrActivationRejected) {
		t.Fatalf("unit code formal activation error = %v, want ErrActivationRejected", err)
	}
	formalCodes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := harness.codes.ActivateFormal(context.Background(), "user-1", formalCodes[0].Code); err != nil {
		t.Fatal(err)
	}
}

func TestMailboxAndSendingUnitsUseMultiplicativeQuota(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 59, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)

	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 19, Codes: generateCapacityCodes(t, harness, 19),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Mailboxes) != 100 || view.Capacity.MailboxUnits != 20 || view.Capacity.MaxMailboxUnits != 99 {
		t.Fatalf("mailbox capacity view = %d mailboxes, %#v", len(view.Mailboxes), view.Capacity)
	}

	view, err = harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 3, SendingUnits: 2, Codes: generateCapacityCodes(t, harness, 6),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Daily) != 3 {
		t.Fatalf("daily quotas = %d, want 3", len(view.Daily))
	}
	startDate := ShanghaiDate("2026-07-30")
	quota := dailyQuotaForDate(t, view.Daily, startDate)
	if quota.SendingUnits != 2 || quota.MailboxHourlyLimit != 45 || quota.BatchDailyLimit != 6000 {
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
		Days: 1, MailboxUnits: 2, Codes: []string{unit, formal[0].Code},
	})
	if !errors.Is(err, ErrCapacityRejected) || view.ID != "" || len(view.Mailboxes) != 0 {
		t.Fatalf("mixed-kind redemption = %#v, %v", view, err)
	}
	view, err = harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 1, Codes: []string{unit},
	})
	if err != nil || len(view.Mailboxes) != 10 {
		t.Fatalf("valid code after rejection = %d mailboxes, %v", len(view.Mailboxes), err)
	}
}

func TestCapacityMailboxFailureRollsBackCodeAndMailboxes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	code := generateCapacityCodes(t, harness, 1)[0]
	failing, err := NewCapacityService(&mailboxFailingStore{Store: harness.database, failAt: 3}, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}

	view, err := failing.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 1, Codes: []string{code},
	})
	if err == nil || view.ID != "" || len(view.Mailboxes) != 0 {
		t.Fatalf("failed mailbox redemption = %#v, %v", view, err)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil || len(current.Mailboxes) != 5 || current.Capacity.MailboxUnits != 1 {
		t.Fatalf("batch after injected failure = %#v, %v", current, err)
	}
	view, err = harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 1, Codes: []string{code},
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
	preparer := &countingMailboxPreparer{}
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, preparer)
	if err != nil {
		t.Fatal(err)
	}
	view, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 1, Codes: []string{code},
	})
	if !errors.Is(err, ErrCapacityRejected) || view.ID != "" {
		t.Fatalf("growth past 500 = %#v, %v, want ErrCapacityRejected", view, err)
	}
	if calls := preparer.calls.Load(); calls != 0 {
		t.Fatalf("preparer calls at mailbox cap = %d, want 0", calls)
	}
}

func TestCapacityFinalTransactionRechecksCapAfterPreflight(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	code := generateCapacityCodes(t, harness, 1)[0]
	wrapped := &afterFirstCapacityTxStore{store: harness.database}
	wrapped.hook = func() error {
		plaintext := "fixture-password"
		return harness.database.WithTx(context.Background(), func(tx store.Tx) error {
			for index := 0; index < 495; index++ {
				localPart := fmt.Sprintf("toctou-%03d", index)
				if err := tx.InsertMailbox(context.Background(), domain.Mailbox{
					ID: localPart, BatchID: current.ID, LocalPart: localPart, Address: localPart + "@mail.test",
					PasswordHash: "fixture-hash", PasswordPlaintext: &plaintext, CreatedAt: harness.now,
				}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	capacity, err := NewCapacityService(wrapped, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, &countingMailboxPreparer{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 1, Codes: []string{code}}); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("post-preflight cap change error = %v, want ErrCapacityRejected", err)
	}
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, SendingUnits: 1, Codes: []string{code},
	}); err != nil {
		t.Fatalf("code burned by final cap rejection: %v", err)
	}
}

func TestConcurrentCapacitySameCodeHasOneWinner(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	code := generateCapacityCodes(t, harness, 1)[0]
	request := CapacityRequest{
		Days: 1, SendingUnits: 1, Codes: []string{code},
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

func TestConcurrentCapacityCannotExceedTwoSendingUnits(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	initial := generateCapacityCodes(t, harness, 1)
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, SendingUnits: 1, Codes: initial,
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
				Days: 1, SendingUnits: 1, Codes: []string{code},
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
	if err != nil || dailyQuotaForDate(t, current.Daily, ShanghaiDate("2026-07-30")).SendingUnits != 2 {
		t.Fatalf("current sending units = %#v, %v", current.Daily, err)
	}
}

func TestConcurrentCapacityMailboxCannotExceedNinetyNineUnitsOrFiveHundredMailboxes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, &countingMailboxPreparer{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 98, Codes: generateCapacityCodes(t, harness, 98)}); err != nil {
		t.Fatal(err)
	}
	codes := generateCapacityCodes(t, harness, 2)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, code := range codes {
		go func(code string) {
			<-start
			_, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 1, Codes: []string{code}})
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
			t.Fatal(err)
		}
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if successes != 0 || rejected != 2 || current.Capacity.MailboxUnits != 99 || len(current.Mailboxes) != 495 {
		t.Fatalf("outcomes = %d/%d, capacity = %#v, mailboxes = %d", successes, rejected, current.Capacity, len(current.Mailboxes))
	}
}

func TestCapacityMapsSendingCodesToOneGroupAcrossWindow(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	generated, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeUnit, 4)
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, 4)
	for index := range generated {
		codes[index] = generated[index].Code
	}
	recording := &recordingCapacityStore{store: harness.database}
	capacity, err := NewCapacityService(recording, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 2, SendingUnits: 2, Codes: codes}); err != nil {
		t.Fatal(err)
	}
	if len(recording.redemptions) != 4 {
		t.Fatalf("redemptions = %#v", recording.redemptions)
	}
	group := recording.redemptions[0].RedemptionGroup
	for index, redemption := range recording.redemptions {
		if redemption.CodeID != generated[index].ID || redemption.RedemptionGroup != group ||
			redemption.StartDate == nil || *redemption.StartDate != "2026-07-30" ||
			redemption.EndDate == nil || *redemption.EndDate != "2026-08-01" ||
			redemption.Units != 2 {
			t.Fatalf("redemption %d = %#v, want code %q group %q window 2026-07-30..2026-08-01 units 2", index, redemption, generated[index].ID, group)
		}
	}
}

func TestCapacityRejectsTrialAdministratorAndExpiredFormalBatch(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	code := generateCapacityCodes(t, harness, 1)[0]
	request := CapacityRequest{Days: 1, MailboxUnits: 1, Codes: []string{code}}
	preparer := &countingMailboxPreparer{}
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, preparer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capacity.Redeem(context.Background(), "user-1", request); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("trial redemption error = %v, want ErrCapacityRejected", err)
	}
	if _, err := capacity.Redeem(context.Background(), "admin-1", request); !errors.Is(err, ErrCapacityForbidden) {
		t.Fatalf("administrator redemption error = %v, want ErrCapacityForbidden", err)
	}
	activateCapacityFormal(t, harness)
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	harness.clock.Set(current.ExpiresAt)
	if _, err := capacity.Redeem(context.Background(), "user-1", request); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("expired formal redemption error = %v, want ErrCapacityRejected", err)
	}
	if calls := preparer.calls.Load(); calls != 0 {
		t.Fatalf("preparer calls for trial/admin/expired requests = %d, want 0", calls)
	}
}

func TestCapacityMailboxPasswordsVerifyAndAddressesAreUnique(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 1, Codes: generateCapacityCodes(t, harness, 1)})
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
		date := ShanghaiDate("2026-07-30")
		requests := []CapacityRequest{
			{Days: 1, MailboxUnits: 2, Codes: generateCapacityCodes(t, harness, 2)},
			{Days: 1, SendingUnits: 2, Codes: generateCapacityCodes(t, harness, 2)},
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
		if len(view.Mailboxes) != 15 || view.Capacity.MailboxUnits != 3 || quota.SendingUnits != 2 || quota.MailboxHourlyLimit != 45 || quota.BatchDailyLimit != 900 {
			t.Fatalf("order %d refreshed view = %d mailboxes, %#v, %#v", index, len(view.Mailboxes), view.Capacity, quota)
		}
	}
}

func TestCapacityAllowsExactlyNinetyNineMailboxUnits(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, &countingMailboxPreparer{})
	if err != nil {
		t.Fatal(err)
	}
	view, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 98, Codes: generateCapacityCodes(t, harness, 98)})
	if err != nil || len(view.Mailboxes) != 495 || view.Capacity.MailboxUnits != 99 {
		t.Fatalf("99-unit redemption = %d mailboxes, %#v, %v", len(view.Mailboxes), view.Capacity, err)
	}
	extra := generateCapacityCodes(t, harness, 1)[0]
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{Days: 1, MailboxUnits: 1, Codes: []string{extra}}); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("100th mailbox-unit error = %v, want ErrCapacityRejected", err)
	}
}

type afterFirstCapacityTxStore struct {
	store CapacityStore
	calls int
	hook  func() error
}

type recordingCapacityStore struct {
	store       CapacityStore
	redemptions []domain.UnitRedemption
}

func (s *recordingCapacityStore) WithTx(ctx context.Context, fn func(store.Tx) error) error {
	return s.store.WithTx(ctx, func(tx store.Tx) error { return fn(&recordingCapacityTx{Tx: tx, owner: s}) })
}

type recordingCapacityTx struct {
	store.Tx
	owner *recordingCapacityStore
}

func (t *recordingCapacityTx) InsertUnitRedemption(ctx context.Context, redemption domain.UnitRedemption) error {
	if err := t.Tx.InsertUnitRedemption(ctx, redemption); err != nil {
		return err
	}
	t.owner.redemptions = append(t.owner.redemptions, redemption)
	return nil
}

func (s *afterFirstCapacityTxStore) WithTx(ctx context.Context, fn func(store.Tx) error) error {
	err := s.store.WithTx(ctx, fn)
	s.calls++
	if s.calls == 1 && s.hook != nil {
		if hookErr := s.hook(); hookErr != nil {
			return hookErr
		}
	}
	return err
}

type capacityServiceHarness struct {
	codeServiceHarness
	capacity *CapacityService
}

func newCapacityServiceHarness(t *testing.T, now time.Time) capacityServiceHarness {
	t.Helper()
	codes := newCodeServiceHarness(t, now)
	capacity, err := NewCapacityService(codes.database, codes.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}
	return capacityServiceHarness{codeServiceHarness: codes, capacity: capacity}
}

func activateCapacityFormal(t *testing.T, harness capacityServiceHarness) {
	t.Helper()
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	formal, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", domain.ActivationCodeFormal, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := harness.codes.ActivateFormal(context.Background(), "user-1", formal[0].Code); err != nil {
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
