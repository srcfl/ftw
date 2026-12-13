package appproto

import (
	"reflect"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
)

// With heat zones and charging cars on a plan too large for its bucket, the
// heat zones give way with the plan's slots, and both keep what they keep
// without the cars' slots. The cars' slots take what room is left and end
// with the plan's.
func TestHeatAndCarsKeepThePlansSlots(t *testing.T) {
	clock := &fakeClock{uptimeMs: 60_000, now: time.UnixMilli(1_760_000_000_000)}
	box := &fakeBox{identity: Identity{ID: "ftw-0001", Build: "test", TZ: "Europe/Stockholm"}}
	start := clock.now.UnixMilli()
	long := &mpc.Plan{GeneratedAtMs: start}
	for i := range 193 {
		long.Actions = append(long.Actions, mpc.Action{SlotStartMs: start + int64(i)*900_000, SlotLenMin: 15, BatteryW: -2500, GridW: -1200, PriceOre: 123.4, SoC: 0.5})
	}
	box.plan, box.planRev = long, 9
	heat := &fakeHeat{}
	zone := heatZone("bathroom", true)
	for k := range 193 {
		zone.Values = append(zone.Values, 21.5)
		zone.ElecWh = append(zone.ElecWh, int64(250+k))
	}
	heat.set([]PlanHeatZone{zone})
	chargers := &fakeChargers{}
	rec := &recorder{}
	h, err := New(Config{
		Clock: clock, Site: box, Info: box, Modes: box, Plans: box,
		PlanChargers: chargers, PlanHeat: heat,
		Codec: testCodec{}, Sender: rec, Caller: ownerCaller(), Grants: newGrants(), Commands: NewCmdLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)

	car := func(bare bool) []PlanCharger {
		var two []PlanCharger
		for _, id := range []string{"easee", "zaptec-garage"} {
			ch := PlanCharger{ID: id, PluggedIn: true, TotalWh: 99_999}
			ch.Windows = []PlanChargerWindow{{StartMs: start, EndMs: start + 193*900_000, Wh: 99_999}}
			if !bare {
				cost := int64(12_345)
				ch.CostMinor, ch.SocEstimate = &cost, true
				for i := range 193 {
					soc := int64(200 + i*4)
					ch.Slots = append(ch.Slots, PlanChargerSlot{StartMs: start + int64(i)*900_000, DurationMs: 900_000, W: 3700, GridW: 1200, SocPermille: &soc})
				}
			}
			two = append(two, ch)
		}
		return two
	}
	chargers.set(car(true))
	deliver(t, h, MsgPlanGet, ptrU32(4), nil)
	chargers.set(car(false))
	deliver(t, h, MsgPlanGet, ptrU32(5), nil)
	got := plans(rec)
	if len(got) != 2 {
		t.Fatalf("plan.get answered %d times (%s)", len(got), rec.types())
	}
	bare, p := body[Plan](t, got[0]), body[Plan](t, got[1])

	if len(bare.Slots) == 193 || len(bare.Heat[0].Values) != len(bare.Slots) {
		t.Fatalf("the heat zone did not give way with the plan: %d plan slots, %d heat", len(bare.Slots), len(bare.Heat[0].Values))
	}
	if !reflect.DeepEqual(p.Slots, bare.Slots) || !reflect.DeepEqual(p.Heat, bare.Heat) {
		t.Fatalf("the cars cost the plan or the heat slots: %d and %d, %d and %d without them",
			len(p.Slots), len(p.Heat[0].Values), len(bare.Slots), len(bare.Heat[0].Values))
	}
	last := p.Slots[len(p.Slots)-1]
	for _, ch := range p.Chargers {
		if len(ch.Slots) == 0 || ch.Slots[0].StartMs != start {
			t.Fatalf("%s kept %d slots", ch.ID, len(ch.Slots))
		}
		if end := ch.Slots[len(ch.Slots)-1]; end.StartMs+end.DurationMs > last.StartMs+last.DurationMs {
			t.Fatalf("%s has a slot past the plan's end", ch.ID)
		}
	}
}
