package savings

import (
	"testing"

	"github.com/srcfl/ftw/go/internal/gridcost"
)

func TestLedgerSolarCoversLoad(t *testing.T) {
	slots := []PriceSlot{{StartMs: 0, EndMs: 3_600_000, ImportOreKwh: 100, SpotOreKwh: 80}}
	buckets := []FlowBucket{{StartMs: 0, LenMs: 3_600_000, PVWh: 1000, LoadWh: 1000}}
	days := EvaluateLedger(buckets, slots, []DayWindow{{StartMs: 0, EndMs: 3_600_000}}, Battery{}, gridcost.ExportPricing{})
	d := days[0]
	if d.NoPVCostOre < 99 || d.NoPVCostOre > 101 {
		t.Fatalf("no-pv cost %v", d.NoPVCostOre)
	}
	if d.NoPVSavedOre() < 99 || d.NoPVSavedOre() > 101 {
		t.Fatalf("saved vs no pv %v", d.NoPVSavedOre())
	}
	if d.SelfSavedOre() > 0.01 || d.SelfSavedOre() < -0.01 {
		t.Fatalf("self-consumption saved %v, want 0", d.SelfSavedOre())
	}
}

func TestCheapChargeBeatsEmptySelfConsumption(t *testing.T) {
	// Actual bought 1 kWh at 10 öre and served a later 1 kWh load with it.
	// Self-consumption has no solar and starts empty, so it buys that load at 200.
	slots := []PriceSlot{
		{StartMs: 0, EndMs: 3_600_000, ImportOreKwh: 10, SpotOreKwh: 10},
		{StartMs: 3_600_000, EndMs: 7_200_000, ImportOreKwh: 200, SpotOreKwh: 150},
	}
	buckets := []FlowBucket{
		{StartMs: 0, LenMs: 3_600_000, ImportWh: 1000},
		{StartMs: 3_600_000, LenMs: 3_600_000, LoadWh: 1000},
	}
	bat := Battery{CapacityWh: 1000, MaxChargeW: 5000, MaxDischargeW: 5000}
	days := EvaluateLedger(buckets, slots, []DayWindow{{StartMs: 0, EndMs: 7_200_000}}, bat, gridcost.ExportPricing{})
	d := days[0]
	actual := d.ImportCostOre - d.ExportRevenueOre
	if actual < 9 || actual > 11 {
		t.Fatalf("actual %v", actual)
	}
	if d.SelfCostOre < 199 || d.SelfCostOre > 201 {
		t.Fatalf("self cost %v", d.SelfCostOre)
	}
	if d.SelfSavedOre() < 189 || d.SelfSavedOre() > 191 {
		t.Fatalf("saved vs self %v", d.SelfSavedOre())
	}
	if d.NoPVSavedOre() < 189 || d.NoPVSavedOre() > 191 {
		t.Fatalf("saved vs no pv %v", d.NoPVSavedOre())
	}
}

func TestNegativeExportDumbSystemPays(t *testing.T) {
	// Measured PV was curtailed to nothing. A blind battery would still
	// have produced 1 kWh and paid to export it at -80 öre/kWh.
	slots := []PriceSlot{{StartMs: 0, EndMs: 3_600_000, ImportOreKwh: 100, SpotOreKwh: -80}}
	buckets := []FlowBucket{{
		StartMs: 0, LenMs: 3_600_000, AvailablePVWh: 1000,
	}}
	days := EvaluateLedger(buckets, slots, []DayWindow{{StartMs: 0, EndMs: 3_600_000}}, Battery{}, gridcost.ExportPricing{})
	d := days[0]
	if d.ImportCostOre-d.ExportRevenueOre > 0.01 {
		t.Fatalf("actual cost %v", d.ImportCostOre-d.ExportRevenueOre)
	}
	if d.SelfExportWh < 999 || d.SelfExportWh > 1001 {
		t.Fatalf("dumb export %v", d.SelfExportWh)
	}
	if d.SelfSavedOre() < 79 || d.SelfSavedOre() > 81 {
		t.Fatalf("saved vs self %v", d.SelfSavedOre())
	}
}

func TestPositivePriceIgnoresUncurtailedPV(t *testing.T) {
	slots := []PriceSlot{{StartMs: 0, EndMs: 3_600_000, ImportOreKwh: 100, SpotOreKwh: 80}}
	buckets := []FlowBucket{{
		StartMs: 0, LenMs: 3_600_000, AvailablePVWh: 1000,
	}}
	days := EvaluateLedger(buckets, slots, []DayWindow{{StartMs: 0, EndMs: 3_600_000}}, Battery{}, gridcost.ExportPricing{})
	if days[0].SelfExportWh > 0.01 {
		t.Fatalf("dumb export %v, want the measured 0", days[0].SelfExportWh)
	}
}

func TestLossySelfUseImportsTheRoundTrip(t *testing.T) {
	slots := []PriceSlot{
		{StartMs: 0, EndMs: 3_600_000, ImportOreKwh: 100, SpotOreKwh: 80},
		{StartMs: 3_600_000, EndMs: 7_200_000, ImportOreKwh: 100, SpotOreKwh: 80},
	}
	buckets := []FlowBucket{
		{StartMs: 0, LenMs: 3_600_000, PVWh: 1000},
		{StartMs: 3_600_000, LenMs: 3_600_000, LoadWh: 1000},
	}
	bat := Battery{
		CapacityWh: 5000, MaxChargeW: 5000, MaxDischargeW: 5000,
		ChargeEfficiency: 0.9, DischargeEfficiency: 0.9,
	}
	days := EvaluateLedger(buckets, slots, []DayWindow{{StartMs: 0, EndMs: 7_200_000}}, bat, gridcost.ExportPricing{})
	d := days[0]
	if d.SelfImportWh < 180 || d.SelfImportWh > 200 {
		t.Fatalf("self import %v, want about 190", d.SelfImportWh)
	}
	if d.SelfEndWh < -0.01 || d.SelfEndWh > 0.01 {
		t.Fatalf("end charge %v, want empty", d.SelfEndWh)
	}
}

func TestReserveLimitsBlindDischarge(t *testing.T) {
	slots := []PriceSlot{{StartMs: 0, EndMs: 3_600_000, ImportOreKwh: 100, SpotOreKwh: 80}}
	buckets := []FlowBucket{{StartMs: 0, LenMs: 3_600_000, LoadWh: 1000}}
	bat := Battery{CapacityWh: 1000, MaxDischargeW: 5000, ReserveWh: 400, StartWh: 1000}
	days := EvaluateLedger(buckets, slots, []DayWindow{{StartMs: 0, EndMs: 3_600_000}}, bat, gridcost.ExportPricing{})
	d := days[0]
	if d.SelfImportWh < 399 || d.SelfImportWh > 401 {
		t.Fatalf("self import %v, want 400", d.SelfImportWh)
	}
	if d.SelfEndWh < 399 || d.SelfEndWh > 401 {
		t.Fatalf("end charge %v, want the reserve", d.SelfEndWh)
	}
}

// A bucket without a Home use record has no baseline. Its import stays in
// the bill and out of both savings and coverage.
func TestLedgerLeavesUnknownHomeUseOutOfTheSaving(t *testing.T) {
	const hour = int64(3_600_000)
	slots := []PriceSlot{
		{StartMs: 0, EndMs: hour, ImportOreKwh: 100, SpotOreKwh: 80},
		{StartMs: hour, EndMs: 2 * hour, ImportOreKwh: 300, SpotOreKwh: 250},
	}
	known := FlowBucket{StartMs: 0, LenMs: hour, ImportWh: 500, PVWh: 500, LoadWh: 1000}
	unknown := FlowBucket{StartMs: hour, LenMs: hour, ImportWh: 2000, LoadUnknown: true}
	bat := Battery{CapacityWh: 10_000, MaxChargeW: 5000, MaxDischargeW: 5000, StartWh: 4000}
	window := []DayWindow{{StartMs: 0, EndMs: 2 * hour}}

	for _, tc := range []struct {
		name      string
		buckets   []FlowBucket
		bill      float64
		compared  float64
		noPV      float64
		coveredMs int64
	}{
		{"fully measured", []FlowBucket{known}, 50, 50, 100, hour},
		{"unknown stretch while import continues", []FlowBucket{known, unknown}, 650, 50, 100, hour},
		{"no Home use", []FlowBucket{unknown}, 600, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := EvaluateLedger(tc.buckets, slots, window, bat, gridcost.ExportPricing{})[0]
			if got := d.ImportCostOre - d.ExportRevenueOre; got < tc.bill-0.01 || got > tc.bill+0.01 {
				t.Fatalf("bill %v, want %v", got, tc.bill)
			}
			if d.ComparedCostOre < tc.compared-0.01 || d.ComparedCostOre > tc.compared+0.01 {
				t.Fatalf("compared bill %v, want %v", d.ComparedCostOre, tc.compared)
			}
			if got, want := d.NoPVSavedOre(), tc.noPV-tc.compared; got < want-0.01 || got > want+0.01 {
				t.Fatalf("saved vs no pv %v, want %v", got, want)
			}
			if got, want := d.SelfSavedOre(), d.SelfCostOre-tc.compared; got != want {
				t.Fatalf("saved vs self %v, want %v", got, want)
			}
			if d.CoveredMs != tc.coveredMs || d.PricedMs != tc.coveredMs {
				t.Fatalf("coverage %d/%d ms, want %d", d.CoveredMs, d.PricedMs, tc.coveredMs)
			}
			// The blind battery waits through a bucket it cannot judge.
			if tc.coveredMs == 0 && (d.SelfCostOre != 0 || d.SelfEndWh != bat.OpeningWh()) {
				t.Fatalf("self-consumption ran without Home use: cost %v, end %v", d.SelfCostOre, d.SelfEndWh)
			}
		})
	}
}
