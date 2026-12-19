package main

import (
	"context"
	"time"
)

// backupStopWait is how long a stop of Core waits for a scheduled backup to
// give up. One that takes longer is recorded as a try that failed.
const backupStopWait = 10 * time.Second

// startBackupSchedule runs the backup schedule until ctx ends or the returned
// stop is called. stop cancels a running backup and waits for the schedule
// to return, so a stop on purpose clears the record of a backup in progress
// while state.db is still open. Without the wait, the next start counted an
// owner's restart as a failed backup and waited 12 h to try again.
func startBackupSchedule(ctx context.Context, run func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(backupStopWait):
		}
	}
}
