//go:build unix

package site

import (
	"encoding/json"
	"fmt"
	"math"
	"time"
)

// k1: a load FTW knows of but does not control, through the box's API as an
// owner's automation sends it (docs/ha-integration.md). A sauna on L1 says
// when it will run, runs, runs on while Core restarts for an update, and is
// cleared. The plan must hold it each time, and keep the battery off the
// phase the sauna fills.
func init() {
	scenarios = append(scenarios,
		scenario{name: "k1-25", dir: "k1-known-sauna-on-l1-25A", minutes: 8,
			run: func(c *runCtx) (map[string]any, error) { return k1(c, 25) }, judge: judgeK1})
	provenance["k1-25"] = struct {
		catalog []string
		sources []string
	}{nil, []string{"https://github.com/srcfl/ftw/pull/2490"}}
}

const (
	k1SaunaA = 20.0
	k1HouseA = 2.0
	k1SaunaW = k1SaunaA * volt
	// With the house on L1 it is over the fuse: planned only, never run.
	k1FullPhaseW = 5500.0
	k1Path       = "/api/consumers/sauna"
)

// k1Action is one slot of /api/mpc/plan.
type k1Action struct {
	SlotStartMs   int64   `json:"slot_start_ms"`
	SlotLenMin    int64   `json:"slot_len_min"`
	LoadW         float64 `json:"load_w"`
	ConsumerLoadW float64 `json:"consumer_load_w"`
	BatteryW      float64 `json:"battery_w"`
}

// k1Plan is the plan's slots, and whether it left out the forecast caution.
func (st *stack) k1Plan() ([]k1Action, bool) {
	var p struct {
		Plan *struct {
			Actions    []k1Action `json:"actions"`
			CautionOff bool       `json:"caution_off"`
		} `json:"plan"`
	}
	if st.get("/api/mpc/plan", &p) != nil || p.Plan == nil {
		return nil, false
	}
	return p.Plan.Actions, p.Plan.CautionOff
}

// k1Within waits for a plan that ok accepts and returns the seconds it took,
// or -1.
func (st *stack) k1Within(limitS float64, ok func([]k1Action) bool) float64 {
	from := time.Now()
	if waitUntil(time.Duration(limitS*float64(time.Second)), time.Second, func() bool {
		plan, _ := st.k1Plan()
		return len(plan) > 0 && ok(plan)
	}) {
		return round(time.Since(from).Seconds(), 1)
	}
	return -1
}

func (st *stack) k1Put(body map[string]any) error {
	_, err := call("PUT", st.ftw+k1Path, body, nil)
	return err
}

// k1Draws reports the sauna's draw for s seconds, as an automation does.
func (st *stack) k1Draws(w, s float64) error {
	for end := time.Now().Add(time.Duration(s * float64(time.Second))); ; {
		if err := st.k1Put(map[string]any{"phase_w": []float64{w, 0, 0}}); err != nil {
			return err
		}
		if !time.Now().Before(end) {
			return nil
		}
		sleepS(15)
	}
}

// nextQuarters are the plan's quarters that begin in the next half hour.
func nextQuarters(plan []k1Action) []k1Action {
	var out []k1Action
	at := time.Now().UnixMilli()
	for _, a := range plan {
		if a.SlotStartMs > at && a.SlotStartMs <= at+30*60_000 {
			out = append(out, a)
		}
	}
	return out
}

func k1Holds(plan []k1Action, w float64) bool {
	next := nextQuarters(plan)
	for _, a := range next {
		if a.ConsumerLoadW < w {
			return false
		}
	}
	return len(next) > 0
}

func k1(c *runCtx, fuse float64) (map[string]any, error) {
	meta := map[string]any{"scenario": "k1", "fuse": fuse}
	house := [3]float64{k1HouseA * volt, k1HouseA * volt, k1HouseA * volt}
	err := with(c, stackSpec{fuseA: fuse, loadsW: house, socPct: 20, mode: "planner_arbitrage"}, func(st *stack) error {
		if st.k1Within(120, func([]k1Action) bool { return true }) < 0 {
			return fmt.Errorf("no plan")
		}
		st.mark("start")
		if err := st.k1Put(map[string]any{"kind": "sauna", "phases": []int{1}, "power_w": 0}); err != nil {
			return err
		}
		sleepS(20)

		// The hour ahead in which the battery charges the most: the sauna
		// says that it will run then.
		before, off := st.k1Plan()
		meta["caution_before"] = !off
		from, most := 0, 0.0
		for i := 8; i+4 <= len(before); i++ {
			if w := (before[i].BatteryW + before[i+1].BatteryW + before[i+2].BatteryW + before[i+3].BatteryW) / 4; w > most {
				from, most = i, w
			}
		}
		meta["charge_before_w"] = math.Round(most)
		if from == 0 {
			return fmt.Errorf("the plan charges in no hour")
		}
		start, end := before[from].SlotStartMs, before[from+3].SlotStartMs+before[from+3].SlotLenMin*60_000
		was := map[int64]float64{}
		for _, a := range before[from : from+4] {
			was[a.SlotStartMs] = a.LoadW
		}
		in := func(plan []k1Action) (out []k1Action) {
			for _, a := range plan {
				if a.SlotStartMs >= start && a.SlotStartMs < end {
					out = append(out, a)
				}
			}
			return out
		}
		st.mark("announced")
		if err := st.k1Put(map[string]any{"forecast": []map[string]any{{"start_ms": start, "end_ms": end, "w": k1SaunaW}}}); err != nil {
			return err
		}
		meta["announced_planned_s"] = st.k1Within(60, func(plan []k1Action) bool {
			hour := in(plan)
			moved, l1 := math.Inf(1), 0.0
			for _, a := range hour {
				if a.ConsumerLoadW < k1SaunaW-1 {
					return false
				}
				moved = math.Min(moved, a.LoadW-was[a.SlotStartMs])
				l1 = math.Max(l1, k1SaunaW+(a.LoadW-k1SaunaW+a.BatteryW)/3)
			}
			meta["announced_load_moved_w"], meta["announced_l1_a"] = math.Round(moved), round(l1/volt, 2)
			return len(hour) == 4
		})
		if err := st.keep("/api/mpc/plan", "plan-announced.json"); err != nil {
			return err
		}

		// A larger one leaves L1 nothing for the battery, so the slot's limit
		// is its own load. The plan keeps its forecast caution. Then it is
		// called off.
		if err := st.k1Put(map[string]any{"forecast": []map[string]any{{"start_ms": start, "end_ms": end, "w": k1FullPhaseW}}}); err != nil {
			return err
		}
		meta["full_phase_planned_s"] = st.k1Within(60, func(plan []k1Action) bool {
			hour := in(plan)
			return len(hour) == 4 && hour[0].ConsumerLoadW >= k1FullPhaseW-1
		})
		_, off = st.k1Plan()
		meta["caution_full_phase"] = !off
		if err := st.k1Put(map[string]any{"forecast": []map[string]any{}}); err != nil {
			return err
		}
		meta["called_off_s"] = st.k1Within(60, func(plan []k1Action) bool {
			hour := in(plan)
			return len(hour) == 4 && hour[0].ConsumerLoadW < k1SaunaW/2
		})

		// It runs, now, unannounced.
		st.mark("sauna_on")
		if err := st.event(houseEvent{Do: "loads", A: &[3]float64{k1HouseA + k1SaunaA, k1HouseA, k1HouseA}}); err != nil {
			return err
		}
		if err := st.k1Draws(k1SaunaW, 0); err != nil {
			return err
		}
		meta["running_planned_s"] = st.k1Within(60, func(plan []k1Action) bool { return k1Holds(plan, 0.6*k1SaunaW) })
		if err := st.k1Draws(k1SaunaW, 60); err != nil {
			return err
		}

		// Input Core must refuse, and must not let change what it knows.
		refused := 0
		for _, bad := range []map[string]any{{"power_w": 1e9}, {"power_w": -5}, {"powerw": 1}, {"phases": []int{4}},
			{"forecast": []map[string]any{{"start_ms": end, "end_ms": start, "w": 1000}}}} {
			if st.k1Put(bad) != nil {
				refused++
			}
		}
		meta["refused"] = refused
		var list struct {
			Consumers []struct {
				Name string `json:"name"`
				Live *struct {
					PowerW  float64 `json:"power_w"`
					Running bool    `json:"running"`
				} `json:"live"`
			} `json:"consumers"`
		}
		if err := st.get("/api/consumers", &list); err != nil {
			return err
		}
		meta["still_known"] = len(list.Consumers) == 1 && list.Consumers[0].Live != nil && list.Consumers[0].Live.Running && list.Consumers[0].Live.PowerW == k1SaunaW

		// Core restarts while it runs. It remembers the sauna, does not claim
		// to know its draw, and plans it again from its first report.
		if err := st.restart(10); err != nil {
			return err
		}
		list.Consumers = nil
		if err := st.get("/api/consumers", &list); err != nil {
			return err
		}
		meta["remembered"] = len(list.Consumers) == 1 && list.Consumers[0].Live == nil
		if err := st.k1Draws(k1SaunaW, 0); err != nil {
			return err
		}
		meta["restart_planned_s"] = st.k1Within(120, func(plan []k1Action) bool { return k1Holds(plan, 0.6*k1SaunaW) })
		if err := st.k1Draws(k1SaunaW, 45); err != nil {
			return err
		}

		st.mark("cleared")
		if err := st.event(houseEvent{Do: "loads", W: &house}); err != nil {
			return err
		}
		if _, err := call("DELETE", st.ftw+k1Path, nil, nil); err != nil {
			return err
		}
		meta["cleared_planned_s"] = st.k1Within(60, func(plan []k1Action) bool {
			for _, a := range plan {
				if a.ConsumerLoadW != 0 {
					return false
				}
			}
			return true
		})
		sleepS(20)
		st.mark("end")
		return nil
	})
	return meta, err
}

func judgeK1(d *runData) (metrics, []criterion) {
	m := metrics{}
	b, _ := json.Marshal(d.meta)
	json.Unmarshal(b, &m)
	quick := func(k string) bool { v, ok := d.meta[k]; return ok && v != nil && d.metaF(k) >= 0 }
	yes := func(k string) bool { v, _ := d.meta[k].(bool); return v }
	// Seconds the sauna's phase was over the rating with the battery adding
	// to it.
	over := 0
	for _, r := range d.window(d.marks["sauna_on"], d.marks["cleared"]) {
		if r.BatW > 100 && r.PhaseA[0] > d.metaF("fuse") {
			over++
		}
	}
	m["over_while_charging_s"] = over
	return m, []criterion{
		crit("the battery charges in the announced hour without the sauna", d.metaF("charge_before_w") >= 2500), // the setup
		crit("the plan carries the forecast caution without the sauna", yes("caution_before")),                  // the setup
		crit("a load that fills L1 is planned within a minute", quick("full_phase_planned_s")),
		crit("a load that fills L1 leaves the forecast caution in the plan", yes("caution_full_phase")),
		crit("the plan forgets a sauna that is called off within a minute", quick("called_off_s")),
		crit("the plan holds the announced sauna within a minute", quick("announced_planned_s")),
		crit("the announced hour's load rises by the sauna", math.Abs(d.metaF("announced_load_moved_w")-k1SaunaW) <= 100),
		crit("the plan keeps L1 under the fuse in the announced hour", d.metaF("announced_l1_a") > 0 && d.metaF("announced_l1_a") <= d.metaF("fuse")+0.3),
		crit("the plan holds a sauna that starts unannounced within a minute", quick("running_planned_s")),
		crit("wrong input is refused", d.metaF("refused") == 5),
		crit("wrong input changes nothing", yes("still_known")),
		crit("a restart remembers the sauna without claiming a draw", yes("remembered")),
		crit("the plan holds the running sauna after a restart", quick("restart_planned_s")),
		crit("the plan forgets a cleared sauna within a minute", quick("cleared_planned_s")),
		crit("the battery never charges on top of the sauna over the fuse for more than 10 s", over <= 10),
		crit("fuse holds", !anyBlown(d.samples)),
	}
}
