package loadpoint

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
)

// surplusTestConfig returns a loadpoint config typical for the
// surplus_only tests: 3Φ-eligible steps at 4140 W and 6900 W (Easee 6 A
// and 10 A on three phases at 230 V), 1Φ-eligible at 1380 W (6 A on one
// phase). Three phases start at 6 A each, so {1380} is 1Φ-only and
// {4140, 6900} are 3Φ-eligible.
func surplusTestConfig() Config {
	return Config{
		ID:            "lp1",
		MinChargeW:    1380,
		MaxChargeW:    11040,
		AllowedStepsW: []float64{0, 1380, 4140, 6900},
		PhaseSplitW:   3680,
		SurplusOnly:   true,
	}
}

// TestSurplusCmd_PauseResumeHysteresis verifies that the rolling-average
// pause/resume hysteresis matches the operator-stated intent: pause when
// avg drops below the 3Φ minimum, and don't resume until avg has climbed
// back to (3Φ-min + surplusResumeMarginW). Without the margin the
// loadpoint cycles the contactor every couple of ticks at the boundary.
func TestSurplusCmd_PauseResumeHysteresis(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()

	// Drive surplusW via a closure variable so each tick can set its
	// own reading. The window holds 4 ticks, so we need 4 below-min
	// readings before the avg flips to "paused".
	var surplus float64
	c.SetSiteSurplusForEV(func() (float64, bool) { return surplus, true })

	// Anchor `now` well into the future so the pause-hold check always
	// passes by the time we ask for resume — surplusMinPauseHold is
	// 35 s, so we'll advance the clock by 60 s before checking resume.
	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)

	// Four ticks below the 4140 W minimum drag the avg below it →
	// pause. Sample = 3000 W < 4140 W. Each tick first records the
	// sample (avg recomputes), then evaluates pause. The first three
	// ticks may still see a stale avg from initial buffer fill, so we
	// only assert on the fourth.
	surplus = 3000
	var got float64
	for i := 0; i < 4; i++ {
		got = c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
	}
	if got != 0 {
		t.Fatalf("after 4 below-min ticks expected paused (got=%v)", got)
	}
	if !c.surplusPausedFor(cfg.ID) {
		t.Fatalf("expected paused state recorded for %s", cfg.ID)
	}

	// Surplus recovers to exactly the 3Φ-min: avg climbs but stays
	// strictly below (min + margin). After the pause-hold elapses we
	// must STILL be paused — the margin is the whole point.
	now = now.Add(60 * time.Second) // past surplusMinPauseHold (35s)
	surplus = 4140                  // exactly minStep3, no margin
	for i := 0; i < 4; i++ {
		got = c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
		now = now.Add(5 * time.Second)
	}
	if got != 0 {
		t.Fatalf("at minStep3 with no margin expected still paused (got=%v)", got)
	}

	// Surplus crosses minStep3 + margin (4340 W): resume should fire
	// once avg passes the threshold. Same window of 4 samples to push
	// avg over the line.
	surplus = 5000
	resumed := false
	for i := 0; i < 4; i++ {
		got = c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
		now = now.Add(5 * time.Second)
		if got > 0 {
			resumed = true
			break
		}
	}
	if !resumed {
		t.Fatalf("expected resume after avg ≥ minStep3+margin, last cmd=%v", got)
	}
}

// TestSurplusCmd_UpStepGatedOnAverage is the anti-flap regression
// (operator report 2026-05-30). The surplus_only setpoint magnitude must
// only step UP when the rolling average sustains the higher step — a single-
// tick instant-surplus spike (the home battery briefly backing off, a cloud
// edge) must NOT ratchet the EV up a step it can't hold. Down-steps stay
// instant so the no-import promise is preserved. Without the gate the EV
// jumps steps every tick and the load swing whipsaws the home battery's PI
// into windup, starving its planned discharge.
func TestSurplusCmd_UpStepGatedOnAverage(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig() // steps {0, 1380, 4140, 6900}
	now := time.Date(2026, 5, 30, 12, 0, 0, 0, time.UTC)
	// Force the 1Φ day-lock so pickSurplusSteps returns the full step set
	// every tick (otherwise the forecast-driven phase logic would vary it).
	c.phaseLocked1P = map[string]bool{cfg.ID: true}
	c.phaseLockedAt = map[string]time.Time{cfg.ID: now}

	var surplus float64
	c.SetSiteSurplusForEV(func() (float64, bool) { return surplus, true })
	step := func(s float64) float64 {
		surplus = s
		got := c.computeSurplusCmd(now, cfg, 11040, c.pickSurplusSteps(now, cfg))
		now = now.Add(5 * time.Second)
		return got
	}

	// Settle on a sustained 2000 W surplus → snaps to the 1380 W step.
	var settled float64
	for i := 0; i < 5; i++ {
		settled = step(2000)
	}
	if settled <= 0 {
		t.Fatalf("expected a positive settled step, got %v", settled)
	}

	// A SINGLE-tick spike to 5000 W must not ratchet the EV up — the 4-tick
	// rolling average has barely moved, so the higher step isn't sustained.
	spike := step(5000)
	if spike > settled {
		t.Errorf("one-tick surplus spike ratcheted EV up: settled=%v spike=%v "+
			"(up-step must be gated on the rolling average)", settled, spike)
	}

	// Now SUSTAIN 5000 W: once the average clears the higher step, the EV
	// ramps up.
	var sustained float64
	for i := 0; i < 5; i++ {
		sustained = step(5000)
	}
	if sustained <= settled {
		t.Errorf("sustained surplus rise did not step EV up: settled=%v sustained=%v",
			settled, sustained)
	}

	// Down-steps are immediate (no-import promise): drop the surplus and the
	// EV sheds to a lower step on the very next tick, no avg gating.
	down := step(2000)
	if down >= sustained {
		t.Errorf("down-step was not immediate: sustained=%v down=%v "+
			"(down must track instant surplus)", sustained, down)
	}
}

// TestSurplusCmd_MinPauseHold verifies that even with the rolling avg
// instantly above the resume threshold, the loadpoint stays paused for
// at least surplusMinPauseHold after a pause edge. Without this guard
// Easee's contactor would flap on a 1-tick PV transient.
func TestSurplusCmd_MinPauseHold(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()

	var surplus float64
	c.SetSiteSurplusForEV(func() (float64, bool) { return surplus, true })

	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)

	// Force pause via 4 below-min ticks.
	surplus = 1000
	for i := 0; i < 4; i++ {
		c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
	}
	if !c.surplusPausedFor(cfg.ID) {
		t.Fatalf("setup: expected paused")
	}

	// 10 s later (well under the 35 s hold) — surplus is huge, avg
	// will be massive, but the hold should keep us paused.
	now = now.Add(10 * time.Second)
	surplus = 9000
	for i := 0; i < 4; i++ {
		got := c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
		if got != 0 {
			t.Fatalf("within %v of pause edge expected still paused, got=%v",
				surplusMinPauseHold, got)
		}
	}

	// 40 s after the pause edge — past the hold. Now resume should
	// fire on the first tick whose avg crosses the threshold.
	now = now.Add(35 * time.Second)
	resumed := false
	for i := 0; i < 4; i++ {
		got := c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
		now = now.Add(5 * time.Second)
		if got > 0 {
			resumed = true
			break
		}
	}
	if !resumed {
		t.Fatalf("after surplusMinPauseHold and high surplus expected resume")
	}
}

// A run shorter than surplusShortRun doubles the pause after it, up to
// surplusMaxPauseHold; a run that lasts resets it. The stop is never late.
func TestSurplusCmd_ShortRunsLengthenThePause(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()
	var surplus float64
	c.SetSiteSurplusForEV(func() (float64, bool) { return surplus, true })
	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)
	tick := func() float64 {
		got := c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
		now = now.Add(5 * time.Second)
		return got
	}
	// pauseFor drops the surplus, checks the stop comes within the window,
	// and returns how long the pause holds under a large surplus.
	pauseFor := func() time.Duration {
		t.Helper()
		surplus = 1000
		stopped := false
		for i := 0; i < surplusWindowSize; i++ {
			if tick() == 0 {
				stopped = true
				break
			}
		}
		if !stopped {
			t.Fatalf("no stop within the surplus window")
		}
		start := now.Add(-5 * time.Second)
		surplus = 9000
		for i := 0; i < 200; i++ {
			if tick() > 0 {
				return now.Add(-5 * time.Second).Sub(start)
			}
		}
		t.Fatalf("no restart")
		return 0
	}
	runFor := func(d time.Duration) {
		for end := now.Add(d); now.Before(end); {
			if tick() == 0 {
				t.Fatalf("stopped while the surplus held")
			}
		}
	}
	surplus = 9000
	runFor(time.Minute)
	if got := pauseFor(); got < surplusMinPauseHold || got > surplusMinPauseHold+10*time.Second {
		t.Fatalf("first pause held %v, want about %v", got, surplusMinPauseHold)
	}
	want := []time.Duration{70 * time.Second, 140 * time.Second, 280 * time.Second, surplusMaxPauseHold, surplusMaxPauseHold}
	for i, w := range want {
		runFor(30 * time.Second)
		if got := pauseFor(); got < w || got > w+10*time.Second {
			t.Fatalf("pause %d after a short run held %v, want about %v", i+2, got, w)
		}
	}
	runFor(surplusShortRun)
	if got := pauseFor(); got > surplusMinPauseHold+10*time.Second {
		t.Fatalf("pause after a long run held %v, want about %v", got, surplusMinPauseHold)
	}
}

// TestSurplusCmd_StepSnap verifies the magnitude side: the setpoint is
// the lower of (planner wantW, instant surplus) snapped to a 3Φ-eligible
// AllowedStepsW entry. Crucially, instant — not avg — drives magnitude;
// without that, a slow PV drop leaks into grid import (the user-stated
// rationale in computeSurplusCmd).
func TestSurplusCmd_StepSnap(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()

	var surplus float64
	c.SetSiteSurplusForEV(func() (float64, bool) { return surplus, true })

	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)

	// Plenty of surplus, planner wants 6900 W (the top step).
	// Output should snap to 6900 W exactly.
	surplus = 8000
	for i := 0; i < 4; i++ {
		// prime the rolling window so the pause hysteresis stays open
		c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
	}
	if got := c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg)); got != 6900 {
		t.Fatalf("with 8000 W surplus + 6900 W wantW expected snap to 6900, got=%v", got)
	}

	// Surplus drops mid-charge to ~5500 W (between the 4140 and 6900
	// steps). Planner still wants 6900. We expect a snap DOWN to 4140
	// — the next step at-or-below `min(wantW, instant)`. Anything
	// higher would leak grid import.
	surplus = 5500
	for i := 0; i < 4; i++ {
		c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg))
	}
	if got := c.computeSurplusCmd(now, cfg, 6900, c.pickSurplusSteps(now, cfg)); got != 4140 {
		t.Fatalf("with 5500 W surplus expected snap down to 4140, got=%v", got)
	}
}

// TestSurplusCmd_NeverRoundsAboveTheSurplus: between two steps the order is
// the lower one, also when the higher is nearer, unless the home battery takes
// enough solar power to cover the gap. Some changes wait. A surplus a little
// under the running step ends it after four readings, or a late reading swings
// the order. A raise needs four readings clear of the higher step. One reading
// under the lowest step does not stop the car, since a stop opens the
// contactor: the average does.
func TestSurplusCmd_NeverRoundsAboveTheSurplus(t *testing.T) {
	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		wantW, soakW   float64
		steadyW, thenW float64 // five readings of the first, then
		readings       int     // this many of the second
		want           float64
	}{
		{name: "nearer the higher step", wantW: 11040, steadyW: 5600, want: 4140},
		{name: "just above the lowest step", wantW: 11040, steadyW: 4200, want: 4140},
		{name: "just under a step", wantW: 11040, steadyW: 6890, want: 4140},
		{name: "float error under a step", wantW: 11040, steadyW: 6900 - 1e-6, want: 6900},
		{name: "at a step", wantW: 11040, steadyW: 6900, want: 6900},
		{name: "the battery takes enough for the higher step", wantW: 11040, steadyW: 6100, soakW: 900, want: 6900},
		{name: "the battery takes too little for it", wantW: 11040, steadyW: 6100, soakW: 700, want: 4140},
		{name: "the plan wants less", wantW: 4140, steadyW: 8000, want: 4140},
		{name: "one reading a little under the running step", wantW: 11040, steadyW: 8000, thenW: 6000, readings: 1, want: 6900},
		{name: "four readings a little under it", wantW: 11040, steadyW: 8000, thenW: 6000, readings: 4, want: 4140},
		{name: "one reading far under it", wantW: 11040, steadyW: 8000, thenW: 5000, readings: 1, want: 4140},
		{name: "one reading above a step the average is under", wantW: 11040, steadyW: 5600, thenW: 8000, readings: 1, want: 4140},
		{name: "too little above the higher step", wantW: 11040, steadyW: 5600, thenW: 7050, readings: 4, want: 4140},
		{name: "enough above it for three readings", wantW: 11040, steadyW: 5600, thenW: 7150, readings: 3, want: 4140},
		{name: "enough above it for four readings", wantW: 11040, steadyW: 5600, thenW: 7150, readings: 4, want: 6900},
		{name: "one reading under the lowest step", wantW: 11040, steadyW: 6000, thenW: 3000, readings: 1, want: 4140},
		{name: "the average under the lowest step", wantW: 11040, steadyW: 6000, thenW: 3000, readings: 3, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewController(NewManager(), nil, nil, nil)
			cfg := surplusTestConfig()
			surplus, got := tc.steadyW, 0.0
			c.SetSiteSurplusForEV(func() (float64, bool) { return surplus, true })
			c.SetBatterySoakForEV(func() float64 { return tc.soakW })
			for i := range 5 + tc.readings {
				if i == 5 {
					surplus = tc.thenW
				}
				got = c.computeSurplusCmd(now, cfg, tc.wantW, c.pickSurplusSteps(now, cfg))
			}
			if got != tc.want {
				t.Fatalf("order %.0f W, want %.0f W", got, tc.want)
			}
		})
	}
}

// TestSurplusCmd_HoldsAStepWhenTheSurplusHoversAtIt: a surplus that moves
// around a step must not swing the order between that step and the one below.
// Each swing is a 2.8 kW load change the home battery has to follow.
func TestSurplusCmd_HoldsAStepWhenTheSurplusHoversAtIt(t *testing.T) {
	for _, tc := range []struct {
		centreW, noiseW float64
		maxChanges      int // in 20 minutes of readings 2 s apart
	}{
		{6900, 150, 2},
		{6900, 400, 8},
		{7000, 400, 12},
		{7300, 400, 1},
	} {
		t.Run(fmt.Sprintf("%.0f W, %.0f W either way", tc.centreW, tc.noiseW), func(t *testing.T) {
			now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)
			c := NewController(NewManager(), nil, nil, nil)
			cfg := surplusTestConfig()
			var surplus float64
			c.SetSiteSurplusForEV(func() (float64, bool) { return surplus, true })
			noise := rand.New(rand.NewPCG(1, 1))
			prev, changes := 0.0, 0
			for range 600 {
				now = now.Add(2 * time.Second)
				surplus = tc.centreW + (noise.Float64()*2-1)*tc.noiseW
				got := c.computeSurplusCmd(now, cfg, 11040, c.pickSurplusSteps(now, cfg))
				if got != prev {
					changes++
				}
				prev = got
			}
			if changes > tc.maxChanges {
				t.Fatalf("the order changed %d times, want at most %d", changes, tc.maxChanges)
			}
		})
	}
}

// TestSurplusCmd_NoReader_ReturnsWantW verifies the test-path fallback:
// when no live surplus reader is wired, computeSurplusCmd returns wantW
// untouched. This is what unit tests of unrelated controller paths rely
// on so they don't have to mock a surplus source.
func TestSurplusCmd_NoReader_ReturnsWantW(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()
	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)
	if got := c.computeSurplusCmd(now, cfg, 4140, c.pickSurplusSteps(now, cfg)); got != 4140 {
		t.Fatalf("no-reader fallback should pass wantW through, got=%v", got)
	}
}

// TestSurplusCmd_StaleReader_Returns0 verifies the conservative fail-
// closed behaviour: if the live surplus reader returns ok=false (stale
// telemetry / no recent sample), we pause immediately rather than risk
// grid import on a guess.
func TestSurplusCmd_StaleReader_Returns0(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()
	c.SetSiteSurplusForEV(func() (float64, bool) { return 0, false })
	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)
	if got := c.computeSurplusCmd(now, cfg, 4140, c.pickSurplusSteps(now, cfg)); got != 0 {
		t.Fatalf("stale reader expected pause-to-0, got=%v", got)
	}
}

// TestPickSurplusSteps_PhaseLockAndDayRollover verifies the 1Φ phase
// lock + the day-rollover unlock that uses the new tick-time argument.
// The lock is sticky: once the day's peak forecast can't sustain a 3Φ
// minimum we drop to the full 1Φ-eligible step set and stay there for
// the day. On the next local-day boundary, if forecast rebounds, we
// unlock. Without `now` plumbed through, the unlock timing wasn't
// testable — that's the point of C6.
func TestPickSurplusSteps_PhaseLockAndDayRollover(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()

	// Day 1 morning: peak forecast is bad (below the 4140 W 3Φ min).
	// pickSurplusSteps should lock 1Φ and return the full step set.
	var peak float64
	c.SetPeakRemainingSurplusW(func() (float64, bool) { return peak, true })
	day1 := time.Date(2026, 5, 3, 9, 0, 0, 0, time.Local)
	peak = 1500 // not enough for 3Φ
	steps := c.pickSurplusSteps(day1, cfg)
	if len(steps) != len(cfg.AllowedStepsW) {
		t.Fatalf("expected fall-back to all allowed steps when peak<minStep3, got=%v", steps)
	}
	if !c.surplusLockedTo1P(cfg.ID) {
		t.Fatalf("expected 1Φ lock after low-peak day")
	}

	// Same day, even if peak briefly recovers, the lock is sticky —
	// re-evaluating must not unlock mid-day (re-upgrade would flap
	// the contactor across the phase-mode boundary on every cloud).
	peak = 9000
	day1Afternoon := day1.Add(6 * time.Hour) // still day 1
	steps = c.pickSurplusSteps(day1Afternoon, cfg)
	if len(steps) != len(cfg.AllowedStepsW) {
		t.Fatalf("lock should be sticky within a day, got=%v", steps)
	}
	if !c.surplusLockedTo1P(cfg.ID) {
		t.Fatalf("expected 1Φ lock to survive same-day peak recovery")
	}

	// Next local day, peak forecast looks good: lock should clear and
	// pickSurplusSteps returns the 3Φ-only set again.
	day2 := day1.Add(24 * time.Hour)
	peak = 9000
	steps = c.pickSurplusSteps(day2, cfg)
	if len(steps) >= len(cfg.AllowedStepsW) {
		t.Fatalf("expected day-rollover unlock to return 3Φ subset, got=%v", steps)
	}
	if c.surplusLockedTo1P(cfg.ID) {
		t.Fatalf("expected 1Φ lock cleared on day-rollover with sufficient forecast")
	}

	// Day 3: bad peak again — re-locks. Confirms the lock isn't a
	// one-shot.
	day3 := day1.Add(48 * time.Hour)
	peak = 1000
	steps = c.pickSurplusSteps(day3, cfg)
	if len(steps) != len(cfg.AllowedStepsW) {
		t.Fatalf("expected re-lock on a second bad day, got=%v", steps)
	}
	if !c.surplusLockedTo1P(cfg.ID) {
		t.Fatalf("expected 1Φ re-lock on a fresh bad-forecast day")
	}
}

// TestPickSurplusSteps_ThreePhaseOnlyNeverLocks1P verifies that a charger
// pinned to "3p" (no single-phase capability — e.g. CTEK Chargestorm) never
// gets the 1Φ-eligible step set and never commits the day-long 1Φ lock, even
// when the day's peak forecast can't sustain a 3Φ minimum. Such a charger must
// simply pause below the 3Φ floor instead of being handed a 1380 W offer it
// can only answer by writing 0 A.
func TestPickSurplusSteps_ThreePhaseOnlyNeverLocks1P(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()
	cfg.PhaseMode = "3p"

	steps3 := surplus3PhaseSteps(cfg, SiteFuse{})

	// Forecast is bad — an "auto" loadpoint would lock 1Φ here.
	c.SetPeakRemainingSurplusW(func() (float64, bool) { return 1000, true })
	c.SetNearTermPeakSurplusW(func(time.Duration) (float64, bool) { return 1000, true })
	day1 := time.Date(2026, 5, 3, 9, 0, 0, 0, time.Local)

	got := c.pickSurplusSteps(day1, cfg)
	if len(got) != len(steps3) {
		t.Fatalf("3p charger must keep the 3Φ-only step set on a bad-forecast day, got=%v want len %d", got, len(steps3))
	}
	if c.surplusLockedTo1P(cfg.ID) {
		t.Fatalf("3p charger must never set the 1Φ day-lock")
	}

	// A stale lock from a prior "auto" config must be cleared the moment
	// the loadpoint is evaluated as "3p".
	c.phaseLocked1P = map[string]bool{cfg.ID: true}
	c.phaseLockedAt = map[string]time.Time{cfg.ID: day1}
	got = c.pickSurplusSteps(day1.Add(time.Minute), cfg)
	if len(got) != len(steps3) {
		t.Fatalf("3p charger must return 3Φ-only steps even with a stale lock, got=%v", got)
	}
	if c.surplusLockedTo1P(cfg.ID) {
		t.Fatalf("stale 1Φ lock must be cleared for a 3p charger")
	}
}

// surplusPausedFor is a test-only accessor for the per-loadpoint paused
// flag. Avoids exporting getSurplusPause from production code.
func (c *Controller) surplusPausedFor(id string) bool {
	paused, _ := c.getSurplusPause(id)
	return paused
}

// TestPickSurplusSteps_NearTermDwell verifies the 30-min minimum-dwell
// on the near-term 1Φ↔3Φ gate. The fix is operator-stated: at most one
// switch per phaseSwitchMinHold so a forecast peak hovering around the
// 4140 W threshold doesn't flap the Easee contactor every couple of
// minutes (the symptom from the May 2026 borderline-PV trace).
func TestPickSurplusSteps_NearTermDwell(t *testing.T) {
	c := NewController(NewManager(), nil, nil, nil)
	cfg := surplusTestConfig()

	// Day peak always comfortable (above 3Φ min) so we exercise the
	// near-term gate, not the day-long lock.
	c.SetPeakRemainingSurplusW(func() (float64, bool) { return 9000, true })

	var nearPeak float64
	c.SetNearTermPeakSurplusW(func(window time.Duration) (float64, bool) {
		return nearPeak, true
	})

	day1 := time.Date(2026, 5, 3, 9, 0, 0, 0, time.Local)
	steps3 := surplus3PhaseSteps(cfg, SiteFuse{})
	minStep3 := smallestNonZero(steps3)

	// First call — near-term forecast comfortably above minStep3 → 3Φ-only.
	nearPeak = minStep3 + 1000
	if got := c.pickSurplusSteps(day1, cfg); len(got) != len(steps3) {
		t.Fatalf("expected 3Φ-only on first call with sufficient near-term peak, got %d steps", len(got))
	}

	// Two seconds later, forecast dips below threshold. Dwell must
	// hold the prior 3Φ decision — no flap-down.
	nearPeak = minStep3 - 500
	if got := c.pickSurplusSteps(day1.Add(2*time.Second), cfg); len(got) != len(steps3) {
		t.Fatalf("dwell must hold 3Φ within phaseSwitchMinHold even when near-term peak dips, got %d steps", len(got))
	}

	// 29 min later — still inside dwell window — same 3Φ verdict held.
	if got := c.pickSurplusSteps(day1.Add(29*time.Minute), cfg); len(got) != len(steps3) {
		t.Fatalf("dwell must hold 3Φ until phaseSwitchMinHold elapses, got %d steps", len(got))
	}

	// Past the dwell with low forecast — switch DOWN to 1Φ-allowed.
	afterDwell := day1.Add(phaseSwitchMinHold + time.Second)
	if got := c.pickSurplusSteps(afterDwell, cfg); len(got) != len(cfg.AllowedStepsW) {
		t.Fatalf("expected 1Φ-allowed after dwell elapses with low near-term peak, got %d steps", len(got))
	}

	// Two seconds later, forecast recovers ABOVE minStep3. Dwell now
	// guards the 1Φ→3Φ direction too — must NOT flap back up.
	nearPeak = minStep3 + 1000
	if got := c.pickSurplusSteps(afterDwell.Add(2*time.Second), cfg); len(got) != len(cfg.AllowedStepsW) {
		t.Fatalf("dwell must hold 1Φ-allowed within phaseSwitchMinHold even on forecast recovery, got %d steps", len(got))
	}

	// Past the second dwell window — switch UP allowed again.
	afterSecondDwell := afterDwell.Add(phaseSwitchMinHold + time.Second)
	if got := c.pickSurplusSteps(afterSecondDwell, cfg); len(got) != len(steps3) {
		t.Fatalf("expected 3Φ-only after second dwell elapses with high near-term peak, got %d steps", len(got))
	}

	// Day rollover with high forecast clears the selection so a fresh
	// morning gets a fresh verdict, not a stale-from-yesterday state.
	day2 := day1.Add(24 * time.Hour)
	nearPeak = minStep3 + 1000
	if got := c.pickSurplusSteps(day2, cfg); len(got) != len(steps3) {
		t.Fatalf("expected 3Φ-only on day 2 with sufficient forecast, got %d steps", len(got))
	}
}
