package mpc

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

// A winter day with a cheap night, a morning peak and a dear evening.
var winterDay = [24]float64{
	150, 145, 140, 140, 145, 160, 210, 270, 300, 290, 260, 240,
	230, 225, 230, 250, 290, 320, 334, 325, 300, 270, 240, 210,
}

func hourPrices(start time.Time, ore ...float64) []state.PricePoint {
	out := make([]state.PricePoint, len(ore))
	for i, p := range ore {
		out[i] = state.PricePoint{Zone: "SE3", SlotTsMs: start.Add(time.Duration(i) * time.Hour).UnixMilli(),
			SlotLenMin: 60, SpotOreKwh: p / 2, TotalOreKwh: p, Source: "test"}
	}
	return out
}

func TestRefillPriceIsTheCheapestHoursTheBatteryNeeds(t *testing.T) {
	day := hourPrices(time.UnixMilli(0), winterDay[:]...)
	p := Params{CapacityWh: 10000, SoCMax: 1, MaxChargeW: 5000, ChargeEfficiency: 1}
	if got := refillPrice(day, p); got != 140 { // two hours
		t.Errorf("small battery = %.1f, want 140", got)
	}
	p.SoCMin, p.SoCMax, p.MaxChargeW = 0.1, 0.9, 2000 // 8 kWh at 2 kW, four hours
	if got := refillPrice(day, p); got != 142.5 {
		t.Errorf("slow battery = %.1f, want 142.5", got)
	}
	p.ChargeEfficiency = 0.95 // a little over four hours, and the loss
	if got, want := refillPrice(day, p), 144/0.95; math.Abs(got-want) > 1e-9 {
		t.Errorf("with loss = %.2f, want %.2f", got, want)
	}
	day[3].TotalOreKwh, day[4].TotalOreKwh = math.Inf(-1), math.NaN()
	if got := refillPrice(day, p); math.IsNaN(got) || math.IsInf(got, 0) {
		t.Errorf("a damaged price set the value to %v", got)
	}
	p.MaxChargeW = 0 // cannot charge: no hours to pick
	if got := refillPrice(hourPrices(time.UnixMilli(0), 100, 200), p); math.Abs(got-150/0.95) > 1e-9 {
		t.Errorf("no charge power = %.1f, want the mean over the loss", got)
	}
	if got := refillPrice(nil, p); got != 0 {
		t.Errorf("no prices = %v, want 0", got)
	}
}

func endValueService(t *testing.T, now time.Time, prices []state.PricePoint) *Service {
	t.Helper()
	svc := plannerTestService(t)
	svc.now = func() time.Time { return now }
	svc.Defaults.Mode = ModeArbitrage
	svc.Defaults.TerminalSoCPrice = 0
	svc.Defaults.MinArbitrageSpreadOreKwh = 30
	if err := svc.Store.SavePrices(prices); err != nil {
		t.Fatal(err)
	}
	return svc
}

// Before tomorrow's prices are published the plan ends at midnight. It must
// still use the battery in the dear evening: last night's price is the best
// word on what the next night's charge costs.
func TestEveningDischargeShowsBeforeTomorrowsPrices(t *testing.T) {
	midnight := time.Now().UTC().Truncate(24 * time.Hour).Add(10 * 24 * time.Hour)
	svc := endValueService(t, midnight.Add(10*time.Hour), hourPrices(midnight, winterDay[:]...))
	plan := svc.Replan(context.Background())
	if plan == nil {
		t.Fatal("no plan")
	}
	if got := svc.lastParams.TerminalSoCPrice; got < 140 || got > 160 {
		t.Errorf("end value = %.1f öre, want last night's price and the charge loss", got)
	}
	var evening float64
	for _, a := range plan.Actions {
		if h := time.UnixMilli(a.SlotStartMs).UTC().Hour(); a.BatteryW < 0 && h >= 16 && h < 22 {
			evening -= a.BatteryW * float64(a.SlotLenMin) / 60
		}
	}
	if evening < 1000 {
		t.Errorf("evening discharge = %.0f Wh, want the battery used", evening)
	}
}

// The battery still waits for the dearest known hours: a low end value must
// not spend it on a middling price with a dear evening hours away. The fixture
// holds 3.8 usable kWh and the house needs 5 before midnight.
func TestLowEndValueStillWaitsForTheKnownPeak(t *testing.T) {
	midnight := time.Now().UTC().Truncate(24 * time.Hour).Add(10 * 24 * time.Hour)
	svc := endValueService(t, midnight.Add(14*time.Hour), hourPrices(midnight, winterDay[:]...))
	plan := svc.Replan(context.Background())
	if plan == nil {
		t.Fatal("no plan")
	}
	if a := plan.Actions[0]; a.BatteryW < -IdleGateThresholdW {
		t.Errorf("discharges %.0f W at %.0f öre with 334 öre ahead", a.BatteryW, a.PriceOre)
	}
}
