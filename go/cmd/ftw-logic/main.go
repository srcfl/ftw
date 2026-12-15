// Command ftw-logic is sitelogic built on its own, for TinyGo: a wasm
// module for a host such as WAMR or wasm3 inside the ESP32 firmware, or a
// native ESP32 build. It exports functions with scalar arguments only, so
// the host needs no JS, no WASI and no JSON:
//
//	tinygo build -target=wasm-unknown -no-debug -o ftw-logic.wasm ./cmd/ftw-logic
//
// Times are milliseconds on the host's clock; an age below 0 means "never
// seen". The exports are a size and build check for stage A of
// homey/NOTES.md section 7, not a finished ABI: the full control tick comes
// with stage B.
//
// With the normal Go toolchain //export is an ordinary comment, so the
// package also builds and vets with the rest of the module.
package main

import (
	"time"

	"github.com/srcfl/ftw/go/internal/sitelogic"
)

func main() {}

// Gate reason codes returned by gate_evaluate.
const (
	gateReady int32 = iota
	gateMeterStale
	gatePhaseCurrentsStale
	gateOffGrid
	gateOther
)

func reasonCode(d sitelogic.GateDecision) int32 {
	switch d.Reason {
	case sitelogic.GateReady:
		return gateReady
	case sitelogic.GateMeterStale:
		return gateMeterStale
	case sitelogic.GatePhaseCurrentsStale:
		return gatePhaseCurrentsStale
	case sitelogic.GateOffGrid:
		return gateOffGrid
	}
	return gateOther
}

func at(now time.Time, ageMs int64) time.Time {
	return now.Add(-time.Duration(ageMs) * time.Millisecond)
}

// gate_evaluate is the pre-dispatch gate for a site meter whose last
// reading is meterAgeMs old, with the main fuse and the age of each phase
// current (below 0: the meter never sent it). frozen and offGrid apply the
// frozen-meter and off-grid rules on top.
//
//export gate_evaluate
func gateEvaluate(meterAgeMs, timeoutMs int64, fuseAmps float64, phases int32,
	l1AgeMs, l2AgeMs, l3AgeMs int64, frozen, offGrid bool) int32 {
	now := time.Unix(0, 0)
	in := sitelogic.GateInput{
		Meter: "site", MeterSeen: meterAgeMs >= 0, MeterUpdatedAt: at(now, meterAgeMs),
		FuseAmps: fuseAmps, Phases: int(phases),
		Timeout: time.Duration(timeoutMs) * time.Millisecond, Now: now,
	}
	for i, age := range [...]int64{l1AgeMs, l2AgeMs, l3AgeMs} {
		if age >= 0 {
			name := [...]string{"meter_l1_a", "meter_l2_a", "meter_l3_a"}[i]
			in.PhaseMetrics = append(in.PhaseMetrics, sitelogic.Metric{Name: name, UpdatedAt: at(now, age)})
		}
	}
	return reasonCode(sitelogic.EvaluateGate(in).FrozenMeter(frozen).OffGrid(offGrid))
}

// battery_charge_cap and battery_discharge_cap resolve a battery's power
// limits from the driver's own (0 = unknown) and the owner's overrides
// (below 0 = not set).
//
//export battery_charge_cap
func batteryChargeCap(driverChargeW, driverDischargeW, overrideChargeW, overrideDischargeW float64) float64 {
	l, _ := sitelogic.BatteryPowerLimits(driverChargeW, driverDischargeW, override(overrideChargeW), override(overrideDischargeW))
	return l.ChargeCap()
}

//export battery_discharge_cap
func batteryDischargeCap(driverChargeW, driverDischargeW, overrideChargeW, overrideDischargeW float64) float64 {
	l, _ := sitelogic.BatteryPowerLimits(driverChargeW, driverDischargeW, override(overrideChargeW), override(overrideDischargeW))
	return l.DischargeCap()
}

func override(w float64) *float64 {
	if w < 0 {
		return nil
	}
	return &w
}

var freeze sitelogic.MeterFreeze

// meter_freeze_observe feeds one site-meter sample (its time and total W)
// and one battery's order and reading to the frozen-meter detector, and
// returns 1 while the meter counts as frozen.
//
//export meter_freeze_observe
func meterFreezeObserve(sampleAtMs int64, totalW, batteryOrderW, batteryReadW float64, nowMs int64) int32 {
	read := func() (sitelogic.MeterSample, map[sitelogic.DeviceKey]sitelogic.Device) {
		return sitelogic.NewMeterSample(totalW, [9]*float64{}), map[sitelogic.DeviceKey]sitelogic.Device{
			{Kind: sitelogic.DeviceBattery, Name: "battery"}: {OrderW: batteryOrderW, ReadW: batteryReadW},
		}
	}
	freeze.Observe("site", true, time.UnixMilli(sampleAtMs), read, time.UnixMilli(nowMs))
	if freeze.Frozen() {
		return 1
	}
	return 0
}

// mode_count is the number of valid modes; a stand-in until mode names
// pass through linear memory.
//
//export mode_count
func modeCount() int32 {
	n := int32(0)
	for _, m := range sitelogic.AllModes() {
		if sitelogic.IsValidMode(m) {
			n++
		}
	}
	return n
}
