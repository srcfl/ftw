package mpc

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The inverter's on-grid minimum replaces the planner's configured floor for
// that battery, higher or lower; a battery that reports none keeps it. The
// levels are arbitrary and unrelated to each other and to the config.

func fleetWithFloors(t *testing.T, plannerMin float64, reported map[string]string) (Params, bool) {
	t.Helper()
	tel := telemetry.NewStore()
	for name, data := range reported {
		soc := .6
		tel.Update(name, telemetry.DerBattery, 0, &soc, json.RawMessage(data))
		tel.DriverHealthMut(name).RecordSuccess()
	}
	s := &Service{Tele: tel}
	return s.onlineFleetParams(Params{InitialSoC: .6, SoCMin: plannerMin, SoCMax: .95, ChargeEfficiency: .95, DischargeEfficiency: .95}, []BatteryFleetMember{
		{Driver: "a", CapacityWh: 20000, MaxChargeW: 5000, MaxDischargeW: 5000},
		{Driver: "b", CapacityWh: 10000, MaxChargeW: 5000, MaxDischargeW: 5000},
	}, 0)
}

func floorJSON(v float64) string { return fmt.Sprintf(`{"min_soc_on_grid_fract":%v}`, v) }

func TestOnlineFleetParamsPlansToTheInvertersOwnMinimum(t *testing.T) {
	for _, tc := range []struct{ config, a, b float64 }{
		{0.10, 0.27, 0.06}, // one higher, one lower than the config
		{0.18, 0.31, 0.44},
	} {
		t.Run(fmt.Sprintf("config %v a %v b %v", tc.config, tc.a, tc.b), func(t *testing.T) {
			p, ok := fleetWithFloors(t, tc.config, map[string]string{"a": floorJSON(tc.a), "b": floorJSON(tc.b)})
			if !ok {
				t.Fatal("onlineFleetParams returned ok=false")
			}
			if got, want := p.Storages[0].MinEnergyWh, 20000*tc.a; math.Abs(got-want) > 1e-6 {
				t.Errorf("a MinEnergyWh = %v, want %v", got, want)
			}
			if got, want := p.Storages[1].MinEnergyWh, 10000*tc.b; math.Abs(got-want) > 1e-6 {
				t.Errorf("b MinEnergyWh = %v, want %v", got, want)
			}
			if want := (20000*tc.a + 10000*tc.b) / 30000; math.Abs(p.SoCMin-want) > 1e-9 {
				t.Errorf("fleet SoCMin = %v, want %v", p.SoCMin, want)
			}
			if err := validateStorageSpecs(p, map[string]string{}); err != nil {
				t.Errorf("storages no longer add up to the fleet: %v", err)
			}
		})
	}
}

func TestOnlineFleetParamsKeepsTheConfigFloorWhereTheInverterReportsNone(t *testing.T) {
	cfg := 0.13
	p, ok := fleetWithFloors(t, cfg, map[string]string{"a": floorJSON(0.29), "b": `{}`})
	if !ok {
		t.Fatal("ok=false")
	}
	if got, want := p.Storages[0].MinEnergyWh, 20000*0.29; math.Abs(got-want) > 1e-6 {
		t.Errorf("a = %v, want %v", got, want)
	}
	if got, want := p.Storages[1].MinEnergyWh, 10000*cfg; math.Abs(got-want) > 1e-6 {
		t.Errorf("b = %v, want the config floor %v", got, want)
	}
	// Nothing reported anywhere: the params are what they were.
	p, _ = fleetWithFloors(t, cfg, map[string]string{"a": `{}`, "b": `{}`})
	if math.Abs(p.SoCMin-cfg) > 1e-9 || p.Storages[0].MinEnergyWh != 20000*cfg {
		t.Errorf("no reported floors changed the plan: SoCMin %v", p.SoCMin)
	}
}

func TestOnlineFleetParamsIgnoresAMinimumWithNoBandAboveIt(t *testing.T) {
	// 0.96 is above the planner's 0.95 ceiling for battery a: not used.
	p, _ := fleetWithFloors(t, 0.12, map[string]string{"a": floorJSON(0.96), "b": floorJSON(0.21)})
	if got, want := p.Storages[0].MinEnergyWh, 20000*0.12; math.Abs(got-want) > 1e-6 {
		t.Errorf("a = %v, want the config floor %v", got, want)
	}
	if got, want := p.Storages[1].MinEnergyWh, 10000*0.21; math.Abs(got-want) > 1e-6 {
		t.Errorf("b = %v, want %v", got, want)
	}
}
