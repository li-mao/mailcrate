package service

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/limao/mailcrate/internal/cache/redis"
	"github.com/limao/mailcrate/internal/store"
)

// StatsSource supplies database row counts for the runtime snapshot.
type StatsSource interface {
	DatabaseStats(context.Context) (store.DatabaseStats, error)
}

// RedisStatsSource supplies the Redis INFO snapshot.
type RedisStatsSource interface {
	Stats(context.Context) (redis.Stats, error)
}

// DiskStats is a filesystem capacity snapshot of the data directory.
type DiskStats struct {
	TotalBytes     int64 `json:"total_bytes"`
	UsedBytes      int64 `json:"used_bytes"`
	AvailableBytes int64 `json:"available_bytes"`
}

// RuntimeStats is the process CPU and memory snapshot.
type RuntimeStats struct {
	CPUPercent  float64 `json:"cpu_percent"`
	Cores       int     `json:"cores"`
	MemoryBytes uint64  `json:"memory_bytes"`
}

// AdminStats is the periodic admin runtime snapshot.
type AdminStats struct {
	GeneratedAt     time.Time           `json:"generated_at"`
	IntervalSeconds int64               `json:"interval_seconds"`
	Redis           redis.Stats         `json:"redis"`
	Database        store.DatabaseStats `json:"database"`
	Runtime         RuntimeStats        `json:"runtime"`
	Disk            DiskStats           `json:"disk"`
}

// StatsService periodically samples Redis, database, process CPU and disk
// usage, keeping the last snapshot for the admin panel. Stats are never
// computed on demand, so opening the panel costs no live queries.
type StatsService struct {
	db       StatsSource
	cache    RedisStatsSource
	interval time.Duration
	dataDir  string
	cores    int

	mu           sync.Mutex
	snapshot     AdminStats
	prevCPUTicks int64
	prevSampleAt time.Time
}

func NewStatsService(db StatsSource, cache RedisStatsSource, interval time.Duration, dataDir string) (*StatsService, error) {
	if db == nil || cache == nil {
		return nil, fmt.Errorf("stats service dependencies are required")
	}
	if interval <= 0 {
		interval = 30 * time.Minute
	}
	if dataDir == "" {
		dataDir = "."
	}
	return &StatsService{
		db: db, cache: cache, interval: interval, dataDir: dataDir,
		cores: runtime.NumCPU(),
	}, nil
}

// Snapshot returns the most recent collected stats.
func (s *StatsService) Snapshot() AdminStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot
}

// Run samples once immediately and then on every interval until ctx ends.
func (s *StatsService) Run(ctx context.Context) {
	s.sample(ctx)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sample(ctx)
		}
	}
}

func (s *StatsService) sample(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	now := time.Now().UTC()
	database, databaseErr := s.db.DatabaseStats(ctx)
	redisStats, redisErr := s.cache.Stats(ctx)
	ticks := readProcessCPUTicks()
	disk := diskStats(s.dataDir)

	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := AdminStats{GeneratedAt: now, IntervalSeconds: int64(s.interval / time.Second)}
	if databaseErr == nil {
		snapshot.Database = database
	} else if !s.snapshot.GeneratedAt.IsZero() {
		snapshot.Database = s.snapshot.Database
	}
	if redisErr == nil {
		snapshot.Redis = redisStats
	} else if !s.snapshot.GeneratedAt.IsZero() {
		snapshot.Redis = s.snapshot.Redis
	}
	if !s.prevSampleAt.IsZero() && ticks > 0 && s.prevCPUTicks > 0 {
		if elapsed := now.Sub(s.prevSampleAt).Seconds(); elapsed > 0 {
			snapshot.Runtime.CPUPercent = (float64(ticks-s.prevCPUTicks) / 100.0) / elapsed / float64(s.cores) * 100
		}
	}
	s.prevCPUTicks = ticks
	s.prevSampleAt = now
	snapshot.Runtime.Cores = s.cores
	snapshot.Runtime.MemoryBytes = processMemory()
	snapshot.Disk = disk
	s.snapshot = snapshot
}

// readProcessCPUTicks sums utime/stime/cutime/cstime from /proc/self/stat in
// clock ticks (Linux USER_HZ, conventionally 100). Non-Linux platforms return
// zero and CPU percent stays zero.
func readProcessCPUTicks() int64 {
	data, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return 0
	}
	text := string(data)
	closeIndex := strings.LastIndex(text, ")")
	if closeIndex < 0 || closeIndex+1 >= len(text) {
		return 0
	}
	rest := strings.Fields(text[closeIndex+1:])
	// rest[0] is field 3 (state); utime is field 14.
	if len(rest) < 15 {
		return 0
	}
	var total int64
	for _, field := range []string{rest[11], rest[12], rest[13], rest[14]} {
		if value, err := strconv.ParseInt(field, 10, 64); err == nil {
			total += value
		}
	}
	return total
}

func processMemory() uint64 {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	resident, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return resident * uint64(os.Getpagesize())
}

func diskStats(path string) DiskStats {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return DiskStats{}
	}
	total := stat.Blocks * uint64(stat.Bsize)
	available := stat.Bavail * uint64(stat.Bsize)
	return DiskStats{
		TotalBytes:     int64(total),
		UsedBytes:      int64(total - available),
		AvailableBytes: int64(available),
	}
}
