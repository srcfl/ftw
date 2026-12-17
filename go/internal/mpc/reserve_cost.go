package mpc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// What the backup reserve costs (#2125): Core DP plans the published plan's
// slots twice, with the reserve's floors and refill target and without
// them, a battery goal kept in both. The difference of their grid costs,
// each net of the energy it leaves stored at the terminal price, is what
// holding the reserve costs over the horizon; per day it is scaled to 24
// hours. Core DP gives both numbers on one basis whichever planner made the
// plan. It runs after publication, within reserveCostTimeout, and only adds
// the number to the plan: it never changes the plan's actions. Core DP cannot
// plan several storages, so there the cost is unknown.

// reserveCostTimeout bounds the two solves together.
const reserveCostTimeout = 10 * time.Second

// withoutReserve is slots without the reserve's floors and refill target,
// keeping a battery goal's target and any SoC band. The cost of the
// backup reserve is then not also the cost of a band.
func withoutReserve(slots []Slot, goal *GoalPlan, bands []BandPlan) []Slot {
	out := append([]Slot(nil), slots...)
	goalSlot := -1
	if goal != nil && goal.InHorizon {
		goalSlot = refillSlot(out, time.UnixMilli(goal.Goal.ByMs))
	}
	for i := range out {
		out[i].SoCFloor = 0
		out[i].SoCTarget = 0
		out[i].SoCCeiling = 0
		out[i].SoCCap = 0
		if i == goalSlot {
			out[i].SoCTarget = goal.PlannedSoC
		}
	}
	for _, b := range bands {
		stampPlannedBand(out, b)
	}
	return out
}

// replayedGridCost is what a plan's grid energy costs, on Core's grid cost
// model.
func replayedGridCost(slots []Slot, p Params, plan Plan) float64 {
	total := 0.0
	for i, slot := range slots {
		total += SlotGridCostOre(slot, plan.Actions[i].GridW*slot.DurationHours()/1000, p)
	}
	return total
}

// reserveCostOre is the terminal-corrected cost of holding the reserve over
// the horizon, and that cost per 24 hours.
func reserveCostOre(ctx context.Context, with, without []Slot, p Params) (horizon, perDay float64, err error) {
	held, err := OptimizeContext(ctx, with, p)
	if err != nil {
		return 0, 0, err
	}
	free, err := OptimizeContext(ctx, without, p)
	if err != nil {
		return 0, 0, err
	}
	if len(held.Actions) != len(with) || len(free.Actions) != len(without) {
		return 0, 0, errors.New("Core DP returned no plan")
	}
	if err := ValidatePlan(with, p, &held); err != nil {
		return 0, 0, fmt.Errorf("validate held reserve plan: %w", err)
	}
	if err := ValidatePlan(without, p, &free); err != nil {
		return 0, 0, fmt.Errorf("validate baseline reserve plan: %w", err)
	}
	heldOre := terminalCorrectedOre(replayedGridCost(with, p, held), planEndSoC(&held), p)
	freeOre := terminalCorrectedOre(replayedGridCost(without, p, free), planEndSoC(&free), p)
	hours := 0.0
	for _, slot := range with {
		hours += slot.DurationHours()
	}
	if hours <= 0 {
		return 0, 0, errors.New("plan has no duration")
	}
	horizon = heldOre - freeOre
	return horizon, horizon * 24 / hours, nil
}

// startReserveCost prices the published plan's reserve in the background,
// at most one at a time; a request while one runs waits for the next plan.
func (s *Service) startReserveCost(plan Plan, slots []Slot, p Params) {
	if plan.Reserve == nil || coreDPModelError(p) != nil {
		return
	}
	without := withoutReserve(slots, plan.Goal, plan.Bands)
	s.mu.Lock()
	if s.stopping || s.reserveCostBusy {
		s.mu.Unlock()
		return
	}
	s.reserveCostBusy = true
	s.reserveCostWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.reserveCostWG.Done()
		defer func() {
			if r := recover(); r != nil {
				slog.Error("mpc: reserve cost panicked", "panic", r, "decision_id", plan.DecisionID)
			}
			s.mu.Lock()
			s.reserveCostBusy = false
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), reserveCostTimeout)
		defer cancel()
		horizon, perDay, err := reserveCostOre(ctx, slots, without, p)
		if err != nil {
			slog.Info("mpc: reserve cost not priced", "decision_id", plan.DecisionID, "err", err)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.stopping || s.last == nil || s.last.DecisionID != plan.DecisionID || s.last.Reserve == nil {
			return
		}
		updated := *s.last
		reserve := *updated.Reserve
		reserve.CostOre, reserve.CostPerDayOre = &horizon, &perDay
		updated.Reserve = &reserve
		if s.executionPlan == s.last {
			s.executionPlan = &updated
		}
		s.last = &updated
	}()
}
