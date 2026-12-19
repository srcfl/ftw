package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A stop of Core lets the schedule record that its backup stopped on purpose
// before state.db closes.
func TestStopWaitsForTheBackupScheduleToEnd(t *testing.T) {
	var ended atomic.Bool
	stop := startBackupSchedule(t.Context(), func(ctx context.Context) {
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond) // the schedule saves its record
		ended.Store(true)
	})
	stop()
	if !ended.Load() {
		t.Fatal("stop returned before the backup schedule ended")
	}
}
