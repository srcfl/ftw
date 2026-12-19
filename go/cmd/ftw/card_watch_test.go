package main

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

// The owner hears once that the card refuses writes, after it has for a while,
// and again only after it worked in between.
func TestTheOwnerHearsOnceOfAFailingCard(t *testing.T) {
	var c cardWatch
	start := time.Now()
	failing := state.HistoryWriterStatus{LastError: "disk I/O error (4618)", FailingSinceMS: start.UnixMilli()}
	for at, want := range []bool{false, false, false, false, true, false, false} {
		if got := c.check(start.Add(time.Duration(at)*30*time.Second), failing); got != want {
			t.Fatalf("after %d s: told %v, want %v", at*30, got, want)
		}
	}
	if c.check(start.Add(time.Hour), state.HistoryWriterStatus{}) {
		t.Fatal("told of a card that works")
	}
	again := state.HistoryWriterStatus{LastError: "disk I/O error (4618)", FailingSinceMS: start.Add(2 * time.Hour).UnixMilli()}
	if !c.check(start.Add(2*time.Hour+cardFaultNotice), again) {
		t.Fatal("a second fault is not told")
	}
}
