package main

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/api"
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/state"
)

// A session may be up before the API server is; it holds nothing then and
// says the box is starting.
func TestControlsBeforeTheServerSayTheBoxIsStarting(t *testing.T) {
	late := &lateAPI{}
	now := time.Now()
	for name, err := range map[string]error{
		"battery": late.HoldBattery(control.BatteryManualHold{}, now),
		"clear":   late.ClearBatteryHold("", now),
		"solar":   late.HoldSolar(control.PVManualHold{}, now),
		"limits":  second(late.PrepareLimits(appproto.SiteLimits{})),
		"test":    second(late.PrepareSelfTest("a")),
	} {
		var r *appproto.ControlRefusal
		if !errors.As(err, &r) || r.Reason != "starting" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if late.Targets("") != nil {
		t.Error("targets before the server")
	}

	ctrl := control.NewState(0, 50, "meter")
	late.bind(api.New(&api.Deps{Ctrl: ctrl, CtrlMu: &sync.Mutex{}}))
	if err := late.HoldBattery(control.BatteryManualHold{PowerW: 1000, ExpiresAt: now.Add(time.Minute)}, now); err != nil {
		t.Fatal(err)
	}
	if hold, ok := late.BatteryHold(now); !ok || hold.PowerW != 1000 || ctrl.ManualHold.PowerW != 1000 {
		t.Errorf("through the server: %+v %v", hold, ok)
	}
}

func second[T any](_ T, err error) error { return err }

// An owner's boost goes before an assistant's battery hold. An assistant's
// waits for any hold, and an owner's own hold stops the owner's boost.
func TestAnOwnersBoostEndsAnAgentsBatteryHold(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		hold, boost  string
		blocks, left bool
	}{
		{"agent:a", "", false, false},
		{"agent:a", "app:phone", false, false},
		{"agent:a", "agent:a", true, true},
		{"", "agent:a", true, true},
		{"", "", true, true},
	} {
		ctrl := control.NewState(0, 50, "meter")
		ctrl.SetBatteryManualHold(control.BatteryManualHold{PowerW: 1000, SetBy: c.hold, ExpiresAt: now.Add(time.Minute)})
		blocks := holdBlocksBoost(ctrl, loadpoint.BatteryBoostLease{SetBy: c.boost}, now)
		if _, left := ctrl.GetBatteryManualHold(now); blocks != c.blocks || left != c.left {
			t.Errorf("hold by %q, boost by %q: blocks %v, hold left %v", c.hold, c.boost, blocks, left)
		}
	}
}

// Home Assistant's peak limit lasts past a restart, like the page's.
func TestThePeakLimitSurvivesARestart(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fused := func() *control.State {
		ctrl := control.NewState(0, 50, "meter")
		ctrl.SiteFuseAmps, ctrl.SiteFuseVoltage, ctrl.SiteFusePhases = 16, 230, 3
		return ctrl
	}
	ctrl := fused()
	ha := haCallbacks(ctrl, &sync.Mutex{}, st, nil, nil)
	if err := ha.SetPeakLimit(4500); err != nil || ctrl.PeakLimitW != 4500 {
		t.Fatalf("%v %v", err, ctrl.PeakLimitW)
	}
	if err := ha.SetPeakLimit(50_000); err == nil {
		t.Error("a limit above the fuse was taken")
	}
	saved, _ := st.LoadConfig("peak_limit_w")
	again := fused()
	restorePeakLimit(again, saved)
	if again.PeakLimitW != 4500 {
		t.Errorf("after a restart: %v", again.PeakLimitW)
	}
	// A fuse made smaller since, or junk, leaves the default.
	for _, v := range []string{"11500.0", "NaN", ""} {
		again = fused()
		was := again.PeakLimitW
		if restorePeakLimit(again, v); again.PeakLimitW != was {
			t.Errorf("%q: %v", v, again.PeakLimitW)
		}
	}
}

// Home Assistant's grid target keeps to the fuse, like the page's, and one
// the box cannot save is one it does not run.
func TestHomeAssistantsGridTargetIsCheckedAndSavedFirst(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctrl := control.NewState(0, 50, "meter")
	ctrl.SiteFuseAmps, ctrl.SiteFuseVoltage, ctrl.SiteFusePhases = 16, 230, 3
	ha := haCallbacks(ctrl, &sync.Mutex{}, st, nil, nil)
	if err := ha.SetGridTarget(-500); err != nil || ctrl.GridTargetW != -500 || ctrl.PI.Setpoint != -500 {
		t.Fatalf("%v %v %v", err, ctrl.GridTargetW, ctrl.PI.Setpoint)
	}
	if err := ha.SetGridTarget(50_000); err == nil {
		t.Error("a target past the fuse was taken")
	}
	if saved, _ := st.LoadConfig("grid_target_w"); saved != "-500.0" || ctrl.GridTargetW != -500 {
		t.Errorf("after a refused target: saved %q, runs %v", saved, ctrl.GridTargetW)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ha.SetGridTarget(200); err == nil {
		t.Error("a target that was not saved was reported as set")
	}
	if ctrl.GridTargetW != -500 || ctrl.PI.Setpoint != -500 {
		t.Errorf("a target that was not saved runs: %v, setpoint %v", ctrl.GridTargetW, ctrl.PI.Setpoint)
	}
}

func TestHomeAssistantsBatteryCoversEVIsSavedFirst(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctrl := control.NewState(0, 50, "meter")
	ha := haCallbacks(ctrl, &sync.Mutex{}, st, nil, nil)
	if err := ha.SetBatteryCoversEV(true); err != nil || !ctrl.BatteryCoversEV {
		t.Fatalf("%v %v", err, ctrl.BatteryCoversEV)
	}
	if saved, _ := st.LoadConfig("battery_covers_ev"); saved != "true" {
		t.Errorf("saved %q", saved)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ha.SetBatteryCoversEV(false); err == nil {
		t.Error("a choice that was not saved was reported as set")
	}
	if !ctrl.BatteryCoversEV {
		t.Error("a choice that was not saved runs")
	}
}
