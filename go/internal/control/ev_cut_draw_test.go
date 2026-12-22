package control

import (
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
