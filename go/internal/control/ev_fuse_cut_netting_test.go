package control

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// cutsSince returns the offers below the one before each, from `at` on.
func (s *evMeterSite) cutsSince(at time.Time) []evTimed {
	var out []evTimed
	prev := math.Inf(1)
	for _, o := range s.offers {
		if !o.at.Before(at) && o.w < prev {
			out = append(out, o)
		}
		prev = o.w
	}
	return out
}

// Field matrix, netting rows: Easee Cloud applies a cut after 30-120 s. A
// house step on L1 takes the car from 15 A to 13 A; while that cut travels,
// a kettle adds 3 A on L1. Core cuts once for the step and once for the
// kettle's part. On master the second cut came 20 s after the first, before
// either could show, and the kettle's took the car lower still.
func TestEVFuseSlowChargerCutCoversItsOverage(t *testing.T) {
	for _, tc := range []struct {
		delay    time.Duration
		declared float64
	}{
		{40 * time.Second, 180}, {2 * time.Minute, 180}, {time.Minute, 0},
	} {
		t.Run(fmt.Sprintf("delay_%v/declared_%.0fs", tc.delay, tc.declared), func(t *testing.T) {
			s := fuseHeatSite(t)
			s.chargerDelay, s.chargerMaxAgeS = tc.delay, tc.declared
			s.run(time.Minute)
			stepAt := s.now
			s.addHouseA(6, 0, 0) // L1 26 A
			took, offer := s.firstCut(2 * time.Minute)
			if took < 0 || offer != 8970 {
				t.Fatalf("step cut after %v to %.0f W, want 8,970 W", took, offer)
			}
			s.run(15 * time.Second)
			s.addHouseA(3, 0, 0) // L1 29 A while the cut travels
			s.run(tc.delay + time.Minute)
			cuts := offerWatts(s.cutsSince(stepAt))
			if len(cuts) != 2 || cuts[0] != 8970 || cuts[1] != 6900 {
				t.Fatalf("cuts %v, want 8,970 W for the step and 6,900 W for the kettle", cuts)
			}
			if a := s.phaseA(); s.evW != 6900 || a[0] > 24 {
				t.Fatalf("car %.0f W, L1 %.1f A after both cuts landed", s.evW, a[0])
			}
		})
	}
}

// cutRig feeds EVFuseBudget site readings one second apart and applies its
// cap to the charger's offer, in 1 A steps, as the controller does, or on
// the charger's step table when snap is set.
type cutRig struct {
	t      *testing.T
	store  *telemetry.Store
	state  *State
	now    time.Time
	offerW float64
	phases int                     // the phases the offer lands on
	snap   func(w float64) float64 // nil: whole amps on three phases
	// carPhases is the loadpoint's verdict on the car: 0 unknown, 1 one
	// phase, 3 three phases.
	carPhases int
}

func newCutRig(t *testing.T, offerW, declaredS float64) *cutRig {
	t.Helper()
	store, state, _, _ := evMeterBudgetFixture(t, 0, nil, offerW, "3p")
	r := &cutRig{t: t, store: store, state: state, now: time.Unix(1_792_246_834, 0), offerW: offerW, phases: 3}
	state.clock = func() time.Time { return r.now }
	data, _ := json.Marshal(map[string]any{"power_max_age_s": declaredS})
	store.Update("charger", telemetry.DerEV, 0, nil, data)
	return r
}

// read delivers one reading with phase currents and returns the cap.
func (r *cutRig) read(phaseA [3]float64) float64 {
	r.t.Helper()
	data, _ := json.Marshal(map[string]any{"l1_a": phaseA[0], "l2_a": phaseA[1], "l3_a": phaseA[2]})
	return r.deliver((phaseA[0]+phaseA[1]+phaseA[2])*230, data)
}

// readGrid delivers one reading of total import only.
func (r *cutRig) readGrid(gridW float64) float64 {
	r.t.Helper()
	return r.deliver(gridW, []byte(`{}`))
}

func (r *cutRig) deliver(gridW float64, data []byte) float64 {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	r.store.Update("meter", telemetry.DerMeter, gridW, nil, data)
	r.store.Get("meter", telemetry.DerMeter).UpdatedAt = r.now
	mode := "3p"
	if r.phases == 1 {
		mode = "1p"
	}
	_, _, points, configs := evMeterBudgetFixture(r.t, 0, nil, r.offerW, mode)
	points[0].CommandedPhases, points[0].CarPhases = r.phases, r.carPhases
	capW, _ := EVFuseBudget(r.store, r.state, points, configs, 17250)
	if capW < r.offerW {
		r.offerW = math.Floor(capW/690) * 690
		if r.snap != nil {
			r.offerW = r.snap(capW)
		}
	}
	return capW
}

// A raise on its way adds to the cut. The car draws 10 A while its 14 A
// raise travels, and the house adds 8 A on L1: 26 A on the 25 A working
// limit. Once the heat budget is spent, the cut takes the 1 A the meter
// shows and the 4 A it does not show yet, so L1 ends at 25 A when the raise
// lands. Taking the overage from the raise alone left L1 at 29 A.
func TestEVFuseRaiseOnItsWayAddsToCut(t *testing.T) {
	r := newCutRig(t, 6900, 180)
	for range 300 {
		r.read([3]float64{18, 15, 15}) // 8 A of house on L1, 5 A on the others
	}
	r.offerW = 9660 // the raise to 14 A, sent with room for it
	r.read([3]float64{18, 15, 15})
	var cutAt int
	for i := 1; i <= 150 && r.offerW == 9660; i++ {
		r.read([3]float64{26, 15, 15})
		cutAt = i
	}
	if r.offerW != 6210 {
		t.Fatalf("offer %.0f W after %d s over, want 9,660 W less 1 A measured and 4 A on its way = 6,210 W", r.offerW, cutAt)
	}
	for range 60 {
		if r.read([3]float64{26, 15, 15}); r.offerW != 6210 {
			t.Fatalf("cut again to %.0f W while the first cut travels", r.offerW)
		}
	}
}

// A cut that has not shown once its charger can have applied it covers
// nothing more, and the next reading over the limit cuts again: after the
// declared response time, or after evUnknownSettle when nothing is declared.
func TestEVFuseCutRetriedAfterResponseTime(t *testing.T) {
	for _, tc := range []struct {
		declared float64
		want     time.Duration
	}{
		{30, 30 * time.Second}, {180, 3 * time.Minute}, {0, evUnknownSettle},
	} {
		t.Run(fmt.Sprintf("declared_%.0fs", tc.declared), func(t *testing.T) {
			s := fuseHeatSite(t)
			s.chargerMaxAgeS, s.chargerIgnores = tc.declared, true
			s.run(time.Minute)
			stepAt := s.now
			s.addHouseA(6, 0, 0) // L1 26 A, under 1.25 x 25 A
			if took, offer := s.firstCut(2 * time.Minute); took < 0 || offer != 8970 {
				t.Fatalf("step cut after %v to %.0f W", took, offer)
			}
			s.run(tc.want + 10*time.Second)
			cuts := s.cutsSince(stepAt)
			if len(cuts) != 2 {
				t.Fatalf("cuts %v, want a second one after %v", offerWatts(cuts), tc.want)
			}
			if gap := cuts[1].at.Sub(cuts[0].at); gap < tc.want || gap > tc.want+5*time.Second {
				t.Fatalf("second cut %v after the first, want %v", gap, tc.want)
			}
		})
	}
}

// Severe overage cuts whatever is on its way. Above the instant factor the
// first cut goes at once. While that cut travels, L1 stays at 33 A; once its
// filtered current passes 1.25 x 25 A, the current a gG fuse carries for an
// hour, Core cuts again without waiting the charger's 180 s.
func TestEVFuseSevereOverageCutsWhateverIsOnItsWay(t *testing.T) {
	s := fuseHeatSite(t)
	s.chargerMaxAgeS, s.chargerIgnores = 180, true
	s.run(time.Minute)
	stepAt := s.now
	s.addHouseA(13, 0, 0) // L1 33 A
	if took, offer := s.firstCut(5 * time.Second); took != 0 || offer != 4140 {
		t.Fatalf("instant cut after %v to %.0f W, want at once to 4,140 W", took, offer)
	}
	s.run(150 * time.Second)
	cuts := s.cutsSince(stepAt)
	if len(cuts) != 2 || cuts[1].w != 0 {
		t.Fatalf("cuts %v, want a second to 0 W", offerWatts(cuts))
	}
	// From 20 A the filtered current passes 31.25 A after 109 s at 33 A.
	if gap := cuts[1].at.Sub(cuts[0].at); gap < 100*time.Second || gap > 115*time.Second {
		t.Fatalf("second cut %v after the first, want once the heat passes 1.25 x In", gap)
	}
}

// A cut the meter shows covers no overage that comes after it. A fast
// charger that declares nothing applies a cut in 5 s, but counts as slow
// for 180 s. The meter shows the cut land as every phase falling 7 A. A
// second step on L1, 30 s later in a new run or 10 s later in the same
// one, then cuts once L1's heat budget is spent, about 22-28 s at 29 A on
// the 24 A line. Before, a landed cut still covered the step in the same
// run until the run's first cut had had 180 s: L1 sat at 29 A for 2 min
// 55 s (#1914, TestSiteSimRandomHouse seed 1 at margin 0).
func TestEVFuseLandedCutCoversOnlyItsRun(t *testing.T) {
	for _, tc := range []struct {
		after   time.Duration // the second step after the first cut
		maxOver time.Duration
	}{
		{30 * time.Second, 30 * time.Second}, {10 * time.Second, 30 * time.Second},
	} {
		t.Run(fmt.Sprintf("step_after_%v", tc.after), func(t *testing.T) {
			s := fuseHeatSite(t)
			s.run(time.Minute)
			s.addHouseA(11, 0, 0) // L1 31 A: instant cut of 7 A, lands in 5 s
			if took, offer := s.firstCut(5 * time.Second); took != 0 || offer != 5520 {
				t.Fatalf("instant cut after %v to %.0f W, want 5,520 W", took, offer)
			}
			s.run(tc.after)
			s.addHouseA(5, 0, 0) // L1 29 A with the car's cut landed
			var over time.Duration
			var peak float64
			for range 4 * 60 {
				s.step()
				if a := s.phaseA()[0]; a > 24 {
					over += time.Second
					peak = math.Max(peak, a)
				}
			}
			if over > tc.maxOver || peak > fuseHourFactor*s.state.SiteFuseAmps {
				t.Fatalf("L1 over the working limit for %v, up to %.1f A", over, peak)
			}
			t.Logf("L1 at %.1f A over the working limit for %v", peak, over)
		})
	}
}

// A car that draws less than its offer hides a cut: the cut comes off the
// offer, not the draw, and changes nothing the meter can show. The first cut
// covers for the charger's 180 s; once it has outlasted that, cuts cover for
// evSettle only, so the next ones follow as on master. With the car at 10 A
// of 15 A and L1 2 A over, L1 stays over for the heat budget (61 s), 180 s
// and three cuts 21 s apart; master took 2 min 36 s.
func TestEVFuseCarUnderItsOfferCutsAgainAfterResponseTime(t *testing.T) {
	s := fuseHeatSite(t)
	s.carMaxW = 6900 // 10 A of its 15 A offer
	s.run(2 * time.Minute)
	stepAt := s.now
	s.addHouseA(11, 0, 0) // L1 26 A
	var over, overFor time.Duration
	for range 10 * 60 {
		s.step()
		if s.phaseA()[0] > 24 {
			over += time.Second
			overFor = over
		} else {
			over = 0
		}
	}
	if s.phaseA()[0] > 24 || overFor > evUnknownSettle+150*time.Second {
		t.Fatalf("L1 %.1f A, over the working limit for %v; cuts %v", s.phaseA()[0], overFor, offerWatts(s.cutsSince(stepAt)))
	}
	t.Logf("L1 over the working limit for %v", overFor)
}

// Without phase currents Core cannot see the hottest phase, so a cut on its
// way covers for evSettle only, as before: the total import cuts again 20 s
// after the first cut while the charger has not applied it.
func TestEVFuseWithoutPhaseCurrentsCoversForSettle(t *testing.T) {
	r := newCutRig(t, 10350, 180)
	for range 30 {
		r.readGrid(15000)
	}
	r.readGrid(20000) // 2,750 W over 17,250 W
	if r.offerW != 7590 {
		t.Fatalf("first cut to %.0f W, want 7,590 W", r.offerW)
	}
	var again int
	for i := 1; i <= 60 && r.offerW == 7590; i++ {
		r.readGrid(20000)
		again = i
	}
	if r.offerW >= 7590 || again < int(evSettle/time.Second) {
		t.Fatalf("second cut after %d s to %.0f W, want one after evSettle", again, r.offerW)
	}
}

// The 22 Oct field site's Easee offers on a step table that is not whole
// amps (fieldNightLoadpoint). With L1 0.6 A over a hot 25 A line, the first
// cut takes 6,200 W to the 5,500 W step. While that cut travels to a slow
// charger it covers the overage, so the offer it left stays: rounding to
// whole amps applies to a new cut, not to an offer kept. Rounding the kept
// offer down took the car 6,200 -> 5,500 -> 4,800 -> 0 W in 3 s.
func TestEVFuseCoveredCutKeepsAStepTableOffer(t *testing.T) {
	table := []float64{4800, 5500, 6200, 6900, 7600, 8300, 9000, 9700, 10400, 11100}
	r := newCutRig(t, 6200, 180)
	r.state.SiteFuseSafetyA = 0
	r.snap = func(w float64) float64 {
		best := 0.0
		for _, step := range table {
			if step <= w+1e-9 {
				best = step
			}
		}
		return best
	}
	for range 300 {
		r.read([3]float64{25, 20, 20}) // heat at the line
	}
	var offers []float64
	for range 90 {
		r.read([3]float64{25.6, 20, 20})
		if len(offers) == 0 || offers[len(offers)-1] != r.offerW {
			offers = append(offers, r.offerW)
		}
	}
	if len(offers) != 2 || offers[1] != 5500 {
		t.Fatalf("offers %v, want one cut to 5,500 W held while it travels", offers)
	}
}

// A change of phases is no cut. A 15 A single-phase order replaced by a 6 A
// three-phase one lowers the current on the order's phase but adds 6 A to
// the other two, so it covers nothing: with L2 at 32 A on the 25 A fuse the
// cut takes the whole offer.
func TestEVFusePhaseChangeCoversNothing(t *testing.T) {
	r := newCutRig(t, 3450, 180)
	r.phases = 1
	for range 30 {
		r.read([3]float64{20, 5, 5})
	}
	r.offerW, r.phases = 4140, 3
	r.read([3]float64{20, 5, 5})
	if r.read([3]float64{20, 32, 20}); r.offerW != 0 {
		t.Fatalf("offer %.0f W with L2 at 32 A and a 6 A three-phase order on its way, want 0 W", r.offerW)
	}
}

// After a restart, the offer Core finds in force is one it did not send in
// this run. A cut takes it as shown: the first reading that spends the heat
// trims the overage from it, and while that cut travels to a slow charger
// no further reading counts the found offer as a raise on its way.
func TestEVFuseRestartTakesFoundOfferAsShown(t *testing.T) {
	s := fuseHeatSite(t)
	s.chargerDelay, s.chargerMaxAgeS = time.Minute, 180
	s.addHouseA(6, 0, 0)
	s.run(30 * time.Second)
	s.boot()
	bootAt := s.now
	if took, offer := s.firstCut(5 * time.Second); took != time.Second || offer != 8970 {
		t.Fatalf("restart at 26 A cut after %v to %.0f W, want the second reading to 8,970 W", took, offer)
	}
	s.run(50 * time.Second)
	if cuts := offerWatts(s.cutsSince(bootAt)); len(cuts) != 1 {
		t.Fatalf("cuts %v while the first travels", cuts)
	}
}

// A cut whose landing the meter cannot tell from an outside step covers a
// phase only up to the reading it was sent on. A house step takes L2 to
// 26 A; once its heat budget is spent, Core cuts 2 A. The second the cut
// lands, the house adds 8 A on L3, so the meter shows L1 and L2 falling
// 2 A and L3 rising 6 A: no charger's shape. L3 had no overage when the
// cut went out, so the cut covers none of L3's 2 A over the 24 A line, and
// L3 cuts once its own heat budget is spent (about 61 s from 20 A). Before,
// the landed cut covered L3 until the charger's 180 s had passed
// (TestSiteSimRandomHouse seed 68 at margin 0).
func TestEVFuseCutCoversOnlyThePhaseOverageItWasSentFor(t *testing.T) {
	s := fuseHeatSite(t)
	s.run(time.Minute)
	s.addHouseA(0, 6, 0) // L2 26 A
	if took, offer := s.firstCut(2 * time.Minute); took < 0 || offer != 8970 {
		t.Fatalf("L2 cut after %v to %.0f W, want 8,970 W", took, offer)
	}
	s.run(s.chargerDelay - time.Second)
	s.addHouseA(0, 0, 8) // lands with the cut: L3 26 A
	var over time.Duration
	for range 4 * 60 {
		s.step()
		if s.phaseA()[2] > 24 {
			over += time.Second
		}
	}
	if a := s.phaseA(); over > 70*time.Second || a[2] > 24 {
		t.Fatalf("L3 over the 24 A line for %v, phases %.1f A after; cuts %v", over, a, offerWatts(s.cutsSince(time.Time{})))
	}
	t.Logf("L3 over the working limit for %v", over)
}

// C4 (27 Oct triage, seeds 207537 and 207539): our own rise on its way that
// no longer fits cuts before the meter shows it. On a 16 A fuse with no
// margin, a charger that declares 40 s takes the car from 6 A to 16 A with
// L1 at 6 A: the step fits under the line. 30 s later the house adds 9.7 A
// on L1 and 3 A on L2 before the raise lands. For a car the loadpoint has
// seen draw on three phases, L1 reads 15.7 A, under the line, but the raise
// would take it to 25.7 A, over 1.2 x In: on that reading the raise comes
// off as far as it takes L1 over the line, to 6 A in whole amps. Before,
// Core waited for the meter to show it.
func TestEVFuseRaiseOnItsWayThatNoLongerFitsCutsAtOnce(t *testing.T) {
	r := newCutRig(t, 4140, 40)
	r.state.SiteFuseAmps, r.carPhases = 16, 3
	for range 60 {
		r.read([3]float64{6, 6, 6})
	}
	r.offerW = 11040 // 6 -> 16 A
	for i := range 30 {
		if r.read([3]float64{6, 6, 6}); r.offerW != 11040 {
			t.Fatalf("raise cut to %.0f W after %d s with L1 at 6 A", r.offerW, i+1)
		}
	}
	if r.read([3]float64{15.7, 9, 6}); r.offerW != 4140 {
		t.Fatalf("offer %.0f W with L1 at 15.7 A and 10 A on its way, want 4,140 W", r.offerW)
	}
}

// The C4 case as the triage wrote it, with only L1 moving, for a car the
// loadpoint has seen draw on three phases. A house step on L1 alone is then
// not the raise landing: the raise would take L1 to 25.7 A, over 1.2 x In,
// so it comes off on that reading. For a car not yet seen, a step on one
// phase may be a one-phase car taking the raise; the meter judges it then.
func TestEVFuseRaiseOnItsWayCutsForACarSeenOnThreePhases(t *testing.T) {
	r := newCutRig(t, 4140, 40)
	r.state.SiteFuseAmps, r.carPhases = 16, 3
	for range 60 {
		r.read([3]float64{6, 6, 6})
	}
	r.offerW = 11040 // 6 -> 16 A
	for range 30 {
		r.read([3]float64{6, 6, 6})
	}
	if r.read([3]float64{15.7, 6, 6}); r.offerW > 4140 {
		t.Fatalf("offer %.0f W with L1 at 15.7 A and 10 A on its way, want 4,140 W or less", r.offerW)
	}
}

// A house load that moves on one phase alone is not a three-phase cut
// landing. While a cut travels to a charger that declares 40 s, such a move
// must not take the cut's cover off the phase it was sent for. Before, a
// 3 A load switching off on L2 read as the cut landing: Core cut again to
// 7,590 W and left L1 2 A under the line for over 2 min. A 1.5 A load
// cycling on L2 gave three cuts and two rises; one cut is enough.
func TestEVFuseOnePhaseHouseMoveIsNotTheCutLanding(t *testing.T) {
	t.Run("drop_on_L2", func(t *testing.T) {
		s := fuseHeatSite(t)
		s.chargerDelay, s.chargerMaxAgeS = 40*time.Second, 40
		s.addHouseA(0, 3, 0) // L2 23 A
		s.run(2 * time.Minute)
		stepAt := s.now
		s.addHouseA(6, 0, 0) // L1 26 A
		if took, offer := s.firstCut(2 * time.Minute); took < 0 || offer != 8970 {
			t.Fatalf("first cut after %v to %.0f W, want 8,970 W", took, offer)
		}
		s.run(10 * time.Second)
		s.addHouseA(0, -3, 0)
		s.run(5 * time.Minute)
		if cuts := offerWatts(s.cutsSince(stepAt)); len(cuts) != 1 || s.offer() != 8970 {
			t.Fatalf("cuts %v, offer %.0f W after; want one cut to 8,970 W", cuts, s.offer())
		}
	})
	t.Run("cycling_on_L2", func(t *testing.T) {
		s := fuseHeatSite(t)
		s.chargerDelay, s.chargerMaxAgeS = 40*time.Second, 40
		s.run(time.Minute)
		stepAt := s.now
		s.addHouseA(5, 0, 0) // L1 25 A on the 24 A line
		for i := range 20 * 60 {
			if i%7 == 0 {
				s.addHouseA(0, []float64{1.5, -1.5}[i/7%2], 0)
			}
			s.step()
		}
		var offers []float64
		for _, o := range s.offersSince(stepAt) {
			if n := len(offers); n == 0 || o.w != offers[n-1] {
				offers = append(offers, o.w)
			}
		}
		if len(offers) != 2 || offers[1] != 9660 {
			t.Fatalf("offers %v, want one cut to 9,660 W and no rise", offers)
		}
	})
}

// While our own battery order moves the phases, a move of every phase
// alike may be the battery's, so it is not read as the car's cut landing.
// A 3 A cut travels to a charger that declares 40 s. A battery order of
// 1 A a phase discharge lands and goes back: L1 reads 28, 27, then 28 A
// again. Read as the cut landing, the 1 A drop took a third of the cut's
// cover, and Core cut a second time, to 8,280 W, for an overage the first
// cut already covers.
func TestEVFuseBatteryOrderMoveIsNotTheCutLanding(t *testing.T) {
	r := newCutRig(t, 11040, 40) // 16 A
	for range 120 {
		r.read([3]float64{20, 15, 15})
	}
	for i := 0; i < 120 && r.offerW == 11040; i++ {
		r.read([3]float64{28, 15, 15}) // 3 A over the 25 A line
	}
	if r.offerW != 8970 {
		t.Fatalf("heat cut to %.0f W, want 8,970 W", r.offerW)
	}
	r.state.batteryCommands = map[string]commandLog{"bat": commandLog{}.add(r.now.Add(-time.Minute), 0).add(r.now, -690)}
	for range 3 {
		r.read([3]float64{27, 14, 14})
	}
	r.state.batteryCommands["bat"] = r.state.batteryCommands["bat"].add(r.now, 0)
	for range 8 {
		if r.read([3]float64{28, 15, 15}); r.offerW != 8970 {
			t.Fatalf("offer %.0f W after our battery order came and went, want the one cut to 8,970 W", r.offerW)
		}
	}
}

// A raise that fits lands, and no phase passes the line, so nothing cuts.
// 16 A fuse, charger that declares 40 s, car from 6 A to 14 A while every
// phase has 8 A of room. Before, C4 counted a landing only when the move
// had a charger's shape. A house load on L2 that switched off in the
// landing reading, or a car that ramped 0.4 A a reading, left the whole
// raise counted as on its way on top of a reading that already held it:
// 14 + 8 A read as over 1.2 x In, and Core cut to 5,520 or 6,900 W.
func TestEVFuseRaiseThatLandedIsNotCountedTwice(t *testing.T) {
	for _, tc := range []struct {
		name      string
		l2        float64 // L2 before the landing; it reads 14 A after
		carPhases int
	}{
		{"clean", 6, 0},
		{"house_off_on_L2_1.2A", 7.2, 0},
		{"house_off_on_L2_2A", 8, 0},
		{"house_off_on_L2_2A_car_seen_on_three_phases", 8, 3},
		{"house_off_on_L2_2A_owner_says_two_phases", 8, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCutRig(t, 4140, 40)
			r.state.SiteFuseAmps, r.carPhases = 16, tc.carPhases
			for range 60 {
				r.read([3]float64{6, tc.l2, 6})
			}
			r.offerW = 9660 // 6 -> 14 A
			for range 10 {
				r.read([3]float64{6, tc.l2, 6})
			}
			for i := range 120 {
				if r.read([3]float64{14, 14, 14}); r.offerW != 9660 {
					t.Fatalf("raise that landed at 14/14/14 A cut to %.0f W after %d s", r.offerW, i+1)
				}
			}
		})
	}
	for _, carPhases := range []int{0, 2, 3} {
		t.Run(fmt.Sprintf("slow_ramp_car_phases_%d", carPhases), func(t *testing.T) {
			r := newCutRig(t, 4140, 40)
			r.state.SiteFuseAmps, r.carPhases = 16, carPhases
			for range 60 {
				r.read([3]float64{6, 6, 6})
			}
			r.offerW = 9660
			r.read([3]float64{6, 6, 6})
			a := 6.0
			for i := range 120 {
				a = math.Min(14, a+0.4)
				if r.read([3]float64{a, a, a}); r.offerW != 9660 {
					t.Fatalf("raise ramping to 14 A cut to %.0f W at %.1f A after %d s", r.offerW, a, i+1)
				}
			}
		})
	}
}

// A one-phase car the loadpoint has not seen yet takes a three-phase raise
// on L1 while the house drifts on L2. 25 A fuse, 40 s charger: the car goes
// from 6 to 16 A, L1 lands at 24 A, and no phase is ever over the line.
// Before, the one-phase landing counted only while L2 stayed within 0.5 A
// of its reading when the raise went out, over the whole response time:
// 0.6 A of drift made the raise count as still to come, L1 read 34 A, and
// Core cut to 4,830 W one second after the landing (field matrix with
// 0.7 A on L2 every 17 s: car1p cut 11,100 -> 0 W). A house load of a
// step or more on L2 in the landing reading hid it too. Until the loadpoint
// has seen the car on three phases, the largest rise counts as the landing.
func TestEVFuseUnseenOnePhaseCarLandsBesideDrift(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, landA float64 // L2 drift before the landing, and in its reading
	}{
		{"no_drift", 0, 0},
		{"drift_0.6A_before", 0.6, 0},
		{"drift_1A_before", 1, 0},
		{"drift_-0.6A_before", -0.6, 0},
		{"drift_0.7A_in_the_landing_reading", 0, 0.7},
		{"drift_-0.7A_in_the_landing_reading", 0, -0.7},
		{"house_1.2A_on_L2_in_the_landing_reading", 0, 1.2},
		{"house_-1.2A_on_L2_in_the_landing_reading", 0, -1.2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCutRig(t, 4140, 40) // 6 A a phase ordered
			for range 120 {
				r.read([3]float64{14, 5, 5}) // car 6 A on L1, house 8 A
			}
			r.offerW = 11040 // 16 A
			r.read([3]float64{14, 5, 5})
			for range 10 {
				r.read([3]float64{14, 5 + tc.before, 5})
			}
			l2 := 5 + tc.before + tc.landA
			for i := range 120 {
				if r.read([3]float64{24, l2, 5}); r.offerW != 11040 {
					t.Fatalf("one-phase car landed at 24 A on a 25 A fuse, L2 %.1f A: cut to %.0f W after %d s", l2, r.offerW, i+1)
				}
			}
		})
	}
}

// A one-phase load that cycles on a phase is not a three-phase cut landing,
// even for a car not yet seen on three phases. The house falls from 18 to
// 10 A a phase, so the car rises toward the line, while 1.5 A on L2
// toggles. Before, each drop of the load read as the cut landing on L2 and
// took its cover off there; the load's return could not give it back, so
// Core cut again and again: 9,660 down to 4,830 W and up, 21 cuts in 20 min
// with a 40 s charger. #1913 cut once.
func TestEVFuseLoadCyclingOnTheOverPhaseDoesNotHunt(t *testing.T) {
	for _, period := range []int{3, 11} {
		t.Run(fmt.Sprintf("every_%ds", period), func(t *testing.T) {
			s := newEVMeterSite(t, 0, 18*690)
			s.chargerDelay, s.chargerMaxAgeS = 40*time.Second, 40
			s.run(5 * time.Minute)
			s.setHouse(10 * 690)
			stepAt := s.now
			loadA := 1.5
			for i := range 20 * 60 {
				if i%period == 0 {
					s.addHouseA(0, loadA, 0)
					loadA = -loadA
				}
				s.step()
			}
			if cuts := offerWatts(s.cutsSince(stepAt)); len(cuts) > 1 {
				t.Fatalf("cuts %v; one is enough", cuts)
			}
		})
	}
}

// A one-phase order's car phase is not known, so a house load that moves
// alone on another phase is not its cut landing. 25 A fuse, a charger that
// declares 40 s, 16 A ordered on one phase: L1 reads 28 A and the heat cut
// takes it to 13 A. While that cut travels, a 3 A load on L2 switches off.
// Before, that move took 3 A of cover off the cut still on its way, and
// Core cut again for an overage the first cut already covered.
func TestEVFuseOnePhaseOrderHouseMoveIsNotTheCutLanding(t *testing.T) {
	r := newCutRig(t, 3680, 40) // 16 A on one phase
	r.phases = 1
	r.snap = func(w float64) float64 { return math.Floor(w/230) * 230 }
	for range 120 {
		r.read([3]float64{20, 15, 12})
	}
	for i := 0; i < 120 && r.offerW == 3680; i++ {
		r.read([3]float64{28, 15, 12}) // 3 A over the 25 A line
	}
	first := r.offerW
	if first >= 3680 {
		t.Fatalf("no heat cut with L1 3 A over the line")
	}
	r.read([3]float64{28, 15, 12})
	for i := range 20 {
		if r.read([3]float64{28, 12, 12}); r.offerW != first {
			t.Fatalf("offer %.0f W %d s after a 3 A house load on L2 switched off, want the one cut to %.0f W", r.offerW, i+1, first)
		}
	}
}
