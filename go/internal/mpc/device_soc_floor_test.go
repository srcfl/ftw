package mpc

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/srcfl/ftw/go/internal/socfloor"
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

// Dispatch never discharges below Core's own floor, so the planner may not
// plan below it either, whatever lower level the inverter reports. Above it
// the inverter's level is used as is; with no level the config floor stays.
func TestOnlineFleetParamsNeverPlansBelowCoresDischargeFloor(t *testing.T) {
	const cfg = 0.13
	core := socfloor.CoreDischargeFloor
	for _, tc := range []struct {
		name   string
		data   string
		wantSo float64
	}{
		{"device 0", floorJSON(0), core},
		{"device 2 %", floorJSON(0.02), core},
		{"device 5 %", floorJSON(0.05), max(0.05, core)},
		{"device 10 %", floorJSON(0.10), max(0.10, core)},
		{"device 30 %", floorJSON(0.30), max(0.30, core)},
		{"no device value", `{}`, cfg},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := fleetWithFloors(t, cfg, map[string]string{"a": tc.data, "b": tc.data})
			if !ok {
				t.Fatal("ok=false")
			}
			for i, capWh := range []float64{20000, 10000} {
				if got, want := p.Storages[i].MinEnergyWh, capWh*tc.wantSo; math.Abs(got-want) > 1e-6 {
					t.Errorf("storage %d MinEnergyWh = %v, want %v", i, got, want)
				}
			}
			if math.Abs(p.SoCMin-tc.wantSo) > 1e-9 {
				t.Errorf("fleet SoCMin = %v, want %v", p.SoCMin, tc.wantSo)
			}
			if p.SoCMin < core-1e-12 {
				t.Errorf("planner floor %v is below Core's discharge floor %v", p.SoCMin, core)
			}
			if err := validateStorageSpecs(p, map[string]string{}); err != nil {
				t.Errorf("storages no longer add up to the fleet: %v", err)
			}
		})
	}
}

func TestPlannedDeviceFloorIsTheHigherOfDeviceAndCore(t *testing.T) {
	core := socfloor.CoreDischargeFloor
	for _, device := range []float64{0, core / 2, core, core * 2, 0.3} {
		if got, want := plannedDeviceFloor(device, 0.13), max(device, core); got != want {
			t.Errorf("plannedDeviceFloor(%v) = %v, want %v", device, got, want)
		}
		// The owner's planner floor of 0 leaves the inverter's own level.
		if got := plannedDeviceFloor(device, 0); got != device {
			t.Errorf("plannedDeviceFloor(%v, 0) = %v, want %v", device, got, device)
		}
	}
}

// With a planner floor of 0 the whole battery is planned, down to the level
// the inverter reports when it has one.
func TestOnlineFleetParamsPlansAWholeBatteryTheOwnerChose(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       float64
	}{
		{"no device value", `{}`, 0},
		{"device 0", floorJSON(0), 0},
		{"device 2 %", floorJSON(0.02), 0.02},
		{"device 10 %", floorJSON(0.10), 0.10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := fleetWithFloors(t, 0, map[string]string{"a": tc.data, "b": tc.data})
			if !ok {
				t.Fatal("ok=false")
			}
			for i, capWh := range []float64{20000, 10000} {
				if got, want := p.Storages[i].MinEnergyWh, capWh*tc.want; math.Abs(got-want) > 1e-6 {
					t.Errorf("storage %d MinEnergyWh = %v, want %v", i, got, want)
				}
			}
			if math.Abs(p.SoCMin-tc.want) > 1e-9 {
				t.Errorf("fleet SoCMin = %v, want %v", p.SoCMin, tc.want)
			}
			if err := validateStorageSpecs(p, map[string]string{}); err != nil {
				t.Errorf("storages no longer add up to the fleet: %v", err)
			}
		})
	}
}
