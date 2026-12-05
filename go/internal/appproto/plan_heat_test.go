package appproto

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/protocol/cloudwire"
)

// fakeHeat is each heat zone's plan as a test sets it.
type fakeHeat struct {
	zones atomic.Pointer[[]PlanHeatZone]
}

func (f *fakeHeat) set(z []PlanHeatZone)              { f.zones.Store(&z) }
func (f *fakeHeat) PlanHeat(time.Time) []PlanHeatZone { return *f.zones.Load() }
func heatZone(id string, write bool, values ...float64) PlanHeatZone {
	z := PlanHeatZone{ID: id, Name: id, Write: write, Strategy: "setpoint", StartMs: 1_760_000_000_000, SlotMs: 900_000,
		Values: []float64{}, ElecWh: []int64{}}
	for _, v := range values {
		z.Values = append(z.Values, v)
		z.ElecWh = append(z.ElecWh, int64(v*10))
	}
	return z
}

// newHeatRig is a phone's session on a box that plans heat, on a feed.
func newHeatRig(t *testing.T, feed *PlanFeed, heat PlanHeat) (*Handler, *fakeBox, *recorder) {
	t.Helper()
	clock := &fakeClock{uptimeMs: 60_000, now: time.UnixMilli(1_760_000_000_000)}
	box := &fakeBox{identity: Identity{ID: "ftw-0001", Build: "test", TZ: "Europe/Stockholm"}}
	box.replan(1, clock.now.UnixMilli())
	rec := &recorder{}
	h, err := New(Config{
		Clock: clock, Site: box, Info: box, Modes: box, Plans: box,
		PlanHeat: heat, PlanFeed: feed,
		Codec: testCodec{}, Sender: rec, Caller: ownerCaller(), Grants: newGrants(), Commands: NewCmdLog(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(h.Close)
	return h, box, rec
}

// A site with no heat zones sends the plan it always sent: no heat key at
// all, so an older app and a home without heat see no change.
func TestAPlanWithoutHeatZonesCarriesNoHeat(t *testing.T) {
	none := &fakeHeat{}
	none.set(nil)
	for name, heat := range map[string]PlanHeat{"no heat control": nil, "no zones": none} {
		t.Run(name, func(t *testing.T) {
			h, _, rec := newHeatRig(t, nil, heat)
			deliver(t, h, MsgPlanGet, ptrU32(1), nil)
			f := rec.only(t, MsgPlan)
			var raw map[string]any
			if err := Unmarshal(f.env.B, &raw); err != nil {
				t.Fatal(err)
			}
			if _, ok := raw["heat"]; ok {
				t.Fatalf("a plan without heat zones carries heat: %v", raw["heat"])
			}
		})
	}
}

// A shadow zone and a written zone reach the phone as the box holds them,
// each saying whether the box writes it.
func TestAShadowZoneAndAWrittenZoneReachThePhone(t *testing.T) {
	heat := &fakeHeat{}
	heat.set([]PlanHeatZone{heatZone("badrum", false, 24.5, 26, 26), heatZone("hall", true, 21, 21.5)})
	h, _, rec := newHeatRig(t, nil, heat)
	deliver(t, h, MsgPlanGet, ptrU32(2), nil)
	p := body[Plan](t, rec.only(t, MsgPlan))
	if len(p.Heat) != 2 {
		t.Fatalf("heat %+v", p.Heat)
	}
	shadow, written := p.Heat[0], p.Heat[1]
	if shadow.ID != "badrum" || shadow.Name != "badrum" || shadow.Write || shadow.Strategy != "setpoint" ||
		fmt.Sprint(shadow.Values) != "[24.5 26 26]" || fmt.Sprint(shadow.ElecWh) != "[245 260 260]" ||
		shadow.StartMs != 1_760_000_000_000 || shadow.SlotMs != 900_000 {
		t.Fatalf("shadow zone %+v", shadow)
	}
	if written.ID != "hall" || !written.Write || len(written.Values) != 2 {
		t.Fatalf("written zone %+v", written)
	}
}

// A heat plan that changes reaches a streaming phone at once, and so does a
// zone the box stops writing. The same heat plan is not sent twice.
func TestAHeatReplanPushesThePlan(t *testing.T) {
	feed := NewPlanFeed(testSettle)
	heat := &fakeHeat{}
	heat.set([]PlanHeatZone{heatZone("badrum", true, 24.5, 24.5)})
	h, _, rec := newHeatRig(t, feed, heat)
	subscribe(t, h, rec)

	feed.Changed()
	if got := waitPlans(t, rec, 1); len(got) != 1 || body[Plan](t, got[0]).Heat[0].Values[1] != 24.5 {
		t.Fatalf("want the first heat plan pushed, got %d (%s)", len(got), rec.types())
	}

	// The next quarter's plan preheats.
	heat.set([]PlanHeatZone{heatZone("badrum", true, 26, 26)})
	feed.Changed()
	got := waitPlans(t, rec, 2)
	if len(got) != 2 {
		t.Fatalf("want the new heat plan pushed, got %d (%s)", len(got), rec.types())
	}
	if z := body[Plan](t, got[1]).Heat[0]; z.Values[0] != 26 || z.ElecWh[0] != 260 || !z.Write {
		t.Fatalf("pushed zone %+v", z)
	}

	// Nothing moved: nothing goes.
	feed.Changed()
	if got := settled(rec); len(got) != 2 {
		t.Fatalf("the same heat plan went again: %d pushes", len(got))
	}

	// The box hands the zone back to its device: the plan is shadow now.
	heat.set([]PlanHeatZone{heatZone("badrum", false, 26, 26)})
	feed.Changed()
	got = waitPlans(t, rec, 3)
	if len(got) != 3 || body[Plan](t, got[2]).Heat[0].Write {
		t.Fatalf("the handed-back zone did not reach the phone as shadow: %d pushes", len(got))
	}
}

// An agent reads each heat zone by an opaque id and never by the owner's
// name for the room.
func TestAnAgentsPlanNamesNoHeatZone(t *testing.T) {
	r := newAgentRig(t)
	heat := &fakeHeat{}
	heat.set([]PlanHeatZone{heatZone("Lisas rum", true, 21)})
	r.heat = heat
	h, rec := r.agentSession(r.controlAgent())
	deliver(t, h, MsgPlanGet, ptrU32(1), struct{}{})
	f := rec.last(t, MsgPlan)
	plan := body[Plan](t, f)
	if len(plan.Heat) != 1 || plan.Heat[0].ID != cloudwire.HeatZoneID(testAgentKey, "Lisas rum") || plan.Heat[0].Name != "" ||
		!plan.Heat[0].Write || plan.Heat[0].Values[0] != 21 {
		t.Fatalf("an agent's heat %+v", plan.Heat)
	}
	if bytes.Contains(f.env.B, []byte("Lisas")) {
		t.Fatal("the agent's plan names the room")
	}

	owner, orec := r.ownerSession()
	deliver(t, owner, MsgPlanGet, ptrU32(2), struct{}{})
	if got := body[Plan](t, orec.last(t, MsgPlan)).Heat; got[0].ID != "Lisas rum" || got[0].Name != "Lisas rum" {
		t.Fatalf("a phone's heat %+v", got)
	}
}

// Many zones on a long horizon outgrow the largest frame: their far slots
// go with the battery's, never the session, and every zone keeps its next
// slot with its values and energy the same length.
func TestManyHeatZonesGiveUpTheirFarSlotsBeforeTheSession(t *testing.T) {
	heat := &fakeHeat{}
	var zones []PlanHeatZone
	for i := range 16 {
		z := heatZone(fmt.Sprintf("zone-%02d", i), i%2 == 0)
		for k := range 144 {
			z.Values = append(z.Values, 20.1+float64(k%7)/10)
			z.ElecWh = append(z.ElecWh, int64(100_000+k))
		}
		zones = append(zones, z)
	}
	heat.set(zones)
	h, box, rec := newHeatRig(t, nil, heat)
	start := box.plan.GeneratedAtMs
	long := &mpc.Plan{GeneratedAtMs: start}
	for i := range 193 {
		long.Actions = append(long.Actions, mpc.Action{SlotStartMs: start + int64(i)*900_000, SlotLenMin: 15, BatteryW: -2500, GridW: -1200, PriceOre: 123.4, SoC: 0.5})
	}
	box.plan, box.planRev = long, 9

	deliver(t, h, MsgPlanGet, ptrU32(4), nil)
	got := plans(rec)
	if len(got) != 1 {
		t.Fatalf("plan.get answered %d times (%s)", len(got), rec.types())
	}
	p := body[Plan](t, got[0])
	if len(p.Heat) != 16 {
		t.Fatalf("%d zones", len(p.Heat))
	}
	for _, z := range p.Heat {
		if len(z.Values) == 0 || len(z.Values) == 144 || len(z.Values) != len(z.ElecWh) {
			t.Fatalf("zone %s: %d values, %d energies", z.ID, len(z.Values), len(z.ElecWh))
		}
	}
	if len(p.Slots) == 0 {
		t.Fatal("the battery's plan is gone")
	}
}

// planHeatVector is a plan with a written and a shadow heat zone as the box
// encodes it. A client decodes the same hex, so a change here is a change
// to the apps' wire.
const planHeatVector = "a66372657607646865617482a86269646662616472756d646e616d656662616472756d657772697465f566656c656357688319023a1904b01904b066736c6f744d731a000dbba06676616c75657383f94e20f94e80f94e806773746172744d731b000001a131ea488068737472617465677968736574706f696e74a76269646468616c6c646e616d656468616c6c657772697465f466656c656357688066736c6f744d73006676616c756573806773746172744d730065736c6f747381a765677269645719012c66726561736f6e70657870656e736976655f696d706f72746773746172744d731b000001a131ea48806862617474657279573904af6a6475726174696f6e4d731a000dbba06a70726963654d696e6f7218576b736f635065726d696c6c65190280657374616c65f4686365696c696e6757f668757074696d654d731a0036ee80"

func TestThePlanWithHeatVector(t *testing.T) {
	price, soc := int64(87), int64(640)
	p := Plan{
		Rev: 7, UptimeMs: 3_600_000,
		Slots: []PlanSlot{{StartMs: 1_791_838_800_000, DurationMs: 900_000, BatteryW: -1200, GridW: 300, PriceMinor: &price, Reason: ReasonExpensiveImport, SocPermille: &soc}},
		Heat: []PlanHeatZone{
			{ID: "badrum", Name: "badrum", Write: true, Strategy: "setpoint", StartMs: 1_791_838_800_000, SlotMs: 900_000,
				Values: []float64{24.5, 26, 26}, ElecWh: []int64{570, 1200, 1200}},
			{ID: "hall", Name: "hall", Values: []float64{}, ElecWh: []int64{}},
		},
	}
	b, err := Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(b); got != planHeatVector {
		t.Fatalf("plan bytes moved:\n got %s\nwant %s", got, planHeatVector)
	}
}
