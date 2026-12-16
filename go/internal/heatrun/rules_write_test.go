package heatrun

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/heatrules"
	"github.com/srcfl/ftw/go/internal/thermal"
)

// pumpHouse is a heat pump whose rules have just said out.
type pumpHouse struct {
	*house
	s        *Service
	decl     map[string]drivers.CatalogControl
	hw       float64
	hwAt     time.Time
	out      heatrules.PumpOut
	askedAgo time.Duration
	airAt    time.Time
	airAgo   time.Duration
}

func newPumpHouse(t *testing.T) *pumpHouse {
	t.Helper()
	p := &pumpHouse{house: newHouse(), hw: 55, out: heatrules.PumpOut{Pause: true, CurveOffset: -3, HotWater: heatrules.HotWaterEconomy}}
	p.w.alone, p.hwAt = true, p.now
	control := func(asset thermal.AssetKind, min, max float64) drivers.CatalogControl {
		return drivers.CatalogControl{ReleaseAlone: true, Input: drivers.CatalogControlInput{Type: "number", Min: &min, Max: &max},
			Thermal: &drivers.CatalogThermalControl{Asset: asset, DeviceHoldMaxS: ip(300)}}
	}
	p.decl = map[string]drivers.CatalogControl{
		"sg": control(thermal.AssetSpaceHeat, 0, 3), "curve": control(thermal.AssetSpaceHeat, -3, 3), "dhw": control(thermal.AssetDHW, 0, 2),
	}
	p.cfg = &config.Heat{Write: true, Rules: &heatrules.Config{
		Pump: &heatrules.Pump{HotWaterTop: "hp/hw", EveryMinutes: 5, MinC: 20, RoomFallKPerH: .1, MinMinutes: 30, MaxMinutesPerDay: 360,
			PaybackH: 3, MaxShiftKW: 1, Limits: []heatrules.Limit{{MinOutdoorC: -5, MaxMinutes: 180}},
			Peak: heatrules.Peak{Factor: 1.5, WindowH: 12}, Rooms: []heatrules.Room{{Name: "hall", Sensor: "g/t", Decides: true}}},
		Write: &heatrules.Write{Pause: &heatrules.PauseControl{Control: "hp/sg", Value: 3}, Curve: "hp/curve",
			HotWater: &heatrules.HotWaterControl{Control: "hp/dhw", Economy: 0, Comfort: 2}},
	}}
	if err := p.cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	p.s = New(Inputs{
		Config: func() *config.Heat { return p.cfg },
		Latest: func(_, metric string) (float64, time.Time, bool) { return p.hw, p.hwAt, metric == "hw" },
		Control: func(_, control string) (drivers.CatalogControl, bool) {
			c, ok := p.decl[control]
			return c, ok
		},
		Writer:    p.w,
		SiteFresh: func() bool { return !p.meterStale },
		Now:       func() time.Time { return p.now },
	})
	return p
}

// write is one refresh after d, with the rules saying p.out.
func (p *pumpHouse) write(d time.Duration) string {
	p.now = p.now.Add(d)
	if !p.hwAt.IsZero() {
		p.hwAt = p.now
	}
	at := p.now.Add(-p.askedAgo)
	out := p.out
	p.s.rules.now = &RulesNow{PumpAt: &at, Pump: &out}
	p.s.writeRulesLocked(context.Background())
	return p.held()
}

func (p *pumpHouse) held() string {
	var out []string
	for _, w := range p.s.rules.now.Writes {
		_, active := p.w.Active(splitKey(w.Control))
		if _, ours := p.s.rules.held[w.Control]; w.Held != ours || (ours && !active) {
			return fmt.Sprintf("%s says held %v, is %v and %v", w.Control, w.Held, ours, active)
		}
		if w.Held {
			out = append(out, fmt.Sprintf("%s=%g", strings.TrimPrefix(w.Control, "hp/"), *w.Value))
		}
	}
	return strings.Join(out, " ")
}

func (p *pumpHouse) want(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %q, want %q (%+v)", what, got, want, p.s.rules.now.Writes)
	}
}

const allThree = "sg=3 curve=-3 dhw=0"

func TestRulesHoldThePumpTogether(t *testing.T) {
	p := newPumpHouse(t)
	p.want(t, "in a pause", p.write(0), allThree)
	if n := len(p.w.sent); n != 3 {
		t.Fatalf("%d writes", n)
	}
	// Renewed before the pump's own five minutes are up, not at every look.
	for i := 0; i < 60; i++ {
		p.want(t, "kept", p.write(30*time.Second), allThree)
	}
	if n := len(p.w.sent); n < 3*7 || n > 3*12 {
		t.Errorf("%d writes in half an hour", n)
	}
	// Each goes back by itself.
	p.out = heatrules.PumpOut{CurveOffset: 2, HotWater: heatrules.HotWaterComfort}
	p.want(t, "after the pause", p.write(30*time.Second), "curve=2 dhw=2")
	p.out = heatrules.PumpOut{HotWater: heatrules.HotWaterNormal}
	p.want(t, "nothing wanted", p.write(30*time.Second), "")
	if got := strings.Join(p.w.released, " "); got != "hp/sg hp/curve hp/dhw" {
		t.Errorf("released %s", got)
	}
}

func TestRulesHandThePumpBack(t *testing.T) {
	for name, c := range map[string]struct {
		change func(p *pumpHouse)
		want   string
	}{
		"heat.write off":       {func(p *pumpHouse) { p.cfg.Write = false }, ""},
		"rules.write gone":     {func(p *pumpHouse) { p.cfg.Write = false; p.cfg.Rules.Write = nil }, ""},
		"rules gone":           {func(p *pumpHouse) { p.cfg = nil }, ""},
		"stale meter":          {func(p *pumpHouse) { p.meterStale = true }, ""},
		"rules not asked":      {func(p *pumpHouse) { p.askedAgo = 11 * time.Minute }, ""},
		"one control gone":     {func(p *pumpHouse) { p.cfg.Rules.Write.Pause = nil }, "curve=-3 dhw=0"},
		"control undeclared":   {func(p *pumpHouse) { delete(p.decl, "curve") }, "sg=3 dhw=0"},
		"cold tank":            {func(p *pumpHouse) { p.hw = 44 }, "curve=-3"},
		"tank not read":        {func(p *pumpHouse) { p.hwAt = time.Time{} }, "curve=-3"},
		"cold tank, more heat": {func(p *pumpHouse) { p.hw, p.out.HotWater = 44, heatrules.HotWaterComfort }, "curve=-3 dhw=2"},
	} {
		p := newPumpHouse(t)
		p.want(t, name+": before", p.write(0), allThree)
		c.change(p)
		p.want(t, name, p.write(30*time.Second), c.want)
		if p.cfg == nil || !p.cfg.Write {
			if len(p.s.rules.held) != 0 || len(p.w.released) != 3 {
				t.Errorf("%s: holds %v, released %v", name, p.s.rules.held, p.w.released)
			}
		}
	}
}

// Two hours under the floor ends the pause, and the tank must be warm again
// before the next.
func TestTankEndsAPause(t *testing.T) {
	p := newPumpHouse(t)
	p.hw = 49
	p.want(t, "just under", p.write(0), allThree)
	p.want(t, "two hours on", p.write(2*time.Hour), "curve=-3")
	p.hw = 49.5
	p.want(t, "reheating", p.write(10*time.Minute), "curve=-3")
	p.hw = 50
	p.want(t, "warm", p.write(10*time.Minute), allThree)
}

// The timer is kept through a restart.
func TestTankTimerSurvivesARestart(t *testing.T) {
	p := newPumpHouse(t)
	p.s.in.RulesDir = t.TempDir()
	p.hw = 49
	p.write(0)
	again := newPumpHouse(t)
	again.s.in.RulesDir, again.hw, again.now = p.s.in.RulesDir, 49, p.now.Add(2*time.Hour)
	again.s.rulesLocked() // reads the saved state
	again.want(t, "two hours and a restart on", again.write(0), "curve=-3")
}

func TestRulesLeaveOthersHoldsAlone(t *testing.T) {
	p := newPumpHouse(t)
	if _, err := p.w.Hold(context.Background(), "hp", "curve", 1, time.Hour); err != nil {
		t.Fatal(err)
	}
	p.want(t, "the owner holds the curve", p.write(0), "sg=3 dhw=0")
	// The owner takes one over while the rules hold it.
	if _, err := p.w.Hold(context.Background(), "hp", "sg", 0, time.Hour); err != nil {
		t.Fatal(err)
	}
	p.want(t, "and takes the pause", p.write(30*time.Second), "dhw=0")
	if len(p.w.released) != 0 {
		t.Errorf("released %v", p.w.released)
	}
	// A hold that cannot live beside another is not ended by a write.
	q := newPumpHouse(t)
	if _, err := q.w.Hold(context.Background(), "hp", "other", 1, time.Hour); err != nil {
		t.Fatal(err)
	}
	q.w.alone = false
	q.want(t, "a hold that stands alone", q.write(0), "")
	if _, ok := q.w.Active("hp", "other"); !ok {
		t.Error("the owner's hold was ended")
	}
	if !p.s.othersHold("hp/sg") || p.s.othersHold("hp/dhw") {
		t.Error("the rules do not know whose hold it is")
	}
}

func TestRulesNeedADriverThatHandsBack(t *testing.T) {
	for name, change := range map[string]func(c *drivers.CatalogControl){
		"no thermal":      func(c *drivers.CatalogControl) { c.Thermal = nil },
		"another asset":   func(c *drivers.CatalogControl) { c.Thermal.Asset = thermal.AssetCooling },
		"keeps its value": func(c *drivers.CatalogControl) { c.Thermal.DeviceHoldMaxS = nil },
		"not alone":       func(c *drivers.CatalogControl) { c.ReleaseAlone = false },
		"out of range":    func(c *drivers.CatalogControl) { c.Input.Max = fp(2) },
	} {
		p := newPumpHouse(t)
		c := p.decl["sg"]
		change(&c)
		p.decl["sg"] = c
		p.want(t, name, p.write(0), "curve=-3 dhw=0")
	}
}

func TestRulesMinInterval(t *testing.T) {
	p := newPumpHouse(t)
	c := p.decl["dhw"]
	c.Thermal.MinIntervalS = ip(3600)
	p.decl["dhw"] = c
	p.write(0)
	p.out.HotWater = heatrules.HotWaterComfort
	p.want(t, "too soon", p.write(2*time.Minute), allThree)
	p.hw = 44
	p.want(t, "a cold tank does not wait", p.write(30*time.Second), "curve=-3 dhw=2")
}

type failing struct {
	*fakeWriter
	fail bool
}

func (w *failing) Hold(ctx context.Context, driver, control string, v float64, d time.Duration) (int64, error) {
	if w.fail {
		w.holds = map[string]int64{} // the driver is put on its default
		return 0, errors.New("no answer")
	}
	return w.fakeWriter.Hold(ctx, driver, control, v, d)
}

func TestRulesTryAgainAfterAFailedWrite(t *testing.T) {
	p := newPumpHouse(t)
	w := &failing{fakeWriter: p.w, fail: true}
	p.s.in.Writer = w
	p.want(t, "no answer", p.write(0), "")
	w.fail = false
	p.want(t, "again", p.write(30*time.Second), allThree)
	p.w.releaseErr = errors.New("no answer")
	p.out.Pause = false
	p.write(30 * time.Second)
	if h := p.s.rules.held["hp/sg"]; !h.releasing {
		t.Fatal("a failed release was forgotten")
	}
	p.w.releaseErr = nil
	p.want(t, "released at the next look", p.write(30*time.Second), "curve=-3 dhw=0")
}

func TestStopHandsThePumpBack(t *testing.T) {
	p := newPumpHouse(t)
	p.s.Start(context.Background())
	p.s.mu.Lock()
	p.write(0)
	p.s.mu.Unlock()
	p.s.Stop()
	if len(p.w.holds) != 0 {
		t.Fatalf("still holds %v", p.w.holds)
	}
}

// bathHouse is a pumpHouse with a bathroom's electric floor too.
func newBathHouse(t *testing.T) *pumpHouse {
	t.Helper()
	p := newPumpHouse(t)
	p.decl["set"] = drivers.CatalogControl{ReleaseAlone: true, Input: drivers.CatalogControlInput{Type: "number", Min: fp(5), Max: fp(30)},
		Thermal: &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat, DeviceHoldMaxS: ip(1800)}}
	p.cfg.Rules.Floors = &heatrules.Floors{MinC: 20, MaxC: 26, HorizonH: 24, WaitH: 6, SteadyH: 3, Peak: heatrules.Peak{Factor: 3, WindowH: 12},
		Rooms: []heatrules.FloorRoom{{Name: "bath", Air: "bath/air", SetpointC: 21, MinSetC: 5, MaxSetC: 30}, {Name: "hall", Air: "hall/air", SetpointC: 19, MinSetC: 5, MaxSetC: 30}}}
	p.cfg.Rules.Write = &heatrules.Write{Floors: map[string]string{"bath": "bath/set"}}
	if err := p.cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	latest := p.s.in.Latest
	p.s.in.Latest = func(d, m string) (float64, time.Time, bool) {
		if m == "air" {
			return 21, p.airAt, true
		}
		return latest(d, m)
	}
	return p
}

func (p *pumpHouse) floor(d time.Duration, set float64) string {
	p.now = p.now.Add(d)
	p.airAt = p.now.Add(-p.airAgo)
	at := p.now.Add(-p.askedAgo)
	hall := 23.0
	p.s.rules.now = &RulesNow{FloorsAt: &at, Floors: []FloorNow{{"bath", heatrules.FloorOut{SetC: &set}}, {"hall", heatrules.FloorOut{SetC: &hall}}}}
	p.s.writeRulesLocked(context.Background())
	return p.held()
}

func TestRulesWriteAnElectricFloor(t *testing.T) {
	p := newBathHouse(t)
	p.cfg.Rules.Pump = nil // a house needs no heat pump for it
	p.want(t, "raised", p.floor(0, 23), "bath/set=23")
	p.want(t, "lowered", p.floor(30*time.Second, 20), "bath/set=20")
	p.want(t, "the owner's own setpoint", p.floor(30*time.Second, 21), "")
	if n := len(p.w.holds); n != 0 {
		t.Errorf("%d holds; the hall has no control and must stay in shadow", n)
	}
	for name, change := range map[string]func(){
		"the air is not read": func() { p.airAgo = time.Hour },
		"stale meter":         func() { p.meterStale = true },
		"not asked lately":    func() { p.askedAgo = 3 * time.Minute },
		"a thermostat that keeps its value": func() {
			c := p.decl["set"]
			c.Thermal = &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat}
			p.decl["set"] = c
		},
		"heat.write off": func() { p.cfg.Write = false },
	} {
		p = newBathHouse(t)
		p.want(t, name+": before", p.floor(0, 23), "bath/set=23")
		change()
		p.want(t, name, p.floor(30*time.Second, 23), "")
	}
}

func TestAColdTankLeavesTheFloorsAlone(t *testing.T) {
	p := newBathHouse(t)
	p.cfg.Rules.Write.Pause = &heatrules.PauseControl{Control: "hp/sg", Value: 3}
	p.hw = 44
	p.want(t, "cold tank", p.floor(0, 23), "bath/set=23")
}
