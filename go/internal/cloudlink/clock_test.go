package cloudlink

import (
	"crypto/ecdsa"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/protocol"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// The box's clock agrees with the service's when it is within 16 s of it,
// with half the round trip counted as error.
func TestClockAgreesWithinTheBoundAndCountsTheRoundTrip(t *testing.T) {
	sent := time.Now()
	for _, c := range []struct {
		name  string
		rtt   time.Duration
		ahead time.Duration // how far the box's clock runs ahead of the service's
		want  bool
	}{
		{"same time", 40 * time.Millisecond, 0, true},
		{"15 s ahead", 40 * time.Millisecond, 15 * time.Second, true},
		{"15 s behind", 40 * time.Millisecond, -15 * time.Second, true},
		{"17 s ahead", 40 * time.Millisecond, 17 * time.Second, false},
		{"17 s behind", 40 * time.Millisecond, -17 * time.Second, false},
		{"10 s off over a 14 s round trip", 14 * time.Second, 10 * time.Second, false},
		{"a day behind, as a restored clock", time.Second, -24 * time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			recv := sent.Add(c.rtt)
			// The service reads its clock halfway through the round trip.
			service := recv.Round(0).Add(-c.rtt / 2).Add(-c.ahead)
			got, off := clockAgrees(service.UnixMilli(), sent, recv)
			if got != c.want {
				t.Fatalf("agrees %v at %v off, want %v", got, off, c.want)
			}
			if d := magnitude(off - c.ahead); d > time.Millisecond {
				t.Fatalf("offset %v, want %v", off, c.ahead)
			}
		})
	}
	if ok, _ := clockAgrees(0, sent, sent.Add(time.Millisecond)); ok {
		t.Fatal("a hello_ok without a time confirmed the clock")
	}
	if ok, _ := clockAgrees(sent.UnixMilli(), sent, sent.Add(-time.Millisecond)); ok {
		t.Fatal("an answer before the question confirmed the clock")
	}
}

// After a check the clock stays trusted while it moves with the monotonic
// clock. Drift and the small steps of a host that keeps time by stepping
// pass; a step back to 1970 or a day away does not.
func TestClockHeldAllowsDriftAndCatchesASteppedClock(t *testing.T) {
	day := 24 * time.Hour
	for _, c := range []struct {
		name       string
		wall, mono time.Duration
		want       bool
	}{
		{"in step", time.Hour, time.Hour, true},
		{"half a second stepped back", time.Hour - 500*time.Millisecond, time.Hour, true},
		{"30 days at 100 ppm", 30*day + 259*time.Second, 30 * day, true},
		{"a day ahead", 2 * day, day, false},
		{"set back to 1970", -time.Duration(time.Now().UnixNano()), time.Hour, false},
		{"17 s within the hour", time.Hour + 17*time.Second, time.Hour, false},
		{"monotonic went back", time.Second, -time.Second, false},
	} {
		if got := clockHeld(c.wall, c.mono); got != c.want {
			t.Errorf("%s: held %v, want %v", c.name, got, c.want)
		}
	}
}

// Each hello_ok checks again: a later failed check, or a service that sends
// no time, ends the trust. A new process begins without one.
func TestEachHelloOKChecksTheClockAgain(t *testing.T) {
	var c clockCheck
	now := time.Now()
	if c.trusted(now) {
		t.Fatal("a clock was trusted before any check")
	}
	sent, recv := now, now.Add(30*time.Millisecond)
	if ok, _ := c.record(recv.Round(0).UnixMilli(), sent, recv); !ok || !c.trusted(recv.Add(30*24*time.Hour)) {
		t.Fatal("a confirmed clock was not trusted a month on")
	}
	if ok, _ := c.record(recv.Round(0).Add(time.Minute).UnixMilli(), sent, recv); ok || c.trusted(recv) {
		t.Fatal("a check that disagreed kept the trust")
	}
	c.record(recv.Round(0).UnixMilli(), sent, recv)
	if ok, _ := c.record(0, sent, recv); ok || c.trusted(recv) {
		t.Fatal("a service that sent no time kept the trust")
	}
}

// ClockSynced, which the agent clock and the energy report read too, is the
// kernel's answer or the process's own check against FTW Cloud.
func TestClockSyncedReadsTheProcessCheck(t *testing.T) {
	now := time.Now()
	t.Cleanup(func() { cloudClock.record(0, now, now) })
	cloudClock.record(now.Round(0).UnixMilli(), now, now)
	if !ClockSynced() {
		t.Fatal("a clock FTW Cloud confirmed was not trusted")
	}
	cloudClock.record(0, now, now)
	if ClockSynced() != kernelSynced() {
		t.Fatal("without a check the kernel did not decide")
	}
}

// A host whose kernel never says NTP has synced, with the right time, has
// its clock confirmed by hello_ok (Fredrik, 28 November 2026): statistics
// start, bodies carry wallMs and hb says ntp. A service that sends no time,
// or one a minute away, leaves the box as it was.
func TestServiceTimeConfirmsAClockTheKernelNeverMarks(t *testing.T) {
	for _, c := range []struct {
		name    string
		nowMs   func() int64
		trusted bool
	}{
		{"confirmed", func() int64 { return time.Now().UnixMilli() }, true},
		{"older service", nil, false},
		{"a minute away", func() int64 { return time.Now().Add(time.Minute).UnixMilli() }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newFakeService(t)
			svc.nowMs = c.nowMs
			check := &clockCheck{}
			h := newHarnessWith(t, svc, []*ecdsa.PublicKey{&svc.key.PublicKey}, nil, func(o *Options) {
				o.clock = check
				o.ClockSynced = func() bool { return check.trusted(time.Now()) }
			})
			if err := h.link.Grant(GrantRequest{Scopes: []string{protocol.ScopeLiveRead}, Policy: cloudwire.CloudTermsPolicy, By: "owner"}); err != nil {
				t.Fatal(err)
			}
			r := h.nextRoster(t)
			if got := r.Grant.StatsSinceMs > 0; got != c.trusted {
				t.Fatalf("statistics start %d, want one: %v", r.Grant.StatsSinceMs, c.trusted)
			}
			if got := r.WallMs != nil; got != c.trusted {
				t.Fatalf("roster wallMs %v, want one: %v", r.WallMs, c.trusted)
			}
			var hb cloudwire.HB
			if err := cloudwire.Unmarshal(svc.waitFor(cloudwire.MsgHB, 4*time.Second).B, &hb); err != nil {
				t.Fatal(err)
			}
			want := cloudwire.ClockNone
			if c.trusted {
				want = cloudwire.ClockNTP
			}
			if hb.Clock != want {
				t.Fatalf("hb clock %q, want %q", hb.Clock, want)
			}
			if st := h.link.Status(); st.StatisticsActive != c.trusted {
				t.Fatalf("statisticsActive %v, want %v", st.StatisticsActive, c.trusted)
			}
		})
	}
}
