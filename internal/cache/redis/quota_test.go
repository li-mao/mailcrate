package redis

import (
	"context"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/quota"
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
	// 失败的预留同样不得消耗小时计数器。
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
	// 若不释放，计数器将变为 3，本次预留会超过 5 的上限；因此成功即证明
	// 递减已生效。
	if ok, err := c.ReserveQuota(ctx, keys, limits, 4, ttls); err != nil || !ok {
		t.Fatalf("reserve 4 after release = %t, %v, want true", ok, err)
	}
	if ok, err := c.ReserveQuota(ctx, keys, limits, 1, ttls); ok || err != nil {
		t.Fatalf("reserve beyond limit = %t, %v, want false", ok, err)
	}
}

func TestRepairQuotasUsesConstantCommandsWhenCountersDoNotDrift(t *testing.T) {
	c, server := newTestCache(t)
	ctx := context.Background()
	keys := make([]string, 50)
	repairs := make([]quota.Repair, 50)
	for index := range keys {
		keys[index] = "quota:batch:b" + string(rune('a'+index%26)) + ":lifetime"
		if index >= 26 {
			keys[index] += "-2"
		}
		if err := c.client.Set(ctx, keys[index], 5, 24*time.Hour).Err(); err != nil {
			t.Fatal(err)
		}
		repairs[index] = quota.Repair{Key: keys[index], Expected: 5, TTL: time.Hour}
	}

	before := server.CommandCount()
	if err := c.RepairQuotas(ctx, repairs); err != nil {
		t.Fatal(err)
	}
	// EVAL 本身算一条，脚本里一次 MGET 算一条；没有漂移时不执行 SET。
	if delta := server.CommandCount() - before; delta != 2 {
		t.Fatalf("no-drift repair issued %d commands, want 2 (EVAL + MGET)", delta)
	}
}

func TestRepairQuotasLowersOnlyDriftedCounters(t *testing.T) {
	c, server := newTestCache(t)
	ctx := context.Background()
	keys := []string{
		"quota:batch:b1:lifetime",
		"quota:batch:b2:day:2026-08-01",
		"quota:batch:b3:lifetime",
	}
	for _, key := range keys {
		if err := c.client.Set(ctx, key, 5, 24*time.Hour).Err(); err != nil {
			t.Fatal(err)
		}
	}

	before := server.CommandCount()
	err := c.RepairQuotas(ctx, []quota.Repair{
		{Key: keys[0], Expected: 3, TTL: time.Hour},
		{Key: keys[1], Expected: 4, TTL: 2 * time.Hour},
		{Key: keys[2], Expected: 5, TTL: time.Hour},
	})
	if err != nil {
		t.Fatal(err)
	}
	// EVAL + MGET + 两个漂高计数器的 SET。
	if delta := server.CommandCount() - before; delta != 4 {
		t.Fatalf("drifted repair issued %d commands, want 4", delta)
	}

	for index, want := range []int64{3, 4, 5} {
		value, err := c.client.Get(ctx, keys[index]).Int64()
		if err != nil || value != want {
			t.Fatalf("counter %s = %d, %v, want %d", keys[index], value, err, want)
		}
	}
	if ttl := server.TTL(keys[0]); ttl <= 0 || ttl > time.Hour {
		t.Fatalf("repaired TTL = %v, want between 0 and 1h", ttl)
	}
}

func TestRepairQuotasDoesNotCreateMissingKeys(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	missing := "quota:batch:missing:lifetime"
	if err := c.RepairQuotas(ctx, []quota.Repair{{Key: missing, Expected: 0, TTL: time.Hour}}); err != nil {
		t.Fatal(err)
	}
	if exists, err := c.client.Exists(ctx, missing).Result(); err != nil || exists != 0 {
		t.Fatalf("missing key exists = %d, %v, want 0", exists, err)
	}
}

func TestRepairQuotasRejectsInvalidRepair(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	for _, repair := range []quota.Repair{
		{Key: "", Expected: 0, TTL: time.Hour},
		{Key: "k", Expected: -1, TTL: time.Hour},
		{Key: "k", Expected: 0, TTL: 0},
	} {
		if err := c.RepairQuotas(ctx, []quota.Repair{repair}); err == nil {
			t.Fatalf("accepted invalid repair %#v", repair)
		}
	}
}
