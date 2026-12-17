package battery

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"
)

var day0 = time.Date(2026, 11, 8, 1, 0, 0, 0, time.UTC)

type shortfall struct {
	charge         bool
	orderW         float64 // 5 kW when zero
	grid, a, tempC *float64
	batteryW       func(i int) float64
	soc            func(i int) float64 // 50 % when nil
}

func f(v float64) *float64 { return &v }

// feed ticks n samples five seconds apart from start, then idles long enough
// to end the run. It returns the time after the idle.
func feed(p *Plateaus, start time.Time, n int, s shortfall) time.Time {
	at := start
	for i := range n {
		var grid, a *float64
		if s.grid != nil {
			grid = f(*s.grid + 20*math.Sin(float64(i)))
		}
		if s.a != nil {
			a = f(*s.a + 0.2*math.Sin(float64(i)))
		}
		order := s.orderW
		if order == 0 {
			order = 5000
		}
		soc := 0.5
		if s.soc != nil {
			soc = s.soc(i)
		}
		p.Tick(at, &ShortfallSample{At: at, Charge: s.charge, OrderW: order, BatteryW: s.batteryW(i), BatteryA: a, GridW: grid, GridAt: at, TempC: s.tempC, SoC: &soc})
		at = at.Add(5 * time.Second)
	}
	at = at.Add(time.Minute)
	p.Tick(at, nil)
	return at
}

// A night of grid charging: the grid sits at 4.3 kW while the house load
// moves the battery's share between 1.3 and 4 kW.
func gridNight(i int) float64 { return 4300 - 300 - 2700*(0.5+0.5*math.Sin(float64(i)/7)) }

func TestPlateauRunNeedsAFlatMinute(t *testing.T) {
	p := &Plateaus{}
	feed(p, day0, 11, shortfall{charge: true, grid: f(4300), batteryW: gridNight})
	if len(p.Series) != 0 {
		t.Fatalf("under a minute made a run: %+v", p.Series)
	}
	feed(p, day0.Add(time.Hour), 60, shortfall{charge: true, grid: f(4300), batteryW: gridNight})
	if len(p.Series) != 1 || p.Series[0].Kind != LimitGridImport || p.Series[0].Direction != "charge" {
		t.Fatalf("want one flat grid import series, got %+v", p.Series)
	}
	run := p.Series[0].Runs[0]
	if math.Abs(run.Median-4300) > 25 || run.Samples != 60 || run.StartMs != day0.Add(time.Hour).UnixMilli() {
		t.Fatalf("run %+v", run)
	}
}

func TestPlateauRunEndsOnGapAndDirection(t *testing.T) {
	p := &Plateaus{}
	at := day0
	flat := func(int) float64 { return 3000 }
	for range 20 {
		p.Tick(at, &ShortfallSample{At: at, Charge: true, OrderW: 5000, BatteryW: 3000})
		at = at.Add(5 * time.Second)
	}
	// A break under 30 s keeps the run going.
	p.Tick(at, nil)
	at = at.Add(20 * time.Second)
	for range 20 {
		p.Tick(at, &ShortfallSample{At: at, Charge: true, OrderW: 5000, BatteryW: 3000})
		at = at.Add(5 * time.Second)
	}
	// A change of direction ends it.
	feed(p, at, 20, shortfall{charge: false, batteryW: flat})
	if len(p.Series) != 2 {
		t.Fatalf("want a charge and a discharge series, got %+v", p.Series)
	}
	for _, s := range p.Series {
		if len(s.Runs) != 1 {
			t.Fatalf("%s: runs %+v", s.Direction, s.Runs)
		}
		if s.Direction == "charge" && s.Runs[0].Samples != 40 {
			t.Fatalf("short break split the run: %+v", s.Runs)
		}
	}
	// A gap over 30 s ends a run.
	p = &Plateaus{}
	at = day0
	for range 20 {
		p.Tick(at, &ShortfallSample{At: at, Charge: true, OrderW: 5000, BatteryW: 3000})
		at = at.Add(5 * time.Second)
	}
	at = at.Add(40 * time.Second)
	feed(p, at, 20, shortfall{charge: true, batteryW: flat})
	if len(p.Series) != 1 || len(p.Series[0].Runs) != 2 {
		t.Fatalf("want two runs after a gap, got %+v", p.Series)
	}
}

func TestOnlyFlatAmountsMakeRuns(t *testing.T) {
	p := &Plateaus{}
	// Discharge on a current limit: 22.4 A while the pack voltage drifts
	// from 187 to 192 V, so the power drifts with it.
	feed(p, day0, 120, shortfall{charge: false, a: f(22.4), batteryW: func(i int) float64 { return 22.4 * (187 + 5*float64(i)/120) }})
	// Grid charge with a varying house: battery power is not flat.
	feed(p, day0.Add(2*time.Hour), 120, shortfall{charge: true, grid: f(4300), a: nil, batteryW: gridNight})
	kinds := map[string]bool{}
	for _, s := range p.Series {
		kinds[s.Direction+"/"+s.Kind] = true
	}
	if !kinds["discharge/battery_current"] || !kinds["charge/grid_import"] || kinds["charge/battery_power"] {
		t.Fatalf("flat amounts %v", kinds)
	}
}

func TestPlateauTrustNeedsThreeRunsOnTwoDays(t *testing.T) {
	p := &Plateaus{}
	night := shortfall{charge: true, grid: f(4316), batteryW: gridNight}
	at := day0
	for range 3 {
		at = feed(p, at, 60, night)
	}
	sample := ShortfallSample{At: at, Charge: true, OrderW: 5000, BatteryW: 2500, GridW: f(4320)}
	if _, ok := p.Explain(sample); ok {
		t.Fatal("one night of runs was trusted")
	}
	feed(p, day0.Add(24*time.Hour), 60, night)
	known, ok := p.Explain(sample)
	if !ok || known.Kind != LimitGridImport || known.Seen != 4 || known.SinceMs != day0.UnixMilli() || math.Abs(known.Value-4316) > 25 || known.Unit != "W" {
		t.Fatalf("trusted plateau %+v ok=%v", known, ok)
	}
	// A battery well below its plateau is not explained.
	if _, ok := p.Explain(ShortfallSample{Charge: true, OrderW: 5000, BatteryW: 1000, GridW: f(1500)}); ok {
		t.Fatal("a drop to 1.5 kW grid import sat on the 4.3 kW plateau")
	}
	// Nor is the other direction.
	if _, ok := p.Explain(ShortfallSample{Charge: false, OrderW: 5000, BatteryW: 2500, GridW: f(4320)}); ok {
		t.Fatal("a charge plateau explained a discharge")
	}
	if got := p.Known(); len(got) != 1 {
		t.Fatalf("known %+v", got)
	}
}

func TestLowerPlateauBecomesNormalAfterTwoDays(t *testing.T) {
	p := &Plateaus{}
	high := shortfall{charge: true, grid: f(4300), batteryW: gridNight}
	low := shortfall{charge: true, grid: f(3100), batteryW: func(i int) float64 { return gridNight(i) * 0.6 }}
	for d := range 3 {
		feed(p, day0.Add(time.Duration(d)*24*time.Hour), 60, high)
	}
	lowSample := ShortfallSample{Charge: true, OrderW: 5000, BatteryW: 2000, GridW: f(3110)}
	at := day0.Add(14 * 24 * time.Hour)
	for range 3 {
		at = feed(p, at, 60, low)
	}
	if known, ok := p.Explain(lowSample); ok {
		t.Fatalf("a new lower level was normal after one day: %+v", known)
	}
	feed(p, day0.Add(15*24*time.Hour), 60, low)
	known, ok := p.Explain(lowSample)
	if !ok || math.Abs(known.Value-3100) > 25 || known.SinceMs != day0.Add(14*24*time.Hour).UnixMilli() {
		t.Fatalf("lower plateau %+v ok=%v", known, ok)
	}
	if known.Earlier == nil || math.Abs(known.Earlier.Value-4300) > 25 || known.Earlier.Seen != 3 {
		t.Fatalf("lost the earlier plateau: %+v", known.Earlier)
	}
	if _, ok := p.Explain(ShortfallSample{Charge: true, OrderW: 5000, BatteryW: 3500, GridW: f(4300)}); ok {
		t.Fatal("the replaced plateau still explains")
	}
}

func TestPlateauTemperatureBands(t *testing.T) {
	p := &Plateaus{}
	cold := shortfall{charge: false, orderW: 4000, a: f(12), tempC: f(-3), batteryW: func(int) float64 { return 12 * 190 }}
	for d := range 3 {
		feed(p, day0.Add(time.Duration(d)*24*time.Hour), 60, cold)
	}
	inCold := ShortfallSample{Charge: false, OrderW: 4000, BatteryW: 2280, BatteryA: f(12.1), TempC: f(-4.5)}
	if known, ok := p.Explain(inCold); !ok || known.Kind != LimitBatteryCurrent || known.TempBandC == nil || *known.TempBandC != -10 {
		t.Fatalf("cold plateau %+v ok=%v", known, ok)
	}
	for _, temp := range []*float64{f(15), nil} {
		warm := inCold
		warm.TempC = temp
		if _, ok := p.Explain(warm); ok {
			t.Fatalf("a -3 °C plateau explained a shortfall at %v", temp)
		}
	}
}

func TestPlateausStayBounded(t *testing.T) {
	p := &Plateaus{}
	at := day0
	for range 70 {
		at = feed(p, at, 12, shortfall{charge: true, orderW: 3000, batteryW: func(int) float64 { return 2000 }})
	}
	if n := len(p.Series[0].Runs); n != plateauKeepMax {
		t.Fatalf("kept %d runs", n)
	}
	p.Tick(at.Add(61*24*time.Hour), nil)
	if len(p.Series) != 0 {
		t.Fatalf("runs older than 60 days kept: %+v", p.Series)
	}
	// A run is cut at two hours.
	p = &Plateaus{}
	feed(p, day0, 2*60*12+12, shortfall{charge: true, orderW: 3000, batteryW: func(int) float64 { return 2000 }})
	if n := len(p.Series[0].Runs); n != 2 {
		t.Fatalf("a long run made %d runs", n)
	}
}

func TestPlateausSurviveTheModelStore(t *testing.T) {
	m := New("battery")
	m.Plateaus = &Plateaus{}
	for d := range 3 {
		feed(m.Plateaus, day0.Add(time.Duration(d)*24*time.Hour), 60, shortfall{charge: true, grid: f(4300), batteryW: gridNight})
	}
	// An open run is not stored.
	m.Plateaus.Tick(day0.Add(4*24*time.Hour), &ShortfallSample{At: day0.Add(4 * 24 * time.Hour), Charge: true, OrderW: 3000, BatteryW: 2000})
	blob, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var back Model
	if err := json.Unmarshal(blob, &back); err != nil {
		t.Fatal(err)
	}
	before, after := m.Plateaus.Known(), back.Plateaus.Known()
	if len(before) != 1 || len(after) != 1 || before[0].Value != after[0].Value || before[0].Seen != after[0].Seen || back.Plateaus.open != nil {
		t.Fatalf("round trip: %+v -> %+v", before, after)
	}
	// A model stored before plateaus existed still loads.
	var old Model
	if err := json.Unmarshal([]byte(`{"name":"battery","a":0.7,"b":0.3}`), &old); err != nil || old.Plateaus != nil || len(old.Plateaus.Known()) != 0 {
		t.Fatalf("old model: %+v %v", old, err)
	}
	old.Plateaus.Tick(day0, &ShortfallSample{At: day0, Charge: true, OrderW: 3000, BatteryW: 2000})
}

// A battery that breaks and gives a steady 0.4-1 kW against a 5 kW order,
// night after night, is failing, not at its usual limit.
func TestFailingBatteryIsNeverNormal(t *testing.T) {
	for _, steadyHouse := range []bool{true, false} {
		for _, w := range []float64{400, 700, 1000} {
			p := &Plateaus{}
			at := day0
			for d := range 4 {
				at = day0.Add(time.Duration(d) * 24 * time.Hour)
				for i := range 3 * 720 {
					house := 600.0
					if !steadyHouse {
						house = 300 + 2700*(0.5+0.5*math.Sin(float64(i)/40))
					}
					battery := w + 10*math.Sin(float64(i))
					p.Tick(at, &ShortfallSample{At: at, Charge: true, OrderW: 5000, BatteryW: battery, BatteryA: f(battery / 190),
						GridW: f(house + battery + 5*math.Cos(float64(i))), GridAt: at})
					at = at.Add(5 * time.Second)
				}
				p.Tick(at.Add(time.Minute), nil)
			}
			if known := p.Known(); len(known) != 0 {
				t.Fatalf("%v W, steady house %v: a failing battery became normal: %+v", w, steadyHouse, known)
			}
		}
	}
	// A battery limit that gave most of one order does not explain a battery
	// that gives too little of a larger one.
	p := &Plateaus{}
	for d := range 3 {
		feed(p, day0.Add(time.Duration(d)*24*time.Hour), 60, shortfall{charge: false, orderW: 4000, a: f(12.6), batteryW: func(int) float64 { return 2400 }})
	}
	if _, ok := p.Explain(ShortfallSample{Charge: false, OrderW: 4000, BatteryW: 2400, BatteryA: f(12.6)}); !ok {
		t.Fatal("set-up plateau not trusted")
	}
	if known, ok := p.Explain(ShortfallSample{Charge: false, OrderW: 6000, BatteryW: 2400, BatteryA: f(12.6)}); ok {
		t.Fatalf("40 %% of the order sat on %+v", known)
	}
}

// A driver that resends a cached meter value keeps its reading fresh, and a
// frozen grid with a moving battery looks just like an import cap. Only a
// meter shown to be live makes a grid plateau.
func TestFrozenMeterMakesNoGridPlateau(t *testing.T) {
	for _, tc := range []struct {
		name   string
		grid   func(i int) float64
		gridAt func(at time.Time) time.Time
		steady bool
		want   bool
	}{
		{"live meter under a cap", func(i int) float64 { return 4316 + 40*math.Sin(float64(i)*1.7) }, func(at time.Time) time.Time { return at }, false, true},
		{"cached value resent", func(int) float64 { return 4316 }, func(at time.Time) time.Time { return at }, false, false},
		// A slower meter than the journal: a new measurement every 10 s or
		// 15 s, its value held in between. Still a live cap.
		{"meter every 10 s", func(i int) float64 { return 4316 + 40*math.Sin(float64(i/2)*1.7) }, slowMeter(10 * time.Second), false, true},
		{"meter every 15 s", func(i int) float64 { return 4316 + 40*math.Sin(float64(i/3)*1.7) }, slowMeter(15 * time.Second), false, true},
		{"meter every 20 s", func(i int) float64 { return 4316 + 40*math.Sin(float64(i/4)*1.7) }, slowMeter(20 * time.Second), false, true},
		{"meter every 60 s", func(i int) float64 { return 4316 + 40*math.Sin(float64(i/12)*1.7) }, slowMeter(time.Minute), false, false},
		{"meter's own time stands still", func(i int) float64 { return 4316 + 40*math.Sin(float64(i)*1.7) }, func(time.Time) time.Time { return day0 }, false, false},
		{"steady battery under a steady grid", func(i int) float64 { return 2600 + 40*math.Sin(float64(i)*1.7) }, func(at time.Time) time.Time { return at }, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Plateaus{}
			at := day0
			for i := range 240 {
				battery := 4316 - 300 - 2700*(0.5+0.5*math.Sin(float64(i)/7))
				if tc.steady {
					battery = 2000
				}
				p.Tick(at, &ShortfallSample{At: at, Charge: true, OrderW: 5000, BatteryW: battery, GridW: f(tc.grid(i)), GridAt: tc.gridAt(at)})
				at = at.Add(5 * time.Second)
			}
			p.Tick(at.Add(time.Minute), nil)
			got := false
			for _, s := range p.Series {
				got = got || s.Kind == LimitGridImport
			}
			if got != tc.want {
				t.Fatalf("grid run kept %v, want %v: %+v", got, tc.want, p.Series)
			}
		})
	}
}

// slowMeter is a meter that measures once per every, from day0.
func slowMeter(every time.Duration) func(time.Time) time.Time {
	return func(at time.Time) time.Time { return day0.Add(at.Sub(day0).Truncate(every)) }
}

// A slow meter still makes a trusted cap over three nights.
func TestSlowMeterCapIsTrusted(t *testing.T) {
	for _, every := range []time.Duration{10 * time.Second, 15 * time.Second} {
		p := &Plateaus{}
		for d := range 3 {
			at := day0.Add(time.Duration(d) * 24 * time.Hour)
			start := at
			for i := range 720 {
				meterAt := start.Add(at.Sub(start).Truncate(every))
				battery := 4316 - 300 - 2700*(0.5+0.5*math.Sin(float64(i)/7))
				grid := 4316 + 40*math.Sin(float64(meterAt.Unix()))
				p.Tick(at, &ShortfallSample{At: at, Charge: true, OrderW: 5000, BatteryW: battery, GridW: f(grid), GridAt: meterAt})
				at = at.Add(5 * time.Second)
			}
			p.Tick(at.Add(time.Minute), nil)
		}
		known, ok := p.Explain(ShortfallSample{Charge: true, OrderW: 5000, BatteryW: 2500, GridW: f(4320)})
		if !ok || known.Kind != LimitGridImport {
			t.Fatalf("a meter every %v: %+v ok=%v, series %+v", every, known, ok, p.Series)
		}
	}
}

// The planner plans with the limits of the band the battery is in now: a
// cold-weather limit never holds a warm battery, and a battery that reports
// no temperature takes only the limits learned without one.
func TestKnownAtKeepsTheBandOfTheTemperatureNow(t *testing.T) {
	p := &Plateaus{}
	at := day0
	cold, warm := f(4), f(14)
	for day := range 3 {
		start := day0.Add(time.Duration(day) * 24 * time.Hour)
		at = feed(p, start, 60, shortfall{a: f(22.4), tempC: cold, batteryW: func(int) float64 { return 4300 }})
		at = feed(p, at.Add(time.Hour), 60, shortfall{a: f(18), tempC: warm, batteryW: func(int) float64 { return 3500 }})
		at = feed(p, at.Add(time.Hour), 60, shortfall{a: f(25), batteryW: func(int) float64 { return 4800 }})
	}
	p.Tick(at, nil)
	byValue := func(known []Plateau, kind string) []float64 {
		var out []float64
		for _, k := range known {
			if k.Kind == kind {
				out = append(out, k.Value)
			}
		}
		return out
	}
	for _, c := range []struct {
		tempC *float64
		want  float64
	}{{f(7.5), 22.4}, {f(10), 18}, {f(19.9), 18}, {nil, 25}} {
		got := byValue(p.KnownAt(c.tempC), LimitBatteryCurrent)
		if len(got) != 1 || math.Abs(got[0]-c.want) > 0.5 {
			t.Fatalf("at %v: current limits %v, want one near %v", c.tempC, got, c.want)
		}
	}
	if got := p.KnownAt(f(31)); len(got) != 0 {
		t.Fatalf("a band with no runs has limits: %+v", got)
	}
	var none *Plateaus
	if got := none.KnownAt(cold); len(got) != 0 {
		t.Fatalf("no model has limits: %+v", got)
	}
}

func TestSteadyHouseUnderGridHoldIsNotAPackLimit(t *testing.T) {
	p := &Plateaus{}
	for d := range 4 {
		feed(p, day0.Add(time.Duration(d)*24*time.Hour), 60, shortfall{charge: true, grid: f(4320), a: f(15), batteryW: func(int) float64 { return 2820 }})
	}
	if len(p.Known()) == 0 {
		t.Fatal("diagnostics lost the measured plateau")
	}
	if got := p.KnownAt(nil); len(got) != 0 {
		t.Fatalf("ambiguous site hold promoted to battery limit: %+v", got)
	}
}

// A battery that eases off near full or near empty does so every day, so the
// verdict must know it. The planner must not: it would hold that power in
// every slot. A user's 9.4 kW battery was planned at 3.8 kW all night from
// what it took at 89 %, and at 2.8 kW out from what it gave at 11 %.
func TestOnlyLimitsFromTheMiddleOfTheBatteryReachThePlan(t *testing.T) {
	from := func(lo, perSample float64) func(int) float64 {
		return func(i int) float64 { return lo + perSample*float64(i) }
	}
	for _, c := range []struct {
		name   string
		charge bool
		soc    func(int) float64
		plans  bool
	}{
		{"charge near full", true, from(0.89, 0.0005), false},
		{"charge just above half", true, from(0.51, 0.0005), false},
		{"charge from near empty", true, from(0.12, 0.0005), true},
		{"charge from just under half to above it", true, from(0.49, 0.0005), true},
		{"discharge near empty", false, from(0.12, -0.0001), false},
		{"discharge just under half", false, from(0.49, -0.0005), false},
		{"discharge from near full", false, from(0.95, -0.0005), true},
		{"discharge from just above half to under it", false, from(0.51, -0.0005), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := &Plateaus{}
			s := shortfall{charge: c.charge, orderW: 6800, a: f(7.4), soc: c.soc, batteryW: func(i int) float64 { return 3800 + 10*math.Sin(float64(i)) }}
			for d := range 4 {
				feed(p, day0.Add(time.Duration(d)*24*time.Hour), 60, s)
			}
			if got := p.Known(); len(got) != 2 {
				t.Fatalf("known %+v, want the current and the power the battery showed", got)
			}
			// The verdict still explains the same shortfall.
			if _, ok := p.Explain(ShortfallSample{At: day0, Charge: c.charge, OrderW: 6800, BatteryW: 3800, BatteryA: f(7.4)}); !ok {
				t.Fatal("the shortfall is no longer explained")
			}
			want := 0
			if c.plans {
				want = 2
			}
			if got := p.KnownAt(nil); len(got) != want {
				t.Fatalf("the plan gets %+v, want %d limits", got, want)
			}
		})
	}
}

// Runs near full do not count toward a limit the plan takes, and do not
// replace one it has.
func TestRunsNearFullLeaveThePlansLimitAlone(t *testing.T) {
	p := &Plateaus{}
	run := func(day int, w, soc float64) {
		feed(p, day0.Add(time.Duration(day)*24*time.Hour), 60, shortfall{charge: true, orderW: 9400, batteryW: func(int) float64 { return w },
			soc: func(int) float64 { return soc }})
	}
	for d := range 4 {
		run(d, 7000, 0.3)
	}
	for d := 4; d < 12; d++ {
		run(d, 5000, 0.92)
	}
	if got := p.Known(); len(got) != 1 || math.Abs(got[0].Value-5000) > 1 {
		t.Fatalf("known %+v, want the newest level, 5 kW", got)
	}
	if got := p.KnownAt(nil); len(got) != 1 || math.Abs(got[0].Value-7000) > 1 || got[0].Seen != 4 {
		t.Fatalf("the plan gets %+v, want the 7 kW the battery held at 30 %%", got)
	}
}

// Runs stored before Core kept the SoC cannot say where they held, so they
// explain a shortfall and do not limit the plan. A box that learned its
// limits near full is free after the update, with nothing to reset.
func TestStoredRunsWithoutSoCDoNotLimitThePlan(t *testing.T) {
	const stored = `{"series":[{"direction":"charge","kind":"battery_power","runs":[
		{"pack_evidence":true,"start_ms":%d,"end_ms":%d,"median":3790,"samples":20},
		{"pack_evidence":true,"start_ms":%d,"end_ms":%d,"median":3795,"samples":20},
		{"pack_evidence":true,"start_ms":%d,"end_ms":%d,"median":3800,"samples":20}]}]}`
	var at []any
	for d := range 3 {
		start := day0.Add(time.Duration(d) * 24 * time.Hour)
		at = append(at, start.UnixMilli(), start.Add(2*time.Minute).UnixMilli())
	}
	var p Plateaus
	if err := json.Unmarshal([]byte(fmt.Sprintf(stored, at...)), &p); err != nil {
		t.Fatal(err)
	}
	if got := p.Known(); len(got) != 1 {
		t.Fatalf("known %+v, want the stored limit", got)
	}
	if got := p.KnownAt(nil); len(got) != 0 {
		t.Fatalf("the plan gets %+v from runs that do not say their SoC", got)
	}
	// What the box learns from now on is stored with its SoC.
	feed(&p, day0.Add(4*24*time.Hour), 60, shortfall{charge: true, batteryW: func(int) float64 { return 3790 }, soc: func(i int) float64 { return 0.2 + 0.001*float64(i) }})
	raw, err := json.Marshal(&p)
	if err != nil {
		t.Fatal(err)
	}
	var back Plateaus
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	runs := back.Series[0].Runs
	last := runs[len(runs)-1]
	if len(runs) != 4 || last.SoCMin == nil || last.SoCMax == nil || math.Abs(*last.SoCMin-0.2) > 1e-9 || math.Abs(*last.SoCMax-0.259) > 1e-9 {
		t.Fatalf("last run %+v, want SoC 0.2 to 0.259", last)
	}
}

// A battery that gives 88 % of any order has no limit at 88 % of the plan's:
// each lower plan would make a lower one. The plan keeps the first level, and
// a later order above it can still find a real limit.
func TestAShareOfTheOrderNeverLowersThePlanTwice(t *testing.T) {
	p := &Plateaus{}
	limit := func() float64 {
		w := 9400.0
		for _, k := range p.KnownAt(nil) {
			if k.Kind == LimitBatteryPower {
				w = min(w, k.Value)
			}
		}
		return w
	}
	night := func(day int, orderW, gives float64) {
		start := day0.Add(time.Duration(day) * 24 * time.Hour)
		for i := range 2 {
			feed(p, start.Add(time.Duration(i)*time.Hour), 60, shortfall{charge: true, orderW: orderW, a: f(gives / 400),
				batteryW: func(int) float64 { return gives }, soc: func(int) float64 { return 0.3 }})
		}
	}
	low := 9400.0
	for d := range 90 {
		order := limit()
		night(d, order, 0.88*order)
		low = min(low, limit())
	}
	if want := 0.88 * 9400; math.Abs(low-want) > 10 {
		t.Fatalf("the plan went down to %.0f W in 90 nights, want it to stop at %.0f W", low, want)
	}
	if got := p.Known(); len(got) == 0 {
		t.Fatal("the verdict no longer knows the battery's shortfall")
	}
}

// Under a peak-power tariff Core moves the order so the grid holds still. A
// battery that gives 88 % of it then shows a flat grid that is Core's doing,
// not a cap in the inverter. A real cap under the same moving order still
// makes a run.
func TestCoresOwnGridHoldIsNotAnInverterCap(t *testing.T) {
	const plannedGridW = 10500
	for _, c := range []struct {
		name  string
		gives func(orderW, houseW float64) float64
		cap   bool
	}{
		{"a share of the order", func(orderW, _ float64) float64 { return 0.88 * orderW }, false},
		{"an inverter that holds 8 kW", func(_, houseW float64) float64 { return 8000 - houseW }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := &Plateaus{}
			for d := range 4 {
				at := day0.Add(time.Duration(d) * 24 * time.Hour)
				for i := range 240 {
					house := 2200 + 1000*math.Sin(float64(i)/20)
					order := plannedGridW - house
					gives := c.gives(order, house) + 10*math.Sin(float64(3*i))
					p.Tick(at, &ShortfallSample{At: at, Charge: true, OrderW: order, BatteryW: gives, GridW: f(house + gives), GridAt: at, SoC: f(0.3)})
					at = at.Add(5 * time.Second)
				}
				p.Tick(at.Add(time.Minute), nil)
			}
			grid := 0
			for _, k := range p.KnownAt(nil) {
				if k.Kind == LimitGridImport {
					grid++
				}
			}
			if (grid == 1) != c.cap {
				t.Fatalf("known %+v, want an import cap: %v", p.KnownAt(nil), c.cap)
			}
		})
	}
}
