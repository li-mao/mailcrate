package domain

import (
	"testing"
	"time"
)

// This catches a model regression that drops or changes the fields needed to
// enforce a batch's lifecycle in the storage layer.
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
