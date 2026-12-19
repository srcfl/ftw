package telemetry

import (
	"testing"
	"time"
)

func TestFreshBatterySoCOnline(t *testing.T) {
	s := NewStore()
	now := time.Now()
	if s.FreshBatterySoCOnline(now) {
		t.Fatal("fresh with no battery at all")
	}
	soc := 0.5
	s.Update("pv", DerPV, -1200, nil, nil)
	s.RecordDriverSuccess("pv")
	s.Update("battery", DerBattery, 0, &soc, nil)
	if s.FreshBatterySoCOnline(time.Now()) {
		t.Fatal("fresh before the driver has health")
	}
	s.RecordDriverSuccess("battery")
	if !s.FreshBatterySoCOnline(time.Now()) {
		t.Fatal("not fresh with an online battery and a new charge level")
	}
	if s.FreshBatterySoCOnline(time.Now().Add(BatterySoCMaxAge + time.Minute)) {
		t.Fatal("fresh on a charge level older than the planner accepts")
	}
	s.DriverHealthMut("battery").SetOffline()
	if s.FreshBatterySoCOnline(time.Now()) {
		t.Fatal("fresh from an offline driver")
	}
}

func TestFreshBatterySoCOnlineSkipsCalibrating(t *testing.T) {
	s := NewStore()
	soc := 0.5
	s.Update("battery", DerBattery, 0, &soc, nil)
	s.RecordDriverSuccess("battery")
	s.SetDriverCalibrating("battery", true)
	if s.FreshBatterySoCOnline(time.Now()) {
		t.Fatal("fresh from a calibrating driver the planner skips")
	}
}

// Only batteries that answer and report a calibration of their own are
// calibrating; one that went quiet is offline, and a meter is no battery.
func TestCalibratingBatteries(t *testing.T) {
	s := NewStore()
	soc := 0.5
	for _, name := range []string{"sungrow", "pixii", "quiet"} {
		s.Update(name, DerBattery, 0, &soc, nil)
		s.RecordDriverSuccess(name)
	}
	s.Update("meter", DerMeter, 100, nil, nil)
	s.RecordDriverSuccess("meter")
	if got := s.CalibratingBatteries(); len(got) != 0 {
		t.Fatalf("calibrating before any report: %v", got)
	}
	s.SetDriverCalibrating("pixii", true)
	s.SetDriverCalibrating("quiet", true)
	s.SetDriverCalibrating("meter", true)
	s.DriverHealthMut("quiet").SetOffline()
	if got := s.CalibratingBatteries(); len(got) != 1 || got[0] != "pixii" {
		t.Fatalf("calibrating = %v, want [pixii]", got)
	}
}

// The planner leaves storage out only when every battery calibrates; an
// offline one, or one FTW controls, keeps the plan waiting.
func TestEveryBatteryCalibrates(t *testing.T) {
	s := NewStore()
	if s.EveryBatteryCalibrates() {
		t.Fatal("a site without a battery calibrates")
	}
	soc := 0.5
	for _, name := range []string{"pixii", "sungrow"} {
		s.Update(name, DerBattery, 0, &soc, nil)
		s.RecordDriverSuccess(name)
	}
	s.SetDriverCalibrating("pixii", true)
	if s.EveryBatteryCalibrates() {
		t.Fatal("every battery calibrates while the Sungrow is controlled")
	}
	s.SetDriverCalibrating("sungrow", true)
	if !s.EveryBatteryCalibrates() {
		t.Fatal("both calibrate, but not every battery does")
	}
	s.DriverHealthMut("sungrow").SetOffline()
	if s.EveryBatteryCalibrates() {
		t.Fatal("every battery calibrates while the Sungrow is offline")
	}
}
