package thermaltwin

import (
	"math"
	"strings"
	"testing"
	"time"
)

// A floor that answers half an hour late, then gives heat back to the slab:
// what the candidate is for.
func lateFloor(windows int, observe func(Sample)) {
	temp, hist := 24.0, make([]float64, 8)
	for i := 0; i < windows; i++ {
		p := 0.0
		if (i/5)%2 == 0 { // on and off for two and a half hours
			p = 0.6 + 0.3*float64(i%3)
		}
		rate := func(tIn float64) float64 {
			return 0.4*(21-tIn) + 0.3*p + 1.2*hist[0] - 0.2*hist[1] - 0.2*hist[2] - 0.1*hist[4] + 0.3
		}
		start := temp
		temp += windowH * rate(temp)
		observe(Sample{TInStartC: start, TInEndC: temp, TOutC: 21, PowerKW: p, Contiguous: i > 0})
		hist = append([]float64{p}, hist[:7]...)
	}
}

func feedBoth(twin *Twin, lag *Lagged) func(Sample) {
	return func(s Sample) {
		if twin.Observe(s) {
			lag.Observe(s, twin.lastErrK, twin.lastJudged)
		} else {
			lag.Break()
		}
	}
}

func TestLaggedBeatsTheTwinOnALateFloor(t *testing.T) {
	twin, lag := NewFor("z/room"), NewLagged("z/room")
	lateFloor(400, feedBoth(twin, lag))
	if lag.All.Evaluations < 300 {
		t.Fatalf("evaluations = %d", lag.All.Evaluations)
	}
	if lag.All.MAEK > 0.5*lag.All.TwinMAEK {
		t.Errorf("candidate MAE %.3f, twin %.3f: the delay was not learned", lag.All.MAEK, lag.All.TwinMAEK)
	}
}

func TestLaggedScoresAStretchAfterHeatWentOff(t *testing.T) {
	lag := NewLagged("z/room")
	temp := 25.0
	for i := 0; i < 24; i++ {
		p := 0.6
		if i >= 12 {
			p = 0
		}
		next := temp
		if p == 0 {
			next -= 0.2
		}
		lag.Observe(Sample{TInStartC: temp, TInEndC: next, TOutC: 21, PowerKW: p, Contiguous: i > 0}, 0.4, i >= 5)
		temp = next
	}
	// Stretches starting at windows 12, 13 and 14 had a mean of 0.6, 0.4 and
	// 0.2 kW over the three windows before; from window 15 it was zero.
	if got := lag.AfterOff.Evaluations; got != 3 {
		t.Errorf("after-off evaluations = %d, want 3", got)
	}
	if math.Abs(lag.AfterOff.TwinBiasK-0.4) > 1e-9 {
		t.Errorf("twin bias = %v, want the sign kept", lag.AfterOff.TwinBiasK)
	}
}

// A gap leaves the heat of the hours before unknown: nothing is learned or
// judged until it is known again.
func TestLaggedWaitsAfterAGap(t *testing.T) {
	twin, lag := NewFor("z/room"), NewLagged("z/room")
	lateFloor(60, feedBoth(twin, lag))
	samples, evals := lag.Samples, lag.All.Evaluations
	s := Sample{TInStartC: 24, TInEndC: 24, TOutC: 21, PowerKW: 0.5}
	for i := 0; i < lagWindows; i++ {
		s.Contiguous = i > 0
		feedBoth(twin, lag)(s)
	}
	if lag.Samples != samples || lag.All.Evaluations != evals {
		t.Errorf("learned across a gap: samples %d→%d, evaluations %d→%d", samples, lag.Samples, evals, lag.All.Evaluations)
	}
	s.Contiguous = true
	feedBoth(twin, lag)(s)
	if lag.Samples != samples+1 {
		t.Errorf("samples = %d, want %d once the history is whole", lag.Samples, samples+1)
	}
}

// The candidate must not touch the twin: the same readings give the same
// twin whether or not stored candidate state exists, and its own state
// survives a restart under its own key.
func TestServiceKeepsTheCandidateApart(t *testing.T) {
	tele, store := fakeTele{}, fakeStore{}
	s := newTestService(tele, store, livingRoom)
	h := &house{a: 1.0 / 40, b: 1.0 / 15, c: 0.05, tIn: 20}
	run(s, t0, 8*30+1, func(now time.Time) {
		h.step(0, 2, 1.0/60)
		tele["wiser/room_temp_c"] = metric{h.tIn, now}
		tele["heishamon/hp_power_w"] = metric{2000, now}
	})
	z := zoneStatus(t, s, livingRoom.Key)
	if z.Samples != 8 || z.Candidate.Samples != 2 {
		t.Fatalf("samples = %d, candidate = %d, want 8 and 2", z.Samples, z.Candidate.Samples)
	}
	if strings.HasPrefix(laggedKeyRoot, stateKeyRoot) {
		t.Error("the candidate's key would be swept as a twin")
	}
	restored := newTestService(fakeTele{}, store, livingRoom)
	if got := zoneStatus(t, restored, livingRoom.Key).Candidate.Samples; got != 2 {
		t.Errorf("restored candidate samples = %d, want 2", got)
	}
	store[laggedKeyRoot+livingRoom.Key] = "broken"
	again := newTestService(fakeTele{}, store, livingRoom)
	if got := zoneStatus(t, again, livingRoom.Key); got.Samples != 8 || got.Candidate.Samples != 0 {
		t.Errorf("twin %d, candidate %d: a broken candidate must cost only itself", got.Samples, got.Candidate.Samples)
	}
	newTestService(fakeTele{}, store)
	for key := range store {
		t.Errorf("%s left behind by a zone no longer declared", key)
	}
}
