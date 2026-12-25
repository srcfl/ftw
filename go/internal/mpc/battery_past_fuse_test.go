package mpc

import (
	"context"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The main fuse limits what passes the meter. What the house takes from the
// battery, and what the battery takes from the roof, never gets there.
func bigBatteryService(t *testing.T, soc float64) *Service {
	t.Helper()
	svc := newCancellationTestService(t, nil)
	tel := telemetry.NewStore()
	tel.Update("bat", telemetry.DerBattery, 0, &soc, nil)
	tel.DriverHealthMut("bat").RecordSuccess()
	svc.Tele = tel
	svc.Defaults.Mode = ModeArbitrage
	svc.Defaults.SoCLevels, svc.Defaults.ActionLevels = 201, 401
	// A 21 kW inverter behind a 21 A main fuse (14.49 kW).
	svc.UpdateBatteryFleet([]BatteryFleetMember{
		{Driver: "bat", CapacityWh: 40000, MaxChargeW: 21000, MaxDischargeW: 21000},
	}, 40000, 21000, 21000)
	svc.UpdateSiteEconomics(SiteEconomics{FuseMaxW: 14490})
	return svc
}

func TestPlanDischargesForTheHouseOnTopOfTheFuse(t *testing.T) {
	svc := bigBatteryService(t, 0.9)
	svc.BaseLoad = 5000
	svc.UpdateSiteEconomics(SiteEconomics{FuseMaxW: 14490, ExportBonusOreKwh: 500})
	plan := svc.ReplanWithReason(context.Background(), "test")
	if plan == nil {
		t.Fatal("no plan published")
	}
	most, export := 0.0, 0.0
	for i, a := range plan.Actions {
		t.Logf("slot %d: battery %.0f W, grid %.0f W", i, a.BatteryW, a.GridW)
		most, export = max(most, -a.BatteryW), max(export, -a.GridW)
	}
	if export > 14490+1 {
		t.Fatalf("exports %.0f W past the 14490 W fuse", export)
	}
	if most < 19000 {
		t.Fatalf("discharges at most %.0f W; the fuse carries 14490 W out and the house takes 5000 W", most)
	}
}

func TestPlanChargesFromTheRoofOnTopOfTheFuse(t *testing.T) {
	svc := bigBatteryService(t, 0.2)
	now := time.Now().UTC().Truncate(time.Hour)
	pv, cloud := 18000.0, 0.0
	points := make([]state.ForecastPoint, 4)
	for i := range points {
		points[i] = state.ForecastPoint{
			SlotTsMs: now.Add(time.Duration(i) * time.Hour).UnixMilli(), SlotLenMin: 60,
			CloudCoverPct: &cloud, PVWEstimated: &pv, Source: "test", FetchedAtMs: now.UnixMilli(),
		}
	}
	if err := svc.Store.SaveForecasts(points); err != nil {
		t.Fatal(err)
	}
	plan := svc.ReplanWithReason(context.Background(), "test")
	if plan == nil {
		t.Fatal("no plan published")
	}
	most, importW := 0.0, 0.0
	for i, a := range plan.Actions {
		t.Logf("slot %d: battery %.0f W, solar %.0f W, grid %.0f W", i, a.BatteryW, a.PVW, a.GridW)
		most, importW = max(most, a.BatteryW), max(importW, a.GridW)
	}
	if importW > 14490+1 {
		t.Fatalf("imports %.0f W past the 14490 W fuse", importW)
	}
	if most < 17000 {
		t.Fatalf("charges at most %.0f W with 18000 W of solar and 500 W of house load", most)
	}
}
