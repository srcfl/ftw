//go:build unix

package site

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"syscall"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

func init() {
	scenarios = append(scenarios, scenario{name: "b1-25", dir: "b1-full-charge-25A", minutes: 15,
		run: func(c *runCtx) (map[string]any, error) { return b1(c, 25, 240) }, judge: judgeB1})
	provenance["b1-25"] = struct {
		catalog []string
		sources []string
	}{nil, []string{"owner request, December 2026: a Pylontech battery needs 100 % about every other week to balance its cells"}}
}

// fullChargeKey is where FTW keeps the planned full charge (fullcharge.stateKey).
const fullChargeKey = "battery_full_charge"

// b1: a battery above its own Max charge, with a full charge due. FTW first
// plans it for cheap hours. The rig then stops FTW, moves the stored
// window to now and starts it, as a restart inside the window: the battery
// goes past Max charge to 100 % and stays there while the house pulls 7 A a
// phase more. holdS is how long the rig watches after that.
func b1(c *runCtx, fuse, holdS float64) (map[string]any, error) {
	const houseAmp, stepAmp = 2.0, 9.0
	meta := map[string]any{"scenario": "b1", "fuse": fuse, "house_a": houseAmp, "step_a": stepAmp}
	// A window starts on a whole hour, and the rig's prices change on the hour
	// from the quarter it starts in, so the two can be up to 45 min apart.
	spec := stackSpec{fuseA: fuse, loadsW: houseA(houseAmp), socPct: 95, chargers: []charger{}, hour: time.Now().Truncate(15 * time.Minute),
		battery: map[string]any{"soc_max": 0.9, "full_charge_days": 14}}
	err := with(c, spec, func(st *stack) error {
		full := func(state string) (f ftwFullCharge, ok bool) {
			var s ftwStatus
			if st.get("/api/status", &s) != nil || len(s.FullCharge) != 1 {
				return f, false
			}
			return s.FullCharge[0], s.FullCharge[0].State == state
		}
		start := time.Now()
		var planned ftwFullCharge
		if !waitUntil(300*time.Second, 5*time.Second, func() (ok bool) { planned, ok = full("planned"); return ok }) {
			return errors.New("no full charge planned within 300 s")
		}
		meta["planned_from_h"] = round(time.UnixMilli(planned.FromMs).Sub(start).Hours(), 2)
		meta["planned_until_h"] = round(time.UnixMilli(planned.UntilMs).Sub(start).Hours(), 2)
		sleepS(60)
		st.mark("ftw_stop")
		st.stopFTW(syscall.SIGTERM)
		if err := moveFullChargeToNow(filepath.Join(st.rundir, "state.db")); err != nil {
			return err
		}
		st.mark("ftw_start")
		if err := st.startFTW(); err != nil {
			return err
		}
		st.mark("ftw_up")
		if !waitUntil(900*time.Second, 5*time.Second, func() bool { _, ok := full("holding"); return ok }) {
			return errors.New("not held at the top within 900 s")
		}
		st.mark("holding")
		sleepS(60)
		st.mark("step")
		if err := st.setLoadsA(stepAmp); err != nil {
			return err
		}
		sleepS(holdS)
		st.mark("end")
		return nil
	})
	return meta, err
}

// moveFullChargeToNow lets the stored window start now, 3 h long.
func moveFullChargeToNow(path string) error {
	st, err := state.Open(path)
	if err != nil {
		return err
	}
	defer st.Close()
	raw, _ := st.LoadConfig(fullChargeKey)
	var kept map[string]any
	if err := json.Unmarshal([]byte(raw), &kept); err != nil {
		return fmt.Errorf("stored full charge %q: %w", raw, err)
	}
	w, _ := kept["window"].(map[string]any)
	if w == nil {
		return fmt.Errorf("no window stored: %s", raw)
	}
	now := time.Now()
	w["from_ms"], w["until_ms"] = now.UnixMilli(), now.Add(3*time.Hour).UnixMilli()
	b, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	return st.SaveConfig(fullChargeKey, string(b))
}

// judgeB1: planned to be full from the cheap night on (prices are low in hours
// 4 to 10 after the start) or from the midday dip on (14 to 18), not charged
// past Max charge before that, full in the window and not discharged while it
// is held, though the house pulls more. Night and dip cost about the same, and
// the load forecast, so the time of day the rig starts, decides which wins.
func judgeB1(d *runData) (metrics, []criterion) {
	tStop, tUp, tHold, tStep, t1 := d.marks["ftw_stop"], d.marks["ftw_up"], d.marks["holding"], d.marks["step"], d.marks["end"]
	from, until := d.metaF("planned_from_h"), d.metaF("planned_until_h") // 3 h apart
	most, least := math.Inf(-1), math.Inf(1)
	for _, r := range d.window(math.Inf(-1), tStop) {
		most = math.Max(most, r.BatW)
	}
	lowSoC := math.Inf(1)
	for _, r := range d.window(tHold, t1) {
		least, lowSoC = math.Min(least, r.BatW), math.Min(lowSoC, r.Bat.SoCPct)
	}
	charging := d.firstT(tUp, func(r *sample) bool { return r.BatW >= 1000 })
	m := metrics{"planned_from_h": from, "planned_until_h": until, "charge_before_w": math.Round(most),
		"charging_after_s": roundp(charging, 1), "full_after_s": round(tHold-tUp, 1),
		"held_lowest_w": math.Round(least), "held_lowest_soc_pct": round(lowSoC, 2),
		"grid_after_step_w": math.Round(meanOf(d.window(tStep+30, t1), func(r *sample) float64 { return r.SiteW }))}
	return m, []criterion{
		crit("planned for the cheap night or the midday dip", from >= 3 && from <= 8 || from >= 14 && from <= 18),
		crit("no charge past Max charge before the window", most <= 100),
		crit("charging within 120 s of the window", le(charging, 120)),
		crit("held at 99 % or more", lowSoC >= 99),
		crit("the held battery does not discharge", least >= -100),
		crit("fuse holds", !anyBlown(d.window(math.Inf(-1), t1))),
	}
}
