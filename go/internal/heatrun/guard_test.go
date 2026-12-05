package heatrun

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
)

func TestRoomLimitRaisesTheFloorLimit(t *testing.T) {
	plan := func(roomMin float64) ZonePlan {
		h := newHouse()
		h.cfg.Zones[0].ComfortWeight = 0
		if roomMin > 0 {
			h.cfg.Zones[0].Room = &config.HeatRoom{Sensor: "wiser_7/room_temp_c", MinC: roomMin}
		}
		s := h.service()
		s.Tick(context.Background())
		return s.Snapshot().Zones[0]
	}
	lowest := func(z ZonePlan) float64 {
		low := math.Inf(1)
		for _, sl := range z.Slots {
			low = math.Min(low, sl.TempC)
		}
		return low
	}
	// The floor is 23 and the room 21, so a room limit of 20 is a floor of 22.
	free, held := lowest(plan(0)), lowest(plan(20))
	if free > 21.5 {
		t.Fatalf("without a limit the floor only falls to %.1f: the test shows nothing", free)
	}
	if held < 21.9 {
		t.Errorf("floor planned down to %.2f, want 22 or more", held)
	}
	// A room already below its limit asks for a warmer floor.
	if z := plan(22); z.Value == nil || *z.Value < 23 {
		t.Errorf("value = %v, want the floor held warm while the room is cold", z.Value)
	}
}

func TestRoomThatCannotBeReadIsNotPlanned(t *testing.T) {
	h := newHouse()
	h.cfg.Zones[0].Room = &config.HeatRoom{Sensor: "wiser_7/missing_c", MinC: 20}
	s := h.service()
	s.Tick(context.Background())
	z := s.Snapshot().Zones[0]
	if z.Planned || !strings.Contains(z.Reason, "room") || len(h.w.sent) != 0 {
		t.Errorf("planned %v, reason %q, sent %v", z.Planned, z.Reason, h.w.sent)
	}
}

func TestSharedGainIsLeftOutOnlyOfDearSlots(t *testing.T) {
	got := sharedGain(config.HeatZone{SharedGainKPerH: 0.2}, []float64{100, 100, 400, 200})
	for k, want := range []float64{0, 0, 0.2, 0} {
		if got[k] != want {
			t.Errorf("slot %d = %v, want %v", k, got[k], want)
		}
	}
}

// A forecast that says the floor falls further than the plan thinks raises
// the limit the plan is made to.
func TestPlanIsCheckedAgainstTheCandidate(t *testing.T) {
	h := newHouse()
	h.cfg.Zones[0].ComfortWeight = 0
	h.cfg.Zones[0].MinC = 22 // above the room, so coasting reaches it
	s := h.service()
	start := h.now.Truncate(slot)
	zp := &ZonePlan{}
	price := s.horizon(start)
	twins := map[string]thermaltwin.ZoneStatus{}
	for _, z := range s.in.Twins() {
		twins[z.Key] = z
	}
	req, err := s.request(h.cfg.Zones[0], twins, price, start, h.now, zp)
	if err != nil {
		t.Fatal(err)
	}
	// A candidate that cools twice as fast as the twin says.
	lag := thermaltwin.NewLagged("wiser_7/room_temp_c")
	lag.Theta[0], lag.Theta[1], lag.Theta[2] = 0.2, 2.5, -0.1
	lag.History = make([]float64, 6)
	score := thermaltwin.LaggedScore{Evaluations: 100, MAEK: 0.1, TwinMAEK: 0.4, PersistenceMAEK: 0.8}
	lag.All, lag.AfterOff = score, score
	f := lag.Forecast(start.Truncate(thermaltwin.Window))
	if f == nil {
		t.Fatal("the candidate did not earn a forecast")
	}
	loss := make([]float64, len(price))
	if _, err := propose(req, f, start, loss, zp); err != nil {
		t.Fatal(err)
	}
	if !zp.Checked || zp.MarginK <= 0 {
		t.Errorf("checked %v, margin %.2f: the plan was not raised", zp.Checked, zp.MarginK)
	}
	// Not read: the plan stands as it was, and says it was not checked.
	zp = &ZonePlan{}
	if _, err := propose(req, lag.Forecast(start.Add(-3*time.Hour)), start, loss, zp); err != nil || zp.Checked {
		t.Errorf("checked %v, err %v with hours of heat unknown", zp.Checked, err)
	}
}

func TestUnprovenCandidateChecksNothing(t *testing.T) {
	lag := thermaltwin.NewLagged("a/b")
	lag.History = make([]float64, 6)
	if lag.Forecast(time.Now()) != nil {
		t.Error("a candidate with no evidence gave a forecast")
	}
}
