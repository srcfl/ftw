package savings

import (
	"math"

	"github.com/srcfl/ftw/go/internal/gridcost"
	"github.com/srcfl/ftw/go/internal/mpc"
)

// ForecastBasis names the rule ForecastDay follows. A client that reads a
// basis it does not know should not show the number.
const ForecastBasis = "plan_to_midnight"

// ForecastInput is what ForecastDay needs to say how today will end.
type ForecastInput struct {
	// SoFarOre is today's saving from local midnight to FromMs, on the
	// same no-PV, no-battery baseline as the day's saved_ore.
	SoFarOre float64
	// FromMs is now; UntilMs is the next local midnight.
	FromMs  int64
	UntilMs int64
	// Actions are the published plan's slots in time order. InitialSoC is
	// the battery level the plan starts from, CapacityWh the battery it
	// plans. Zero capacity means there is no battery to account for.
	Actions    []mpc.Action
	InitialSoC float64
	CapacityWh float64
	// DayStartSoC is the measured battery level at the midnight that began
	// today, 0 to 1.
	DayStartSoC float64
	// StoredValueOreKwh values the stored energy the day leaves behind or
	// uses up: today's mean import price (DayMeanImportOre).
	StoredValueOreKwh float64
	Export            gridcost.ExportPricing
}

// DayForecast is today's saving by midnight and its parts, in öre.
//
//	ClosingOre = SoFarOre + PlanSavedOre
//	SavedOre   = ClosingOre + StoredOre
type DayForecast struct {
	SavedOre float64
	// ClosingOre is what the day's saved_ore will read at midnight if the
	// plan holds. A finished day is not corrected for stored energy.
	ClosingOre float64
	// PlanSavedOre is the plan's saving from FromMs to midnight.
	PlanSavedOre float64
	// StoredWh is the battery's energy at midnight minus its energy at the
	// midnight that began today. StoredOre is that energy at
	// StoredValueOreKwh: positive when the day leaves energy for tomorrow,
	// negative when it spends energy bought before today.
	StoredWh          float64
	StoredOre         float64
	StoredValueOreKwh float64
}

// ForecastDay adds the plan's saving for the rest of today to the saving so
// far, then corrects for the battery's energy at midnight against where it
// started the day. It prices each planned slot as the ledger prices a
// measured one: demand at the import price is the baseline, planned import
// costs the import price and planned export earns the export price.
//
// It reports false when the plan does not cover every moment from FromMs
// to midnight, or when an input is not a finite number.
func ForecastDay(in ForecastInput) (DayForecast, bool) {
	if in.UntilMs <= in.FromMs || !finiteAll(in.SoFarOre, in.InitialSoC, in.CapacityWh, in.DayStartSoC, in.StoredValueOreKwh) {
		return DayForecast{}, false
	}
	var planOre float64
	var coveredMs int64
	prevSoC := in.InitialSoC
	endSoC, endKnown := 0.0, false
	for _, a := range in.Actions {
		start := a.SlotStartMs
		end := start + int64(a.SlotLenMin)*60_000
		if end <= start || !finiteAll(a.PriceOre, a.SpotOre, a.LoadW, a.GridW, a.SoC) {
			return DayForecast{}, false
		}
		if !endKnown && start < in.UntilMs && end >= in.UntilMs {
			endSoC = prevSoC + (a.SoC-prevSoC)*float64(in.UntilMs-start)/float64(end-start)
			endKnown = true
		}
		prevSoC = a.SoC
		from, until := max(start, in.FromMs), min(end, in.UntilMs)
		if until <= from {
			continue
		}
		coveredMs += until - from
		kwh := func(w float64) float64 { return w * float64(until-from) / 3_600_000_000 }
		demandW := a.LoadW + evPowerW(a)
		if demandW < 0 {
			demandW = 0
		}
		baseline := kwh(demandW) * a.PriceOre
		actual := kwh(math.Max(a.GridW, 0))*a.PriceOre -
			kwh(math.Max(-a.GridW, 0))*gridcost.ExportPriceOre(a.SpotOre, in.Export)
		planOre += baseline - actual
	}
	// A second of slack absorbs rounding in slot starts; a real gap is a
	// slot the plan does not cover.
	if !endKnown || coveredMs < in.UntilMs-in.FromMs-1000 {
		return DayForecast{}, false
	}
	out := DayForecast{PlanSavedOre: planOre, StoredValueOreKwh: in.StoredValueOreKwh}
	if in.CapacityWh > 0 {
		out.StoredWh = (endSoC - in.DayStartSoC) * in.CapacityWh
		out.StoredOre = out.StoredWh / 1000 * in.StoredValueOreKwh
	}
	out.ClosingOre = in.SoFarOre + out.PlanSavedOre
	out.SavedOre = out.ClosingOre + out.StoredOre
	if !finiteAll(out.SavedOre, out.StoredWh) {
		return DayForecast{}, false
	}
	return out, true
}

// DayMeanImportOre is the time-weighted mean import price over [startMs,
// endMs). It reports false unless prices cover at least minShare of it.
func DayMeanImportOre(slots []PriceSlot, startMs, endMs int64, minShare float64) (float64, bool) {
	if endMs <= startMs {
		return 0, false
	}
	var sum, covered float64
	for _, sl := range slots {
		a, b := max(sl.StartMs, startMs), min(sl.EndMs, endMs)
		if b <= a || !finiteAll(sl.ImportOreKwh) {
			continue
		}
		sum += sl.ImportOreKwh * float64(b-a)
		covered += float64(b - a)
	}
	if covered <= 0 || covered < minShare*float64(endMs-startMs) {
		return 0, false
	}
	return sum / covered, true
}

// evPowerW is the planned charger power, summed across chargers. A plan with
// one charger may carry it only in LoadpointW.
func evPowerW(a mpc.Action) float64 {
	if len(a.LoadpointPowerW) == 0 {
		return a.LoadpointW
	}
	var sum float64
	for _, w := range a.LoadpointPowerW {
		sum += w
	}
	return sum
}

func finiteAll(vs ...float64) bool {
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return false
		}
	}
	return true
}
