package mpc

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

// startNight is two cheap quarters with a slightly dearer one between them.
// A car that needs two quarters saves little by stopping in the middle.
func startNight(dip float64) ([]Slot, Params) {
	prices := []float64{200, 100, 100 + dip, 100, 100 + 2*dip, 200}
	start := time.Now().Add(time.Hour).Truncate(15 * time.Minute)
	slots := make([]Slot, len(prices))
	for i, price := range prices {
		slots[i] = Slot{StartMs: start.Add(time.Duration(i) * 15 * time.Minute).UnixMilli(), LenMin: 15, PriceOre: price, SpotOre: price / 2}
	}
	// 10 kW for a quarter stores 2.5 kWh, one grid level.
	return slots, Params{Mode: ModeSelfConsumption, SoCLevels: 3, ActionLevels: 3,
		CapacityWh: 10000, SoCMin: .1, SoCMax: .9, InitialSoC: .1, ChargeEfficiency: 1, DischargeEfficiency: 1,
		Loadpoint: &LoadpointSpec{ID: "car", PluggedIn: true, CapacityWh: 25000, Levels: 11, SoCMax: 1, InitialSoC: .5,
			TargetSoC: .7, TargetSlotIdx: 5, MaxChargeW: 10000, ChargeEfficiency: 1, AllowedStepsW: []float64{0, 10000},
			Charging: DefaultChargingPeriods(false, 0)}}
}

func chargeStarts(plan Plan, charging bool) (starts int, wh float64) {
	for _, a := range plan.Actions {
		w := a.LoadpointW
		if len(a.LoadpointPowerW) > 0 {
			w = a.LoadpointPowerW["car"]
		}
		on := w > 1
		if on && !charging {
			starts++
		}
		charging = on
		wh += w * a.DurationHours()
	}
	return starts, wh
}

func TestStartCostKeepsAChargeTogetherUntilAStopPays(t *testing.T) {
	for _, tc := range []struct {
		name            string
		dip, cost, bill float64
		starts          int
	}{
		{"free starts split the charge", 10, 0, 500, 2},
		{"a start that saves less than it costs is not made", 10, 40, 525, 1},
		{"a start that saves more than it costs is made", 40, 40, 500, 2},
	} {
		slots, p := startNight(tc.dip)
		p.Loadpoint.Charging.StartCostOre = tc.cost
		plan := Optimize(slots, p)
		starts, wh := chargeStarts(plan, false)
		if starts != tc.starts || math.Abs(wh-5000) > 1 {
			t.Errorf("%s: %d starts and %.0f Wh, want %d and 5000", tc.name, starts, wh, tc.starts)
		}
		if math.Abs(plan.TotalCostOre-tc.bill) > 1e-6 {
			t.Errorf("%s: bill %.1f, want %.1f without the start cost", tc.name, plan.TotalCostOre, tc.bill)
		}
	}
}

func TestStartCostNeverKeepsACarFromItsGoal(t *testing.T) {
	slots, p := startNight(10)
	p.Loadpoint.Charging.StartCostOre = 300
	if _, wh := chargeStarts(Optimize(slots, p), false); math.Abs(wh-5000) > 1 {
		t.Fatalf("charged %.0f Wh, want 5000", wh)
	}
}

func TestStartCostIsNotPaidByACarThatCharges(t *testing.T) {
	slots, p := startNight(10)
	slots[0].PriceOre = 110
	p.Loadpoint.Charging.StartCostOre = 40
	p.Loadpoint.Charging.InitialCharging = true
	plan := Optimize(slots, p)
	if starts, _ := chargeStarts(plan, true); starts != 0 || plan.Actions[0].LoadpointW <= 0 {
		t.Fatalf("a running charge stopped for a later start: %+v", plan.Actions)
	}
}

func TestNativeAndCoreAgreeOnWhenAStopPays(t *testing.T) {
	template := nativeWorker(t, 500*time.Millisecond)
	defer template.Close()
	o, err := NewEnergyplanOptimizer(template.cfg.Command[0])
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	for _, dip := range []float64{10, 40} {
		slots, p := startNight(dip)
		p.Loadpoint.Charging.StartCostOre = 40
		plan, err := o.Optimize(context.Background(), slots, p)
		if err != nil {
			t.Fatal(err)
		}
		native, _ := chargeStarts(plan, false)
		if core, _ := chargeStarts(Optimize(slots, p), false); native != core {
			t.Errorf("dip %.0f: Energyplan starts %d times, Core %d", dip, native, core)
		}
	}
}

func TestChargeStartIsPricedInEnergy(t *testing.T) {
	hour := time.Now().UTC().Truncate(time.Hour)
	weather := func(temps ...float64) []state.ForecastPoint {
		rows := make([]state.ForecastPoint, len(temps))
		for i := range temps {
			rows[i] = state.ForecastPoint{SlotTsMs: hour.Add(time.Duration(i) * time.Hour).UnixMilli(), SlotLenMin: 60, TempC: &temps[i]}
		}
		return rows
	}
	for _, tc := range []struct {
		name    string
		price   float64
		leaves  int // slot the car leaves by; 0 is no goal
		weather []state.ForecastPoint
		want    float64
	}{
		{"mild, Swedish ore", 365, 0, weather(10, 10, 10, 10), .05 * 365},
		{"mild, euro cents", 30, 0, weather(10, 10, 10, 10), .05 * 30},
		{"-10 C, Swedish ore", 365, 0, weather(-10, -10, -10, -10), .5 * 365},
		{"-10 C, euro cents", 30, 0, weather(-10, -10, -10, -10), .5 * 30},
		{"the mean over the plan", 100, 0, weather(0, -10, 0, -10), .35 * 100},
		{"only until the car leaves", 100, 1, weather(5, 5, -20, -20), .05 * 100},
		{"no forecast", 100, 0, nil, .05 * 100},
		{"a forecast that covers part of the plan", 100, 0, weather(-5), .35 * 100},
		{"prices below zero", -20, 0, weather(-10, -10, -10, -10), 0},
	} {
		slots := make([]Slot, 4)
		for i := range slots {
			slots[i] = Slot{StartMs: hour.Add(time.Duration(i) * time.Hour).UnixMilli(), LenMin: 60, PriceOre: tc.price}
		}
		car := &LoadpointSpec{ID: "car", Charging: DefaultChargingPeriods(false, 0)}
		if tc.leaves > 0 {
			car.TargetSoC, car.TargetSlotIdx = .8, tc.leaves
		}
		plain := &LoadpointSpec{ID: "no preference"}
		priceChargeStarts([]*LoadpointSpec{car, plain, nil}, slots, tc.weather)
		if math.Abs(car.Charging.StartCostOre-tc.want) > 1e-9 {
			t.Errorf("%s: start cost %.3f, want %.3f", tc.name, car.Charging.StartCostOre, tc.want)
		}
		if plain.Charging != (ChargingPeriods{}) {
			t.Errorf("%s: a car without the preference got %+v", tc.name, plain.Charging)
		}
	}
}

// The service gives every plan a start cost from its own prices and weather.
func TestServicePricesChargeStartsFromTheForecast(t *testing.T) {
	now := time.Now().UTC()
	cost := func(tempC float64) float64 {
		svc := plannerTestService(t)
		svc.now = func() time.Time { return now }
		hour := now.Truncate(time.Hour)
		var rows []state.ForecastPoint
		for i := -1; i < 4; i++ {
			rows = append(rows, state.ForecastPoint{SlotTsMs: hour.Add(time.Duration(i) * time.Hour).UnixMilli(), SlotLenMin: 60,
				TempC: &tempC, Source: "test", FetchedAtMs: now.UnixMilli()})
		}
		if err := svc.Store.SaveForecasts(rows); err != nil {
			t.Fatal(err)
		}
		lp := &LoadpointSpec{ID: "car", CapacityWh: 60000, Levels: 11, SoCMax: .6, InitialSoC: .5, PluggedIn: true,
			MaxChargeW: 7360, ChargeEfficiency: .9, Charging: DefaultChargingPeriods(false, 0)}
		svc.Loadpoints = func() []*LoadpointSpec { return []*LoadpointSpec{lp} }
		if svc.Replan(context.Background()) == nil {
			t.Fatal("no plan")
		}
		return lp.Charging.StartCostOre
	}
	mild, cold := cost(10), cost(-10)
	if mild <= 0 || math.Abs(cold/mild-10) > 1e-6 {
		t.Fatalf("start cost %.2f at 10 C and %.2f at -10 C, want ten times as much in the cold", mild, cold)
	}
}
