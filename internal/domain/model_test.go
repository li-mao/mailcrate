package domain

import (
	"testing"
	"time"
)

// 该测试捕捉模型回归：丢失或改变存储层强制执行批次生命周期所需字段的
// 情况。
func TestBatchCarriesLifecycleState(t *testing.T) {
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	batch := Batch{
		ID: "batch-1", UserID: "user-1", Kind: BatchFormal,
		CreatedAt: createdAt, ExpiresAt: createdAt.Add(7 * 24 * time.Hour),
	}

	if batch.Kind != BatchFormal || !batch.ExpiresAt.Equal(createdAt.Add(7*24*time.Hour)) {
		t.Fatalf("batch lost lifecycle state: %#v", batch)
	}
}
