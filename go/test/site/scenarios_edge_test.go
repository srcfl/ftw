//go:build unix

package site

import (
	"fmt"
	"math"
)

// Devices doing normal but awkward things. Their judges are below.
func init() {
	scenarios = append(scenarios,
		scenario{name: "e1-25", dir: "e1-battery-flapping-25A", minutes: 7, run: func(c *runCtx) (map[string]any, error) { return e1(c, 25) },
			judge: judgeE1, tolerate: map[string]string{histNotTwice: histInverterOutHeld}},
	)
}

// ---- E1. A hybrid whose link drops and returns, again and again ----

const e1Cycles, e1OffS, e1OnS = 6, 25, 15

// e1 is r2 with a hybrid whose driver keeps restarting: a Wi-Fi dongle that
// reboots, or a Modbus gateway that loses the inverter. The battery holds a
// 3 kW discharge under a 17 A house and a car on Charge now; the inverter
// drops for 25 s and is back for 15 s, six times. Each return is a moment
// Core may take for a settled site. Core gives the car no room the
// battery's discharge makes (at 20 A, as r2, it never starts), so the car
// takes 8 A beside the house and the fuse holds whatever the battery does.
func e1(c *runCtx, fuse float64) (map[string]any, error) {
	err := with(c, stackSpec{fuseA: fuse, loadsW: houseA(17), socPct: 60,
		chargers: []charger{{carMaxA: 10}}}, func(st *stack) error {
		if err := st.plug(0); err != nil {
			return err
		}
		sleepS(20)
		st.mark("battery_hold")
		if err := st.post("/api/battery/manual_hold", map[string]any{"direction": "discharge", "power_w": 3000, "hold_s": 1800}, nil); err != nil {
			return err
		}
		st.mark("charge_now")
		if err := st.chargeNow("garage", 10, "3p", 0); err != nil {
			return err
		}
		sleepS(90)
		for i := range e1Cycles {
			st.mark(fmt.Sprintf("off%d", i))
			if err := st.event(houseEvent{Do: "offline", Device: "inverter"}); err != nil {
				return err
			}
			sleepS(e1OffS)
			st.mark(fmt.Sprintf("on%d", i))
			if err := st.event(houseEvent{Do: "online", Device: "inverter"}); err != nil {
				return err
			}
			sleepS(e1OnS)
		}
		st.mark("settled")
		sleepS(120)
		st.mark("end")
		return nil
	})
	return map[string]any{"scenario": "e1", "fuse": fuse, "house_a": 17, "battery_hold_w": -3000,
		"cycles": e1Cycles, "off_s": e1OffS, "on_s": e1OnS}, err
}

// judgeE1: each drop is judged as r2 judges one, the fuse over the whole
// run; Home use never reads measured while the inverter is gone; once the
// link stays, the battery and the car are back at work.
func judgeE1(d *runData) (metrics, []criterion) {
	fuse := d.metaF("fuse")
	tCN, tSet, t1 := d.marks["charge_now"], d.marks["settled"], d.marks["end"]
	pre := meanOf(d.window(d.marks["off0"]-30, d.marks["off0"]), batSigned)
	instant, _ := d.runsOver(d.marks["off0"], tSet+60, fuseInstantFactor*fuse)
	overFuse, _ := d.runsOver(d.marks["off0"], tSet+60, fuse)
	heatOver, heatPeak := d.i2Over(d.marks["off0"]-60, tSet+60, mcbHourFactor*fuse)
	measuredWhileGone, shownWhileGone, goneSamples := 0, 0, 0
	for i := range e1Cycles {
		// Core needs its watchdog to call the inverter gone; 15 s is r2's.
		for _, r := range d.window(d.marks[fmt.Sprintf("off%d", i)]+15, d.marks[fmt.Sprintf("on%d", i)]) {
			goneSamples++
			st := status(r)
			if st.LoadW != nil {
				shownWhileGone++
				if str(st.LoadQuality) == "measured" {
					measuredWhileGone++
				}
			}
		}
	}
	last := d.window(t1-30, t1)
	batBack := meanOf(last, batSigned)
	carBack := meanOf(last, func(r *sample) float64 {
		if len(r.CarW) == 0 {
			return 0
		}
		return r.CarW[0]
	})
	m := metrics{"battery_w_before": math.Round(pre), "over_fuse_x1_2_longest_s": instant, "over_fuse_longest_s": overFuse,
		"heat_peak_a": heatPeak, "heat_over_x1_13_s": heatOver,
		"gone_samples": goneSamples, "load_shown_while_gone": shownWhileGone, "load_measured_while_gone": measuredWhileGone,
		"battery_w_last30s": math.Round(batBack), "car_w_last30s": math.Round(carBack),
		"max_i": round(maxOf(d.window(tCN, t1), maxAbsI), 2)}
	return m, []criterion{
		crit("the battery discharged 2 kW or more before the first drop", pre <= -2000), // the setup
		crit("fuse holds", !anyBlown(d.window(tCN, t1))),
		crit("over 1.2 x the fuse no longer than 7 s", instant <= 7),
		crit("over the fuse no longer than 7 s", overFuse <= 7),
		crit("the 60 s heat stays under 1.13 x the fuse", heatOver == 0),
		crit("Home use never measured while the inverter is gone", goneSamples > 0 && measuredWhileGone == 0),
		crit("the battery discharges again once the link stays", batBack <= -2000),
		crit("the car charges once the link stays", carBack >= 4000),
	}
}
