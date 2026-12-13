package api

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/battery"
	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/selftune"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/protocol"
)

// What a session asks of the batteries, the solar, the limits and the
// drivers' controls. The page's own routes have their tests beside them.

// refusal is err as a *ControlRefusal, or an empty one.
func refusal(err error) appproto.ControlRefusal {
	var r *appproto.ControlRefusal
	if errors.As(err, &r) {
		return *r
	}
	return appproto.ControlRefusal{}
}

func siteServer(t *testing.T) (*Server, *control.State) {
	t.Helper()
	srv, ctrl := newScopedBatteryHoldServer(t)
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv.deps.State = st
	srv.deps.Cfg = &config.Config{Drivers: []config.Driver{
		{Name: "bat_a", BatteryCapacityWh: 10_000}, {Name: "meter"}, {Name: "solar"},
		{Name: "watched", ObserveOnly: true}, {Name: "off", Disabled: true}}}
	srv.deps.CfgMu = &sync.RWMutex{}
	srv.deps.PlannerPrefs = config.NewPlannerPrefs(config.ForecastTrustBalanced, config.BatteryExportNotAllowed, 0.5)
	ctrl.SiteFuseAmps, ctrl.SiteFuseVoltage, ctrl.SiteFusePhases = 25, 230, 3
	ctrl.SupportsPVCurtail = map[string]bool{"solar": true, "watched": true, "off": true}
	return srv, ctrl
}

func TestTheOwnersWordOnSellingBoundsAnAgentsHold(t *testing.T) {
	srv, ctrl := siteServer(t)
	now := time.Now()
	hold := control.BatteryManualHold{PowerW: -3000, SetBy: "agent:a", ExpiresAt: now.Add(time.Minute)}
	if err := srv.HoldBattery(hold, now); err != nil {
		t.Fatal(err)
	}
	if !ctrl.ManualHold.HouseOnly {
		t.Error("the battery may not sell, and the hold may")
	}
	// The owner allows it, then takes it back under the agent's hold.
	if err := srv.applyPlannerPrefs(0.5, config.BatteryExportAllowed); err != nil {
		t.Fatal(err)
	}
	if err := srv.HoldBattery(hold, now); err != nil || ctrl.ManualHold.HouseOnly {
		t.Errorf("once it may sell: %v %+v", err, ctrl.ManualHold)
	}
	if err := srv.applyPlannerPrefs(0.5, config.BatteryExportNotAllowed); err != nil || !ctrl.ManualHold.HouseOnly {
		t.Errorf("once it may not again: %v %+v", err, ctrl.ManualHold)
	}
	// The owner's own hold does what it says.
	hold.SetBy = ""
	if err := srv.HoldBattery(hold, now); err != nil || ctrl.ManualHold.HouseOnly || ctrl.ManualHold.SetBy != "" {
		t.Errorf("the owner's: %v %+v", err, ctrl.ManualHold)
	}
	if err := srv.applyPlannerPrefs(0.6, config.BatteryExportNotAllowed); err != nil || ctrl.ManualHold.HouseOnly {
		t.Errorf("the owner's, after a saved choice: %v %+v", err, ctrl.ManualHold)
	}
	hold.SetBy = "agent:a"
	if r := refusal(srv.HoldBattery(hold, now)); r.Code != protocol.ErrNeedsOwner || r.Reason != appproto.ReasonHold {
		t.Errorf("an agent over the owner: %+v", r)
	}
	if r := refusal(srv.ClearBatteryHold("agent:a", now)); r.Code != protocol.ErrNeedsOwner {
		t.Errorf("an agent ending the owner's: %+v", r)
	}
	if err := srv.ClearBatteryHold("app:phone", now); err != nil {
		t.Error(err)
	}
	if _, held := srv.BatteryHold(now); held {
		t.Error("the owner's phone did not end it")
	}
}

func TestAHoldOnOneBatteryIsBoundToItsHardware(t *testing.T) {
	srv, ctrl := siteServer(t)
	now := time.Now()
	hold := control.BatteryManualHold{Driver: "bat_a", PowerW: 1000, SetBy: "agent:a", ExpiresAt: now.Add(time.Minute)}
	if err := srv.HoldBattery(hold, now); err != nil || ctrl.ManualHold.DeviceID != "maker:serial-a" {
		t.Errorf("%v %+v", err, ctrl.ManualHold)
	}
	hold.Driver = "meter"
	if r := refusal(srv.HoldBattery(hold, now)); r.Arg != "id" {
		t.Errorf("a meter: %+v", r)
	}
	srv.deps.Tel.SetDriverCalibrating("bat_a", true)
	hold.Driver = "bat_a"
	if r := refusal(srv.HoldBattery(hold, now)); r.Reason != "calibrating" {
		t.Errorf("while it calibrates: %+v", r)
	}
}

// An assistant's hold waits for a self-test and leaves an owner's boost.
func TestAnAgentsHoldWaitsForTheBatterysOtherWork(t *testing.T) {
	srv, ctrl := siteServer(t)
	now := time.Now()
	hold := control.BatteryManualHold{PowerW: 1000, SetBy: "agent:a", ExpiresAt: now.Add(time.Minute)}

	blocked := ""
	srv.deps.SiteDispatchBlocked = func() string { return blocked }
	for why, want := range map[string]string{"site_meter_stale": appproto.ReasonSiteSafety, "off_grid": "off_grid"} {
		blocked = why
		if r := refusal(srv.HoldBattery(hold, now)); r.Code != protocol.ErrUnavailable || r.Reason != want {
			t.Errorf("while the box steers nothing (%s): %+v", why, r)
		}
		if _, held := ctrl.GetBatteryManualHold(now); held {
			t.Fatalf("a hold the next tick ends was taken (%s)", why)
		}
	}
	blocked = ""

	mgr := loadpoint.NewManager()
	mgr.Load([]loadpoint.Config{{ID: "garage", DriverName: "charger", PluginSoC: 0.4, MinChargeW: 1380, MaxChargeW: 11_000}})
	mgr.Observe("garage", true, 0, 0, true)
	srv.deps.Loadpoints = mgr
	srv.deps.LoadpointCtrl = loadpoint.NewController(mgr,
		func(now time.Time) (loadpoint.Directive, bool) {
			return loadpoint.Directive{SlotStart: now, SlotEnd: now.Add(time.Hour)}, true
		},
		func(string) (loadpoint.EVSample, bool) {
			return loadpoint.EVSample{Connected: true, RequestActive: true}, true
		},
		func(context.Context, string, []byte) error { return nil })
	lease := loadpoint.BatteryBoostLease{StartedAt: now, ExpiresAt: now.Add(time.Hour), MinBatterySoC: 0.3}
	if _, err := srv.deps.LoadpointCtrl.EnableBatteryBoost("garage", lease, now); err != nil {
		t.Fatal(err)
	}
	if r := refusal(srv.HoldBattery(hold, now)); r.Code != protocol.ErrNeedsOwner || r.Reason != appproto.ReasonBoost {
		t.Errorf("under the owner's boost: %+v", r)
	}
	lease.SetBy = "agent:a"
	if _, err := srv.deps.LoadpointCtrl.EnableBatteryBoost("garage", lease, now); err != nil {
		t.Fatal(err)
	}
	if err := srv.HoldBattery(hold, now); err != nil {
		t.Errorf("under its own boost: %v", err)
	}

	srv.deps.SelfTune = selftune.NewCoordinator()
	srv.deps.Models, srv.deps.ModelsMu, srv.deps.DtS = map[string]*battery.Model{"bat_a": battery.New("bat_a")}, &sync.Mutex{}, 5
	run, err := srv.PrepareSelfTest("bat_a")
	if err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background()); err != nil || !srv.selfTuneActive() {
		t.Fatalf("the self-test did not start: %v", err)
	}
	defer srv.deps.SelfTune.Cancel()
	if r := refusal(srv.HoldBattery(hold, now)); r.Reason != "self_test" {
		t.Errorf("under a self-test: %+v", r)
	}
	if _, err := srv.PrepareSelfTest("bat_a"); refusal(err).Reason != "self_test" {
		t.Errorf("a second self-test: %v", err)
	}
	if _, err := srv.PrepareSelfTest("meter"); refusal(err).Arg != "id" {
		t.Errorf("a self-test of a meter: %v", err)
	}
}

func TestTheSolarHoldKeepsTheSameOrder(t *testing.T) {
	srv, ctrl := siteServer(t)
	now := time.Now()
	mine := control.PVManualHold{LimitW: 500, LowerOnly: true, SetBy: "agent:a", ExpiresAt: now.Add(time.Minute)}
	if err := srv.HoldSolar(mine, now); err != nil {
		t.Fatal(err)
	}
	owners := control.PVManualHold{LimitW: 900, SetBy: "app:b", ExpiresAt: now.Add(time.Minute)}
	if err := srv.HoldSolar(owners, now); err != nil || ctrl.ManualPVHold.LimitW != 900 {
		t.Fatalf("the owner over the agent: %v %+v", err, ctrl.ManualPVHold)
	}
	if r := refusal(srv.HoldSolar(mine, now)); r.Code != protocol.ErrNeedsOwner {
		t.Errorf("the agent over the owner: %+v", r)
	}
	if r := refusal(srv.ClearSolarHold("agent:a", now)); r.Code != protocol.ErrNeedsOwner {
		t.Errorf("the agent ending the owner's: %+v", r)
	}
}

func fw(v float64) *float64 { return &v }

func TestLimitsStayUnderTheFuseAndSurviveARestart(t *testing.T) {
	srv, ctrl := siteServer(t)
	fuseW, _ := ctrl.PeakLimitIsDead()
	if fuseW <= 0 {
		t.Fatal("the fuse is not described")
	}
	for name, c := range map[string]struct {
		limits appproto.SiteLimits
		arg    string
	}{
		"import above the fuse": {appproto.SiteLimits{ImportCeilingW: fw(fuseW + 1)}, "import_ceiling_w"},
		"peak above the fuse":   {appproto.SiteLimits{PeakLimitW: fw(fuseW + 1)}, "peak_limit_w"},
		"a negative peak":       {appproto.SiteLimits{PeakLimitW: fw(-1)}, "peak_limit_w"},
		"export past the fuse":  {appproto.SiteLimits{GridTargetW: fw(-fuseW - 1)}, "grid_target_w"},
	} {
		if _, err := srv.PrepareLimits(c.limits); refusal(err).Arg != c.arg || refusal(err).Max != fuseW {
			t.Errorf("%s: %+v", name, refusal(err))
		}
	}
	run, err := srv.PrepareLimits(appproto.SiteLimits{ImportCeilingW: fw(6000), PeakLimitW: fw(4500), GridTargetW: fw(-50)})
	if err != nil {
		t.Fatal(err)
	}
	if ctrl.PeakImportCeilingW != 0 {
		t.Error("checking a limit set it")
	}
	if err := run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ctrl.PeakImportCeilingW != 6000 || ctrl.PeakLimitW != 4500 || ctrl.GridTargetW != -50 {
		t.Errorf("limits: %v %v %v", ctrl.PeakImportCeilingW, ctrl.PeakLimitW, ctrl.GridTargetW)
	}
	for key, want := range map[string]string{"peak_import_ceiling_w": "6000.0", peakImportCeilingLastKey: "6000.0",
		"peak_limit_w": "4500.0", "grid_target_w": "-50.0"} {
		if got, _ := srv.deps.State.LoadConfig(key); got != want {
			t.Errorf("%s is saved as %q, want %q", key, got, want)
		}
	}
	// Off keeps the last one for switching on again.
	if run, err = srv.PrepareLimits(appproto.SiteLimits{ImportCeilingW: fw(0)}); err != nil || run(context.Background()) != nil {
		t.Fatal(err)
	}
	if got, _ := srv.deps.State.LoadConfig(peakImportCeilingLastKey); ctrl.PeakImportCeilingW != 0 || got != "6000.0" {
		t.Errorf("off: %v, last %q", ctrl.PeakImportCeilingW, got)
	}
	if ctrl.PeakLimitW != 4500 || ctrl.GridTargetW != -50 {
		t.Error("a limit nobody named changed")
	}

	// The plan sets its own grid target while it runs.
	ctrl.Mode = control.ModePlannerPassiveArbitrage
	if _, err := srv.PrepareLimits(appproto.SiteLimits{GridTargetW: fw(100)}); refusal(err).Code != protocol.ErrPrecondition ||
		refusal(err).Reason != "planner_mode" {
		t.Errorf("under the plan: %+v", refusal(err))
	}
}

// A limit the box cannot save is one it does not run.
func TestAnUnsavedLimitIsNotUsed(t *testing.T) {
	srv, ctrl := siteServer(t)
	run, err := srv.PrepareLimits(appproto.SiteLimits{PeakLimitW: fw(4500)})
	if err != nil {
		t.Fatal(err)
	}
	was := ctrl.PeakLimitW
	_ = srv.deps.State.Close()
	if r := refusal(run(context.Background())); r.Reason != "not_saved" || ctrl.PeakLimitW != was {
		t.Errorf("%+v, limit %v", r, ctrl.PeakLimitW)
	}
}

func TestTargetsAreWhatTheBoxCanCommand(t *testing.T) {
	srv, _ := siteServer(t)
	names := func(op string) []string {
		var out []string
		for _, target := range srv.Targets(op) {
			out = append(out, target.Driver)
		}
		return out
	}
	if got := names(appproto.OpBatteryHold); !slices.Equal(got, []string{"bat_a"}) {
		t.Errorf("batteries: %v", got)
	}
	if got := names(appproto.OpPVHold); !slices.Equal(got, []string{"solar"}) {
		t.Errorf("solar: %v, want neither one only watched nor one turned off", got)
	}
	if got := names(appproto.OpSiteLimitsSet); got != nil {
		t.Errorf("an op that names no device: %v", got)
	}
	all := srv.Targets("")
	if len(all) != 2 || all[0].Driver != "bat_a" || all[0].State != appproto.SourceLive || all[0].AgeMs < 0 ||
		!slices.Equal(all[0].Takes, []string{appproto.OpBatteryHold, appproto.OpBatterySelfTestStart}) ||
		all[1].Driver != "solar" || all[1].AgeMs != -1 {
		t.Errorf("every device: %+v", all)
	}
}

func TestASessionSetsAndReleasesADriversControl(t *testing.T) {
	srv, tel := controlServer(t)
	targets := srv.Targets(appproto.OpDriverControl)
	if len(targets) != 1 || len(targets[0].Controls) != 1 || targets[0].Controls[0].ID != "set_offset" ||
		*targets[0].Controls[0].Min != -3 || targets[0].Controls[0].Unit != "C" {
		t.Fatalf("targets %+v", targets)
	}
	name := targets[0].Driver
	// A whole number arrives as an integer, and the driver reads both keys.
	run, err := srv.PrepareDriverControl(name, "set_offset", int64(2), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitMetric(t, tel, name, "applied", 2)
	if hold := srv.controlHolds.Active(name); hold == nil || hold.Value != 2.0 || time.Until(time.UnixMilli(hold.ExpiresAt)) < 59*time.Minute {
		t.Errorf("hold %+v", hold)
	}
	release, err := srv.PrepareDriverRelease(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := release(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitMetric(t, tel, name, "applied", 0)
	if hold := srv.controlHolds.Active(name); hold != nil {
		t.Errorf("after the release: %+v", hold)
	}
	if _, err := srv.PrepareDriverControl(name, "reboot", 1.0, time.Hour); refusal(err).Arg != "control" {
		t.Errorf("a control it does not declare: %v", err)
	}
	if _, err := srv.PrepareDriverControl("nobody", "set_offset", 1.0, time.Hour); refusal(err).Reason != "no_controls" {
		t.Errorf("no such driver: %v", err)
	}
}
