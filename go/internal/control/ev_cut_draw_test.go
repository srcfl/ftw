package control

import (
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/sitesim"
)

// A 25 A house draws 12/8/5 A, and a car takes 9 A of a 16 A offer. A house
// step puts L3 at 27.5 A. The cut that lowers the car lands in the same second
// as another house step, so the meter still shows L3 over the line.
//
// The first cut must start from what the car draws: one off the offer lowers
// nothing. The next must come although the meter never showed the first land
// (srcfl/ftw#1931), however long the charger says its power takes to show.
func TestEVCutStartsFromWhatTheCarDraws(t *testing.T) {
	for _, declared := range []time.Duration{0, 5 * time.Second, 40 * time.Second, 3 * time.Minute} {
		s := runSimScenario(simScenario{name: "car below its offer", run: 5 * time.Minute,
			plant: func(p *sitesim.Plant) { p.HouseW, p.Car.MaxW = houseA(12, 8, 5), 9*690 },
			setup: func(s *simSite) { s.evMaxAge = declared }}, simStart)
		if s.failure != "" || s.p.EVSE.DrawW != 9*690 || s.offerW != 16*690 {
			t.Fatalf("declared %v: car at %.0f W of %.0f W before the step: %s", declared, s.p.EVSE.DrawW, s.offerW, s.failure)
		}
		s.p.HouseW[2] = 18.5 * 230
		var landed, over time.Duration
		for sec := time.Second; sec <= 5*time.Minute; sec += time.Second {
			s.step()
			if cutW := 9*690 - s.p.EVSE.DrawW; landed == 0 && cutW > 0 {
				landed = sec
				s.p.HouseW[2] += cutW/3 - .5*230
			}
			if landed > 0 && s.p.A[2] > 25 {
				over += time.Second
			}
		}
		// The heat of a 25 A fuse at 27.5 A reaches the line after 87 s.
		if landed == 0 || landed > 95*time.Second {
			t.Errorf("declared %v: the car was lowered after %v, want within 95 s", declared, landed)
		}
		if over > 25*time.Second {
			t.Errorf("declared %v: L3 stayed over the line for %v after the hidden landing, want 25 s at most", declared, over)
		}
	}
}

// A car on fewer phases than its offer takes all the amps of it at a part of
// the watts. The rest of the watts is not left over: the cut comes off the
// offer, and the car goes on charging. A one-phase car that takes less than
// its offer is cut from what it takes, once the loadpoint has seen its phase.
func TestEVCutCountsAmpsForAFewPhaseCar(t *testing.T) {
	for _, tc := range []struct {
		name         string
		phases       int
		maxA, houseA float64
		wantA        float64 // the offer the first cut leaves
	}{
		{"one phase, all of the offer", 1, 16, 11.5, 13},
		{"two phases, all of the offer", 2, 16, 11.5, 13},
		{"one phase, 9 A of the offer", 1, 9, 18.5, 6},
	} {
		s := runSimScenario(simScenario{name: tc.name, run: 10 * time.Minute,
			plant: func(p *sitesim.Plant) {
				p.HouseW, p.Car.Phases, p.Car.MaxW = houseA(5, 5, 5), tc.phases, tc.maxA*230*float64(tc.phases)
			}}, simStart)
		wantW := tc.maxA * 230 * float64(tc.phases)
		st, _ := s.mgr.State(s.lp.ID)
		if s.failure != "" || math.Abs(s.p.EVSE.DrawW-wantW) > 1 || s.offerW != 16*690 {
			t.Fatalf("%s: car at %.0f W of %.0f W before the step: %s", tc.name, s.p.EVSE.DrawW, s.offerW, s.failure)
		}
		s.p.HouseW[0] = tc.houseA * 230
		for sec := 0; sec < 300 && s.offerW == 16*690; sec++ {
			s.step()
		}
		if got := s.offerW / 690; math.Abs(got-tc.wantA) > 1e-6 {
			t.Errorf("%s (seen on %d): the first cut leaves %.1f A, want %.0f A", tc.name, st.CarPhases, got, tc.wantA)
		}
	}
}

// The car's own draw tells the fewest phases it is on, against the highest
// offer it may follow.
func TestPhasesDrawnNeedsMoreThanTheOfferHolds(t *testing.T) {
	now := simStart
	for _, c := range []struct {
		name  string
		offer float64
		age   time.Duration
		w     float64
		want  int
	}{
		{"one phase, all of the offer", 16, time.Hour, 3680, 1},
		{"one phase at 253 V", 16, time.Hour, 16 * 253, 1},
		{"two phases, all of the offer", 16, time.Hour, 7360, 2},
		{"three phases, all of the offer", 16, time.Hour, 11040, 3},
		{"three phases at 207 V, 6 A", 6, time.Hour, 18 * 207, 3},
		{"three phases, 9 A of the offer: two hold it", 16, time.Hour, 6210, 2},
		{"an offer that may not have landed", 6, 30 * time.Second, 11040, 0},
		{"no offer", 0, time.Hour, 3680, 0},
	} {
		o := chargerOffers{settle: time.Minute, drawLive: true,
			log:   commandLog{{at: now.Add(-c.age), w: c.offer * 690, a: c.offer, n: 3}},
			draws: []evDraw{{at: now, got: now, seen: now, w: c.w, rawW: c.w}}}
		if got := o.phasesDrawn(230); got != c.want {
			t.Errorf("%s: %d phases, want %d", c.name, got, c.want)
		}
	}
}

// drawnW is one sample's word on a cut. It must be from before the site
// reading, from a charger that measures, and not on its way up to an offer.
func TestDrawnWNeedsASampleTheReadingHolds(t *testing.T) {
	now := simStart
	sample := func(age time.Duration, w float64) evDraw {
		return evDraw{at: now.Add(-age), got: now.Add(-age), seen: now.Add(-age), w: w, rawW: w}
	}
	offers := func(ago time.Duration, from, to float64) commandLog {
		return commandLog{{at: now.Add(-time.Hour), w: from, a: from / 690, n: 3}, {at: now.Add(-ago), w: to, a: to / 690, n: 3}}
	}
	for _, c := range []struct {
		name  string
		c     chargerOffers
		want  float64
		known bool
	}{
		{"newest from before the reading", chargerOffers{drawLive: true, draws: []evDraw{sample(20*time.Second, 9000), sample(5*time.Second, 6210), sample(time.Second, 4140)}}, 6210, true},
		{"only newer than the reading", chargerOffers{drawLive: true, draws: []evDraw{sample(0, 4140)}}, 0, false},
		{"charger gone", chargerOffers{draws: []evDraw{sample(5*time.Second, 6210)}}, 0, false},
		{"charger reads 0 W", chargerOffers{drawLive: true, draws: []evDraw{sample(5*time.Second, 0)}}, 0, false},
		{"a raise still on its way", chargerOffers{drawLive: true, settle: time.Minute, log: offers(30*time.Second, 4140, 11040), draws: []evDraw{sample(5*time.Second, 6210)}}, 0, false},
		{"a cut on its way", chargerOffers{drawLive: true, settle: time.Minute, log: offers(30*time.Second, 11040, 4140), draws: []evDraw{sample(5*time.Second, 6210)}}, 6210, true},
	} {
		if got, known := c.c.drawnW(now, 230); known != c.known || known && got != c.want {
			t.Errorf("%s: drew %.0f W, known %v; want %.0f W, %v", c.name, got, known, c.want, c.known)
		}
	}
}
