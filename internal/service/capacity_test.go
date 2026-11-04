package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
	"github.com/limao/mailcrate/internal/store"
)

var testQuotaPolicy = domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 2}

func TestBatchViewJSONOmitsCapacityFromTrial(t *testing.T) {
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

func TestCapacityRejectsTrialAdministratorAndExpiredFormalRedemption(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	if _, err := harness.batches.EnsureTrial(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	preparer := &countingMailboxPreparer{}
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, preparer)
	if err != nil {
		t.Fatal(err)
	}
	code := generateCapacityCodes(t, harness, 1)[0]
	request := CapacityRequest{Days: 1, MailboxUnits: 1, SendingUnits: 1, Codes: []string{code}}
	if _, err := capacity.Redeem(context.Background(), "user-1", request); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("trial redemption error = %v, want ErrCapacityRejected", err)
	}
	if _, err := capacity.Redeem(context.Background(), "admin-1", request); !errors.Is(err, ErrCapacityForbidden) {
		t.Fatalf("administrator redemption error = %v, want ErrCapacityForbidden", err)
	}
	if calls := preparer.calls.Load(); calls != 0 {
		t.Fatalf("preparer calls for rejected trial/admin requests = %d, want 0", calls)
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
		t.Fatalf("preparer calls for expired formal request = %d, want 0", calls)
	}
}

func TestFormalToCustomReplacesBatchWithFullCharge(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	formal, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	formalMailboxIDs := mailboxIDs(formal)
	if len(formalMailboxIDs) != 5 {
		t.Fatalf("formal mailboxes = %d, want 5", len(formalMailboxIDs))
	}

	codes := generateCapacityCodes(t, harness, 2*2*2)
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 2, MailboxUnits: 2, SendingUnits: 2, Codes: codes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.Kind != domain.BatchCustom || view.ID == formal.ID || len(view.Mailboxes) != 2*5 {
		t.Fatalf("custom view = kind %q id %q mailboxes %d, want new custom batch with 10 mailboxes", view.Kind, view.ID, len(view.Mailboxes))
	}
	if view.Capacity == nil || view.Capacity.MailboxUnits != 2 || view.Capacity.SendingUnits != 2 ||
		view.Capacity.RemainingDays != 2 || view.Capacity.MaxRemainingDays != 30 {
		t.Fatalf("capacity summary = %#v, want U=2 S=2 R=2", view.Capacity)
	}
	if view.Quota.MailboxHourlyLimit != 30 || view.Quota.BatchDailyLimit != 400 || view.Quota.BatchLifetimeLimit != 0 {
		t.Fatalf("quota summary = %#v, want 30/hour and 400/day", view.Quota)
	}
	if len(view.Daily) != 2 {
		t.Fatalf("daily quota rows = %d, want 2", len(view.Daily))
	}
	for _, quota := range view.Daily {
		if quota.SendingUnits != 2 || quota.MailboxHourlyLimit != 30 || quota.BatchDailyLimit != 400 {
			t.Fatalf("daily quota row = %#v, want S=2 hourly=30 daily=400", quota)
		}
	}
	expectedExpiry, err := windowEnd(harness.now, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !view.ExpiresAt.Equal(expectedExpiry) {
		t.Fatalf("custom expiry = %v, want %v", view.ExpiresAt, expectedExpiry)
	}

	oldMailboxes := listMailboxesFromStore(t, harness, formal.ID)
	if len(oldMailboxes) != 0 {
		t.Fatalf("formal mailboxes after replacement = %d, want 0", len(oldMailboxes))
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if current.ID != view.ID || current.Kind != domain.BatchCustom {
		t.Fatalf("current batch = id %q kind %q, want custom %q", current.ID, current.Kind, view.ID)
	}
	for _, mailbox := range view.Mailboxes {
		if _, retained := formalMailboxIDs[mailbox.ID]; retained {
			t.Fatalf("formal mailbox %q retained in custom batch", mailbox.ID)
		}
	}
}

func TestCustomExtensionChargesDeltaAndKeepsExistingMailboxes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	initial := createCustomBatch(t, harness, 1, 1, 2)
	initialMailboxIDs := mailboxIDs(initial)
	initialPasswords := mailboxPasswords(initial)
	if len(initialMailboxIDs) != 5 {
		t.Fatalf("initial custom mailboxes = %d, want 5", len(initialMailboxIDs))
	}

	// Current U*S*R = 1*1*2 = 2, target 2*2*4 = 16, so exactly 14 codes are due.
	codes := generateCapacityCodes(t, harness, 2*2*4-1*1*2)
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 4, MailboxUnits: 2, SendingUnits: 2, Codes: codes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if view.Kind != domain.BatchCustom || view.ID != initial.ID || len(view.Mailboxes) != 10 {
		t.Fatalf("extended view = kind %q id %q mailboxes %d, want same custom batch with 10 mailboxes", view.Kind, view.ID, len(view.Mailboxes))
	}
	if view.Capacity == nil || view.Capacity.MailboxUnits != 2 || view.Capacity.SendingUnits != 2 ||
		view.Capacity.RemainingDays != 4 {
		t.Fatalf("extended capacity = %#v, want U=2 S=2 R=4", view.Capacity)
	}
	if view.Quota.MailboxHourlyLimit != 30 || view.Quota.BatchDailyLimit != 400 || len(view.Daily) != 4 {
		t.Fatalf("extended quota = %#v daily=%d, want 30/400 over four days", view.Quota, len(view.Daily))
	}
	expectedExpiry, err := windowEnd(harness.now, 4)
	if err != nil {
		t.Fatal(err)
	}
	if !view.ExpiresAt.Equal(expectedExpiry) {
		t.Fatalf("extended expiry = %v, want %v", view.ExpiresAt, expectedExpiry)
	}
	extendedPasswords := mailboxPasswords(view)
	for id := range initialMailboxIDs {
		if _, retained := extendedPasswords[id]; !retained {
			t.Fatalf("existing mailbox %q was removed by extension", id)
		}
		if extendedPasswords[id] != initialPasswords[id] {
			t.Fatalf("existing mailbox %q password changed during extension", id)
		}
	}
	if len(extendedPasswords) != 10 {
		t.Fatalf("extended mailbox count = %d, want 10", len(extendedPasswords))
	}
}

func TestCustomExtensionRejectsDecreaseNoOpAndOutOfRangeTarget(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	current := createCustomBatch(t, harness, 2, 2, 2)
	extra := generateCapacityCodes(t, harness, 1)[0]

	tests := []struct {
		name    string
		request CapacityRequest
		wantErr error
	}{
		{
			name:    "lower mailbox units",
			request: CapacityRequest{Days: 2, MailboxUnits: 1, SendingUnits: 2, Codes: []string{extra}},
			wantErr: ErrCapacityRejected,
		},
		{
			name:    "lower sending units",
			request: CapacityRequest{Days: 2, MailboxUnits: 2, SendingUnits: 1, Codes: []string{extra}},
			wantErr: ErrCapacityRejected,
		},
		{
			name:    "lower remaining days",
			request: CapacityRequest{Days: 1, MailboxUnits: 2, SendingUnits: 2, Codes: []string{extra}},
			wantErr: ErrCapacityRejected,
		},
		{
			name:    "no-op target",
			request: CapacityRequest{Days: 2, MailboxUnits: 2, SendingUnits: 2, Codes: []string{extra}},
			wantErr: ErrCapacityRejected,
		},
		{
			name:    "target above thirty days",
			request: CapacityRequest{Days: 31, MailboxUnits: 2, SendingUnits: 2, Codes: []string{extra}},
			wantErr: ErrCapacityRequestInvalid,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			view, err := harness.capacity.Redeem(context.Background(), "user-1", test.request)
			if !errors.Is(err, test.wantErr) || view.ID != "" || len(view.Mailboxes) != 0 {
				t.Fatalf("rejected redemption = %#v, %v; want zero view and %v", view, err, test.wantErr)
			}
		})
	}

	unchanged, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.ID != current.ID || unchanged.Capacity == nil ||
		unchanged.Capacity.MailboxUnits != 2 || unchanged.Capacity.SendingUnits != 2 || unchanged.Capacity.RemainingDays != 2 ||
		len(unchanged.Mailboxes) != 10 {
		t.Fatalf("batch after rejected extensions = %#v", unchanged)
	}

	// The reusable code was never consumed by any rejection.
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 3, MailboxUnits: 2, SendingUnits: 2,
		Codes: append([]string{extra}, generateCapacityCodes(t, harness, 3)...),
	})
	if err != nil {
		t.Fatalf("valid extension after rejections: %v", err)
	}
	if view.Capacity == nil || view.Capacity.RemainingDays != 3 {
		t.Fatalf("valid extension capacity = %#v, want remaining days 3", view.Capacity)
	}
}

func TestCapacityCodeConsumptionRollsBackWithoutBurningValidCodes(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	formal, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}

	codes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", codes[1].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 2, SendingUnits: 1, Codes: []string{codes[0].Code, codes[1].Code},
	}); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("disabled-code redemption error = %v, want ErrCapacityRejected", err)
	}
	afterRejected, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if afterRejected.ID != formal.ID || afterRejected.Kind != domain.BatchFormal || len(afterRejected.Mailboxes) != 5 {
		t.Fatalf("formal batch after rejected code = %#v, want original batch and five mailboxes", afterRejected)
	}

	// The surviving code was not burned by the rejected transaction.
	custom, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 1, SendingUnits: 1, Codes: []string{codes[0].Code},
	})
	if err != nil {
		t.Fatalf("code burned by rejected transaction: %v", err)
	}
	if custom.Kind != domain.BatchCustom || len(custom.Mailboxes) != 5 {
		t.Fatalf("custom batch after retry = %#v", custom)
	}

	// The same all-or-nothing rule applies to custom extensions.
	extensionCodes, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := harness.codes.DisableActivationCode(context.Background(), "admin-1", extensionCodes[2].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 2, MailboxUnits: 2, SendingUnits: 1,
		Codes: []string{extensionCodes[0].Code, extensionCodes[1].Code, extensionCodes[2].Code},
	}); !errors.Is(err, ErrCapacityRejected) {
		t.Fatalf("disabled extension code error = %v, want ErrCapacityRejected", err)
	}
	unchanged, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.ID != custom.ID || unchanged.Capacity == nil ||
		unchanged.Capacity.MailboxUnits != 1 || unchanged.Capacity.SendingUnits != 1 || unchanged.Capacity.RemainingDays != 1 ||
		len(unchanged.Mailboxes) != 5 {
		t.Fatalf("custom batch after rejected extension = %#v", unchanged)
	}
	extension, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 2, MailboxUnits: 1, SendingUnits: 1, Codes: []string{extensionCodes[0].Code},
	})
	if err != nil {
		t.Fatalf("extension code burned by rejected transaction: %v", err)
	}
	if extension.Capacity == nil || extension.Capacity.RemainingDays != 2 {
		t.Fatalf("extended capacity = %#v, want remaining days 2", extension.Capacity)
	}
}

func TestCapacityAllowsNinetyNineMailboxUnits(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	activateCapacityFormal(t, harness)
	capacity, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper, testQuotaPolicy, testProtocolConfig, &countingMailboxPreparer{})
	if err != nil {
		t.Fatal(err)
	}
	view, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 99, SendingUnits: 1, Codes: generateCapacityCodes(t, harness, 99),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Mailboxes) != 495 || view.Capacity == nil || view.Capacity.MailboxUnits != 99 {
		t.Fatalf("99-unit redemption = %d mailboxes, %#v", len(view.Mailboxes), view.Capacity)
	}
	if view.Quota.MailboxHourlyLimit != 15 || view.Quota.BatchDailyLimit != 9900 {
		t.Fatalf("99-unit quota = %#v, want 15/hour and 9900/day", view.Quota)
	}
	extra := generateCapacityCodes(t, harness, 1)[0]
	if _, err := capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: 1, MailboxUnits: 100, SendingUnits: 1, Codes: []string{extra},
	}); !errors.Is(err, ErrCapacityRequestInvalid) {
		t.Fatalf("100th mailbox-unit error = %v, want ErrCapacityRequestInvalid", err)
	}
	current, err := harness.batches.Current(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if current.Capacity == nil || current.Capacity.MailboxUnits != 99 || len(current.Mailboxes) != 495 {
		t.Fatalf("current after oversized request = %#v", current.Capacity)
	}
}

type countingMailboxPreparer struct {
	calls atomic.Int32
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
	if _, err := harness.codes.UpgradeToFormal(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
}

func createCustomBatch(t *testing.T, harness capacityServiceHarness, mailboxUnits, sendingUnits, days int) BatchView {
	t.Helper()
	activateCapacityFormal(t, harness)
	view, err := harness.capacity.Redeem(context.Background(), "user-1", CapacityRequest{
		Days: days, MailboxUnits: mailboxUnits, SendingUnits: sendingUnits,
		Codes: generateCapacityCodes(t, harness, mailboxUnits*sendingUnits*days),
	})
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func generateCapacityCodes(t *testing.T, harness capacityServiceHarness, count int) []string {
	t.Helper()
	generated, err := harness.codes.GenerateActivationCodes(context.Background(), "admin-1", count)
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, len(generated))
	for index := range generated {
		codes[index] = generated[index].Code
	}
	return codes
}

func mailboxIDs(view BatchView) map[string]struct{} {
	ids := make(map[string]struct{}, len(view.Mailboxes))
	for _, mailbox := range view.Mailboxes {
		ids[mailbox.ID] = struct{}{}
	}
	return ids
}

func mailboxPasswords(view BatchView) map[string]string {
	passwords := make(map[string]string, len(view.Mailboxes))
	for _, mailbox := range view.Mailboxes {
		password := ""
		if mailbox.Password != nil {
			password = *mailbox.Password
		}
		passwords[mailbox.ID] = password
	}
	return passwords
}

func listMailboxesFromStore(t *testing.T, harness capacityServiceHarness, batchID string) []domain.Mailbox {
	t.Helper()
	var mailboxes []domain.Mailbox
	if err := harness.database.WithTx(context.Background(), func(tx store.Tx) error {
		var err error
		mailboxes, err = tx.ListMailboxes(context.Background(), batchID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return mailboxes
}
