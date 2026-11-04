package quota

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/domain"
)

type fakeStore struct {
	targets  []Target
	err      error
	gotNow   time.Time
	gotStart time.Time
	calls    int
}

func (f *fakeStore) ListQuotaTargets(_ context.Context, now, dayStart time.Time) ([]Target, error) {
	f.calls++
	f.gotNow = now
	f.gotStart = dayStart
	return f.targets, f.err
}

type fakeRepairer struct {
	repairs [][]Repair
	err     error
}

func (f *fakeRepairer) RepairQuotas(_ context.Context, repairs []Repair) error {
	f.repairs = append(f.repairs, append([]Repair(nil), repairs...))
	return f.err
}

func fixedNow() time.Time {
	return time.Date(2026, time.August, 1, 0, 0, 0, 0, time.UTC)
}

func TestReconcileQuotaBatchesTrialAndFormalRepairs(t *testing.T) {
	store := &fakeStore{targets: []Target{
		{
			BatchID: "trial-1", Kind: domain.BatchTrial,
			ExpiresAt: time.Date(2026, time.August, 2, 0, 0, 0, 0, time.UTC),
			Lifetime:  3,
		},
		{
			BatchID: "formal-1", Kind: domain.BatchFormal,
			ExpiresAt: time.Date(2026, time.August, 8, 0, 0, 0, 0, time.UTC),
			Day:       2,
		},
	}}
	repairer := &fakeRepairer{}
	reconciler, err := NewReconciler(store, repairer, fixedNow)
	if err != nil {
		t.Fatal(err)
	}

	if err := reconciler.ReconcileQuota(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.calls != 1 || len(repairer.repairs) != 1 {
		t.Fatalf("store calls = %d, repair calls = %d", store.calls, len(repairer.repairs))
	}
	got := repairer.repairs[0]
	if len(got) != 2 {
		t.Fatalf("repairs = %#v, want two", got)
	}
	if got[0].Key != "quota:batch:trial-1:lifetime" || got[0].Expected != 3 || got[0].TTL != 24*time.Hour {
		t.Fatalf("trial repair = %#v", got[0])
	}
	if got[1].Key != "quota:batch:formal-1:day:2026-08-01" || got[1].Expected != 2 || got[1].TTL != 16*time.Hour {
		t.Fatalf("formal repair = %#v", got[1])
	}
}

func TestReconcileQuotaSkipsExpiredTargetsWithoutCallingRepairer(t *testing.T) {
	store := &fakeStore{targets: []Target{{
		BatchID: "trial-1", Kind: domain.BatchTrial,
		ExpiresAt: fixedNow().Add(-time.Minute),
		Lifetime:  1,
	}}}
	repairer := &fakeRepairer{}
	reconciler, err := NewReconciler(store, repairer, fixedNow)
	if err != nil {
		t.Fatal(err)
	}

	if err := reconciler.ReconcileQuota(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(repairer.repairs) != 0 {
		t.Fatalf("repairs = %#v, want none", repairer.repairs)
	}
}

func TestReconcileQuotaPropagatesStoreAndRepairErrors(t *testing.T) {
	storeErr := errors.New("store failed")
	reconciler, err := NewReconciler(&fakeStore{err: storeErr}, &fakeRepairer{}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := reconciler.ReconcileQuota(context.Background()); !errors.Is(err, storeErr) {
		t.Fatalf("store error = %v, want %v", err, storeErr)
	}

	repairErr := errors.New("repair failed")
	reconciler, err = NewReconciler(&fakeStore{targets: []Target{{
		BatchID: "b", Kind: domain.BatchFormal, Day: 1,
	}}}, &fakeRepairer{err: repairErr}, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := reconciler.ReconcileQuota(context.Background()); !errors.Is(err, repairErr) {
		t.Fatalf("repair error = %v, want %v", err, repairErr)
	}
}

func TestNewReconcilerRejectsMissingDependencies(t *testing.T) {
	if _, err := NewReconciler(nil, &fakeRepairer{}, fixedNow); err == nil {
		t.Fatal("accepted nil store")
	}
	if _, err := NewReconciler(&fakeStore{}, nil, fixedNow); err == nil {
		t.Fatal("accepted nil repairer")
	}
}
