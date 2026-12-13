package appproto

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/protocol"
)

// fakeSiteControls is a site with one battery that also measures solar, and
// a heat pump with one control. ran lists what approved changes carried out.
type fakeSiteControls struct {
	battery *control.BatteryManualHold
	solar   *control.PVManualHold
	// refuse, when set, is what the next write or check answers.
	refuse error
	ran    []string
	limits SiteLimits
	value  any
	hold   time.Duration
}

const (
	fakeBattery  = "Sungrow källare"
	fakeHeatPump = "Heishamon"
)

func fp(v float64) *float64 { return &v }

func (f *fakeSiteControls) Targets(op string) []ControlTarget {
	all := []ControlTarget{
		{Driver: fakeBattery, Takes: []string{OpBatteryHold, OpBatterySelfTestStart, OpPVHold}, State: SourceLive, AgeMs: 900},
		{Driver: fakeHeatPump, Takes: []string{OpDriverControl}, State: SourceStale, AgeMs: 90_000,
			Controls: []protocol.DriverControl{
				{ID: "set_heat_curve_offset", Label: "Heat curve", Type: "number", Min: fp(-3), Max: fp(3), Step: fp(0.5), Unit: "°C", Default: fp(0)},
				{ID: "quiet", Type: "boolean"},
				{ID: "dhw_mode", Type: "string", Options: []string{"auto", "boost"}},
			}},
	}
	if op == "" {
		return all
	}
	var out []ControlTarget
	for _, t := range all {
		if slices.Contains(t.Takes, op) {
			out = append(out, t)
		}
	}
	return out
}

func (f *fakeSiteControls) BatteryHold(time.Time) (control.BatteryManualHold, bool) {
	if f.battery == nil {
		return control.BatteryManualHold{}, false
	}
	return *f.battery, true
}

func (f *fakeSiteControls) HoldBattery(h control.BatteryManualHold, _ time.Time) error {
	if f.refuse != nil {
		return f.refuse
	}
	f.battery = &h
	return nil
}

func (f *fakeSiteControls) ClearBatteryHold(string, time.Time) error {
	f.battery = nil
	return f.refuse
}

func (f *fakeSiteControls) SolarHold(time.Time) (control.PVManualHold, bool) {
	if f.solar == nil {
		return control.PVManualHold{}, false
	}
	return *f.solar, true
}

func (f *fakeSiteControls) HoldSolar(h control.PVManualHold, _ time.Time) error {
	if f.refuse != nil {
		return f.refuse
	}
	f.solar = &h
	return nil
}

func (f *fakeSiteControls) ClearSolarHold(string, time.Time) error {
	f.solar = nil
	return f.refuse
}

func (f *fakeSiteControls) run(what string) (func(context.Context) error, error) {
	if f.refuse != nil {
		return nil, f.refuse
	}
	return func(context.Context) error { f.ran = append(f.ran, what); return nil }, nil
}

func (f *fakeSiteControls) PrepareLimits(l SiteLimits) (func(context.Context) error, error) {
	f.limits = l
	return f.run("limits")
}

func (f *fakeSiteControls) PrepareDriverControl(driver, id string, value any, hold time.Duration) (func(context.Context) error, error) {
	f.value, f.hold = value, hold
	return f.run(driver + " " + id)
}

func (f *fakeSiteControls) PrepareDriverRelease(driver string) (func(context.Context) error, error) {
	return f.run(driver + " release")
}

func (f *fakeSiteControls) PrepareSelfTest(battery string) (func(context.Context) error, error) {
	return f.run(battery + " test")
}

var holdOps = []string{OpBatteryHold, OpPVHold, OpLoadpointBoost, OpLoadpointHold}

func newSiteRig(t *testing.T) (*agentRig, protocol.AgentRow) {
	t.Helper()
	r := newAgentRig(t)
	r.site = &fakeSiteControls{}
	scopes := []string{protocol.ScopeDispatchHold, protocol.ScopeGoalsRequest, protocol.ScopeLiveRead, protocol.ScopeHealthRead}
	ops := append(slices.Clone(holdOps), OpSiteLimitsSet, OpDriverControl, OpBatterySelfTestStart)
	slices.Sort(scopes)
	slices.Sort(ops)
	row, _ := r.grant(apiauth.RoleAgent, scopes, ops,
		protocol.Caps{HoldS: 900, MaxW: 5000, PerMin: 60}, 24*time.Hour, protocol.Principal{Client: "Claude"})
	return r, row
}

func srcOf(name string) string { return (&Handler{cfg: Config{AgentKey: testAgentKey}}).srcID(name) }

// result is how a command ended.
func result(t *testing.T, rec *recorder) CmdResult {
	t.Helper()
	return body[CmdResult](t, rec.last(t, MsgCmdResult))
}

func TestAnAgentHoldsTheBatteryWithinItsCaps(t *testing.T) {
	r, row := newSiteRig(t)
	h, rec := r.agentSession(row)
	self := apiauth.KindAgent + ":" + row.ID

	for name, c := range map[string]struct {
		args map[string]any
		code string
		arg  string
	}{
		"more power than maxW": {map[string]any{"direction": "discharge", "power_w": 5001, "hold_s": 600}, protocol.ErrCapExceeded, ""},
		"longer than holdS":    {map[string]any{"direction": "charge", "power_w": 3000, "hold_s": 901}, protocol.ErrCapExceeded, ""},
		"no end":               {map[string]any{"direction": "charge", "power_w": 3000}, ErrUnknownOp, "hold_s"},
		"no power":             {map[string]any{"direction": "charge", "hold_s": 600}, ErrUnknownOp, "power_w"},
		"no direction":         {map[string]any{"power_w": 3000, "hold_s": 600}, ErrUnknownOp, "direction"},
		"a driver by its name": {map[string]any{"direction": "idle", "hold_s": 600, "id": fakeBattery}, ErrUnknownOp, "id"},
		"a driver without one": {map[string]any{"direction": "idle", "hold_s": 600, "id": srcOf(fakeHeatPump)}, ErrUnknownOp, "id"},
	} {
		rec.reset()
		deliver(t, h, MsgCmd, nil, cmdFor("c-"+name, OpBatteryHold, c.args, 7))
		res := result(t, rec)
		if res.Error == nil || res.Error.Code != c.code || (c.arg != "" && res.Error.Args["arg"] != c.arg) {
			t.Errorf("%s: %+v", name, res.Error)
		}
		if r.site.battery != nil {
			t.Fatalf("%s reached the battery", name)
		}
		r.clock.uptimeMs += holdGapMs
	}

	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("ok", OpBatteryHold,
		map[string]any{"direction": "discharge", "power_w": 3000, "hold_s": 600, "id": srcOf(fakeBattery)}, 7))
	res := result(t, rec)
	if res.State != CmdApplied || res.Observed == nil || res.Observed.Value != -3000.0 {
		t.Fatalf("result %+v %+v", res, res.Error)
	}
	got := r.site.battery
	if got == nil || got.PowerW != -3000 || got.Driver != fakeBattery || got.SetBy != self || !got.ExpiresAt.Equal(r.clock.Now().Add(10*time.Minute)) {
		t.Fatalf("hold %+v", got)
	}

	// The next one within 30 seconds waits; stopping its own does not.
	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("soon", OpBatteryHold, map[string]any{"direction": "idle", "hold_s": 600}, 7))
	if res := result(t, rec); res.Error == nil || res.Error.Args["reason"] != "hold_gap" {
		t.Errorf("a second hold at once: %+v", res)
	}
	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("stop", OpBatteryHold, map[string]any{"clear": true}, 7))
	if res := result(t, rec); res.State != CmdApplied || r.site.battery != nil {
		t.Errorf("stopping its own: %+v", res)
	}

	// A spent minute holds back the next command, never a stop.
	r.clock.uptimeMs += holdGapMs
	deliver(t, h, MsgCmd, nil, cmdFor("again", OpBatteryHold, map[string]any{"direction": "idle", "hold_s": 600}, 7))
	for ok := true; ok; {
		ok, _ = h.cfg.Agents.allowCmd(row.ID, row.Caps.PerMin, r.clock.UptimeMs())
	}
	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("spent", OpPVHold, map[string]any{"limit_w": 0, "hold_s": 600}, 7))
	if got := resultCode(t, rec); got != protocol.ErrRateLimited {
		t.Errorf("a command past the minute: %s", got)
	}
	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("stop now", OpBatteryHold, map[string]any{"clear": true}, 7))
	if res := result(t, rec); res.State != CmdApplied || r.site.battery != nil {
		t.Errorf("a stop past the minute: %+v %+v", res, res.Error)
	}

	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("stop2", OpBatteryHold, map[string]any{"clear": true}, 7))
	if got := resultCode(t, rec); got != protocol.ErrNotFound {
		t.Errorf("nothing to stop: %s", got)
	}
}

func TestAnAgentLeavesSomeoneElsesHoldAlone(t *testing.T) {
	r, row := newSiteRig(t)
	h, rec := r.agentSession(row)
	owners := control.BatteryManualHold{PowerW: 2000, ExpiresAt: r.clock.Now().Add(time.Hour)}
	r.site.battery = &owners
	r.site.solar = &control.PVManualHold{LimitW: 1000, SetBy: "app:" + r.owner.DeviceID}
	r.lp.boostID, r.lp.boostActive = "lp1", true

	for i, c := range []struct {
		op     string
		args   map[string]any
		reason string
	}{
		{OpBatteryHold, map[string]any{"direction": "idle", "hold_s": 60}, ReasonHold},
		{OpBatteryHold, map[string]any{"clear": true}, ReasonHold},
		{OpPVHold, map[string]any{"limit_w": 0, "hold_s": 60}, ReasonHold},
		{OpPVHold, map[string]any{"clear": true}, ReasonHold},
		{OpLoadpointBoost, map[string]any{"id": lp1(), "duration_s": 600, "min_battery_soc_pct": 30}, ReasonBoost},
		{OpLoadpointBoost, map[string]any{"id": lp1(), "cancel": true}, ReasonBoost},
	} {
		rec.reset()
		deliver(t, h, MsgCmd, nil, cmdFor("c"+string(rune('a'+i)), c.op, c.args, 7))
		res := result(t, rec)
		if res.Error == nil || res.Error.Code != protocol.ErrNeedsOwner || res.Error.Args["reason"] != c.reason {
			t.Errorf("%s %v: %+v", c.op, c.args, res.Error)
		}
	}
	if *r.site.battery != owners || r.site.solar == nil || !r.lp.boostActive || r.lp.boostCalls+r.lp.cancelCalls != 0 {
		t.Errorf("the owner's holds changed: %+v %+v", r.site, r.lp)
	}

	// One the box finds only when it writes says the same.
	r.site.battery = nil
	r.site.refuse = &ControlRefusal{Code: protocol.ErrNeedsOwner, Reason: ReasonBoost, Msg: "Sungrow källare"}
	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("late", OpBatteryHold, map[string]any{"direction": "idle", "hold_s": 60}, 7))
	res := result(t, rec)
	if res.Error == nil || res.Error.Code != protocol.ErrNeedsOwner || !reflect.DeepEqual(res.Error.Args, map[string]any{"op": OpBatteryHold, "reason": ReasonBoost}) {
		t.Errorf("a boost met at the write: %+v", res.Error)
	}
}

func TestAnAgentOnlyLowersTheSolar(t *testing.T) {
	r, row := newSiteRig(t)
	h, rec := r.agentSession(row)
	// A limit above the grant's power is no more power from the box.
	deliver(t, h, MsgCmd, nil, cmdFor("a", OpPVHold, map[string]any{"limit_w": 8000, "hold_s": 600}, 7))
	if res := result(t, rec); res.State != CmdApplied {
		t.Fatalf("result %+v %+v", res, res.Error)
	}
	if got := r.site.solar; got == nil || !got.LowerOnly || got.LimitW != 8000 || got.SetBy != "agent:"+row.ID {
		t.Errorf("hold %+v", got)
	}
	r.clock.uptimeMs += holdGapMs
	deliver(t, h, MsgCmd, nil, cmdFor("b", OpPVHold, map[string]any{"limit_w": 0, "hold_s": 600}, 7))
	if got := r.site.solar; got == nil || got.LimitW != 0 {
		t.Errorf("solar off: %+v", got)
	}
	r.clock.uptimeMs += holdGapMs
	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("c", OpPVHold, map[string]any{"limit_w": 1e12, "hold_s": 600}, 7))
	if res := result(t, rec); res.State != CmdRejected || res.Error == nil || res.Error.Args["arg"] != "limit_w" {
		t.Errorf("a limit no home has: %+v %+v", res, res.Error)
	}
}

func TestAnAgentsBoostHasItsCapAndAFloor(t *testing.T) {
	r, row := newSiteRig(t)
	h, rec := r.agentSession(row)
	deliver(t, h, MsgCmd, nil, cmdFor("a", OpLoadpointBoost, map[string]any{"id": lp1(), "duration_s": 600}, 7))
	if res := result(t, rec); res.Error == nil || res.Error.Args["arg"] != "min_battery_soc_pct" || r.lp.boostCalls != 0 {
		t.Fatalf("no charge to keep: %+v", res)
	}
	deliver(t, h, MsgCmd, nil, cmdFor("b", OpLoadpointBoost, map[string]any{"id": lp1(), "duration_s": 600, "min_battery_soc_pct": 30}, 7))
	if got := r.lp.boostLease; got.MaxW != 5000 || got.SetBy != "agent:"+row.ID || got.MinBatterySoC != 0.3 {
		t.Errorf("lease %+v", got)
	}
	r.clock.uptimeMs += holdGapMs
	deliver(t, h, MsgCmd, nil, cmdFor("c", OpLoadpointBoost,
		map[string]any{"id": lp1(), "duration_s": 600, "min_battery_soc_pct": 30, "max_w": 2000}, 7))
	if r.lp.boostLease.MaxW != 2000 {
		t.Errorf("a lower cap of its own: %v", r.lp.boostLease.MaxW)
	}
	rec.reset()
	deliver(t, h, MsgCmd, nil, cmdFor("d", OpLoadpointBoost, map[string]any{"id": lp1(), "cancel": true}, 7))
	if res := result(t, rec); res.State != CmdApplied || r.lp.boostActive {
		t.Errorf("cancel: %+v", res)
	}
}

// An owner's phone replaces any hold, and no grant's caps bind it.
func TestAnOwnersHoldReplacesAnAgents(t *testing.T) {
	r, row := newSiteRig(t)
	r.site.battery = &control.BatteryManualHold{PowerW: 1000, SetBy: "agent:" + row.ID}
	owner, rec := r.ownerSession()
	deliver(t, owner, MsgCmd, nil, cmdFor("a", OpBatteryHold,
		map[string]any{"direction": "charge", "power_w": 9000, "hold_s": 1800, "id": fakeBattery}, 7))
	if res := result(t, rec); res.State != CmdApplied || r.site.battery.PowerW != 9000 {
		t.Fatalf("result %+v hold %+v", res, r.site.battery)
	}
	rec.reset()
	deliver(t, owner, MsgCmd, nil, cmdFor("b", OpBatteryHold, map[string]any{"direction": "charge", "power_w": 9000, "hold_s": 1801}, 7))
	if res := result(t, rec); res.Error == nil || res.Error.Args["arg"] != "hold_s" {
		t.Errorf("longer than half an hour: %+v", res)
	}
}

// ask sends an agent.request and returns its id, or the refusal.
func ask(t *testing.T, h *Handler, rec *recorder, op string, args map[string]any) (string, *ErrorBody) {
	t.Helper()
	rec.reset()
	deliver(t, h, protocol.MsgAgentRequest, ptrU32(1), protocol.AgentRequest{Op: op, Args: args})
	if rec.has(MsgError) {
		e := body[ErrorBody](t, rec.last(t, MsgError))
		return "", &e
	}
	id, _ := body[map[string]any](t, rec.last(t, protocol.MsgAgentOK))["reqId"].(string)
	return id, nil
}

// approve lists the requests as the owner, confirms id and returns the
// request as the owner saw it, with how the change ended.
func (r *agentRig) approve(t *testing.T, id string) (protocol.Request, CmdResult) {
	t.Helper()
	owner, rec := r.ownerSession()
	deliver(t, owner, protocol.MsgAgentList, ptrU32(2), struct{}{})
	list := body[protocol.AgentList](t, rec.last(t, protocol.MsgAgentOK))
	i := slices.IndexFunc(list.Requests, func(q protocol.Request) bool { return q.ReqID == id })
	if i < 0 {
		t.Fatalf("request %s is not listed: %+v", id, list.Requests)
	}
	req := list.Requests[i]
	// The phone signs what it got, names or not.
	deliver(t, owner, protocol.MsgAgentConfirm, ptrU32(3),
		r.signer.Confirm(r.signedFor(), protocol.AgentConfirm{ReqID: id, Approve: true, AtMs: r.ms()}, req))
	if rec.has(MsgError) {
		t.Fatalf("confirm: %+v", body[ErrorBody](t, rec.last(t, MsgError)))
	}
	return req, result(t, rec)
}

func TestLimitsWaitForTheOwner(t *testing.T) {
	r, row := newSiteRig(t)
	h, rec := r.agentSession(row)
	deliver(t, h, MsgCmd, nil, cmdFor("a", OpSiteLimitsSet, map[string]any{"peak_limit_w": 5000}, 7))
	if res := result(t, rec); res.Error == nil || res.Error.Code != protocol.ErrNeedsOwner || res.Error.Args["use"] != protocol.MsgAgentRequest {
		t.Errorf("limits as a command: %+v", res)
	}
	if _, bad := ask(t, h, rec, OpSiteLimitsSet, map[string]any{}); bad == nil || bad.Code != ErrUnknownOp {
		t.Errorf("no limit at all: %+v", bad)
	}
	r.site.refuse = &ControlRefusal{Code: ErrUnknownOp, Arg: "import_ceiling_w", Max: 17_250, Msg: "above the fuse"}
	if _, bad := ask(t, h, rec, OpSiteLimitsSet, map[string]any{"import_ceiling_w": 30_000}); bad == nil ||
		bad.Args["arg"] != "import_ceiling_w" || bad.Args["max"] != 17_250.0 {
		t.Errorf("above the fuse: %+v", bad)
	}
	r.site.refuse = nil
	id, bad := ask(t, h, rec, OpSiteLimitsSet, map[string]any{"import_ceiling_w": 6000, "grid_target_w": -50})
	if bad != nil || len(r.site.ran) != 0 {
		t.Fatalf("%+v, ran %v", bad, r.site.ran)
	}
	_, res := r.approve(t, id)
	l := r.site.limits
	if res.State != CmdApplied || !slices.Equal(r.site.ran, []string{"limits"}) ||
		l.ImportCeilingW == nil || *l.ImportCeilingW != 6000 || l.GridTargetW == nil || *l.GridTargetW != -50 || l.PeakLimitW != nil {
		t.Errorf("result %+v, ran %v, limits %+v", res, r.site.ran, l)
	}
}

func TestADriversControlWaitsForTheOwnerWithItsName(t *testing.T) {
	r, row := newSiteRig(t)
	h, rec := r.agentSession(row)
	pump := srcOf(fakeHeatPump)
	for name, c := range map[string]struct {
		args map[string]any
		arg  string
	}{
		"past the range":       {map[string]any{"id": pump, "control": "set_heat_curve_offset", "value": 3.5, "hold_s": 3600}, "value"},
		"between two steps":    {map[string]any{"id": pump, "control": "set_heat_curve_offset", "value": 0.3, "hold_s": 3600}, "value"},
		"a word for a number":  {map[string]any{"id": pump, "control": "set_heat_curve_offset", "value": "hot", "hold_s": 3600}, "value"},
		"not an option":        {map[string]any{"id": pump, "control": "dhw_mode", "value": "off", "hold_s": 3600}, "value"},
		"a number for on":      {map[string]any{"id": pump, "control": "quiet", "value": 1, "hold_s": 3600}, "value"},
		"no value":             {map[string]any{"id": pump, "control": "quiet", "hold_s": 3600}, "value"},
		"a control not there":  {map[string]any{"id": pump, "control": "reboot", "value": 1, "hold_s": 3600}, "control"},
		"no end":               {map[string]any{"id": pump, "control": "quiet", "value": true}, "hold_s"},
		"more than a day":      {map[string]any{"id": pump, "control": "quiet", "value": true, "hold_s": 86401}, "hold_s"},
		"a value with release": {map[string]any{"id": pump, "release": true, "value": 2}, "value"},
		"a device without any": {map[string]any{"id": srcOf(fakeBattery), "control": "quiet", "value": true, "hold_s": 3600}, "id"},
	} {
		if _, bad := ask(t, h, rec, OpDriverControl, c.args); bad == nil || bad.Args["arg"] != c.arg {
			t.Errorf("%s: %+v", name, bad)
		}
	}

	id, bad := ask(t, h, rec, OpDriverControl, map[string]any{"id": pump, "control": "set_heat_curve_offset", "value": -1.5, "hold_s": 7200})
	if bad != nil {
		t.Fatal(bad)
	}
	req, res := r.approve(t, id)
	want := map[string]string{"id": fakeHeatPump, "control": "Heat curve", "value": "-1.5 °C"}
	if !reflect.DeepEqual(req.Names, want) {
		t.Errorf("names %v, want %v", req.Names, want)
	}
	if res.State != CmdApplied || !slices.Equal(r.site.ran, []string{fakeHeatPump + " set_heat_curve_offset"}) ||
		r.site.value != -1.5 || r.site.hold != 2*time.Hour {
		t.Errorf("result %+v, ran %v, value %v for %v", res, r.site.ran, r.site.value, r.site.hold)
	}

	// The agent's own list names nothing.
	rec.reset()
	deliver(t, h, protocol.MsgAgentList, ptrU32(9), struct{}{})
	mine := body[protocol.AgentList](t, rec.last(t, protocol.MsgAgentOK))
	if len(mine.Requests) != 1 || mine.Requests[0].Names != nil || mine.Requests[0].Args["id"] != pump || mine.Ops != nil {
		t.Errorf("the agent's list: %+v", mine)
	}

	id, bad = ask(t, h, rec, OpDriverControl, map[string]any{"id": pump, "release": true})
	if bad != nil {
		t.Fatal(bad)
	}
	if _, res := r.approve(t, id); res.State != CmdApplied || r.site.ran[len(r.site.ran)-1] != fakeHeatPump+" release" {
		t.Errorf("release: %+v, ran %v", res, r.site.ran)
	}
}

func TestABatterySelfTestWaitsForTheOwner(t *testing.T) {
	r, row := newSiteRig(t)
	h, rec := r.agentSession(row)
	id, bad := ask(t, h, rec, OpBatterySelfTestStart, map[string]any{"id": srcOf(fakeBattery)})
	if bad != nil {
		t.Fatal(bad)
	}
	req, res := r.approve(t, id)
	if req.Names["id"] != fakeBattery || res.State != CmdApplied || !slices.Equal(r.site.ran, []string{fakeBattery + " test"}) {
		t.Errorf("names %v, result %+v, ran %v", req.Names, res, r.site.ran)
	}
	// A failure the box cannot put in a word names nothing.
	r.site.refuse = errors.New("Sungrow källare: modbus timeout")
	if _, bad := ask(t, h, rec, OpBatterySelfTestStart, map[string]any{"id": srcOf(fakeBattery)}); bad == nil ||
		!reflect.DeepEqual(bad.Args, map[string]any{"op": OpBatterySelfTestStart, "reason": "failed"}) {
		t.Errorf("a failure: %+v", bad)
	}
}

// drivers.get says what each source can be told to do, and a device that
// measures nothing is there for its controls.
func TestDriversGetSaysWhatEachTakes(t *testing.T) {
	r, row := newSiteRig(t)
	h, rec := r.agentSession(row)
	deliver(t, h, protocol.MsgDriversGet, ptrU32(1), struct{}{})
	got := body[protocol.Drivers](t, rec.last(t, protocol.MsgDrivers)).Drivers
	var pump, battery *protocol.DriverState
	for i := range got {
		switch got[i].Src {
		case srcOf(fakeHeatPump):
			pump = &got[i]
		case srcOf(fakeBattery):
			battery = &got[i]
		}
	}
	if pump == nil || !slices.Equal(pump.Takes, []string{OpDriverControl}) || len(pump.Controls) != 3 ||
		pump.Controls[0].Unit != "°C" || *pump.Controls[0].Max != 3 || pump.State != string(SourceStale) || pump.AgeMs != 90_000 {
		t.Errorf("heat pump %+v", pump)
	}
	if battery == nil || !slices.Contains(battery.Takes, OpBatteryHold) || battery.Controls != nil {
		t.Errorf("battery %+v", battery)
	}
}

// An owner's list says which ops this box lets a grant name.
func TestAgentListTellsAnOwnerTheOps(t *testing.T) {
	r, _ := newSiteRig(t)
	owner, rec := r.ownerSession()
	deliver(t, owner, protocol.MsgAgentList, ptrU32(1), struct{}{})
	ops := body[protocol.AgentList](t, rec.last(t, protocol.MsgAgentOK)).Ops
	for op := range protocol.RegistryAgentOps {
		if !slices.Contains(ops, op) {
			t.Errorf("%s is missing from %v", op, ops)
		}
	}
	for _, op := range protocol.AgentOpsUnlisted {
		if !slices.Contains(ops, op) {
			t.Errorf("%s, which an older box takes, is not an op here", op)
		}
	}
}

// Taking any op, the scope or room from an agent ends what it holds.
func TestANarrowerGrantEndsItsHolds(t *testing.T) {
	full := protocol.AgentRow{Scopes: []string{protocol.ScopeDispatchHold, protocol.ScopeGoalsRequest},
		Ops: []string{OpBatteryHold, OpPVHold, OpSetMode}, Caps: protocol.Caps{HoldS: 900, MaxW: 5000}}
	for name, c := range map[string]struct {
		change func(*protocol.AgentRow)
		want   bool
	}{
		"the same":             {func(*protocol.AgentRow) {}, false},
		"more":                 {func(r *protocol.AgentRow) { r.Ops = append(r.Ops, OpLoadpointHold); r.Caps.MaxW = 11_000 }, false},
		"without a request op": {func(r *protocol.AgentRow) { r.Ops = r.Ops[:2] }, false},
		"without the solar":    {func(r *protocol.AgentRow) { r.Ops = []string{OpBatteryHold, OpSetMode} }, true},
		"without the scope":    {func(r *protocol.AgentRow) { r.Scopes = r.Scopes[1:] }, true},
		"less power":           {func(r *protocol.AgentRow) { r.Caps.MaxW = 4000 }, true},
		"a shorter hold":       {func(r *protocol.AgentRow) { r.Caps.HoldS = 300 }, true},
	} {
		after := full
		after.Scopes, after.Ops = slices.Clone(full.Scopes), slices.Clone(full.Ops)
		c.change(&after)
		if got := Narrowed(full, after); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}

	lp := &fakeLoadpoints{ids: map[string]bool{"lp1": true}, boostID: "lp1", boostActive: true,
		boostLease: loadpoint.BatteryBoostLease{SetBy: "agent:a"}, holdID: "lp1", holdSet: true,
		hold: loadpoint.ManualHold{SetBy: "app:b"}}
	site := &fakeSiteControls{battery: &control.BatteryManualHold{SetBy: "agent:a"}, solar: &control.PVManualHold{SetBy: "agent:c"}}
	ended := EndAgentHolds(lp, site, "agent:a", time.Now())
	if !slices.Equal(ended, []string{OpLoadpointBoost, OpBatteryHold}) || lp.boostActive || site.battery != nil {
		t.Errorf("ended %v", ended)
	}
	if !lp.holdSet || site.solar == nil {
		t.Error("another caller's hold ended")
	}
	if EndAgentHolds(nil, nil, "agent:a", time.Now()) != nil {
		t.Error("a box with nothing to hold")
	}
}
