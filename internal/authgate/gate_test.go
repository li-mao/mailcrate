package authgate

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunLimitsConcurrency(t *testing.T) {
	gate := New(2)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := gate.Run(context.Background(), func() bool {
				started <- struct{}{}
				<-release
				return true
			})
			done <- err
		}()
	}
	for range 2 {
		<-started
	}

	thirdStarted := make(chan struct{})
	thirdDone := make(chan error, 1)
	go func() {
		_, err := gate.Run(context.Background(), func() bool {
			close(thirdStarted)
			return true
		})
		thirdDone <- err
	}()
	select {
	case <-thirdStarted:
		t.Fatal("third verification started while both slots were occupied")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-thirdStarted:
	case <-time.After(time.Second):
		t.Fatal("third verification did not start after slots were released")
	}
	if err := <-thirdDone; err != nil {
		t.Fatal(err)
	}
}

func TestRunHonorsContextWhileWaiting(t *testing.T) {
	gate := New(1)
	hold := make(chan struct{})
	started := make(chan struct{})
	go func() {
		_, _ = gate.Run(context.Background(), func() bool {
			close(started)
			<-hold
			return true
		})
	}()
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := gate.Run(ctx, func() bool { return true }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context canceled", err)
	}
	close(hold)
}
