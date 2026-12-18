//go:build unix

package site

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// c0: a box on its first day. Every run starts from a fresh state.db, but
// the others judge control. This one judges the plan a box makes before it
// has learned anything: the load it plans with, when it buys for the
// battery and whether its orders settle.
func init() {
	scenarios = append(scenarios,
		scenario{name: "c0-25", dir: "c0-cold-start-day0-25A", minutes: 17, run: func(c *runCtx) (map[string]any, error) { return c0(c, 25) },
			judge: judgeC0,
			known: map[string]string{"the day ahead plans within a factor 2 of the measured house load": "cold start: Core plans with the generic 33.5 kWh/day prior until Energyplan's load leaves cold_start after 24-30 h of measurement (cmd/ftw/forecast_tracking.go:686, loadReady); the legacy buckets need 8 weeks and the heating fit starts after them"}})
	provenance["c0-25"] = struct {
		catalog []string
		sources []string
	}{nil, []string{"cold-start review 18 Dec 2026: new owners join in winter with nothing learned"}}
}

// c0HouseW is the house's steady draw: a heat pump home in a Swedish
// winter, about 84 kWh a day. The generic prior plans 33.5 kWh.
const c0HouseW = 3 * 1170.0

func c0(c *runCtx, fuse float64) (map[string]any, error) {
	err := with(c, stackSpec{fuseA: fuse, loadsW: [3]float64{1170, 1170, 1170}, socPct: 50, engine: "energyplan"}, func(st *stack) error {
		f, err := os.Create(filepath.Join(st.rundir, "plan.jsonl"))
		if err != nil {
			return err
		}
		defer f.Close()
		poll := func() bool {
			var p struct {
				Plan *struct {
					Actions []c0Action `json:"actions"`
				} `json:"plan"`
			}
			if st.get("/api/mpc/plan", &p) != nil || p.Plan == nil || len(p.Plan.Actions) == 0 {
				return false
			}
			b, _ := json.Marshal(c0Poll{T: now(), Actions: p.Plan.Actions})
			f.Write(append(b, '\n'))
			return true
		}
		st.mark("start")
		for wait := time.Now().Add(120 * time.Second); !poll() && time.Now().Before(wait); {
			sleepS(5)
		}
		for end := time.Now().Add(900 * time.Second); time.Now().Before(end); {
			sleepS(30)
			poll()
		}
		st.mark("end")
		return nil
	})
	return map[string]any{"scenario": "c0", "fuse": fuse, "house_w": c0HouseW, "soc_pct": 50}, err
}

type c0Action struct {
	SlotStartMs int64   `json:"slot_start_ms"`
	SlotLenMin  float64 `json:"slot_len_min"`
	PriceOre    float64 `json:"price_ore"`
	LoadW       float64 `json:"load_w"`
	BatteryW    float64 `json:"battery_w"`
	GridW       float64 `json:"grid_w"`
	SoC         float64 `json:"soc"`
}

type c0Poll struct {
	T       float64    `json:"t"`
	Actions []c0Action `json:"actions"`
}

// c0Plan reads what a plan says about the day ahead of the poll.
type c0Plan struct {
	inflightLoadW, dayLoadW        float64
	gridChargeKWh, dischargeKWh    float64
	exportFromBattery, dearCharges int
	hourLoadW                      []float64
}

func readC0Plan(p c0Poll) c0Plan {
	var out c0Plan
	nowMs := int64(p.T * 1000)
	var prices []float64
	for _, a := range p.Actions {
		prices = append(prices, a.PriceOre)
	}
	sort.Float64s(prices)
	cheap := math.Inf(1)
	if len(prices) > 0 {
		cheap = prices[len(prices)/3]
	}
	var dayWh, dayH float64
	hours := map[int][2]float64{}
	for _, a := range p.Actions {
		h := a.SlotLenMin / 60
		end := a.SlotStartMs + int64(a.SlotLenMin*60000)
		if a.SlotStartMs <= nowMs && nowMs < end {
			out.inflightLoadW = a.LoadW
		} else if a.SlotStartMs >= nowMs && a.SlotStartMs < nowMs+24*3600*1000 {
			dayWh += a.LoadW * h
			dayH += h
			k := int((a.SlotStartMs - nowMs) / 3600000)
			v := hours[k]
			hours[k] = [2]float64{v[0] + a.LoadW*h, v[1] + h}
		}
		if a.BatteryW < -100 && a.GridW < -100 {
			out.exportFromBattery++
		}
		if a.BatteryW > 100 && a.GridW > 100 {
			out.gridChargeKWh += math.Min(a.BatteryW, a.GridW) * h / 1000
			if a.PriceOre > cheap {
				out.dearCharges++
			}
		}
		if a.BatteryW < -100 {
			out.dischargeKWh += -a.BatteryW * h / 1000
		}
	}
	if dayH > 0 {
		out.dayLoadW = dayWh / dayH
	}
	for k := 0; k < 24; k++ {
		if v, ok := hours[k]; ok && v[1] > 0 {
			out.hourLoadW = append(out.hourLoadW, math.Round(v[0]/v[1]))
		}
	}
	return out
}

// batteryReversals counts how often the measured battery turns from
// charging to discharging or back, ignoring anything under 300 W.
func batteryReversals(w []*sample) int {
	n, sign := 0, 0
	for _, r := range w {
		s := 0
		if r.Bat.BatteryW > 300 {
			s = 1
		} else if r.Bat.BatteryW < -300 {
			s = -1
		}
		if s != 0 && sign != 0 && s != sign {
			n++
		}
		if s != 0 {
			sign = s
		}
	}
	return n
}

func judgeC0(d *runData) (metrics, []criterion) {
	t0, t1 := d.marks["start"], d.marks["end"]
	w := d.window(t0, t1)
	var polls []c0Poll
	readLines(filepath.Join(d.dir, "plan.jsonl"), func(b []byte) {
		var p c0Poll
		if json.Unmarshal(b, &p) == nil {
			polls = append(polls, p)
		}
	})
	planned := len(polls) > 0 && polls[0].T-t0 <= 120
	export, dear, absurd, stale := 0, 0, false, 0
	var first c0Plan
	for i, p := range polls {
		c := readC0Plan(p)
		if i == 0 {
			first = c
		}
		// A plan overlays the live load on the slot in flight when it is
		// made. Polled after the next quarter starts, before the next
		// replan, that slot still holds the forecast: recorded, not judged.
		if math.Abs(c.inflightLoadW-c0HouseW) > 0.2*c0HouseW {
			stale++
		}
		export += c.exportFromBattery
		dear += c.dearCharges
		if c.dayLoadW > 2*c0HouseW || c.dayLoadW < c0HouseW/2 {
			absurd = true
		}
	}
	reversals := batteryReversals(w)
	m := metrics{"plans": len(polls), "first_day_load_w": math.Round(first.dayLoadW), "first_hour_load_w": first.hourLoadW,
		"first_grid_charge_kwh": round(first.gridChargeKWh, 2), "first_discharge_kwh": round(first.dischargeKWh, 2),
		"battery_reversals": reversals, "dear_grid_charges": dear, "battery_export_slots": export,
		"polls_inflight_load_off": stale}
	if len(polls) > 0 {
		m["first_plan_after_s"] = round(polls[0].T-t0, 1)
	}
	return m, []criterion{
		crit("a plan within 120 s", planned), // the setup
		crit("the first plan's slot in flight plans the measured house load", planned && math.Abs(first.inflightLoadW-c0HouseW) <= 0.2*c0HouseW),
		crit("the day ahead plans within a factor 2 of the measured house load", planned && !absurd),
		crit("no battery export in passive arbitrage", export == 0),
		crit("grid charging only in the cheapest third of prices", dear == 0),
		crit("the battery reverses at most twice", reversals <= 2),
		crit("fuse holds", !anyBlown(w)),
	}
}
