package control

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/fullcharge"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/sitesim"
	"github.com/srcfl/ftw/go/internal/state"
)

// fullChargeDay is a day of the box with "Full charge at least every 14 days"
// on: the runner, the planner and dispatch closed loop on the plant.
type fullChargeDay struct {
	overdue  bool                      // the last full charge was 20 days ago, else yesterday
	accepts  func(soc float64) float64 // the BMS's charge limit
	restart  time.Duration             // FTW restarts this long into the day
	manual   bool                      // a planner mode never runs
	maxSoC   float64                   // the owner's maximum
	peakSoC  float64
	fullFor  time.Duration // longest stretch at the top
	window   mpc.FullChargeWindow
	state    string // at the end of the day
	overMax  time.Duration
	sagged   bool // left the top inside the window before it was done
	hookDone bool
}

func (f *fullChargeDay) extra(ctx context.Context) dayExtra {
	return func(svc *mpc.Service, st *state.Store, s *simSite) func(time.Time) {
		s.p.Battery.AcceptsW = f.accepts
		runner := fullcharge.NewRunner(ctx, st, svc)
		start := s.p.Now
		last := start.Add(-24 * time.Hour)
		if f.overdue {
			last = start.Add(-20 * 24 * time.Hour)
		}
		runner.Seed("battery", last)
		var atTop time.Duration
		restarted := false
		return func(now time.Time) {
			if f.restart > 0 && !restarted && now.Sub(start) >= f.restart {
				restarted = true
				runner.Close()
				s.boot()
				svc.Tele = s.store
				runner = fullcharge.NewRunner(ctx, st, svc)
			}
			lim := s.state.DriverLimits["battery"]
			lim.SoCMax, lim.SoCMaxSet = f.maxSoC, true
			s.state.DriverLimits["battery"] = lim
			ordered := 0.0
			for _, t := range s.state.LastTargets {
				ordered = t.TargetW
			}
			if s.store.Get("battery", 0) == nil && s.store.DriverHealth("battery") == nil {
				return
			}
			b := fullcharge.ReadBattery(s.store, "battery", 14, ordered, now)
			b.Ready = b.Ready || s.p.Battery != nil // telemetry ages on the wall clock
			b.SoC, b.ActualW = s.p.Battery.SoC, s.p.Battery.W
			runner.Tick(now, []fullcharge.Battery{b}, !f.manual)
			holds := runner.Holds(now)
			s.state.FullCharge = holds
			if w := runner.Window(); w != nil {
				f.window = *w
			}
			soc := s.p.Battery.SoC
			f.peakSoC = max(f.peakSoC, soc)
			if soc >= 0.985 {
				atTop += sitesim.Step
				f.fullFor = max(f.fullFor, atTop)
			} else {
				if holds["battery"] && atTop > time.Minute {
					f.sagged = true
				}
				atTop = 0
			}
			if _, lifted := holds["battery"]; !lifted && soc > f.maxSoC+0.002 && s.p.Battery.W > 100 {
				f.overMax += sitesim.Step
			}
			f.state = runner.Status(now, true)[0].State
			f.hookDone = true
		}
	}
}

func fullChargeSimDay(mode string) *sitesim.Day {
	d := &sitesim.Day{ID: "full-charge", Timezone: "Europe/Stockholm", SlotMin: 15, Slots: 96, FuseA: 20, Mode: mode, NextDayPricesAtSlot: 52,
		Start:   time.Date(2026, 12, 14, 0, 0, 0, 0, time.FixedZone("CET", 3600)),
		Battery: sitesim.DayBattery{CapacityWh: 10000, SoC: .45, MinSoC: .1, MaxSoC: .95, MaxChargeW: 5000, MaxDischargeW: 5000}}
	for i := range 192 {
		h := float64(i%96) / 4
		spot := 90.0
		switch {
		case h >= 2 && h < 5:
			spot = 30
		case h >= 7 && h < 9:
			spot = 160
		case h >= 17 && h < 20:
			spot = 240
		}
		d.LoadW = append(d.LoadW, 500+300*math.Sin(h/24*2*math.Pi)+float64(i%3)*150)
		d.PVW = append(d.PVW, 0)
		d.BuyOre = append(d.BuyOre, spot*1.25+70)
		d.SellOre = append(d.SellOre, spot)
	}
	return d
}

func taper(from, floorW float64) func(float64) float64 {
	return func(soc float64) float64 {
		if soc < from {
			return 1e6
		}
		return floorW + (5000-floorW)*(1-soc)/(1-from)
	}
}

func TestSiteSimFullCharge(t *testing.T) {
	quietLogs(t)
	engine, binary := dayEngine()
	run := func(t *testing.T, d *sitesim.Day, f *fullChargeDay) dayResult {
		if f.maxSoC == 0 {
			f.maxSoC = d.Battery.MaxSoC
		}
		d.Battery.MaxSoC = f.maxSoC
		r := runDay(t, d, dayForecastPerfect, engine, binary, f.extra(context.Background()))
		t.Logf("%s: adj cost %.0f öre, peak SoC %.3f, %s at the top, window %s-%s est. %.0f öre, ends %q, %.1f A",
			engine, r.AdjCostOre, f.peakSoC, f.fullFor.Round(time.Minute), hourOf(f.window.FromMs), hourOf(f.window.UntilMs), f.window.CostOre, f.state, r.PeakA)
		for _, v := range dayVerdicts(r) {
			t.Error(v)
		}
		if f.overMax > 0 {
			t.Errorf("charged past the owner's maximum for %s with no full charge planned", f.overMax)
		}
		return r
	}
	wantFull := func(t *testing.T, f *fullChargeDay) {
		t.Helper()
		if f.fullFor < fullcharge.HoldTime-2*time.Minute || f.state != fullcharge.StateNotDue {
			t.Errorf("at the top for %s and the day ends %q: want two hours and the clock started over", f.fullFor, f.state)
		}
		if f.sagged {
			t.Error("left the top during the hold")
		}
	}
	t.Run("not due", func(t *testing.T) {
		t.Parallel()
		f := &fullChargeDay{}
		run(t, fullChargeSimDay("arbitrage"), f)
		if f.peakSoC > .955 || f.window.FromMs != 0 {
			t.Errorf("peak %.3f, window %+v: want an ordinary day", f.peakSoC, f.window)
		}
	})
	for _, mode := range []string{"arbitrage", "passive_arbitrage"} {
		t.Run("due "+mode, func(t *testing.T) {
			t.Parallel()
			f := &fullChargeDay{overdue: true}
			run(t, fullChargeSimDay(mode), f)
			wantFull(t, f)
		})
	}
	t.Run("low maximum", func(t *testing.T) {
		t.Parallel()
		f := &fullChargeDay{overdue: true, maxSoC: .8}
		run(t, fullChargeSimDay("arbitrage"), f)
		wantFull(t, f)
	})
	t.Run("slow last percent", func(t *testing.T) {
		t.Parallel()
		f := &fullChargeDay{overdue: true, accepts: taper(.9, 250)}
		run(t, fullChargeSimDay("arbitrage"), f)
		wantFull(t, f)
	})
	t.Run("one high cell stops it at 97", func(t *testing.T) {
		t.Parallel()
		f := &fullChargeDay{overdue: true, accepts: func(soc float64) float64 {
			if soc >= .97 {
				return 0
			}
			return 1e6
		}}
		run(t, fullChargeSimDay("arbitrage"), f)
		if f.state != fullcharge.StateNotDue || f.peakSoC < .965 {
			t.Errorf("peak %.3f and the day ends %q: want the level the BMS allows to count", f.peakSoC, f.state)
		}
	})
	t.Run("stuck at 85", func(t *testing.T) {
		t.Parallel()
		f := &fullChargeDay{overdue: true, accepts: func(soc float64) float64 {
			if soc >= .85 {
				return 0
			}
			return 1e6
		}}
		run(t, fullChargeSimDay("arbitrage"), f)
		if f.state != fullcharge.StateRetry {
			t.Errorf("the day ends %q, want a later retry", f.state)
		}
	})
	// The last percent of a small battery is a slot of a few Wh, less than a
	// planned slot must carry to count on an ordinary day.
	for _, kWh := range []float64{1.2, 2.4, 4} {
		for _, soc := range []float64{.45, .52} {
			t.Run(fmt.Sprintf("%.1f kWh from %.0f %%", kWh, soc*100), func(t *testing.T) {
				t.Parallel()
				d := fullChargeSimDay("arbitrage")
				d.Battery.CapacityWh, d.Battery.SoC = kWh*1000, soc
				d.Battery.MaxChargeW, d.Battery.MaxDischargeW = kWh*500, kWh*500
				f := &fullChargeDay{overdue: true}
				run(t, d, f)
				wantFull(t, f)
			})
		}
	}
	t.Run("restart in the hold", func(t *testing.T) {
		t.Parallel()
		probe := &fullChargeDay{overdue: true}
		d := fullChargeSimDay("arbitrage")
		run(t, d, probe)
		f := &fullChargeDay{overdue: true, restart: time.UnixMilli(probe.window.FromMs).Sub(d.Start) + time.Hour}
		run(t, fullChargeSimDay("arbitrage"), f)
		wantFull(t, f)
	})
	t.Run("self-consumption without sun", func(t *testing.T) {
		t.Parallel()
		f := &fullChargeDay{overdue: true}
		run(t, fullChargeSimDay("self_consumption"), f)
		if f.state != fullcharge.StateNoHours || f.peakSoC > .955 {
			t.Errorf("peak %.3f, ends %q: want it to wait for sun, not buy", f.peakSoC, f.state)
		}
	})
	t.Run("no planner mode", func(t *testing.T) {
		t.Parallel()
		f := &fullChargeDay{overdue: true, manual: true}
		run(t, fullChargeSimDay("arbitrage"), f)
		if f.window.FromMs != 0 {
			t.Errorf("planned %+v without a planner mode", f.window)
		}
	})
}

func hourOf(ms int64) string {
	if ms == 0 {
		return "none"
	}
	return fmt.Sprint(time.UnixMilli(ms).In(time.FixedZone("CET", 3600)).Format("15:04"))
}
