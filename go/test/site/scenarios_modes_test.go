//go:build unix

package site

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/control"
)

// m1-m4: one scenario for each control mode the others never select. Until
// 19 December 2026 every run selected planner_passive_arbitrage or
// self_consumption, so a plan that never used the battery in
// planner_arbitrage passed the whole rig.
func init() {
	scenarios = append(scenarios,
		scenario{name: "m1-25", dir: "m1-stop-batteries-25A", minutes: 6, run: func(c *runCtx) (map[string]any, error) { return m1(c, 25) }, judge: judgeM1},
		scenario{name: "m2-25", dir: "m2-peak-shaving-25A", minutes: 10, run: func(c *runCtx) (map[string]any, error) { return m2(c, 25) }, judge: judgeM2},
		scenario{name: "m3-16", dir: "m3-force-charge-16A", minutes: 6, run: func(c *runCtx) (map[string]any, error) { return m3(c, 16) }, judge: judgeM3},
		scenario{name: "m4-25", dir: "m4-arbitrage-evening-peak-25A", minutes: 30, run: func(c *runCtx) (map[string]any, error) { return m4(c, 25) }, judge: judgeM4})
	for name, source := range map[string]string{
		"m1-25": "mode coverage, 19 Dec 2026: no scenario selected idle",
		"m2-25": "mode coverage, 19 Dec 2026: no scenario selected peak_shaving",
		"m3-16": "mode coverage, 19 Dec 2026: no scenario selected charge",
		"m4-25": "field report 19 Dec 2026, v0.199.0-beta.1: the day's plan leaves a full battery unused through the evening peak",
	} {
		provenance[name] = struct {
			catalog []string
			sources []string
		}{nil, []string{source}}
	}
}

// Every mode the owner can select runs in the full set. The modes come from
// the stacks the scenarios ask for, not from a list kept beside them.
func TestEveryModeHasAScenario(t *testing.T) {
	ran := map[string][]string{}
	for _, sc := range scenarios {
		if sc.skip != "" {
			continue
		}
		dry := &runCtx{rundir: t.TempDir(), dry: func(spec stackSpec) {
			mode := (&stack{spec: spec}).mode()
			ran[mode] = append(ran[mode], sc.name)
		}}
		if _, err := sc.run(dry); !errors.Is(err, errDry) {
			t.Errorf("%s: a dry run returned %v", sc.name, err)
		}
	}
	for _, mode := range control.AllModes() {
		if len(ran[string(mode)]) == 0 {
			t.Errorf("no scenario selects %s", mode)
		}
		delete(ran, string(mode))
	}
	for mode, names := range ran {
		t.Errorf("%v select %q, which Core does not have", names, mode)
	}
}

// houseStep is what the house draws and its panels give for s seconds.
type houseStep struct {
	mark  string
	loadA float64
	pvW   float64
	s     float64
}

// steps runs the house through steps, each marked by its name.
func (st *stack) steps(steps []houseStep) error {
	for _, s := range steps {
		st.mark(s.mark)
		if err := st.setLoadsA(s.loadA); err != nil {
			return err
		}
		if err := st.event(houseEvent{Do: "pv", PVW: f64(s.pvW)}); err != nil {
			return err
		}
		sleepS(s.s)
	}
	return nil
}

// ---- M1. Stop batteries: the battery stands still whatever the house does ----

func m1(c *runCtx, fuse float64) (map[string]any, error) {
	err := with(c, stackSpec{fuseA: fuse, loadsW: houseA(6), socPct: 60, mode: string(control.ModeIdle)}, func(st *stack) error {
		if err := st.plug(0); err != nil {
			return err
		}
		sleepS(30)
		if err := st.steps([]houseStep{{"import", 6, 0, 60}, {"surplus", 2, 7000, 90}, {"night", 6, 0, 30}}); err != nil {
			return err
		}
		st.mark("charge_now")
		if err := st.chargeNow("garage", 16, "3p", 0); err != nil {
			return err
		}
		sleepS(90)
		st.mark("end")
		return nil
	})
	return map[string]any{"scenario": "m1", "fuse": fuse}, err
}

func judgeM1(d *runData) (metrics, []criterion) {
	t0, t1 := d.marks["import"], d.marks["end"]
	surplus := d.window(d.marks["surplus"]+30, d.marks["night"])
	car := d.window(t1-30, t1)
	most := maxOf(d.window(t0, t1), func(r *sample) float64 { return math.Abs(r.BatW) })
	m := metrics{"battery_max_w": math.Round(most),
		"surplus_grid_w": math.Round(meanOf(surplus, func(r *sample) float64 { return r.SiteW })),
		"car_w":          math.Round(meanOf(car, func(r *sample) float64 { return carW(r, 0) }))}
	return m, []criterion{
		crit("the surplus is sold", len(surplus) > 0 && meanOf(surplus, func(r *sample) float64 { return r.SiteW }) <= -5000),
		crit("the car charges", len(car) > 0 && meanOf(car, func(r *sample) float64 { return carW(r, 0) }) >= 10000),
		crit("the battery stays within 100 W of rest", most <= 100),
		crit("fuse holds", !anyBlown(d.samples)),
	}
}

// ---- M2. Peak shaving: the battery takes what the house draws over the limit ----

const (
	m2LimitW = 4000.0
	// The rig's grid tolerance, and the meter's share of noise.
	m2SlackW = 150.0
)

func m2(c *runCtx, fuse float64) (map[string]any, error) {
	err := with(c, stackSpec{fuseA: fuse, loadsW: houseA(3), socPct: 60, mode: string(control.ModePeakShaving)}, func(st *stack) error {
		if err := st.post("/api/peak_limit", map[string]any{"peak_limit_w": m2LimitW}, nil); err != nil {
			return err
		}
		sleepS(30)
		// House 2.1 kW, 6.9 kW, 2.1 kW; then 6 kW of sun, gone again.
		if err := st.steps([]houseStep{{"under", 3, 0, 60}, {"peak", 10, 0, 120}, {"after_peak", 3, 0, 120},
			{"sun", 3, 6000, 90}, {"after_sun", 3, 0, 120}}); err != nil {
			return err
		}
		st.mark("end")
		return nil
	})
	return map[string]any{"scenario": "m2", "fuse": fuse, "peak_limit_w": m2LimitW}, err
}

func judgeM2(d *runData) (metrics, []criterion) {
	mean := func(from, to string, settleS float64, f func(*sample) float64) float64 {
		return meanOf(d.window(d.marks[from]+settleS, d.marks[to]), f)
	}
	grid := func(r *sample) float64 { return r.SiteW }
	bat := func(r *sample) float64 { return r.BatW }
	peak := d.window(d.marks["peak"]+30, d.marks["after_peak"])
	m := metrics{
		"under_battery_w":      math.Round(mean("under", "peak", 0, bat)),
		"peak_grid_max_w":      math.Round(maxOf(peak, grid)),
		"peak_battery_w":       math.Round(mean("peak", "after_peak", 30, bat)),
		"after_peak_battery_w": math.Round(mean("after_peak", "sun", 60, bat)),
		"sun_grid_w":           math.Round(mean("sun", "after_sun", 45, grid)),
		"sun_battery_w":        math.Round(mean("sun", "after_sun", 45, bat)),
		"after_sun_battery_w":  math.Round(mean("after_sun", "end", 60, bat)),
		"after_sun_grid_w":     math.Round(mean("after_sun", "end", 60, grid)),
	}
	abs := func(k string) float64 { return math.Abs(m[k].(float64)) }
	return m, []criterion{
		crit("the battery rests while import is under the limit", abs("under_battery_w") <= m2SlackW),
		crit("import is at the limit within 30 s of the peak", len(peak) > 0 && maxOf(peak, grid) <= m2LimitW+m2SlackW),
		crit("the battery keeps the rest of its energy: it takes only what is over the limit", m["peak_battery_w"].(float64) >= -(3*10*volt-m2LimitW)-m2SlackW),
		crit("the battery rests again after the peak", abs("after_peak_battery_w") <= m2SlackW),
		crit("the battery takes the surplus", abs("sun_grid_w") <= m2SlackW && m["sun_battery_w"].(float64) >= 3000),
		crit("no grid charging once the sun is gone", m["after_sun_battery_w"].(float64) <= m2SlackW),
		crit("fuse holds", !anyBlown(d.samples)),
	}
}

// ---- M3. Charge: the battery fills as fast as the fuse allows ----

// m3LearnS is how far into the first room the battery may take to full power,
// 75 s after a start. Core does not know yet that the battery is on three
// phases, so each rise must fit the fuse on one, and it waits 20 s for the
// meter to show the rise before. Two rises tell it.
const m3LearnS = 45

func m3(c *runCtx, fuse float64) (map[string]any, error) {
	err := with(c, stackSpec{fuseA: fuse, loadsW: houseA(3), socPct: 40, mode: string(control.ModeCharge)}, func(st *stack) error {
		sleepS(30)
		// 3 A leaves the battery its 5 kW on 16 A; 13 A leaves it 2.1 kW.
		if err := st.steps([]houseStep{{"room", 3, 0, 90}, {"tight", 13, 0, 120}, {"room_again", 3, 0, 90}}); err != nil {
			return err
		}
		st.mark("end")
		return nil
	})
	return map[string]any{"scenario": "m3", "fuse": fuse}, err
}

func judgeM3(d *runData) (metrics, []criterion) {
	fuse := d.metaF("fuse")
	bat := func(r *sample) float64 { return r.BatW }
	tTight, tAgain, t1 := d.marks["tight"], d.marks["room_again"], d.marks["end"]
	over, _ := d.runsOver(tTight, tAgain, fuse)
	m := metrics{
		"room_battery_w":       math.Round(meanOf(d.window(d.marks["room"]+m3LearnS, tTight), bat)),
		"tight_battery_w":      math.Round(meanOf(d.window(tTight+30, tAgain), bat)),
		"room_again_battery_w": math.Round(meanOf(d.window(tAgain+45, t1), bat)),
		"over_fuse_longest_s":  over,
		"max_i":                round(maxOf(d.window(tTight, tAgain), maxAbsI), 2),
	}
	tight := m["tight_battery_w"].(float64)
	return m, []criterion{
		crit("the battery charges at full power with room, 75 s after a start", m["room_battery_w"].(float64) >= 4700),
		// The battery's 2 s, meter and tick (2 + 2 s) and 3 s.
		crit("over the fuse at most 9 s after the house steps", over <= 9),
		crit("the battery keeps charging in the room that is left", tight >= 1000 && tight <= (fuse-13)*3*volt+m2SlackW),
		crit("full power again when the room is back", m["room_again_battery_w"].(float64) >= 4700),
		crit("fuse holds", !anyBlown(d.samples)),
	}
}

// ---- M4. Arbitrage on the evening before tomorrow's prices: the battery sells into the peak ----

// m4SEKPerKWh is a winter day, by the hour: a cheap night, dear from six, the
// dearest at 17. FTW sees no price past midnight: tomorrow's are not out.
// No hour left of the day is cheap enough to fill the battery again, so a
// plan that asks the evening's price for the energy left does not sell.
var m4SEKPerKWh = [24]float64{
	0.40, 0.40, 0.40, 0.40, 0.40, 0.40,
	2.80, 2.80, 2.80, 2.80, 2.80, 2.80, 2.80, 2.80, 2.80, 2.80, 2.80,
	3.50, 3.00, 3.00, 3.00,
	2.80, 2.80, 2.80,
}

const (
	m4PeakHour  = 17
	m4PeakHours = 4
	m4SoCPct    = 90.0
	m4TariffOre = 50.0
	// More than the house is forecast to use until midnight, so some is
	// left to sell.
	m4BatteryWh = 30000.0
	// What it gives from 90 % down to FTW's 10 % floor.
	m4UsableKWh = 24.0
)

// m4 starts FTW in the last quarter or so before the evening peak with a
// full battery. A plan that values the energy left at midnight at the
// evening's own price holds it through the peak; the battery can be filled
// again at the night's price, so it should sell at the peak's.
func m4(c *runCtx, fuse float64) (map[string]any, error) {
	// 17:00 on FTW's clock is a quarter at least 6 min away: FTW starts and
	// plans first.
	peak := time.Now().Add(6 * time.Minute).Truncate(15 * time.Minute).Add(15 * time.Minute)
	midnight := peak.Add(-m4PeakHour * time.Hour)
	var sek []float64
	for _, p := range m4SEKPerKWh {
		sek = append(sek, p, p, p, p)
	}
	spec := stackSpec{fuseA: fuse, loadsW: houseA(1), socPct: m4SoCPct, mode: string(control.ModePlannerArbitrage),
		replay: &replayStack{batteryWh: m4BatteryWh, midnight: midnight, zone: "SE4", tariff: m4TariffOre,
			prices: &replayPrices{from: midnight, sek: sek, next: len(sek), nextAt: midnight.Add(48 * time.Hour)}}}
	err := with(c, spec, func(st *stack) error {
		f, err := os.Create(filepath.Join(st.rundir, "plan.jsonl"))
		if err != nil {
			return err
		}
		defer f.Close()
		st.mark("start")
		end := peak.Add(6 * time.Minute)
		peakMarked := false
		for time.Now().Before(end) {
			if !peakMarked && !time.Now().Before(peak) {
				st.mark("peak")
				peakMarked = true
			}
			var p struct {
				Plan *struct {
					Actions []c0Action `json:"actions"`
				} `json:"plan"`
			}
			if st.get("/api/mpc/plan", &p) == nil && p.Plan != nil && len(p.Plan.Actions) > 0 {
				b, _ := json.Marshal(c0Poll{T: now(), Actions: p.Plan.Actions})
				f.Write(append(b, '\n'))
			}
			sleepS(10)
		}
		st.mark("end")
		return nil
	})
	return map[string]any{"scenario": "m4", "fuse": fuse, "peak": float64(peak.UnixMilli()) / 1000}, err
}

// m4PeakShare is the part of the battery a plan sells into the peak, of the
// usable energy it does not keep for the house before or after it.
func m4PeakShare(peakKWh, keptKWh float64) float64 {
	free := m4UsableKWh - keptKWh
	if free <= 0 {
		return 1
	}
	return peakKWh / free
}

func judgeM4(d *runData) (metrics, []criterion) {
	tPeak, t1 := d.metaF("peak"), d.marks["end"]
	var before []c0Poll
	readLines(filepath.Join(d.dir, "plan.jsonl"), func(b []byte) {
		var p c0Poll
		if json.Unmarshal(b, &p) == nil && p.T < tPeak {
			before = append(before, p)
		}
	})
	// What each plan made before the peak takes from the battery in it, as
	// a share of what the plan does not keep for the house outside it. The
	// house's forecast comes from FTW's load model, which reads the fast
	// clock's hour, not the replay's: from one run to the next it wants 7.5
	// to 9.4 kWh of the battery after the peak. Covering it beats selling at
	// the peak (2.80 SEK plus the tariff against 3.00), so a fixed share of
	// the usable 24 kWh failed plans that did the best thing.
	var sold, shares []float64
	lastMs := 0.0
	for _, p := range before {
		kWh, kept := 0.0, 0.0
		for _, a := range p.Actions {
			start, h := float64(a.SlotStartMs)/1000, a.SlotLenMin/60
			if a.BatteryW < 0 {
				if start >= tPeak && start < tPeak+m4PeakHours*3600 {
					kWh -= a.BatteryW * h / 1000
				} else {
					kept -= a.BatteryW * h / 1000
				}
			}
			lastMs = math.Max(lastMs, float64(a.SlotStartMs)/1000+h*3600)
		}
		sold = append(sold, round(kWh, 2))
		shares = append(shares, m4PeakShare(kWh, kept))
	}
	planned, share := 0.0, 0.0
	if len(sold) > 0 {
		planned, share = slices.Min(sold), slices.Min(shares)
	}
	// A minute for the plan's slot to become the battery's order.
	w := d.window(tPeak+60, t1)
	batW, gridW := meanOf(w, func(r *sample) float64 { return r.BatW }), meanOf(w, func(r *sample) float64 { return r.SiteW })
	m := metrics{"plans_before_peak": len(before), "planned_peak_discharge_min_kwh": planned, "usable_kwh": m4UsableKWh,
		"planned_peak_share_min": round(share, 2),
		"plan_ends_h_after_peak": round((lastMs-tPeak)/3600, 2),
		"peak_battery_w":         math.Round(batW), "peak_grid_w": math.Round(gridW)}
	return m, []criterion{
		crit("a plan before the peak that ends where the known prices do", len(before) > 0 && math.Abs(lastMs-(tPeak+(24-m4PeakHour)*3600)) < 1), // the setup
		crit("every plan before the peak uses most of the battery in it", len(before) > 0 && share >= 0.6),
		crit("the battery discharges in the dearest hour", len(w) > 0 && batW <= -3000),
		crit("the battery sells what the house does not use", len(w) > 0 && gridW <= -2000),
		crit("fuse holds", !anyBlown(d.samples)),
	}
}
