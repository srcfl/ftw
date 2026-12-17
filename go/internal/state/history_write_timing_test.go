package state

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestHistoryWriteTimingSeparatesRepeatedStepMaximumFromTotal(t *testing.T) {
	timing := newHistoryWriteTiming("other")
	timing.add("read_bucket", 2*time.Millisecond)
	timing.add("read_bucket", 7*time.Millisecond)
	err := timing.failure(context.Canceled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("timing lost cancellation: %v", err)
	}
	for _, want := range []string{"read_bucket_ms=9", "read_bucket_max_ms=7", "read_bucket_steps=2"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("repeated step timing missing %q: %v", want, err)
		}
	}
}
