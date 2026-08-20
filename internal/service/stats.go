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

// StatsSource 提供运行时快照所需的数据库行数。
type StatsSource interface {
	DatabaseStats(context.Context) (store.DatabaseStats, error)
}

// RedisStatsSource 提供 Redis INFO 快照。
type RedisStatsSource interface {
	Stats(context.Context) (redis.Stats, error)
}

// DiskStats 是数据目录的文件系统容量快照。
type DiskStats struct {
	TotalBytes     int64 `json:"total_bytes"`
	UsedBytes      int64 `json:"used_bytes"`
	AvailableBytes int64 `json:"available_bytes"`
}

// RuntimeStats 是进程 CPU 与内存快照。
type RuntimeStats struct {
	CPUPercent  float64 `json:"cpu_percent"`
	Cores       int     `json:"cores"`
	MemoryBytes uint64  `json:"memory_bytes"`
}

// AdminStats 是周期采集的管理员运行时快照。
type AdminStats struct {
	GeneratedAt     time.Time           `json:"generated_at"`
	IntervalSeconds int64               `json:"interval_seconds"`
	Redis           redis.Stats         `json:"redis"`
	Database        store.DatabaseStats `json:"database"`
	Runtime         RuntimeStats        `json:"runtime"`
	Disk            DiskStats           `json:"disk"`
}

// StatsService 周期采样 Redis、数据库、进程 CPU 与磁盘用量，并为管理面板
// 保留最近一次快照。统计从不按需计算，因此打开面板不会产生实时查询。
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

// Snapshot 返回最近一次采集的统计。
func (s *StatsService) Snapshot() AdminStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot
}

// Run 立即采样一次，之后按固定间隔采样直到 ctx 结束。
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

// readProcessCPUTicks 以时钟滴答（Linux USER_HZ，通常为 100）累加
// /proc/self/stat 中的 utime/stime/cutime/cstime。非 Linux 平台返回零，
// CPU 百分比保持为零。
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
	// rest[0] 是第 3 个字段（state）；utime 是第 14 个字段。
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
