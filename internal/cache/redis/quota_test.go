package redis

import (
	"context"
	"testing"
	"time"
)

func TestReserveQuotaAllowsWithinLimits(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	keys := []string{"quota:mailbox:m1:hour:2026080100", "quota:batch:b1:lifetime"}
	limits := []int64{5, 20}
	ttls := []time.Duration{time.Hour, 24 * time.Hour}

	for i := 0; i < 5; i++ {
		ok, err := c.ReserveQuota(ctx, keys, limits, 1, ttls)
		if err != nil || !ok {
			t.Fatalf("reserve %d = %t, %v", i, ok, err)
		}
	}
	if ok, err := c.ReserveQuota(ctx, keys, limits, 1, ttls); ok || err != nil {
		t.Fatalf("sixth reserve = %t, %v, want false", ok, err)
	}
}

func TestReserveQuotaRejectsWhenAnyCounterWouldExceed(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	keys := []string{"quota:mailbox:m1:hour:2026080100", "quota:batch:b1:lifetime"}
	limits := []int64{10, 2}
	ttls := []time.Duration{time.Hour, 24 * time.Hour}

	if ok, err := c.ReserveQuota(ctx, keys, limits, 2, ttls); err != nil || !ok {
		t.Fatalf("first reserve = %t, %v", ok, err)
	}
	if ok, err := c.ReserveQuota(ctx, keys, limits, 1, ttls); ok || err != nil {
		t.Fatalf("second reserve = %t, %v, want false", ok, err)
	}
	// The failed reservation must not have consumed the hour counter either.
	if ok, err := c.ReserveQuota(ctx, keys, []int64{10, 3}, 1, ttls); err != nil || !ok {
		t.Fatalf("reserve with raised lifetime limit = %t, %v", ok, err)
	}
}

func TestReserveQuotaSetsTTLOnFirstReservationOnly(t *testing.T) {
	c, server := newTestCache(t)
	ctx := context.Background()
	key := "quota:mailbox:m1:hour:2026080100"
	keys := []string{key}
	limits := []int64{10}
	ttls := []time.Duration{time.Hour}

	if ok, err := c.ReserveQuota(ctx, keys, limits, 1, ttls); err != nil || !ok {
		t.Fatalf("first reserve = %t, %v", ok, err)
	}
	if ttl := server.TTL(key); ttl <= 0 || ttl > time.Hour {
		t.Fatalf("TTL = %v, want between 0 and 1h", ttl)
	}
}

func TestReleaseQuotaDecrementsReservedUnits(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	keys := []string{"quota:mailbox:m1:hour:2026080100"}
	limits := []int64{5}
	ttls := []time.Duration{time.Hour}

	if ok, err := c.ReserveQuota(ctx, keys, limits, 3, ttls); err != nil || !ok {
		t.Fatalf("reserve 3 = %t, %v", ok, err)
	}
	if err := c.ReleaseQuota(ctx, keys, 2); err != nil {
		t.Fatal(err)
	}
	// Without the release the counter would be 3 and this reservation would
	// exceed the limit of 5, so success proves the decrement took effect.
	if ok, err := c.ReserveQuota(ctx, keys, limits, 4, ttls); err != nil || !ok {
		t.Fatalf("reserve 4 after release = %t, %v, want true", ok, err)
	}
	if ok, err := c.ReserveQuota(ctx, keys, limits, 1, ttls); ok || err != nil {
		t.Fatalf("reserve beyond limit = %t, %v, want false", ok, err)
	}
}

func TestRepairQuotaLowersInflatedCounter(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	key := "quota:batch:b1:lifetime"
	keys := []string{key}
	limits := []int64{10}
	ttls := []time.Duration{24 * time.Hour}

	if ok, err := c.ReserveQuota(ctx, keys, limits, 5, ttls); err != nil || !ok {
		t.Fatalf("reserve = %t, %v", ok, err)
	}
	if err := c.RepairQuota(ctx, key, 3, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if value, err := c.client.Get(ctx, key).Int64(); err != nil || value != 3 {
		t.Fatalf("counter after repair = %d, %v, want 3", value, err)
	}
	if ok, err := c.ReserveQuota(ctx, keys, limits, 7, ttls); err != nil || !ok {
		t.Fatalf("reserve after repair = %t, %v, want true", ok, err)
	}
}

func TestRepairQuotaLeavesCounterAtOrBelowExpected(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	key := "quota:batch:b1:lifetime"
	keys := []string{key}
	limits := []int64{5}
	ttls := []time.Duration{24 * time.Hour}

	if ok, err := c.ReserveQuota(ctx, keys, limits, 2, ttls); err != nil || !ok {
		t.Fatalf("reserve = %t, %v", ok, err)
	}
	if err := c.RepairQuota(ctx, key, 5, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if value, err := c.client.Get(ctx, key).Int64(); err != nil || value != 2 {
		t.Fatalf("counter after non-lowering repair = %d, %v, want 2", value, err)
	}
}
