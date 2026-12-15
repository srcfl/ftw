package control

import (
	"encoding/json"
	"log/slog"
	"math"
	"time"

	"github.com/srcfl/ftw/go/internal/sitelogic"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// ObserveSiteMeterFreeze feeds the site meter's newest sample and FTW's own
// devices to sitelogic.MeterFreeze, which finds a meter that repeats one
// reading while FTW's devices move. Call it every control tick under the
// control lock, before the dispatch gate reads SiteMeterFrozen.
func (s *State) ObserveSiteMeterFreeze(store *telemetry.Store, now time.Time) {
	if s == nil || store == nil {
		return
	}
	w, data, at, ok := store.OnlineMeterSample(s.SiteMeterDriver)
	read := func() (sitelogic.MeterSample, map[sitelogic.DeviceKey]sitelogic.Device) {
		return readMeterSample(w, data), s.ownDevices(store)
	}
	ev := s.meterFreeze.Observe(s.SiteMeterDriver, ok, at, read, now)
	switch ev.Kind {
	case sitelogic.FreezeCleared:
		slog.Info("site meter values move again", "site_meter", s.SiteMeterDriver)
	case sitelogic.FreezeFrozen:
		slog.Warn("site meter repeats one reading while FTW's devices moved; treating it as stale",
			"site_meter", s.SiteMeterDriver, "devices_moved_w", math.Round(ev.MovedW),
			"since", ev.Since.Round(time.Second), "samples", ev.Samples)
	}
}

// SiteMeterFrozen reports whether ObserveSiteMeterFreeze found the site
// meter repeating one reading while FTW's devices moved.
func (s *State) SiteMeterFrozen() bool {
	return s != nil && s.meterFreeze.Frozen()
}

// siteMeterRepeatsAfterMove reports whether meter is the sample
// ObserveSiteMeterFreeze judged last, and it repeats the values from before
// FTW's devices moved (sitelogic.MeterFreeze.RepeatsAfterMove).
func (s *State) siteMeterRepeatsAfterMove(meter *telemetry.DerReading) bool {
	return meter != nil && s.meterFreeze.RepeatsAfterMove(s.SiteMeterDriver, meter.UpdatedAt)
}

// ownDevices are every battery and charger that reports a reading. One FTW
// has no order for counts as ordered to 0 W: a battery before FTW's first
// order after a start, a charger with no offer (unplugged, or its offer not
// yet known). So a meter frozen from the start, or a car plugged in during
// a freeze, is judged like any other move.
func (s *State) ownDevices(store *telemetry.Store) map[sitelogic.DeviceKey]sitelogic.Device {
	out := make(map[sitelogic.DeviceKey]sitelogic.Device)
	for driver, w := range store.OnlineRawWByType(telemetry.DerBattery) {
		out[sitelogic.DeviceKey{Kind: sitelogic.DeviceBattery, Name: driver}] = sitelogic.Device{OrderW: s.PrevTargets[driver], ReadW: w}
	}
	for driver, w := range store.OnlineRawWByType(telemetry.DerEV) {
		out[sitelogic.DeviceKey{Kind: sitelogic.DeviceEV, Name: driver}] = sitelogic.Device{OrderW: s.evCommanded[driver], ReadW: w}
	}
	return out
}

// readMeterSample takes the total and the phase values a meter reading
// carries in its data.
func readMeterSample(w float64, data json.RawMessage) sitelogic.MeterSample {
	var d struct {
		L1A *float64 `json:"l1_a"`
		L2A *float64 `json:"l2_a"`
		L3A *float64 `json:"l3_a"`
		L1W *float64 `json:"l1_w"`
		L2W *float64 `json:"l2_w"`
		L3W *float64 `json:"l3_w"`
		L1V *float64 `json:"l1_v"`
		L2V *float64 `json:"l2_v"`
		L3V *float64 `json:"l3_v"`
	}
	if len(data) > 0 {
		_ = json.Unmarshal(data, &d)
	}
	return sitelogic.NewMeterSample(w, [9]*float64{d.L1A, d.L2A, d.L3A, d.L1W, d.L2W, d.L3W, d.L1V, d.L2V, d.L3V})
}
