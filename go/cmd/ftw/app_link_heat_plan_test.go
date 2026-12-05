package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/appuplink"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/heatrun"
	"github.com/srcfl/ftw/go/internal/thermal"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
)

// heatHouse is one bathroom floor on a thermostat Core may write, with a
// price peak from 17:00 to 20:00 that makes the plan preheat at 15:00.
type heatHouse struct {
	mu    sync.Mutex
	now   time.Time
	cfg   *config.Heat
	stale bool
	holds map[string]heatHold
}

type heatHold struct {
	control string
	exp     int64
}

func newHeatHouse() *heatHouse {
	return &heatHouse{
		now: time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local),
		cfg: &config.Heat{Write: true, Zones: []config.HeatZone{{
			Name: "badrum", Sensor: "wiser_7/floor_temp_c", Control: "wiser_7/set_setpoint",
			Boundary: "wiser_7/room_temp_c", Source: "direct_electric", HeatKW: 0.6,
			TargetC: 24.5, MinC: 20, MaxC: 27, ComfortWeight: 2,
		}}},
		holds: map[string]heatHold{},
	}
}

func (h *heatHouse) clock() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now }

func (h *heatHouse) Hold(_ context.Context, driver, control string, _ float64, d time.Duration) (int64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	exp := h.now.Add(d).UnixMilli()
	h.holds[driver] = heatHold{control, exp}
	return exp, nil
}

func (h *heatHouse) Active(driver string) (string, int64, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	hd, ok := h.holds[driver]
	if !ok || hd.exp <= h.now.UnixMilli() {
		return "", 0, false
	}
	return hd.control, hd.exp, true
}

func (h *heatHouse) Release(_ context.Context, driver string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.holds, driver)
	return nil
}

func (h *heatHouse) service() *heatrun.Service {
	fp := func(v float64) *float64 { return &v }
	ip := func(v int) *int { return &v }
	return heatrun.New(heatrun.Inputs{
		Config: func() *config.Heat { h.mu.Lock(); defer h.mu.Unlock(); return h.cfg },
		Twins: func() []thermaltwin.ZoneStatus {
			// A write needs the candidate twin trusted and checking the plan,
			// so the house has one that agrees with it: the same time
			// constant and capacity, no lagged effect.
			lag := thermaltwin.NewLagged("wiser_7/room_temp_c")
			lag.Theta[0], lag.Theta[1], lag.Theta[2] = 0.1, 2.5, 0
			lag.History = make([]float64, 6)
			score := thermaltwin.LaggedScore{Evaluations: 100, MAEK: 0.1, TwinMAEK: 0.4, PersistenceMAEK: 0.8}
			lag.All, lag.AfterOff = score, score
			return []thermaltwin.ZoneStatus{{Zone: thermaltwin.Zone{Key: "wiser_7/floor_temp_c"}, Status: thermaltwin.StatusTrusted,
				Candidate: thermaltwin.CandidateStatus{Status: thermaltwin.StatusTrusted, Forecast: lag.Forecast(h.clock().Truncate(thermaltwin.Window))},
				Params:    thermaltwin.Params{TauH: fp(10), CapacityKWhPerK: fp(0.4)}}}
		},
		Latest: func(_, metric string) (float64, time.Time, bool) {
			switch metric {
			case "floor_temp_c":
				return 22, h.clock(), true
			case "room_temp_c":
				return 21, h.clock(), true
			}
			return 0, time.Time{}, false
		},
		Prices: func(from, to time.Time) []heatrun.Price {
			var out []heatrun.Price
			for t := from.Truncate(time.Hour); t.Before(to); t = t.Add(time.Hour) {
				v := 100.0
				if t.Hour() >= 17 && t.Hour() < 20 {
					v = 450
				}
				out = append(out, heatrun.Price{Start: t, Len: time.Hour, Value: v})
			}
			return out
		},
		Control: func(driver, control string) (drivers.CatalogControl, bool) {
			return drivers.CatalogControl{ID: control,
				Input:   drivers.CatalogControlInput{Type: "number", Min: fp(5), Max: fp(30), Step: fp(0.5)},
				Thermal: &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat, Strategy: thermal.InfluenceSetpoint, DeviceHoldMaxS: ip(1800)},
			}, true
		},
		Writer:    h,
		SiteFresh: func() bool { h.mu.Lock(); defer h.mu.Unlock(); return !h.stale },
		Now:       h.clock,
	})
}

func (h *heatHouse) set(f func()) { h.mu.Lock(); defer h.mu.Unlock(); f() }

// A site with no heat zones puts no heat on the plan, before and after the
// heat control has planned.
func TestNoHeatZonesPutNoHeatOnThePlan(t *testing.T) {
	h := newHeatHouse()
	h.cfg = &config.Heat{}
	svc := h.service()
	heat := appPlanHeat{svc: svc}
	if got := heat.PlanHeat(h.now); got != nil {
		t.Fatalf("before a plan: %+v", got)
	}
	svc.Tick(context.Background())
	if got := heat.PlanHeat(h.now); got != nil {
		t.Fatalf("no zones: %+v", got)
	}
}

// The zone's plan reaches the wire as the heat control made it: the value
// held in each slot, the electricity it expects, and whether Core writes it.
// A slot that has ended is no longer plan.
func TestTheHeatPlanOnTheWire(t *testing.T) {
	h := newHeatHouse()
	h.cfg.Write = false
	svc := h.service()
	svc.Tick(context.Background())
	snap := svc.Snapshot()
	zp := snap.Zones[0]

	got := appPlanHeat{svc: svc}.PlanHeat(h.now)
	if len(got) != 1 {
		t.Fatalf("zones %+v", got)
	}
	z := got[0]
	if z.ID != "badrum" || z.Name != "badrum" || z.Write || z.Strategy != "setpoint" ||
		z.StartMs != h.now.UnixMilli() || z.SlotMs != 900_000 ||
		len(z.Values) != len(zp.Slots) || len(z.ElecWh) != len(zp.Slots) {
		t.Fatalf("shadow zone %+v", z)
	}
	var drawn int64
	for k, sl := range zp.Slots {
		if z.Values[k] != sl.Value {
			t.Fatalf("slot %d value %v, plan %v", k, z.Values[k], sl.Value)
		}
		drawn += z.ElecWh[k]
	}
	if drawn <= 0 {
		t.Fatal("the plan draws nothing all day")
	}

	// Half an hour on, the first two slots have ended.
	later := appPlanHeat{svc: svc}.PlanHeat(h.now.Add(31 * time.Minute))[0]
	if later.StartMs != h.now.Add(30*time.Minute).UnixMilli() || len(later.Values) != len(zp.Slots)-2 || later.Values[0] != zp.Slots[2].Value {
		t.Fatalf("later: from %d with %d slots", later.StartMs, len(later.Values))
	}
}

// fixedClock is the box's clock held at the house's time.
type fixedClock struct{ h *heatHouse }

func (c fixedClock) UptimeMs() int64       { return 60_000 }
func (c fixedClock) Now() time.Time        { return c.h.clock() }
func (c fixedClock) Sync() (string, int64) { return "ntp", c.h.clock().UnixMilli() }

// The heat plan rides the plan feed as the box wires it: a streaming phone
// gets the shadow plan, then the written plan when the owner turns writing
// on, then the shadow again when a stale meter hands the device back
// between plans.
func TestAHeatReplanReachesAStreamingPhone(t *testing.T) {
	h := newHeatHouse()
	h.cfg.Write = false
	svc := h.service()
	feed := appproto.NewPlanFeed(appproto.PlanSettle)
	svc.OnPlanChange(feed.Changed)

	sent := &sentFrames{}
	handler, err := appproto.New(appproto.Config{
		Clock:    fixedClock{h},
		Site:     emptySite{},
		Info:     appBoxInfo{id: "ftw-0001", build: "test", tz: "UTC"},
		Modes:    &appModes{},
		Plans:    &appPlans{ctrl: &control.State{}, ctrlMu: &sync.Mutex{}},
		PlanHeat: appPlanHeat{svc: svc},
		PlanFeed: feed,
		Codec:    appuplink.Codec(),
		Sender:   sent,
		Caller:   apiauth.Caller{Kind: apiauth.KindApp, Role: apiauth.RoleOwner, Scopes: appproto.ScopesForRole(apiauth.RoleOwner)},
		Grants:   roleGrant(apiauth.RoleOwner),
		Commands: appproto.NewCmdLog(),
	})
	if err != nil {
		t.Fatal(err)
	}
	phone := subscribed(t, handler, sent)

	svc.Tick(context.Background())
	shadow := phone.waitPlan(t, func(p appproto.Plan) bool { return len(p.Heat) == 1 })
	if shadow.Heat[0].Write || len(shadow.Heat[0].Values) == 0 {
		t.Fatalf("shadow %+v", shadow.Heat[0])
	}

	time.Sleep(2 * appproto.PlanSettle)
	h.set(func() { h.cfg.Write = true })
	svc.Tick(context.Background())
	written := phone.waitPlan(t, func(p appproto.Plan) bool { return len(p.Heat) == 1 && p.Heat[0].Write })
	if len(written.Heat[0].Values) == 0 {
		t.Fatalf("written %+v", written.Heat[0])
	}

	time.Sleep(2 * appproto.PlanSettle)
	n := len(phone.plans(t))
	h.set(func() { h.stale = true; h.now = h.now.Add(30 * time.Second) })
	svc.Refresh(context.Background())
	until := time.Now().Add(10 * time.Second)
	for len(phone.plans(t)) <= n && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	all := phone.plans(t)
	if len(all) <= n {
		t.Fatal("the hand-back did not reach the phone")
	}
	if back := all[len(all)-1].Heat; len(back) != 1 || back[0].Write || len(back[0].Values) == 0 {
		t.Fatalf("handed back: %+v", back)
	}
}
