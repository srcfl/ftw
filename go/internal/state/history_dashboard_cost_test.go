package state

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Four one-minute price slots: 100, 300, 300 and 50 öre/kWh. The mean is
// 187.5, which prices vehicle energy in the baseline.
func minuteSlotPrices(t *testing.T, s *Store, base int64) {
	t.Helper()
	var pts []PricePoint
	for m, total := range []float64{100, 300, 300, 50} {
		pts = append(pts, PricePoint{Zone: "SE3", SlotTsMs: base + int64(m)*60000, SlotLenMin: 1, SpotOreKwh: total / 2, TotalOreKwh: total, Source: "test"})
	}
	if err := s.SavePrices(pts); err != nil {
		t.Fatal(err)
	}
}

// The saving compares a baseline with the bill of the same intervals. Where
// Home use is unknown the import still costs money and stays in the bill,
// but adds to neither side of the saving.
func TestSourceSavingLeavesUnknownHomeUseOut(t *testing.T) {
	const minute = 1000.0 / 60 // Wh in one minute at 1 kW
	for _, tc := range []struct {
		name string
		// In minute 0 a 4 kW charger runs under a 1 kW house; later the
		// charger is off and the grid brings 1 kW. evMissing says, per
		// minute, whether the charger's power is unknown.
		evMissing [4]bool
		chargerOn bool
		importWh  float64
		bill      float64
		compared  float64
		house     float64
		vehicleWh float64
		coveredMs int64
	}{
		{
			name:      "fully measured",
			chargerOn: true,
			importWh:  8 * minute,
			bill:      5*minute*.1 + minute*(.3+.3+.05),
			compared:  5*minute*.1 + minute*(.3+.3+.05),
			house:     minute * (.1 + .3 + .3 + .05),
			vehicleWh: 4 * minute,
			coveredMs: 240000,
		},
		{
			// The charger stops while its power is unknown. Its last value
			// would make Home use negative, so the stretch stays unknown
			// until the charger reports again.
			name:      "unknown stretch while import continues",
			evMissing: [4]bool{false, true, true, false},
			chargerOn: true,
			importWh:  8 * minute,
			bill:      5*minute*.1 + minute*(.3+.3+.05),
			compared:  5*minute*.1 + minute*.05,
			house:     minute * (.1 + .05),
			vehicleWh: 4 * minute,
			coveredMs: 120000,
		},
		{
			name:      "no Home use",
			evMissing: [4]bool{true, true, true, true},
			importWh:  4 * minute,
			bill:      minute * (.1 + .3 + .3 + .05),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sourceStore(t)
			base := time.Now().UTC().Truncate(24 * time.Hour).UnixMilli()
			minuteSlotPrices(t, s, base)
			for i := int64(0); i <= 24; i++ {
				m := min(int(i/6), 3)
				v := HistorySources{GridW: 1000}
				if m == 0 && tc.chargerOn {
					v.GridW, v.EVW = 5000, 4000
				}
				if tc.evMissing[m] {
					v.EVW, v.Missing = 0, MissingEV
				}
				sourceTick(t, s, base+i*10000, v)
			}
			b, err := s.DailyCostBreakdownContext(context.Background(), base, base+240000, "SE3", ExportPricing{})
			if err != nil {
				t.Fatal(err)
			}
			near(t, "import Wh", b.ImportWh, tc.importWh)
			near(t, "bill", b.ActualCostOre(), tc.bill)
			near(t, "compared bill", b.ComparedCostOre, tc.compared)
			near(t, "house baseline", b.BaselineHouseOre, tc.house)
			near(t, "vehicle Wh", b.EVWh, tc.vehicleWh)
			near(t, "vehicle baseline", b.BaselineEvOre, tc.vehicleWh*.1875)
			near(t, "saved", b.SavedOre(), tc.house+tc.vehicleWh*.1875-tc.compared)
			if b.HistoryCoveredMs != tc.coveredMs || b.PricedCoveredMs != tc.coveredMs {
				t.Fatalf("coverage %d/%d ms, want %d", b.HistoryCoveredMs, b.PricedCoveredMs, tc.coveredMs)
			}
		})
	}
}

// Before source intervals, the point log marked unknown Home use per point.
// The bill now keeps that import too; the saving still leaves it out.
func TestPartialPointSavingLeavesUnknownHomeUseOut(t *testing.T) {
	s := freshStore(t)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(24 * time.Hour).UnixMilli()
	minuteSlotPrices(t, s, base)
	// A point's power covers the interval it closes. Minute 0 has 2 kW of
	// solar under a 3 kW house; minutes 1 and 2 lose Home use while the
	// grid keeps importing 1 kW; minute 3 is a plain 1 kW house.
	for i := int64(0); i <= 24; i++ {
		p := HistoryPoint{TsMs: base + i*10000, GridW: 1000, LoadW: 1000, JSON: "{}"}
		switch {
		case i <= 6:
			p.PVW, p.LoadW = -2000, 3000
		case i <= 17:
			p.LoadW, p.Missing = 0, MissingLoad
		}
		dashboardTick(t, s, fmt.Sprint(i), &p)
	}
	b, err := s.DailyCostBreakdownContext(context.Background(), base, base+240000, "SE3", ExportPricing{})
	if err != nil {
		t.Fatal(err)
	}
	minute := 1000.0 / 60
	near(t, "import Wh", b.ImportWh, 4*minute)
	near(t, "bill", b.ActualCostOre(), minute*(.1+.3+.3+.05))
	near(t, "compared bill", b.ComparedCostOre, minute*(.1+.05))
	near(t, "baseline", b.BaselineCostOre, 3*minute*.1+minute*.05)
	near(t, "saved", b.SavedOre(), 2*minute*.1)
	if b.HistoryCoveredMs != 120000 || b.PricedCoveredMs != 120000 {
		t.Fatalf("coverage %d/%d ms, want 120000", b.HistoryCoveredMs, b.PricedCoveredMs)
	}
}
