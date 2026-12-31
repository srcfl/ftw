package mpc

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"
)

// A full charge takes a battery to 100 % and holds it there, so its BMS can
// balance the cells and set its charge level right. internal/fullcharge
// decides when one is due and when it is done. The planner does two things:
//
//   - CheapestFullCharge finds the hours where it costs least, by planning
//     the horizon once for each start and comparing the bills.
//   - SetFullCharge puts the chosen window in every plan, as a band with a
//     100 % minimum, and lifts the ceiling of the batteries that take part.
//
// The window is a target, not a limit, so it can never make a plan
// infeasible. The fuse, the import and export limits, the mode and the cars
// hold as in any other plan: in self-consumption the battery reaches the top
// on solar alone.

// fullChargeBandID names the window in Plan.Bands. The leading underscore
// keeps it apart from an owner's band (ValidSocBandID).
const fullChargeBandID = "_full_charge"

// FullChargeWindow is a planned full charge. The batteries are at the top
// from FromMs and held there until UntilMs.
type FullChargeWindow struct {
	Drivers []string `json:"drivers"`
	FromMs  int64    `json:"from_ms"`
	UntilMs int64    `json:"until_ms"`
	// CostOre is what the full charge adds to the bill over the horizon, as
	// estimated when the window was chosen.
	CostOre float64 `json:"cost_ore"`
}

func (w FullChargeWindow) band() SocBand {
	return SocBand{ID: fullChargeBandID, MinSoC: 1, FromMs: w.FromMs, UntilMs: w.UntilMs}
}

// ErrNoFullChargeWindow means no start in the horizon gets the batteries to
// the top: too little sun in self-consumption, too short a horizon, or an
// owner's band that keeps them lower.
var ErrNoFullChargeWindow = errors.New("no hours in the plan's horizon reach a full charge")

const (
	// The search's grid is coarser than the planner's own: it only compares
	// starts with each other, once for every hour of the horizon.
	fullChargeSoCLevels    = 101
	fullChargeActionLevels = 51
	// fullChargeShort is how much of the batteries a start may miss the top
	// by and still count as reached: the search's grid is 1 % of them.
	fullChargeShort = 0.015
)

// SetFullCharge sets the planned full charge; nil clears it. The caller asks
// for a replan.
func (s *Service) SetFullCharge(w *FullChargeWindow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w == nil {
		s.fullCharge = nil
		return
	}
	copied := *w
	copied.Drivers = slices.Clone(w.Drivers)
	s.fullCharge = &copied
}

// planningFleetLocked is the configured fleet with the ceiling lifted for the
// batteries in a planned full charge. Callers hold s.mu.
func (s *Service) planningFleetLocked() []BatteryFleetMember {
	if s.fullCharge == nil {
		return slices.Clone(s.BatteryFleet)
	}
	return fleetAtFull(s.BatteryFleet, s.fullCharge.Drivers)
}

func fleetAtFull(fleet []BatteryFleetMember, drivers []string) []BatteryFleetMember {
	out := slices.Clone(fleet)
	for i := range out {
		if slices.Contains(drivers, out[i].Driver) {
			out[i].SoCMax, out[i].fullCharge = 1, true
		}
	}
	return out
}

// planningBands is the owner's bands, then the planned full charge.
func (s *Service) planningBands(now time.Time) []SocBand {
	bands := s.SocBands(now)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.fullCharge != nil {
		if b := s.fullCharge.band(); b.Live(now) {
			bands = append(bands, b)
		}
	}
	return bands
}

// applyFullCharge puts a planned full charge on the slot sets. When every
// battery takes part it is a band on the fleet, and it returns that. With
// others on the site it marks the slots instead: a band would charge them to
// their top too, and take the fleet's hours for a battery that needs a few
// kWh. Several batteries are always Energyplan's to plan, so only its
// request and the check of its answer read the marks.
func applyFullCharge(sets [][]Slot, timeline []Slot, p Params, b SocBand) (BandPlan, bool) {
	taking := 0
	for _, storage := range p.Storages {
		if storage.FullCharge {
			taking++
		}
	}
	if taking == len(p.Storages) {
		return applyOneSocBand(sets, timeline, p, b), true
	}
	if taking > 0 {
		arrival, hold := bandSlots(timeline, b)
		for _, set := range sets {
			for _, i := range append([]int{arrival}, hold...) {
				if i >= 0 && i < len(set) {
					set[i].FullCharge = true
				}
			}
		}
	}
	return BandPlan{}, false
}

// fullIn reports whether the storage is held at its maximum in the slot.
func (s StorageAssetSpec) fullIn(slot Slot) bool { return slot.FullCharge && s.FullCharge }

// ownedBands is planningBands without the planned full charge.
func ownedBands(bands []SocBand) []SocBand {
	if n := len(bands); n > 0 && bands[n-1].ID == fullChargeBandID {
		return bands[:n-1]
	}
	return bands
}

// FullChargeBlocked reports whether an owner's band sets a maximum somewhere
// in the window. The owner's band wins.
func (s *Service) FullChargeBlocked(w FullChargeWindow, now time.Time) bool {
	return blocksFullCharge(s.SocBands(now), w.band())
}

func blocksFullCharge(bands []SocBand, full SocBand) bool {
	for _, b := range bands {
		if b.HasMax() && b.overlaps(full) {
			return true
		}
	}
	return false
}

// PlannedUntil is how far the prices of the plan CheapestFullCharge chooses
// from reach. Zero before this run has made one: a plan restored after a
// restart does not have the slots to choose from.
func (s *Service) PlannedUntil() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.fullChargeSlots) == 0 {
		return time.Time{}
	}
	end, ok := slotEndMs(s.fullChargeSlots[len(s.fullChargeSlots)-1])
	if !ok {
		return time.Time{}
	}
	return time.UnixMilli(end)
}

// CheapestFullCharge finds where in the published plan's horizon a full
// charge of length costs least for the named batteries. It plans the horizon
// once for every whole hour the window can start on and once without a window,
// on the prices and forecast of the published plan and the batteries' charge
// level now. A start that does not reach the top is left out. Windows that
// end by the given time win over later ones; pass now for the cheapest of
// all.
//
// The search uses Core's own planner on the named batteries as one, with what
// the plan has the cars and the other batteries do as part of the load,
// whichever planner made the plan. It picks hours and never commands anything.
func (s *Service) CheapestFullCharge(ctx context.Context, drivers []string, length time.Duration, by, now time.Time) (FullChargeWindow, error) {
	s.mu.RLock()
	plan := s.last
	slots := slices.Clone(s.fullChargeSlots)
	p := s.lastParams
	p.SoCMin, p.SoCMax = s.Defaults.SoCMin, s.Defaults.SoCMax
	fleet := slices.Clone(s.BatteryFleet)
	fuseMaxW := s.SiteEconomics.FuseMaxW
	s.mu.RUnlock()
	if plan == nil || len(slots) == 0 || len(slots) > len(plan.Actions) || plan.Actions[0].SlotStartMs != slots[0].StartMs {
		return FullChargeWindow{}, errors.New("no plan to choose from yet")
	}
	// The other batteries keep to the plan, as the cars do.
	taking := make([]BatteryFleetMember, 0, len(fleet))
	for _, b := range fleet {
		if slices.Contains(drivers, b.Driver) {
			taking = append(taking, b)
			continue
		}
		for i := range slots {
			slots[i].LoadW += plan.Actions[i].StoragePowerW[b.Driver]
		}
	}
	for i := range slots {
		slots[i].LoadW = max(0, slots[i].LoadW) + max(0, plan.Actions[i].LoadpointW)
	}
	nowMs := now.Truncate(time.Minute).UnixMilli() // bands are cut on whole minutes
	slots = slices.DeleteFunc(slots, func(slot Slot) bool {
		end, ok := slotEndMs(slot)
		return !ok || end <= nowMs
	})
	normal, ok := s.onlineFleetParams(p, taking, fuseMaxW)
	if !ok || len(slots) == 0 {
		return FullChargeWindow{}, errors.New("waiting for a battery with a fresh charge level")
	}
	lifted, _ := s.onlineFleetParams(p, fleetAtFull(taking, drivers), fuseMaxW)
	normal, lifted = asOneBattery(normal), asOneBattery(lifted)

	free, err := OptimizeContext(ctx, slots, normal)
	if err != nil {
		return FullChargeWindow{}, err
	}
	// What is left in the battery is worth what it saves at the day's
	// cheapest hours, in every mode. The planner's own end values, the
	// evening's price in self-consumption and the cost of a refill in
	// arbitrage, make a full charge late in the horizon look like income.
	leftOreKwh := refillPrice(s.lastKnownDay(slots), normal) * normal.ChargeEfficiency * normal.DischargeEfficiency
	bill := func(slots []Slot, p Params, plan Plan) float64 {
		p.TerminalSoCPrice = leftOreKwh
		return fullChargeBillOre(slots, p, plan)
	}
	freeOre := bill(slots, normal, free)

	bands := s.SocBands(now)
	horizonEnd, _ := slotEndMs(slots[len(slots)-1])
	var best FullChargeWindow
	found, bestInTime := false, false
	for i, slot := range slots {
		// Whole hours, and the current slot for a battery already near the
		// top.
		if i > 0 && slot.StartMs%time.Hour.Milliseconds() != 0 {
			continue
		}
		w := FullChargeWindow{Drivers: slices.Clone(drivers), FromMs: max(slot.StartMs, nowMs)}
		w.UntilMs = w.FromMs + length.Milliseconds()
		if w.UntilMs > horizonEnd {
			break
		}
		if blocksFullCharge(bands, w.band()) {
			continue
		}
		held := slices.Clone(slots)
		bandPlan := applyOneSocBand([][]Slot{held}, held, lifted, w.band())
		candidate, err := OptimizeContext(ctx, held, lifted)
		if err != nil {
			return FullChargeWindow{}, err
		}
		if len(candidate.Actions) != len(held) || bandShortWh(held, candidate, bandPlan, lifted) > fullChargeShort*lifted.CapacityWh {
			continue
		}
		w.CostOre = math.Round(bill(held, lifted, candidate) - freeOre)
		inTime := w.UntilMs <= by.UnixMilli()
		if !found || inTime && !bestInTime || inTime == bestInTime && w.CostOre < best.CostOre-0.5 {
			best, found, bestInTime = w, true, inTime
		}
	}
	if !found {
		return FullChargeWindow{}, ErrNoFullChargeWindow
	}
	return best, nil
}

// asOneBattery drops what Core DP cannot plan: several storages and cars.
func asOneBattery(p Params) Params {
	p.Storages, p.Loadpoint, p.Loadpoints = nil, nil, nil
	p.SoCLevels, p.ActionLevels = fullChargeSoCLevels, fullChargeActionLevels
	return p
}

// fullChargeBillOre is a plan's bill for comparing full charges: grid energy
// and peak tariff, less the value of what the battery ends with.
func fullChargeBillOre(slots []Slot, p Params, plan Plan) float64 {
	return terminalCorrectedOre(replayedGridCost(slots, p, plan), planEndSoC(&plan), p) + plannedDemandOre(p.DemandCharges, slots, plan)
}

// plannedDemandOre is what the plan's import costs under the peak tariffs:
// the price times the mean of the TopN highest days, each day at its highest
// clock hour.
func plannedDemandOre(charges []DemandCharge, slots []Slot, plan Plan) float64 {
	total := 0.0
	for _, c := range charges {
		if c.TopN <= 0 {
			continue
		}
		days := map[string]float64{}
		for _, h := range c.Hours {
			kWh := h.ElapsedImportKWh
			for i, slot := range slots {
				end, ok := slotEndMs(slot)
				overlapMs := min(end, h.EndMs) - max(slot.StartMs, h.StartMs)
				if ok && overlapMs > 0 && i < len(plan.Actions) {
					kWh += max(0, plan.Actions[i].GridW) / 1000 * float64(overlapMs) / 3.6e6
				}
			}
			weight := h.Weight
			if weight <= 0 {
				weight = 1
			}
			if hours := float64(h.EndMs-h.StartMs) / 3.6e6; hours > 0 {
				days[h.Group] = max(days[h.Group], kWh/hours*weight)
			}
		}
		peaks := slices.Clone(c.AlreadyKW)
		for _, kW := range days {
			peaks = append(peaks, kW)
		}
		slices.Sort(peaks)
		slices.Reverse(peaks)
		for _, kW := range peaks[:min(len(peaks), c.TopN)] {
			total += c.PricePerKW * kW / float64(c.TopN)
		}
	}
	return total
}
