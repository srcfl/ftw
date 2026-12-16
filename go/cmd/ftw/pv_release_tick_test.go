package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/control"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// countingRegistry is the running registry with a count of each action sent.
type countingRegistry struct {
	*drivers.Registry
	sent map[string]int
}

func (r *countingRegistry) Send(ctx context.Context, name string, payload []byte) error {
	var command struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(payload, &command)
	r.sent[command.Action]++
	return r.Registry.Send(ctx, name, payload)
}

// pvBox is a real registry with one Lua inverter, a real state store and the
// PV part of the control tick.
type pvBox struct {
	t       *testing.T
	reg     *countingRegistry
	tel     *telemetry.Store
	st      *state.Store
	ctrl    *control.State
	ctrlMu  sync.Mutex
	tracker *driverActuationTracker
	curtail *forecastCurtailment
	now     time.Time
}

// startPVBox runs one Core start. body is the answer to curtail_disable.
func startPVBox(t *testing.T, st *state.Store, id, body string, settings map[string]any) *pvBox {
	t.Helper()
	lua := filepath.Join(t.TempDir(), id+".lua")
	src := `DRIVER = { id = "` + id + `", capabilities = { "pv" } }
local refusals = 0
function driver_init(config) end
function driver_poll() return 1000 end
function driver_command(action, w, cmd)
  if action == "curtail_disable" then ` + body + ` end
  return true
end
function driver_default_mode() end
`
	if err := os.WriteFile(lua, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := drivers.NewRegistry(telemetry.NewStore())
	t.Cleanup(reg.ShutdownAll)
	driver := config.Driver{Name: "pv", Lua: lua, SupportsPVCurtail: true, Config: settings}
	if err := reg.Add(context.Background(), driver); err != nil {
		t.Fatal(err)
	}
	tel := telemetry.NewStore()
	b := &pvBox{
		t: t, st: st, tel: tel, now: time.Now(),
		reg:     &countingRegistry{Registry: reg, sent: map[string]int{}},
		ctrl:    control.NewState(0, 50, "meter"),
		tracker: newDriverActuationTracker(tel),
	}
	b.ctrl.SupportsPVCurtail = supportsPVCurtailFrom([]config.Driver{driver})
	b.curtail = newForecastCurtailment(b.reg, reg.LiftsPVLimit, st)
	t.Cleanup(b.curtail.Close)
	return b
}

// tick runs n control ticks in main's order.
func (b *pvBox) tick(n int) {
	b.t.Helper()
	for range n {
		b.now = b.now.Add(time.Second)
		b.tel.Update("pv", telemetry.DerPV, -6000, nil, nil)
		b.tel.DriverHealthMut("pv").RecordSuccess()
		b.ctrlMu.Lock()
		intent := forecastCurtailmentActive(b.ctrl, b.now)
		b.ctrlMu.Unlock()
		b.curtail.ObserveIntent(intent)
		runPVCurtail(context.Background(), b.curtail, b.tracker, &b.ctrlMu, b.ctrl, b.tel, b.reg.Names(), time.Second, b.now)
	}
}

func (b *pvBox) limitThenLetGo() {
	b.t.Helper()
	b.ctrl.SetPVManualHold(control.PVManualHold{Driver: "pv", LimitW: 2000, ExpiresAt: time.Now().Add(time.Hour)})
	b.tick(3)
	if b.reg.sent["curtail"] != 3 || !b.curtail.Active() {
		b.t.Fatalf("limit not in force: sent=%v active=%v", b.reg.sent, b.curtail.Active())
	}
	b.ctrl.ClearPVManualHold()
}

func (b *pvBox) wantReleases(releases int, limited bool) {
	b.t.Helper()
	if got := b.reg.sent["curtail_disable"]; got != releases {
		b.t.Errorf("sent %d releases, want %d", got, releases)
	}
	if got := b.curtail.Active(); got != limited {
		b.t.Errorf("PV counted as limited = %v, want %v", got, limited)
	}
}

func openPVStore(t *testing.T) *state.Store {
	t.Helper()
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func registerPV(t *testing.T, st *state.Store, device state.Device) {
	t.Helper()
	device.DriverName = "pv"
	if _, err := st.RegisterDevice(device); err != nil {
		t.Fatal(err)
	}
}

func waitStored(t *testing.T, st *state.Store, want string, present bool) {
	t.Helper()
	var raw string
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		raw, _ = st.LoadConfig(forecastCurtailmentKey)
		if strings.Contains(raw, want) == present {
			return
		}
	}
	t.Fatalf("stored %s, want %q present=%v", raw, want, present)
}

func TestPVReleaseIsSentUntilItSucceedsOnce(t *testing.T) {
	st := openPVStore(t)
	registerPV(t, st, state.Device{Make: "sungrow", Serial: "A1"})
	b := startPVBox(t, st, "sungrow", `refusals = refusals + 1; return refusals > 2`, nil)
	b.limitThenLetGo()

	b.tick(2)
	b.wantReleases(2, true)
	waitStored(t, st, "sungrow:A1", true)

	b.tick(10)
	b.wantReleases(3, false)
	waitStored(t, st, "sungrow:A1", false)
}

func TestPVReleaseFollowsAStoredLimitAfterRestart(t *testing.T) {
	st := openPVStore(t)
	registerPV(t, st, state.Device{Make: "sungrow", Serial: "A1"})
	before := startPVBox(t, st, "sungrow", `return false`, nil)
	before.limitThenLetGo()
	before.tick(2)
	before.wantReleases(2, true)
	waitStored(t, st, "sungrow:A1", true)
	before.curtail.Close()

	after := startPVBox(t, st, "sungrow", `refusals = refusals + 1; return refusals > 1`, nil)
	after.tick(1)
	after.wantReleases(1, true)
	after.tick(10)
	after.wantReleases(2, false)
	waitStored(t, st, "sungrow:A1", false)
	after.curtail.Close()

	again := startPVBox(t, st, "sungrow", `return true`, nil)
	again.tick(5)
	again.wantReleases(0, false)
}

// An inverter is known by its address until it has told its serial number.
func TestPVReleaseClearsEveryIdentityOfTheInverter(t *testing.T) {
	st := openPVStore(t)
	registerPV(t, st, state.Device{Endpoint: "modbus://pv:502"})
	b := startPVBox(t, st, "sungrow", `return true`, nil)
	b.limitThenLetGo()
	waitStored(t, st, "ep:modbus://pv:502", true)
	registerPV(t, st, state.Device{Make: "sungrow", Serial: "A1", Endpoint: "modbus://pv:502"})
	b.tick(10)
	b.wantReleases(1, false)
	waitStored(t, st, "ep:", false)
}

func TestPVReleaseWorksBeforeTheInverterIsRegistered(t *testing.T) {
	b := startPVBox(t, openPVStore(t), "sungrow", `refusals = refusals + 1; return refusals > 1`, nil)
	b.limitThenLetGo()
	b.tick(1)
	b.wantReleases(1, true)
	b.tick(10)
	b.wantReleases(2, false)
}

// A stored limit no inverter can be named for has nothing that could release
// it, so it does not hold PV learning back.
func TestPVStateWithoutAnInverterIsNotALimit(t *testing.T) {
	for _, raw := range []string{`{"version":1,"device_ids":null,"unknown":true,"intent":false}`, `{"version":2}`, `not json`} {
		st := openPVStore(t)
		registerPV(t, st, state.Device{Make: "sungrow", Serial: "A1"})
		if err := st.SaveConfig(forecastCurtailmentKey, raw); err != nil {
			t.Fatal(err)
		}
		b := startPVBox(t, st, "sungrow", `return true`, nil)
		b.tick(2)
		b.wantReleases(0, false)
	}
}

func TestFerroampReleaseNeedsItsReleasePower(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings map[string]any
		releases int
		limited  bool
	}{
		{"no release power", nil, 10, true},
		{"release power", map[string]any{"pplim_release_w": 15000}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := openPVStore(t)
			registerPV(t, st, state.Device{Make: "ferroamp", Serial: "F1"})
			b := startPVBox(t, st, "ferroamp", `return nil`, tc.settings)
			b.limitThenLetGo()
			b.tick(10)
			b.wantReleases(tc.releases, tc.limited)
		})
	}
}
