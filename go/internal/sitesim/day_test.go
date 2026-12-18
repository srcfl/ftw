package sitesim

import (
	"math"
	"testing"
	"time"
)

// A day without a battery pays for what the panels do not cover and sells
// the rest up to the export cap; a malformed day is refused.
func TestDayNoBatteryCostAndValidate(t *testing.T) {
	d := Day{ID: "x", Timezone: "Europe/Stockholm", Start: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), SlotMin: 15, Slots: 2,
		LoadW: []float64{1000, 1000}, PVW: []float64{0, 9000}, BuyOre: []float64{200, 200}, SellOre: []float64{50, 50},
		Battery: DayBattery{CapacityWh: 10000, SoC: .5, MinSoC: .1, MaxSoC: .95}, FuseA: 20, MaxExportW: 4000}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	// 250 Wh bought at 2 kr, 1 kWh (4 kW capped, a quarter) sold at 0.5 kr.
	if cost, imp, exp := d.NoBatteryCostOre(); math.Abs(cost-(50-50)) > 1e-9 || imp != 250 || exp != 1000 {
		t.Errorf("cost %v öre, import %v Wh, export %v Wh", cost, imp, exp)
	}
	for name, broken := range map[string]func(*Day){
		"short series":  func(d *Day) { d.PVW = d.PVW[:1] },
		"negative load": func(d *Day) { d.LoadW = []float64{-1, 0} },
		"SoC window":    func(d *Day) { d.Battery.MinSoC = .96 },
		"forecast order": func(d *Day) {
			d.Forecasts = []DayForecast{{FromSlot: 1, LoadW: []float64{1}, PVW: []float64{0}}, {FromSlot: 0, LoadW: []float64{1}, PVW: []float64{0}}}
		},
	} {
		c := d
		broken(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Charge losses fill the cells less than the AC energy in; discharge losses
// empty them more than the AC energy out.
func TestBatteryEfficiency(t *testing.T) {
	for _, c := range []struct{ w, want float64 }{{3600, .5 + .9*.01}, {-3600, .5 - .01/.9}} {
		b := Battery{MaxChargeW: 5000, MaxDischargeW: 5000, CapacityWh: 36000, SoC: .5, ChargeEff: .9, DischargeEff: .9, W: c.w}
		for range 360 {
			b.step(t0, 0)
		}
		if math.Abs(b.SoC-c.want) > 1e-6 {
			t.Errorf("%v W for 6 min: SoC %v, want %v", c.w, b.SoC, c.want)
		}
	}
}
