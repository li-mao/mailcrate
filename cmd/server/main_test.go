package main

import (
	"context"
	"testing"
	"time"
)

func TestRestoreSignalBehaviorAfterFirstCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	called := make(chan struct{}, 1)
	go restoreSignalBehavior(ctx, func() { called <- struct{}{} })
	cancel()
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("signal stop function was not called after cancellation")
	}
}
