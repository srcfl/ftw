package appproto

import (
	"encoding/hex"
	"fmt"
	"reflect"
	"testing"

	"github.com/srcfl/ftw/go/internal/mpc"
)

// planCarSlotsVector is a plan whose charger carries its slots, the charge's
// cost and the car's expected levels, as the box encodes it. The apps decode
// the same hex, so a change here is a change to their wire.
const planCarSlotsVector = "a6637265760865736c6f747382a6656772696457192cec66726561736f6e6469646c656773746172744d731b000001a131ea4880686261747465727957006a6475726174696f6e4d731a000dbba06a70726963654d696e6f721864a6656772696457192cec66726561736f6e6469646c656773746172744d731b000001a131f80420686261747465727957006a6475726174696f6e4d731a000dbba06a70726963654d696e6f721864657374616c65f4686365696c696e6757f668636861726765727381ab62696465656173656565736c6f747382a56177192af8656772696457192af86773746172744d731b000001a131ea48806a6475726174696f6e4d731a000dbba06b736f635065726d696c6c651901b1a56177192af8656772696457191b586773746172744d731b000001a131f804206a6475726174696f6e4d731a000dbba06b736f635065726d696c6c651901da67676f616c526576076770656e64696e67f467746f74616c576819157c6777696e646f777381a362776819157c65656e644d731b000001a13205bfc06773746172744d731b000001a131ea4880686f75746461746564f469636f73744d696e6f7219036169706c7567676564496ef56b736f63457374696d617465f56c677269644465666572726564f468757074696d654d731a0036ee80"

func TestThePlanWithCarSlotsVector(t *testing.T) {
	price, cost, soc1, soc2 := int64(100), int64(865), int64(433), int64(474)
	p := Plan{
		Rev: 8, UptimeMs: 3_600_000,
		Slots: []PlanSlot{
			{StartMs: 1_791_838_800_000, DurationMs: 900_000, GridW: 11500, PriceMinor: &price, Reason: ReasonIdle},
			{StartMs: 1_791_839_700_000, DurationMs: 900_000, GridW: 11500, PriceMinor: &price, Reason: ReasonIdle},
		},
		Chargers: []PlanCharger{{
			ID: "easee", PluggedIn: true, GoalRev: 7,
			Windows: []PlanChargerWindow{{StartMs: 1_791_838_800_000, EndMs: 1_791_840_600_000, Wh: 5500}},
			TotalWh: 5500,
			Slots: []PlanChargerSlot{
				{StartMs: 1_791_838_800_000, DurationMs: 900_000, W: 11000, GridW: 11000, SocPermille: &soc1},
				{StartMs: 1_791_839_700_000, DurationMs: 900_000, W: 11000, GridW: 7000, SocPermille: &soc2},
			},
			CostMinor: &cost, SocEstimate: true,
		}},
	}
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(b); got != planCarSlotsVector {
		t.Fatalf("plan bytes moved:\n got %s\nwant %s", got, planCarSlotsVector)
	}
}

// carsOnPlan pushes a plan of n quarters to a phone with two chargers, each
// charging every quarter with a rising level, or with only windows and totals
// when bare, as before chargers carried slots.
func carsOnPlan(t *testing.T, n int, bare bool) (Plan, int64) {
	t.Helper()
	feed := NewPlanFeed(testSettle)
	h, box, rec, chargers := newFeedRig(t, feed, ownerCaller(), newGrants(), false)
	subscribe(t, h, rec)

	start := box.plan.GeneratedAtMs
	long := &mpc.Plan{GeneratedAtMs: start}
	for i := range n {
		long.Actions = append(long.Actions, mpc.Action{SlotStartMs: start + int64(i)*900_000, SlotLenMin: 15, BatteryW: -2500, GridW: -1200, PriceOre: 123.4, SoC: 0.5})
	}
	box.plan, box.planRev = long, 9
	var two []PlanCharger
	for _, id := range []string{"easee", "zaptec-garage"} {
		ch := PlanCharger{ID: id, PluggedIn: true, TotalWh: 99_999}
		ch.Windows = []PlanChargerWindow{{StartMs: start, EndMs: start + int64(n)*900_000, Wh: 99_999}}
		if !bare {
			cost := int64(12_345)
			ch.CostMinor, ch.SocEstimate = &cost, true
			for i := range n {
				soc := int64(200 + i*4)
				ch.Slots = append(ch.Slots, PlanChargerSlot{StartMs: start + int64(i)*900_000, DurationMs: 900_000, W: 3700, GridW: 1200, SocPermille: &soc})
			}
		}
		two = append(two, ch)
	}
	chargers.set(two)
	feed.Changed()

	got := waitPlans(t, rec, 1)
	if len(got) != 1 {
		t.Fatalf("want one push, got %d (%s)", len(got), rec.types())
	}
	return body[Plan](t, got[0]), start
}

// The chargers' slots never cost the plan a slot. A plan that fits its
// bucket keeps every slot, and a longer one keeps the slots it kept before
// chargers carried theirs. The chargers' slots fill what room is left,
// nearest first, and end with the plan's.
func TestTheCarsSlotsNeverCostThePlanASlot(t *testing.T) {
	for _, n := range []int{96, 193} {
		t.Run(fmt.Sprintf("%d quarters", n), func(t *testing.T) {
			bare, _ := carsOnPlan(t, n, true)
			p, start := carsOnPlan(t, n, false)
			if n == 96 && len(bare.Slots) != n {
				t.Fatalf("a plan that fits lost slots before any car: %d of %d", len(bare.Slots), n)
			}
			if !reflect.DeepEqual(p.Slots, bare.Slots) {
				t.Fatalf("the cars cost the plan slots: %d, %d without them", len(p.Slots), len(bare.Slots))
			}
			last := p.Slots[len(p.Slots)-1]
			for i, ch := range p.Chargers {
				if !reflect.DeepEqual(ch.Windows, bare.Chargers[i].Windows) {
					t.Fatalf("%s lost windows to its slots", ch.ID)
				}
				if len(ch.Slots) == 0 || len(ch.Slots) >= len(p.Slots) || ch.CostMinor == nil || *ch.CostMinor != 12_345 || !ch.SocEstimate {
					t.Fatalf("%s: %d slots of the plan's %d, cost %v, estimate %v", ch.ID, len(ch.Slots), len(p.Slots), ch.CostMinor, ch.SocEstimate)
				}
				for j, s := range ch.Slots {
					if s.StartMs != start+int64(j)*900_000 {
						t.Fatalf("%s slot %d starts at %d: the far end goes first", ch.ID, j, s.StartMs)
					}
				}
				if end := ch.Slots[len(ch.Slots)-1]; end.StartMs+end.DurationMs > last.StartMs+last.DurationMs {
					t.Fatalf("%s has a slot past the plan's end", ch.ID)
				}
			}
		})
	}
}

// A run that goes on past the plan's last slot ends with it, and a charger
// whose slots all lie past it keeps none and no estimate. The source's
// slots stay as they were.
func TestACarsRunEndsWithThePlansLastSlot(t *testing.T) {
	shared := []PlanChargerSlot{
		{StartMs: 0, DurationMs: 3_600_000, W: 3700},
		{StartMs: 3_600_000, DurationMs: 900_000, W: 11000, GridW: 11000},
	}
	chargers := []PlanCharger{
		{ID: "easee", Slots: shared},
		{ID: "garage", Slots: shared[1:], SocEstimate: true},
	}
	endChargerSlots(chargers, 1_800_000)
	if s := chargers[0].Slots; len(s) != 1 || s[0].DurationMs != 1_800_000 {
		t.Fatalf("the run was not cut at the plan's end: %+v", s)
	}
	if chargers[1].Slots != nil || chargers[1].SocEstimate {
		t.Fatalf("a charger past the plan kept %+v", chargers[1])
	}
	if shared[0].DurationMs != 3_600_000 {
		t.Fatal("the cut changed the source's slots")
	}
}
