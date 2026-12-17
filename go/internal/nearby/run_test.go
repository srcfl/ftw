package nearby

import (
	"context"
	"testing"
	"time"
)

// A first setup holds the computer back from the phone's first word until
// the phone has been away for SetupQuiet, through the box getting its owner,
// and never for longer than SetupMost. A box that has its owner already
// holds nothing back.
func TestASetupIsUnderWayFromThePhonesFirstWordUntilItHasBeenAway(t *testing.T) {
	start := time.Date(2026, 12, 15, 21, 50, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return start.Add(d) }
	var s setup
	if s.underWay(at(0), true, time.Time{}) {
		t.Fatal("a setup with no phone")
	}
	// A phone at a new box, which gets its owner 40 s later.
	if !s.underWay(at(10*time.Second), true, at(8*time.Second)) {
		t.Fatal("no setup with a phone at a new box")
	}
	if !s.underWay(at(60*time.Second), false, at(45*time.Second)) {
		t.Fatal("the setup ended when the box got its owner")
	}
	// The phone left at 45 s: the setup ends SetupQuiet after.
	if !s.underWay(at(45*time.Second+SetupQuiet-time.Second), false, at(45*time.Second)) {
		t.Fatal("the setup ended early")
	}
	if s.underWay(at(45*time.Second+SetupQuiet), false, at(45*time.Second)) {
		t.Fatal("the setup did not end")
	}
	// The owner's phone comes back to the box later: nothing is held.
	if s.underWay(at(time.Hour), false, at(time.Hour-time.Second)) {
		t.Fatal("a box with an owner held the computer back")
	}
	// A phone that never leaves a new box holds for SetupMost, then no
	// more until it has been away.
	var long setup
	if !long.underWay(at(0), true, at(0)) {
		t.Fatal("no setup")
	}
	if !long.underWay(at(SetupMost-time.Second), true, at(SetupMost-2*time.Second)) {
		t.Fatal("the long setup ended early")
	}
	if long.underWay(at(SetupMost), true, at(SetupMost-time.Second)) || long.underWay(at(SetupMost+time.Minute), true, at(SetupMost+time.Minute)) {
		t.Fatal("a phone that never leaves holds the computer back for ever")
	}
	if long.underWay(at(2*SetupMost), true, at(2*SetupMost-SetupQuiet)) {
		t.Fatal("held with the phone away")
	}
	if !long.underWay(at(2*SetupMost+time.Minute), true, at(2*SetupMost+time.Minute)) {
		t.Fatal("no new setup after the phone had been away")
	}
}

// The watch tells of the beginning and the end, and lets go when it stops.
func TestTheWatchTellsWhenASetupBeginsAndLetsGoWhenItStops(t *testing.T) {
	box := newFakeBox(t, "FTW-A1B2C3")
	desk := NewDesk(box, quiet())
	told := make(chan bool, 4)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { watchSetup(ctx, box, desk, func(on bool) { told <- on }, 5*time.Millisecond); close(done) }()
	select {
	case on := <-told:
		t.Fatalf("told %v with no phone", on)
	case <-time.After(40 * time.Millisecond):
	}
	desk.Seen()
	select {
	case on := <-told:
		if !on {
			t.Fatal("told the setup was over as it began")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("never told of the setup")
	}
	cancel()
	select {
	case on := <-told:
		if on {
			t.Fatal("told of a setup as the watch stopped")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the watch stopped holding")
	}
	<-done
}
