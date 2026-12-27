package mpc

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The owner's Max charge under Settings, Batteries set the dispatch ceiling
// and never reached the planner. A battery set to 100 % was planned to the
// planner's 95 %, and got to 100 % only on a manual charge. One set to 80 %
// was planned to 95 %, energy dispatch then refused.

func TestOnlineFleetParamsPlansEachBatteryToItsOwnMaximum(t *testing.T) {
	tel := telemetry.NewStore()
	soc := .5
	for _, name := range []string{"full", "low", "unset", "device"} {
		data := json.RawMessage(`{}`)
		if name == "device" {
			data = json.RawMessage(`{"max_soc_fract":0.9}`)
		}
		tel.Update(name, telemetry.DerBattery, 0, &soc, data)
		tel.DriverHealthMut(name).RecordSuccess()
	}
	s := &Service{Tele: tel}
	p, ok := s.onlineFleetParams(Params{SoCMin: .1, SoCMax: .95, ChargeEfficiency: .95, DischargeEfficiency: .95}, []BatteryFleetMember{
		{Driver: "full", CapacityWh: 10000, SoCMax: 1},
		{Driver: "low", CapacityWh: 10000, SoCMax: .8},
		{Driver: "unset", CapacityWh: 10000},
		{Driver: "device", CapacityWh: 10000, SoCMax: 1},
	}, 0)
	if !ok {
		t.Fatal("onlineFleetParams returned ok=false")
	}
	for i, want := range []float64{10000, 8000, 9500, 9000} {
		if got := p.Storages[i].MaxEnergyWh; math.Abs(got-want) > 1e-6 {
			t.Errorf("%s MaxEnergyWh = %.1f, want %.0f", p.Storages[i].ID, got, want)
		}
	}
	if want := 36500.0 / 40000; math.Abs(p.SoCMax-want) > 1e-9 {
		t.Errorf("fleet SoCMax = %.6f, want %.6f", p.SoCMax, want)
	}
	if err := validateStorageSpecs(p, map[string]string{}); err != nil {
		t.Errorf("storages no longer add up to the fleet: %v", err)
	}
}

func TestAMaximumUnderThePlannersFloorIsNotPlannedWith(t *testing.T) {
	b := BatteryFleetMember{Driver: "a", CapacityWh: 10000, SoCMax: .1}
	if got := b.plannedSoCMax(Params{SoCMin: .1, SoCMax: .95}); got != .95 {
		t.Fatalf("planned maximum = %.2f, want the planner's: a band of no width cannot be planned", got)
	}
}

func TestPlanFollowsTheBatterysOwnMaximum(t *testing.T) {
	highest := func(own float64) float64 {
		start := time.Date(2026, 12, 24, 1, 0, 0, 0, stockholm(t))
		st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		prices := make([]state.PricePoint, 32)
		for i := range prices {
			spot := 10.0
			if i >= 8 {
				spot = 300
			}
			prices[i] = state.PricePoint{Zone: "SE3", SlotTsMs: start.Add(time.Duration(i) * 15 * time.Minute).UnixMilli(), SlotLenMin: 15,
				SpotOreKwh: spot, TotalOreKwh: spot + 60, Source: "test", FetchedAtMs: start.UnixMilli()}
		}
		if err := st.SavePrices(prices); err != nil {
			t.Fatal(err)
		}
		svc := New(st, nil, "SE3", Params{
			Mode: ModeArbitrage, SoCLevels: 101, ActionLevels: 41,
			CapacityWh: 10000, InitialSoC: .7, SoCMin: .1, SoCMax: .95,
			MaxChargeW: 5000, MaxDischargeW: 5000, ChargeEfficiency: .95, DischargeEfficiency: .95,
		})
		svc.Horizon, svc.BaseLoad = 8*time.Hour, 500
		svc.now = func() time.Time { return start.Add(30 * time.Second) }
		tel := telemetry.NewStore()
		soc := .7
		tel.Update("battery", telemetry.DerBattery, 0, &soc, json.RawMessage(`{}`))
		tel.DriverHealthMut("battery").RecordSuccess()
		svc.Tele = tel
		svc.UpdateBatteryFleet([]BatteryFleetMember{{Driver: "battery", CapacityWh: 10000, MaxChargeW: 5000, MaxDischargeW: 5000, SoCMax: own}}, 10000, 5000, 5000)
		svc.UpdateSiteEconomics(SiteEconomics{FuseMaxW: 13800, Timezone: "Europe/Stockholm"})
		if svc.Replan(context.Background()) == nil {
			t.Fatalf("no plan published: %+v", svc.PlanSnapshot())
		}
		top := 0.0
		for _, a := range svc.PlanSnapshot().Plan.Actions {
			top = math.Max(top, a.SoC)
		}
		return top
	}
	for own, want := range map[float64]float64{0: .95, 1: 1, .8: .8} {
		if got := highest(own); math.Abs(got-want) > .011 {
			t.Errorf("own maximum %.2f: the plan peaks at %.3f, want %.2f", own, got, want)
		}
	}
}

// A band asking for a full battery holds each battery's own top, not the
// planner's, in dispatch as in the plan.
func TestBandFloorUsesTheFleetsOwnTop(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	svc := &Service{Defaults: Params{SoCMin: .1, SoCMax: .95}}
	svc.UpdateBatteryFleet([]BatteryFleetMember{{Driver: "a", CapacityWh: 10000, SoCMax: 1}}, 10000, 5000, 5000)
	svc.SetSocBands([]SocBand{{ID: "full", MinSoC: 1, FromMs: now.Add(-time.Hour).UnixMilli(), UntilMs: now.Add(time.Hour).UnixMilli()}})
	if got := svc.SocBandFloorSoC(now); got != 1 {
		t.Fatalf("floor = %.3f, want the battery's own 100 %%", got)
	}
}
