package loadpoint

import (
	"math"
	"reflect"
	"testing"
	"time"
	"unsafe"

	"github.com/srcfl/ftw/go/internal/events"
)

// A settings save loads the chargers again while a car charges. An order on
// unknown phases counts as one on a single phase, so a three-phase charge
// looked like three times its current, and the fuse budget stopped the car
// for half a minute.
func TestLoadKeepsThePhasesOfTheLastOrder(t *testing.T) {
	cfg := []Config{{ID: "garage", DriverName: "charger", PhaseMode: "3p", MinChargeW: 11520, MaxChargeW: 11520}}
	m := NewManager()
	m.Load(cfg)
	m.SetCommanded("garage", 11520, "manual_hold")
	m.setCommandedPhases("garage", 3)
	m.Load(cfg)
	st, _ := m.State("garage")
	if !st.CommandedKnown || st.CommandedW != 11520 || st.CommandedPhases != 3 {
		t.Fatalf("order after a reload: known %t, %g W on %d phases", st.CommandedKnown, st.CommandedW, st.CommandedPhases)
	}
}

// A settings save during a plug-in keeps that the car gave its own level and
// that the owner was already told the goal is at risk.
func TestLoadKeepsTheCarLevelAndTheGoalRiskPush(t *testing.T) {
	cfg := []Config{{ID: "garage", DriverName: "easee", VehicleCapacityWh: 60_000, MinChargeW: 1600, MaxChargeW: 11100}}
	r := &sessionRig{now: time.Unix(1_700_000_000, 0)}
	r.mgr = NewManager()
	r.mgr.Load(cfg)
	r.mgr.SetNowFn(func() time.Time { return r.now })
	bus := events.NewBus()
	r.mgr.SetBus(bus)
	got := goalRiskLog(bus)

	r.mgr.SetTarget("garage", 0.8, r.now.Add(8*time.Hour))
	r.tick(0, true, 0, 0, true)
	if !r.mgr.AnchorVehicleSoC("garage", 0.4) {
		t.Fatal("anchor refused")
	}
	short := map[string]float64{"garage": 9_000}
	r.mgr.ObservePlanShortfall(short, r.now)
	if len(got()) != 1 {
		t.Fatalf("setup: goal at risk %d times, want 1", len(got()))
	}

	r.mgr.Load(cfg)

	if st, _ := r.mgr.State("garage"); !st.LevelFromCar {
		t.Error("the car's own level reads as not from the car after a reload")
	}
	r.mgr.ObservePlanShortfall(short, r.now.Add(time.Minute))
	if n := len(got()); n != 1 {
		t.Errorf("goal at risk pushed %d times for one plug-in, want 1", n)
	}
}

// A car that reports its own level is done only by its reading, also after a
// settings save.
func TestLoadKeepsACarThatReportsDoneOnlyByItsReading(t *testing.T) {
	r := newSessionRig(t)
	r.mgr.SetTarget("garage", 0.8, time.Time{})
	r.tick(0, true, 11_000, 0, true)
	r.mgr.AnchorVehicleSoC("garage", 0.5)
	r.mgr.Load([]Config{{ID: "garage", VehicleCapacityWh: 60_000}})
	r.tick(5*time.Hour, true, 11_000, 30_000, true)
	if c, _ := r.log.counts(); c != 0 {
		t.Fatalf("%d complete events from the box's estimate for a car that reports", c)
	}
}

// A car seen on one phase stays one-phase after a settings save.
func TestLoadKeepsAOnePhaseCar(t *testing.T) {
	cfg := []Config{{ID: "garage", DriverName: "easee", MinChargeW: 1600, MaxChargeW: 11100}}
	m := NewManager()
	m.Load(cfg)
	m.Observe("garage", true, 0, 0, true)
	start := time.Date(2026, 10, 22, 3, 0, 0, 0, time.UTC)
	base := [3]float64{1.6, 1.7, 2.3}
	order := func(w float64) { m.SetCommanded("garage", w, "plan"); m.setCommandedPhases("garage", 3) }
	run := func(from, to time.Duration, amps func(time.Duration) [3]float64, drawW float64) {
		for d := from; d <= to; d += 5 * time.Second {
			at := start.Add(d)
			m.observePhases("garage", SitePhases{A: amps(d), At: at}, drawW/230, 230, time.Minute, at)
		}
	}
	order(0)
	run(0, 10*time.Second, func(time.Duration) [3]float64 { return base }, 0)
	order(4830)
	run(15*time.Second, 90*time.Second, func(d time.Duration) [3]float64 {
		if d < 55*time.Second {
			return base
		}
		return [3]float64{base[0] + 7, base[1], base[2]}
	}, 1610)
	if st, _ := m.State("garage"); st.CarPhases != 1 {
		t.Fatalf("setup: car phases %d, want 1", st.CarPhases)
	}
	m.Load(cfg)
	if st, _ := m.State("garage"); st.CarPhases != 1 {
		t.Errorf("car phases after a reload = %d, want 1", st.CarPhases)
	}
}

// A level the owner set survives a lost charger connection when the same
// session returns, also if a settings save came in between.
func TestLoadKeepsTheLevelToRestoreAfterALostConnection(t *testing.T) {
	m := sessionManager(&sessionMemory{data: map[string]string{}}, "garage", "charger")
	m.observeConnectionProof("garage", 1, false)
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	if !m.SetCurrentSoC("garage", .40) {
		t.Fatal("could not set the owner's level")
	}
	m.observeConnectionProof("garage", 2, false)
	m.Load([]Config{{ID: "garage", DriverName: "charger", VehicleCapacityWh: 60000}})
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	if s, _ := m.State("garage"); s.SoCSource == "assumed" || math.Abs(s.CurrentSoC-.40) > 1e-9 {
		t.Fatalf("owner's level lost across a reload: %+v", s)
	}
}

// resetByLoad lists the loadpointRuntime fields Load does not copy from the
// old runtime when the id and driver stay the same. Every other field must
// come through a reload unchanged.
var resetByLoad = map[string]string{
	"Config":           "the new configuration",
	"configCapacityWh": "the new configuration's vehicle_capacity_wh",
	"baseCapacityWh":   "set again from the new configuration while the car's own capacity applies",
	"surplusWithheld":  "the controller sets it again every tick",
}

// A field added to loadpointRuntime must either come through Load or be
// listed in resetByLoad, so a settings save cannot drop session state.
func TestLoadCarriesEveryRuntimeField(t *testing.T) {
	cfg := []Config{{ID: "garage", DriverName: "charger", VehicleCapacityWh: 60000}}
	m := NewManager()
	m.Load(cfg)
	old := m.byID["garage"]
	ov := reflect.ValueOf(old).Elem()
	typ := ov.Type()
	for name := range resetByLoad {
		if _, ok := typ.FieldByName(name); !ok {
			t.Errorf("resetByLoad lists %s, which loadpointRuntime no longer has", name)
		}
	}
	for i := 0; i < typ.NumField(); i++ {
		if _, reset := resetByLoad[typ.Field(i).Name]; reset {
			continue
		}
		fillNonZero(t, typ.Field(i).Name, open(ov.Field(i)))
	}
	// The car's capacity and the configured one agree, so Load keeps the
	// session's start level as it is.
	old.car.CapacityWh = old.VehicleCapacityWh
	before := *old

	m.Load(cfg)

	nv := reflect.ValueOf(m.byID["garage"]).Elem()
	bv := reflect.ValueOf(&before).Elem()
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if _, reset := resetByLoad[name]; reset {
			continue
		}
		if !reflect.DeepEqual(open(bv.Field(i)).Interface(), open(nv.Field(i)).Interface()) {
			t.Errorf("Load drops %s: carry it in Load, or list it in resetByLoad with the reason", name)
		}
	}
}

// open makes an unexported field readable and settable.
func open(v reflect.Value) reflect.Value {
	return reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem()
}

func fillNonZero(t *testing.T, name string, v reflect.Value) {
	t.Helper()
	if v.Type() == reflect.TypeOf(time.Time{}) {
		v.Set(reflect.ValueOf(time.Unix(1_700_000_000, 0).UTC()))
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(0.5)
	case reflect.String:
		v.SetString(name)
	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			fillNonZero(t, name, v.Index(i))
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillNonZero(t, name, v.Index(0))
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillNonZero(t, name, v.Elem())
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			fillNonZero(t, name, open(v.Field(i)))
		}
	default:
		t.Fatalf("%s: cannot fill a %s; teach fillNonZero this kind", name, v.Kind())
	}
}
