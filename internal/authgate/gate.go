// Package authgate limits concurrent expensive password verifications.
package authgate

import (
	"context"
	"fmt"
)

// DefaultLimit is the maximum number of concurrent Argon2 verifications.
// Four hashes use at most about 256 MiB with the project's 64 MiB parameters.
const DefaultLimit = 4

// Gate is a context-aware semaphore for password verification.
type Gate struct {
	slots chan struct{}
}

func New(limit int) *Gate {
	if limit <= 0 {
		limit = DefaultLimit
	}
	return &Gate{slots: make(chan struct{}, limit)}
}

// Run acquires a slot, executes fn, and always releases the slot. Callers must
// not perform non-verification work while holding a slot.
func (g *Gate) Run(ctx context.Context, fn func() bool) (bool, error) {
	if g == nil {
		return fn(), nil
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
		return fn(), nil
	case <-ctx.Done():
		return false, fmt.Errorf("acquire password verification slot: %w", ctx.Err())
	}
}
