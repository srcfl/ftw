package state

import (
	"fmt"
	"math"
	"time"
)

// homeLoad makes the telemetry of one large real home, as measured on a box
// in December 2026: 588 series from 20 drivers, about 230 of them read in any
// ten seconds, and 6 % of those ten-second rows holding a new value. One tick
// comes every three seconds and carries what each driver read since the last.
type homeLoad struct {
	drivers []homeDriver
	wh      map[string]float64
	lastMS  int64
}

type homeDriver struct {
	name    string
	everyMS int64
	metrics []homeMetric
}

// homeMetric changes at every read, or holds its value for holdMS.
type homeMetric struct {
	name   string
	holdMS int64
}

const homeTickMS = 3000

func newHomeLoad() *homeLoad {
	h := &homeLoad{wh: map[string]float64{}}
	add := func(everyMS int64, names []string, series, live int) {
		for d, name := range names {
			driver := homeDriver{name: name, everyMS: everyMS}
			for i := d; i < series; i += len(names) {
				// Most registers are settings, limits and states.
				m := homeMetric{name: fmt.Sprintf("%s_register_%03d", name, i), holdMS: int64(6+i%40) * time.Hour.Milliseconds()}
				switch {
				case i < live:
					m = homeMetric{name: fmt.Sprintf("%s_power_%03d_w", name, i)}
				case i < 2*live:
					m.holdMS = int64(60+10*(i%9)) * 1000 // a temperature or a counter
				}
				driver.metrics = append(driver.metrics, m)
			}
			h.drivers = append(h.drivers, driver)
		}
	}
	add(1000, []string{"meter", "ferroamp", "sungrow"}, 30, 9)
	add(5000, []string{"easee", "heatpump", "pixii", "tesla", "zap"}, 120, 4)
	add(60000, []string{"d01", "d02", "d03", "d04", "d05", "d06", "d07", "d08", "d09", "d10", "d11", "d12"}, 438, 2)
	return h
}

func (h *homeLoad) series() int {
	n := 0
	for _, d := range h.drivers {
		n += len(d.metrics)
	}
	return n
}

func homeWave(i int, at int64) float64 {
	return math.Round((1000+500*math.Sin(float64(at)/600000+float64(i))+37*math.Sin(float64(at)/7000+float64(3*i)))*10) / 10
}

func (h *homeLoad) tick(at time.Time) (*HistoryPoint, []Sample, []EnergyObservation) {
	ms := at.UnixMilli()
	from := h.lastMS
	if from == 0 {
		from = ms - homeTickMS
	}
	h.lastMS = ms
	var samples []Sample
	for d, driver := range h.drivers {
		phase := int64(137 * (d + 1))
		for read := bucketStart(from-phase, driver.everyMS) + driver.everyMS + phase; read <= ms; read += driver.everyMS {
			for i, m := range driver.metrics {
				v := homeWave(i+d, read)
				if m.holdMS > 0 {
					v = homeWave(i+d, bucketStart(read+int64(i)*7919, m.holdMS))
				}
				// A driver emits its metrics one after the other.
				samples = append(samples, Sample{Driver: driver.name, Metric: m.name, TsMs: read + int64(i/8) + read/7%40, Value: v, Unit: "W"})
			}
		}
	}
	grid, pv, bat, ev := homeWave(1, ms)-700, -homeWave(2, ms), homeWave(3, ms)-900, homeWave(4, ms)
	soc := 0.61 + float64(ms/60000%100)/1000
	p := &HistoryPoint{TsMs: ms, GridW: grid, PVW: pv, BatW: bat, BatSoC: soc, Missing: MissingLoad, JSON: fmt.Sprintf(
		`{"drivers":{"easee":{"ev_w":%.1f},"ferroamp":{"bat_w":%.3f,"pv_w":%.3f,"soc":%.3f},"meter":{"meter_w":%.1f},"sungrow":{"bat_w":%.3f,"pv_w":%.3f,"soc":%.3f}},`+
			`"ev_w":%.1f,"forecast_measurement_quality":"source_interval_pending","history_reason":"","load_house_w":null,"targets":{"ferroamp":%.0f,"sungrow":%.0f},"v2x_w":0}`,
		ev, bat/2, pv/2, soc, grid, bat/2, pv/2, soc, ev, bat/2, bat/2)}
	p.Sources = &HistorySources{AtMS: ms, Topology: "meter|ferroamp:pv|sungrow:pv|ferroamp:battery|sungrow:battery|easee:ev", GridW: grid, PVW: pv, BatteryW: bat, EVW: ev}
	var seen []EnergyObservation
	flow := func(driver string, kind EnergyAssetKind, flow EnergyFlow, w float64) {
		w = math.Max(0, w)
		key := driver + string(flow)
		h.wh[key] += w * float64(ms-from) / 3_600_000
		wh := math.Round(1e6 + h.wh[key])
		device := driver + ":SN-0123456789ABCDEF"
		seen = append(seen, EnergyObservation{AssetID: HardwareEnergyAssetID(device, kind), DeviceID: device, AssetKind: kind, Label: driver, Flow: flow, AtMs: ms - int64(len(driver))*61, PowerW: &w, CounterWh: &wh})
	}
	flow("meter", AssetGridMeter, FlowGridImport, grid)
	flow("meter", AssetGridMeter, FlowGridExport, -grid)
	for _, driver := range []string{"ferroamp", "sungrow"} {
		flow(driver, AssetBattery, FlowBatteryCharge, bat/2)
		flow(driver, AssetBattery, FlowBatteryDischarge, -bat/2)
		flow(driver, AssetPV, FlowPVGeneration, -pv/2)
	}
	flow("easee", AssetVehicleCharger, FlowVehicleCharge, ev)
	return p, samples, seen
}
