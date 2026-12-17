package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// refreshCalls is a fake refresh that fails a set number of times, then
// succeeds, and reports each call on a channel.
type refreshCalls struct {
	mu       sync.Mutex
	failures int
	calls    chan time.Time
}

func newRefreshCalls(failures int) *refreshCalls {
	return &refreshCalls{failures: failures, calls: make(chan time.Time, 64)}
}

func (r *refreshCalls) refresh(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case r.calls <- time.Now():
	default: // a full buffer must not block the loop from stopping
	}
	if r.failures > 0 {
		r.failures--
		return errors.New("dial tcp: lookup github.com: no such host")
	}
	return nil
}

func (r *refreshCalls) wait(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for i := 0; i < n; i++ {
		select {
		case <-r.calls:
		case <-deadline:
			t.Fatalf("got %d refreshes, want %d", i, n)
		}
	}
}

func (r *refreshCalls) none(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case <-r.calls:
		t.Fatal("refreshed again before the interval")
	case <-time.After(within):
	}
}

func runRefreshForTest(t *testing.T, r *refreshCalls, interval, firstRetry, maxRetry time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runDriverRepositoryRefresh(ctx, r.refresh, interval, firstRetry, maxRetry)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("refresh loop did not stop when its context ended")
		}
	})
}

// A box that starts before its network is up must not wait a whole interval
// to see the signed driver channel.
func TestDriverRepositoryRefreshTriesAgainSoonAfterAFailure(t *testing.T) {
	r := newRefreshCalls(2)
	runRefreshForTest(t, r, time.Hour, time.Millisecond, 4*time.Millisecond)

	r.wait(t, 3) // the start, then two retries; the third call succeeds
	r.none(t, 100*time.Millisecond)
}

func TestDriverRepositoryRefreshKeepsTryingWhileItFails(t *testing.T) {
	r := newRefreshCalls(1000)
	runRefreshForTest(t, r, time.Hour, time.Millisecond, 2*time.Millisecond)

	r.wait(t, 10)
}

// The interval stays the upper bound: a retry never waits longer than a
// regular refresh would.
func TestDriverRepositoryRetryNeverWaitsLongerThanTheInterval(t *testing.T) {
	r := newRefreshCalls(1000)
	runRefreshForTest(t, r, 2*time.Millisecond, time.Hour, time.Hour)

	r.wait(t, 5)
}

func TestDriverRepositoryRefreshWaitsTheIntervalAfterASuccess(t *testing.T) {
	r := newRefreshCalls(0)
	runRefreshForTest(t, r, time.Hour, time.Millisecond, time.Millisecond)

	r.wait(t, 1)
	r.none(t, 100*time.Millisecond)
}
