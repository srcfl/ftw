package mpc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// Field case, November 2026: after a restart with the PV inverter silent, the
// forecast identity stayed unconfirmed. The forecast snapshot then gave no
// load predictor, the household reading was invalid for the same reason, and
// planner.base_load_w was unset. Core planned 0 W of house load in every slot
// for 12 hours while the house drew 1.4-4.8 kW.
func TestPendingIdentityNeverPlansZeroHouseLoad(t *testing.T) {
	svc := plannerTestService(t)
	svc.BaseLoad = 0 // planner.base_load_w unset, as on the field site
	svc.HouseholdMeasurement = func() telemetry.ForecastReading {
		return telemetry.ForecastReading{HouseholdW: 4800, Valid: false, Reason: "unconfirmed_device_identity"}
	}
	// What the forecast snapshot returned while the identity was pending.
	svc.ForecastSnapshot = func(time.Time, []state.ForecastPoint) ForecastInputs {
		return ForecastInputs{Weather: []state.ForecastPoint{}}
	}
	plan := svc.Replan(context.Background())
	if plan == nil {
		// Refusing to plan is acceptable when it is named: dispatch then falls
		// back to self-consumption, which covers the house from the battery.
		if msg := svc.PlanSnapshot().Error; !strings.Contains(msg, "house load") {
			t.Fatalf("refused without naming the missing house load: %q", msg)
		}
		return
	}
	for i, a := range plan.Actions {
		if !(a.LoadW > 0) {
			t.Errorf("slot %d planned house load %.0f W (battery %.0f W, cost %.1f öre)", i, a.LoadW, a.BatteryW, plan.TotalCostOre)
		}
	}
}

func TestZeroForecastLoadIsMissingData(t *testing.T) {
	slots := []Slot{{LoadW: 0}, {LoadW: 0}, {LoadW: 900}}
	legacy := []Slot{{LoadW: 700}, {LoadW: 0}, {LoadW: 0}}
	got, err := recoverInvalidForecastLoads(slots, legacy, 300)
	if err == nil || got[0].LoadW != 700 || got[1].LoadW != 300 || got[2].LoadW != 900 {
		t.Fatalf("zero load not replaced by legacy, then prior: %+v %v", got, err)
	}
	if slots[0].LoadW != 0 {
		t.Fatal("recovery mutated the raw forecast")
	}
	got, _ = recoverInvalidForecastLoads(slots, legacy, 0)
	if got[1].LoadW != 0 {
		t.Fatalf("invented a load with no source: %+v", got)
	}
	prefix, err := houseLoadPrefix(got)
	if err == nil || len(prefix) != 1 {
		t.Fatalf("plan kept a slot with no house load: %d slots, %v", len(prefix), err)
	}
	if priorForecast(slots, 0, false) != nil {
		t.Fatal("an unset load prior became a zero-load forecast")
	}
}
