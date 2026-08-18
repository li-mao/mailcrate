package service

import (
	"context"
	"testing"
	"time"

	"github.com/limao/mailcrate/internal/cache/redis"
	"github.com/limao/mailcrate/internal/store"
)

type fakeStatsDB struct {
	stats store.DatabaseStats
	err   error
}

func (f *fakeStatsDB) DatabaseStats(context.Context) (store.DatabaseStats, error) {
	return f.stats, f.err
}

type fakeStatsCache struct {
	stats redis.Stats
	err   error
}

func (f *fakeStatsCache) Stats(context.Context) (redis.Stats, error) {
	return f.stats, f.err
}

func TestStatsServiceSamplePopulatesSnapshot(t *testing.T) {
	db := &fakeStatsDB{stats: store.DatabaseStats{Users: 3, Mailboxes: 10, SizeBytes: 4096}}
	cache := &fakeStatsCache{stats: redis.Stats{Keys: 5, UsedMemoryBytes: 1024}}
	service, err := NewStatsService(db, cache, 30*time.Minute, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	service.sample(context.Background())
	snapshot := service.Snapshot()

	if snapshot.Database.Users != 3 || snapshot.Database.Mailboxes != 10 || snapshot.Database.SizeBytes != 4096 {
		t.Fatalf("database snapshot = %#v", snapshot.Database)
	}
	if snapshot.Redis.Keys != 5 || snapshot.Redis.UsedMemoryBytes != 1024 {
		t.Fatalf("redis snapshot = %#v", snapshot.Redis)
	}
	if snapshot.GeneratedAt.IsZero() || snapshot.Runtime.Cores < 1 {
		t.Fatalf("snapshot metadata = %#v", snapshot)
	}
	if snapshot.Disk.TotalBytes <= 0 {
		t.Fatalf("disk snapshot = %#v, want positive total", snapshot.Disk)
	}
}
