package savings

import (
	"math"
	"testing"

	"github.com/srcfl/ftw/go/internal/gridcost"
	"github.com/srcfl/ftw/go/internal/mpc"
)

const hourMs int64 = 60 * 60 * 1000

func at(h int) int64 { return int64(h) * hourMs }

// fixturePrices is one winter day: cheap night and morning, an expensive
// evening. Export earns the spot price.
var fixturePrices = []struct {
	from, to  int
	imp, spot float64
}{
	{0, 6, 50, 30}, {6, 8, 60, 40}, {8, 17, 100, 70}, {17, 21, 300, 220}, {21, 24, 120, 90},
}

func priceAt(h int) (imp, spot float64) {
	for _, p := range fixturePrices {
		if h >= p.from && h < p.to {
			return p.imp, p.spot
		}
	}
	panic("no price")
}

func fixtureSlots() []PriceSlot {
	var out []PriceSlot
	for _, p := range fixturePrices {
		out = append(out, PriceSlot{StartMs: at(p.from), EndMs: at(p.to), ImportOreKwh: p.imp, SpotOreKwh: p.spot})
	}
	return out
}

// hourly builds one planned hour.
func hourly(h int, loadW, batteryW, soc float64) mpc.Action {
	imp, spot := priceAt(h)
	return mpc.Action{
		SlotStartMs: at(h), SlotLenMin: 60, PriceOre: imp, SpotOre: spot,
		LoadW: loadW, BatteryW: batteryW, GridW: loadW + batteryW, SoC: soc,
	}
}

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.01 {
		t.Fatalf("%s = %.3f, want %.3f", name, got, want)
	}
}

// The household uses 500 W through the night and morning. The battery,
// 10 kWh at half charge at midnight, buys 4 kWh between 06:00 and 08:00.
// At noon the ledger shows a loss: the charge is paid for and the evening
// it is for has not come.
func morningSoFar(t *testing.T) float64 {
	t.Helper()
	var buckets []FlowBucket
	for h := 0; h < 12; h++ {
		b := FlowBucket{StartMs: at(h), LenMs: hourMs, LoadWh: 500, ImportWh: 500}
		if h == 6 || h == 7 {
			b.ImportWh += 2000
		}
		buckets = append(buckets, b)
	}
	day := EvaluateLedger(buckets, fixtureSlots(), []DayWindow{{StartMs: 0, EndMs: at(12)}}, Battery{}, gridcost.ExportPricing{})[0]
	// Baseline 6×0.5×50 + 2×0.5×60 + 4×0.5×100 = 410.
	// Paid 6×0.5×50 + 2×2.5×60 + 4×0.5×100 = 650.
	near(t, "saved so far", day.NoPVSavedOre(), -240)
	return day.NoPVSavedOre()
}

// The fixture day: a morning charge, an evening discharge, and a battery
// that ends at 30 % after starting at 50 %. Two of the six kWh the evening
// spends were bought before today, so the day pays for them.
func TestForecastDayMorningChargeEveningDischargeEndsLower(t *testing.T) {
	soFar := morningSoFar(t)
	var plan []mpc.Action
	soc := 0.9
	for h := 12; h < 24; h++ {
		switch {
		case h < 17:
			plan = append(plan, hourly(h, 500, 0, soc))
		case h < 21:
			soc -= 0.15
			plan = append(plan, hourly(h, 1500, -1500, soc))
		default:
			plan = append(plan, hourly(h, 800, 0, soc))
		}
	}
	value, ok := DayMeanImportOre(fixtureSlots(), 0, at(24), 0.95)
	if !ok {
		t.Fatal("no mean price")
	}
	near(t, "day mean import price", value, 120)
	got, ok := ForecastDay(ForecastInput{
		SoFarOre: soFar, FromMs: at(12), UntilMs: at(24),
		Actions: plan, InitialSoC: 0.9, CapacityWh: 10_000, DayStartSoC: 0.5,
		StoredValueOreKwh: value,
	})
	if !ok {
		t.Fatal("forecast refused a plan that reaches midnight")
	}
	// The evening's 6 kWh replace 4 h × 1.5 kWh at 300 öre.
	near(t, "plan saved", got.PlanSavedOre, 1800)
	near(t, "stored Wh", got.StoredWh, -2000)
	near(t, "stored öre", got.StoredOre, -240)
	near(t, "saved by midnight", got.SavedOre, -240+1800-240)
	// The day's row reads without the stored energy once the day is over.
	near(t, "closing", got.ClosingOre, -240+1800)
}

// The stored energy is valued at today's mean import price, weighted by
// time: 6 h at 50, 2 at 60, 9 at 100, 4 at 300 and 3 at 120.
func TestDayMeanImportOreWeighsByTime(t *testing.T) {
	got, ok := DayMeanImportOre(fixtureSlots(), 0, at(24), 0.95)
	if !ok {
		t.Fatal("no mean")
	}
	near(t, "mean", got, (6*50+2*60+9*100+4*300+3*120)/24.0)
	if _, ok := DayMeanImportOre(fixtureSlots()[:4], 0, at(24), 0.95); ok {
		t.Fatal("a day without prices after 21:00 got a mean")
	}
	if _, ok := DayMeanImportOre(nil, 0, at(24), 0.95); ok {
		t.Fatal("no prices got a mean")
	}
}

// A battery that charges in the morning and spends it all by evening ends
// where it started: the forecast is the saving so far and the plan's, with
// nothing to correct.
func TestForecastDayChargeForTheEveningIsNotALoss(t *testing.T) {
	soFar := morningSoFar(t)
	var plan []mpc.Action
	soc := 0.9
	for h := 12; h < 24; h++ {
		switch {
		case h < 17:
			plan = append(plan, hourly(h, 500, 0, soc))
		case h < 21:
			soc -= 0.1
			plan = append(plan, hourly(h, 1000, -1000, soc))
		default:
			plan = append(plan, hourly(h, 800, 0, soc))
		}
	}
	got, ok := ForecastDay(ForecastInput{
		SoFarOre: soFar, FromMs: at(12), UntilMs: at(24),
		Actions: plan, InitialSoC: 0.9, CapacityWh: 10_000, DayStartSoC: 0.5,
		StoredValueOreKwh: 150,
	})
	if !ok {
		t.Fatal("no forecast")
	}
	near(t, "stored Wh", got.StoredWh, 0)
	near(t, "saved by midnight", got.SavedOre, -240+4*1*300)
	if got.SavedOre <= 0 {
		t.Fatalf("a charge spent the same evening reads as a loss: %v", got.SavedOre)
	}
}

// Energy bought late for tomorrow costs today money and is worth today's
// mean price. Bought at that price, it leaves the day even.
func TestForecastDayCreditsEnergyLeftForTomorrow(t *testing.T) {
	plan := []mpc.Action{
		hourly(21, 500, 0, 0.5),
		hourly(22, 500, 2000, 0.7),
		hourly(23, 500, 2000, 0.9),
	}
	got, ok := ForecastDay(ForecastInput{
		FromMs: at(21), UntilMs: at(24),
		Actions: plan, InitialSoC: 0.5, CapacityWh: 10_000, DayStartSoC: 0.5,
		StoredValueOreKwh: 120,
	})
	if !ok {
		t.Fatal("no forecast")
	}
	near(t, "plan saved", got.PlanSavedOre, -2*2*120)
	near(t, "stored Wh", got.StoredWh, 4000)
	near(t, "saved by midnight", got.SavedOre, 0)
	near(t, "closing", got.ClosingOre, -480)
}

// Without a battery the day's level does not matter, and planned export
// earns the export price, not the import price.
func TestForecastDayWithoutBatteryPricesExport(t *testing.T) {
	plan := []mpc.Action{
		{SlotStartMs: at(22), SlotLenMin: 60, PriceOre: 120, SpotOre: 90, LoadW: 500, PVW: -1500, GridW: -1000},
		{SlotStartMs: at(23), SlotLenMin: 60, PriceOre: 120, SpotOre: 90, LoadW: 500, GridW: 500},
	}
	got, ok := ForecastDay(ForecastInput{
		SoFarOre: 50, FromMs: at(22), UntilMs: at(24), Actions: plan,
		DayStartSoC: 0.9, StoredValueOreKwh: 150,
		Export: gridcost.ExportPricing{BonusOreKwh: 10, FeeOreKwh: 5},
	})
	if !ok {
		t.Fatal("no forecast")
	}
	// 22–23: baseline 0.5×120 = 60; export 1 kWh at 90+10−5 = 95 earns 95.
	// 23–24: baseline 60, paid 60.
	near(t, "plan saved", got.PlanSavedOre, 60+95)
	near(t, "stored", got.StoredOre, 0)
	near(t, "saved by midnight", got.SavedOre, 50+155)
}

// Now falls inside a slot: only the rest of it counts. Midnight falls inside
// a two-hour slot: the level there is read between the slot's ends, and
// only the hour before midnight counts.
func TestForecastDayClipsToNowAndMidnight(t *testing.T) {
	plan := []mpc.Action{
		hourly(22, 1000, -1000, 0.4),
		{SlotStartMs: at(23), SlotLenMin: 120, PriceOre: 120, SpotOre: 90, LoadW: 1000, BatteryW: -1000, GridW: 0, SoC: 0.2},
	}
	got, ok := ForecastDay(ForecastInput{
		FromMs: at(22) + hourMs/2, UntilMs: at(24),
		Actions: plan, InitialSoC: 0.45, CapacityWh: 10_000, DayStartSoC: 0.5,
		StoredValueOreKwh: 100,
	})
	if !ok {
		t.Fatal("no forecast")
	}
	near(t, "plan saved", got.PlanSavedOre, 0.5*120+1*120)
	near(t, "stored Wh", got.StoredWh, (0.3-0.5)*10_000)
}

// No number when the plan leaves part of the day unplanned.
func TestForecastDayNeedsEveryMomentToMidnight(t *testing.T) {
	full := []mpc.Action{hourly(21, 500, 0, 0.5), hourly(22, 500, 0, 0.5), hourly(23, 500, 0, 0.5)}
	in := ForecastInput{FromMs: at(21), UntilMs: at(24), InitialSoC: 0.5, CapacityWh: 10_000, DayStartSoC: 0.5, StoredValueOreKwh: 100}
	for name, actions := range map[string][]mpc.Action{
		"none":            nil,
		"ends at 23:00":   full[:2],
		"a gap at 22:00":  {full[0], full[2]},
		"starts at 22:00": full[1:],
	} {
		in.Actions = actions
		if _, ok := ForecastDay(in); ok {
			t.Errorf("%s: forecast given", name)
		}
	}
	bad := append([]mpc.Action(nil), full...)
	bad[1].GridW = math.Inf(1)
	in.Actions = bad
	if _, ok := ForecastDay(in); ok {
		t.Error("a non-finite grid power passed")
	}
	in.Actions = full
	in.DayStartSoC = math.NaN()
	if _, ok := ForecastDay(in); ok {
		t.Error("a non-finite battery level passed")
	}
	in.DayStartSoC = 0.5
	if _, ok := ForecastDay(in); !ok {
		t.Error("a full plan was refused")
	}
}
