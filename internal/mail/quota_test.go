package mail

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
)

type fakeQuotaStore struct {
	reserved        bool
	callErr         error
	keys            []string
	limits          []int64
	amounts         []int64
	released        [][]string
	releasedAmounts []int64
	repairs         []quotaRepair
}

type quotaRepair struct {
	key      string
	expected int64
}

func (f *fakeQuotaStore) ReserveQuota(_ context.Context, keys []string, limits []int64, amount int64, _ []time.Duration) (bool, error) {
	f.keys = append([]string(nil), keys...)
	f.limits = append([]int64(nil), limits...)
	f.amounts = append(f.amounts, amount)
	return f.reserved, f.callErr
}

func (f *fakeQuotaStore) ReleaseQuota(_ context.Context, keys []string, amount int64) error {
	f.released = append(f.released, append([]string(nil), keys...))
	f.releasedAmounts = append(f.releasedAmounts, amount)
	return nil
}

func (f *fakeQuotaStore) RepairQuota(_ context.Context, key string, expected int64, _ time.Duration) error {
	f.repairs = append(f.repairs, quotaRepair{key: key, expected: expected})
	return nil
}

func trialQuota() BatchQuota {
	return BatchQuota{
		Kind:         domain.BatchTrial,
		MailboxCount: 2,
		ExpiresAt:    time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC),
	}
}

func formalQuota(mailboxUnits, sendingUnits int) BatchQuota {
	return BatchQuota{
		Kind:         domain.BatchFormal,
		MailboxCount: 5,
		ExpiresAt:    time.Date(2026, time.August, 8, 0, 0, 0, 0, time.UTC),
		MailboxUnits: mailboxUnits,
		SendingUnits: sendingUnits,
	}
}

func deliverAccounts() *memoryRepository {
	return &memoryRepository{
		accounts: map[string]Account{
			"sender@mail.test": {MailboxID: "sender", BatchID: "batch-1", Address: "sender@mail.test"},
			"one@mail.test":    {MailboxID: "one", BatchID: "batch-1", Address: "one@mail.test"},
			"two@mail.test":    {MailboxID: "two", BatchID: "batch-1", Address: "two@mail.test"},
			"three@mail.test":  {MailboxID: "three", BatchID: "batch-1", Address: "three@mail.test"},
		},
	}
}

func TestDeliverReservesTrialQuotaPerRecipient(t *testing.T) {
	repository := deliverAccounts()
	repository.quota = trialQuota()
	quotaStore := &fakeQuotaStore{reserved: true}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test",
		[]string{"one@mail.test", "two@mail.test", "three@mail.test"}, []byte("Subject: test\r\n\r\nhello"))
	if err != nil {
		t.Fatal(err)
	}
	if len(quotaStore.amounts) != 1 || quotaStore.amounts[0] != 3 {
		t.Fatalf("reserved amounts = %v, want [3]", quotaStore.amounts)
	}
	if len(quotaStore.keys) != 2 || len(quotaStore.limits) != 2 {
		t.Fatalf("quota keys/limits = %v / %v", quotaStore.keys, quotaStore.limits)
	}
	if quotaStore.limits[0] != 5 || quotaStore.limits[1] != 20 {
		t.Fatalf("trial limits = %v, want [5 20]", quotaStore.limits)
	}
	if !strings.HasPrefix(quotaStore.keys[0], "quota:mailbox:sender:hour:2026080100") {
		t.Fatalf("hour key = %q", quotaStore.keys[0])
	}
	if quotaStore.keys[1] != "quota:batch:batch-1:lifetime" {
		t.Fatalf("lifetime key = %q", quotaStore.keys[1])
	}
	if len(repository.deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(repository.deliveries))
	}
}

func TestDeliverRejectsWhenTrialLifetimeQuotaExceeded(t *testing.T) {
	repository := deliverAccounts()
	repository.quota = trialQuota()
	quotaStore := &fakeQuotaStore{reserved: false}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test",
		[]string{"one@mail.test"}, []byte("Subject: test\r\n\r\nhello"))
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("Deliver error = %v, want quota exceeded", err)
	}
	if len(repository.deliveries) != 0 {
		t.Fatalf("deliveries = %d, want 0", len(repository.deliveries))
	}
}

func TestDeliverRejectsWhenQuotaStoreUnavailable(t *testing.T) {
	repository := deliverAccounts()
	repository.quota = trialQuota()
	quotaStore := &fakeQuotaStore{callErr: errors.New("redis down")}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test",
		[]string{"one@mail.test"}, []byte("Subject: test\r\n\r\nhello"))
	if !errors.Is(err, ErrQuotaUnavailable) {
		t.Fatalf("Deliver error = %v, want quota unavailable", err)
	}
	if len(repository.deliveries) != 0 {
		t.Fatalf("deliveries = %d, want 0", len(repository.deliveries))
	}
}

func TestDeliverCompensatesWhenStorageFails(t *testing.T) {
	repository := deliverAccounts()
	repository.quota = trialQuota()
	repository.storeErr = errors.New("storage failed")
	quotaStore := &fakeQuotaStore{reserved: true}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test",
		[]string{"one@mail.test"}, []byte("Subject: test\r\n\r\nhello"))
	if err == nil || errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("Deliver error = %v, want storage failure", err)
	}
	if len(quotaStore.released) != 1 || quotaStore.releasedAmounts[0] != 1 {
		t.Fatalf("released = %v amounts %v, want one release of 1", quotaStore.released, quotaStore.releasedAmounts)
	}
	if len(quotaStore.released[0]) != len(quotaStore.keys) {
		t.Fatalf("released keys %v do not match reserved keys %v", quotaStore.released[0], quotaStore.keys)
	}
}

func TestDeliverReservesFormalQuotaWithSendingUnits(t *testing.T) {
	repository := deliverAccounts()
	repository.quota = formalQuota(1, 2)
	quotaStore := &fakeQuotaStore{reserved: true}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test",
		[]string{"one@mail.test"}, []byte("Subject: test\r\n\r\nhello"))
	if err != nil {
		t.Fatal(err)
	}
	if len(quotaStore.limits) != 2 || quotaStore.limits[0] != 45 || quotaStore.limits[1] != 300 {
		t.Fatalf("formal limits = %v, want [45 300]", quotaStore.limits)
	}
	if quotaStore.keys[1] != "quota:batch:batch-1:day:2026-08-01" {
		t.Fatalf("day key = %q", quotaStore.keys[1])
	}
}

func TestQuotaPlanFormalUnitDay(t *testing.T) {
	policy := domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 3}
	service := NewService(&memoryRepository{quota: BatchQuota{
		ID: "b", Kind: domain.BatchFormal, MailboxUnits: 2, SendingUnits: 1,
	}}, &fakeQuotaStore{}, fixedNow(), policy)
	keys, limits, _, err := service.quotaPlan(context.Background(), Account{MailboxID: "m", BatchID: "b"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || limits[0] != 30 || limits[1] != 400 {
		t.Fatalf("keys=%v limits=%v", keys, limits)
	}
}

func TestDeliverRejectsUnknownBatchKind(t *testing.T) {
	repository := deliverAccounts()
	repository.quota = BatchQuota{Kind: domain.BatchKind("unknown"), MailboxCount: 2, ExpiresAt: time.Now().Add(time.Hour)}
	quotaStore := &fakeQuotaStore{reserved: true}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	err := service.Deliver(context.Background(), repository.accounts["sender@mail.test"], "sender@mail.test",
		[]string{"one@mail.test"}, []byte("Subject: test\r\n\r\nhello"))
	if err == nil {
		t.Fatal("Deliver accepted unknown batch kind")
	}
	if len(quotaStore.amounts) != 0 {
		t.Fatalf("reserved amounts = %v, want none", quotaStore.amounts)
	}
}

func TestReconcileQuotaRepairsTrialLifetimeCounter(t *testing.T) {
	repository := &memoryRepository{
		accounts: deliverAccounts().accounts,
		liveBatches: []BatchQuota{{
			ID: "batch-1", Kind: domain.BatchTrial, MailboxCount: 2,
			ExpiresAt: time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC),
		}},
		usageLifetime: 3,
	}
	quotaStore := &fakeQuotaStore{}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	if err := service.ReconcileQuota(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(quotaStore.repairs) != 1 || quotaStore.repairs[0].key != "quota:batch:batch-1:lifetime" || quotaStore.repairs[0].expected != 3 {
		t.Fatalf("repairs = %#v", quotaStore.repairs)
	}
}

func TestReconcileQuotaRepairsFormalDayCounter(t *testing.T) {
	repository := &memoryRepository{
		accounts: deliverAccounts().accounts,
		liveBatches: []BatchQuota{{
			ID: "batch-1", Kind: domain.BatchFormal, MailboxCount: 5,
			ExpiresAt: time.Date(2026, time.August, 8, 0, 0, 0, 0, time.UTC),
		}},
		usageDay: 2,
	}
	quotaStore := &fakeQuotaStore{}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	if err := service.ReconcileQuota(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(quotaStore.repairs) != 1 || quotaStore.repairs[0].key != "quota:batch:batch-1:day:2026-08-01" || quotaStore.repairs[0].expected != 2 {
		t.Fatalf("repairs = %#v", quotaStore.repairs)
	}
}

func TestReconcileQuotaSkipsBatchThatExpiredAfterListing(t *testing.T) {
	repository := &memoryRepository{
		accounts: deliverAccounts().accounts,
		liveBatches: []BatchQuota{{
			ID: "batch-1", Kind: domain.BatchTrial, MailboxCount: 2,
			ExpiresAt: fixedNow()().Add(-time.Minute),
		}},
	}
	quotaStore := &fakeQuotaStore{}
	service := NewService(repository, quotaStore, fixedNow(), testQuotaPolicy)

	if err := service.ReconcileQuota(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(quotaStore.repairs) != 0 {
		t.Fatalf("repairs = %#v, want none", quotaStore.repairs)
	}
}

func TestReconcileQuotaFailsWithoutQuotaStore(t *testing.T) {
	repository := &memoryRepository{accounts: deliverAccounts().accounts}
	service := NewService(repository, nil, fixedNow(), testQuotaPolicy)

	if err := service.ReconcileQuota(context.Background()); !errors.Is(err, ErrQuotaUnavailable) {
		t.Fatalf("ReconcileQuota error = %v, want quota unavailable", err)
	}
}
