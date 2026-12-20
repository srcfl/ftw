package drivers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestOffGridHoldBlocksEveryWriteIncludingReload(t *testing.T) {
	var held atomic.Bool
	held.Store(true)
	tel := telemetry.NewStore()
	reg := NewRegistry(tel)
	reg.ActuationHeld = held.Load

	path := filepath.Join(t.TempDir(), "fox.lua")
	if err := os.WriteFile(path, []byte(`
function driver_init() end
function driver_poll() return 60000 end
function driver_command() host.emit_metric("commands", 1) end
function driver_default_mode() host.emit_metric("defaults", 1) end
function driver_cleanup() host.emit_metric("cleanups", 1) end
`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Driver{Name: "fox", Lua: path}
	if err := reg.Add(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := drainMetrics(tel); got["defaults"] != 0 || got["cleanups"] != 0 {
		t.Fatalf("startup under the latch wrote %v", got)
	}
	env := reg.Env("fox")
	if env == nil {
		t.Fatal("missing env")
	}
	if err := env.allowWrite("modbus.write"); !errors.Is(err, ErrActuationHeld) {
		t.Fatalf("host write: %v", err)
	}
	for _, payload := range []string{
		`{"action":"battery","power_w":-1500}`,
		`{"action":"curtail","power_w":0}`,
		`{"action":"ev_set_current","power_w":0,"phase_mode":"3p"}`,
		`{"action":"ev_resume"}`,
	} {
		if err := reg.Send(context.Background(), "fox", []byte(payload)); !errors.Is(err, ErrActuationHeld) {
			t.Fatalf("send %s: %v", payload, err)
		}
	}
	// The explicit hold is the plain 0 W command, and a bare pause. A
	// phase_mode beside 0 W is the write Easee turned into a 0 A re-assert
	// on 2026-12-03, and it stays refused.
	for _, payload := range []string{
		`{"action":"ev_set_current","power_w":0}`,
		`{"action":"ev_pause"}`,
	} {
		if err := reg.Send(context.Background(), "fox", []byte(payload)); err != nil {
			t.Fatalf("stand-down %s: %v", payload, err)
		}
	}
	if err := reg.SendDefault(context.Background(), "fox"); !errors.Is(err, ErrActuationHeld) {
		t.Fatalf("default: %v", err)
	}
	if got := drainMetrics(tel); got["commands"] != 2 || got["defaults"] != 0 {
		t.Fatalf("stand-down writes: %v, want two charger holds and no default", got)
	}

	// The 2026-12-03 window: config reload restarts the driver while the
	// latch is held. The stop and the replacement must not run
	// driver_default_mode. Remove drops the live metric cache afterwards,
	// so the count reads the sample buffer, which Remove leaves in place.
	reg.Remove("fox")
	if got := drainMetrics(tel); got["defaults"] != 0 || got["cleanups"] != 0 {
		t.Fatalf("reload stop wrote %v", got)
	}
	if err := reg.Add(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := drainMetrics(tel); got["defaults"] != 0 {
		t.Fatalf("reload start wrote a default while off-grid: %v", got)
	}
	if err := reg.Send(context.Background(), "fox", []byte(`{"action":"battery","power_w":500}`)); !errors.Is(err, ErrActuationHeld) {
		t.Fatalf("send after reload: %v", err)
	}

	held.Store(false)
	if err := reg.Send(context.Background(), "fox", []byte(`{"action":"battery","power_w":0}`)); err != nil {
		t.Fatal(err)
	}
	if got := drainMetrics(tel); got["commands"] != 1 {
		t.Fatalf("on-grid commands = %v, want one command", got)
	}
	reg.Remove("fox")
}

func drainMetrics(tel *telemetry.Store) map[string]int {
	out := map[string]int{}
	for _, s := range tel.FlushSamples() {
		out[s.Metric]++
	}
	return out
}

func TestOffGridForcedChargeIsOrdinaryChargeOnly(t *testing.T) {
	for payload, want := range map[string]bool{
		`{"action":"ev_start"}`:  true,
		`{"action":"ev_resume"}`: true,
		`{"action":"ev_set_current","power_w":6900,"voltage":230,"max_amps_per_phase":25,"site_phases":3,"cap_amps_per_phase":10}`: true,
		`{"action":"ev_set_current","power_w":0}`:                          true,
		`{"action":"v2x_set_power","power_w":3000}`:                        true,
		`{"action":"ev_set_current","power_w":6900,"phase_mode":"1p"}`:     false,
		`{"action":"ev_set_current","power_w":6900,"phase_split_w":4000}`:  false,
		`{"action":"ev_set_current","power_w":6900,"min_phase_hold_s":60}`: false,
		`{"action":"ev_set_current","power_w":-100}`:                       false,
		`{"action":"ev_set_current"}`:                                      false,
		`{"action":"ev_start","phase_mode":"3p"}`:                          false,
		`{"action":"v2x_set_power","power_w":-3000}`:                       false,
		`{"action":"battery","power_w":3000}`:                              false,
		`{"action":"curtail","power_w":0}`:                                 false,
		`{"action":"init"}`:                                                false,
	} {
		if got := IsOffGridForcedCharge([]byte(payload)); got != want {
			t.Errorf("%s: %v, want %v", payload, got, want)
		}
	}
}

func TestOffGridForceAdmitsOneChargerAndEndsWithTheOutage(t *testing.T) {
	var held atomic.Bool
	tel := telemetry.NewStore()
	reg := NewRegistry(tel)
	reg.ActuationHeld = held.Load
	dir := t.TempDir()
	for _, name := range []string{"easee", "zap"} {
		path := filepath.Join(dir, name+".lua")
		if err := os.WriteFile(path, []byte(`
function driver_init() end
function driver_poll() return 60000 end
function driver_command() host.emit_metric("commands", 1) end
function driver_default_mode() host.emit_metric("defaults", 1) end
`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := reg.Add(context.Background(), config.Driver{Name: name, Lua: path}); err != nil {
			t.Fatal(err)
		}
	}
	defer reg.Remove("easee")
	defer reg.Remove("zap")
	drainMetrics(tel)

	// No outage, nothing to force: the ordinary path runs.
	if err := reg.ForceOffGrid("easee"); !errors.Is(err, ErrOffGridForceUnheld) {
		t.Fatalf("force on grid: %v", err)
	}
	held.Store(true)
	if err := reg.ForceOffGrid("easee"); err != nil {
		t.Fatal(err)
	}
	if got := reg.OffGridForcedDrivers(); len(got) != 1 || got[0] != "easee" {
		t.Fatalf("forced = %v", got)
	}
	ctx := context.Background()
	for _, payload := range []string{`{"action":"ev_start"}`, `{"action":"ev_set_current","power_w":6900,"max_amps_per_phase":25}`} {
		if err := reg.Send(ctx, "easee", []byte(payload)); err != nil {
			t.Fatalf("forced %s: %v", payload, err)
		}
		if err := reg.Send(ctx, "zap", []byte(payload)); !errors.Is(err, ErrActuationHeld) {
			t.Fatalf("unforced %s: %v", payload, err)
		}
	}
	// Never a phase change, a battery setpoint or a default, forced or not.
	for _, payload := range []string{
		`{"action":"ev_set_current","power_w":6900,"phase_mode":"3p"}`,
		`{"action":"battery","power_w":-1500}`,
		`{"action":"curtail","power_w":0}`,
	} {
		if err := reg.Send(ctx, "easee", []byte(payload)); !errors.Is(err, ErrActuationHeld) {
			t.Fatalf("forced %s: %v", payload, err)
		}
	}
	if err := reg.SendDefault(ctx, "easee"); !errors.Is(err, ErrActuationHeld) {
		t.Fatalf("forced default: %v", err)
	}
	// The forced command may write registers; outside it the host refuses.
	if err := reg.Env("easee").allowWrite("modbus.write"); !errors.Is(err, ErrActuationHeld) {
		t.Fatalf("host write outside a forced command: %v", err)
	}
	if got := drainMetrics(tel); got["commands"] != 2 || got["defaults"] != 0 {
		t.Fatalf("writes = %v, want the two forced charge commands", got)
	}

	// The session ends: back to the 0 W hold.
	reg.EndOffGridForce("easee")
	if err := reg.Send(ctx, "easee", []byte(`{"action":"ev_start"}`)); !errors.Is(err, ErrActuationHeld) {
		t.Fatalf("after the session: %v", err)
	}

	// The grid's return clears every force; the next outage starts at 0 W.
	if err := reg.ForceOffGrid("easee"); err != nil {
		t.Fatal(err)
	}
	held.Store(false)
	if reg.OffGridForced("easee") || len(reg.OffGridForcedDrivers()) != 0 {
		t.Fatal("a force outlived the outage")
	}
	reg.EndOffGridForces()
	held.Store(true)
	if reg.OffGridForced("easee") {
		t.Fatal("the next outage inherited the force")
	}

	// A restart is a new registry: nothing forced.
	if NewRegistry(tel).OffGridForced("easee") {
		t.Fatal("a force survived a restart")
	}
}

// A hold that admits nothing (HeldAllows false) refuses the 0 W charger hold
// as well, including the driver's own register write for it.
func TestHeldAllowsCanRefuseTheChargerHold(t *testing.T) {
	tel := telemetry.NewStore()
	reg := NewRegistry(tel)
	reg.ActuationHeld = func() bool { return true }
	reg.HeldAllows = func(string, []byte) bool { return false }
	path := filepath.Join(t.TempDir(), "ev.lua")
	if err := os.WriteFile(path, []byte(`
function driver_init() end
function driver_poll() return 60000 end
function driver_command() host.emit_metric("commands", 1) end
function driver_default_mode() host.emit_metric("defaults", 1) end
`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reg.Add(context.Background(), config.Driver{Name: "ev", Lua: path}); err != nil {
		t.Fatal(err)
	}
	defer reg.Remove("ev")
	for _, payload := range []string{`{"action":"ev_set_current","power_w":0}`, `{"action":"ev_pause"}`} {
		if err := reg.Send(context.Background(), "ev", []byte(payload)); !errors.Is(err, ErrActuationHeld) {
			t.Fatalf("send %s: %v, want ErrActuationHeld", payload, err)
		}
	}
	if got := drainMetrics(tel); got["commands"] != 0 || got["defaults"] != 0 {
		t.Fatalf("held registry wrote %v", got)
	}
}
