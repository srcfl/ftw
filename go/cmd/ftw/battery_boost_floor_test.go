package main

import "testing"

func TestBatteryBoostReserveFloorFollowsTheInverter(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name                 string
		lease                float64
		device, cfg, planner *float64
		want                 float64
	}{
		{"inverter above lease", 0.10, f(0.27), f(0.15), nil, 0.27},
		{"inverter below config wins", 0.05, f(0.08), f(0.35), f(0.4), 0.08},
		{"inverter below lease keeps the lease", 0.20, f(0.06), nil, nil, 0.20},
		{"config fallback", 0.05, nil, f(0.22), nil, 0.22},
		{"planner fallback", 0.05, nil, nil, f(0.18), 0.18},
		{"higher of battery and planner config", 0.05, nil, f(0.12), f(0.21), 0.21},
		{"neither known: only the lease", 0.14, nil, nil, nil, 0.14},
		{"planner chose 0: the lease still holds", 0.14, nil, nil, f(0), 0.14},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := batteryBoostReserveFloor(tc.lease, tc.device, tc.cfg, tc.planner); got != tc.want {
				t.Fatalf("floor = %v, want %v", got, tc.want)
			}
		})
	}
}
