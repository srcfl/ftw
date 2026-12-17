package main

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

func TestHistoryMaintenanceReturnsSoonToABacklog(t *testing.T) {
	for last, want := range map[string]time.Duration{
		"pending": time.Minute, "complete": time.Hour, "failed": time.Hour, "paused": time.Hour,
	} {
		if got := historyMaintenanceWait(state.HistoryMaintenanceStatus{State: last}); got != want {
			t.Errorf("after %q: %v, want %v", last, got, want)
		}
	}
}
