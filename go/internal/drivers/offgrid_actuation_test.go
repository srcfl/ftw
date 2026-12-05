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
