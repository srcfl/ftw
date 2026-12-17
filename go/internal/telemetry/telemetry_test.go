package telemetry

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

// ---- Kalman ----

func TestKalmanInitialMeasurement(t *testing.T) {
	k := NewKalman(100, 50)
	out := k.Update(1234)
	if out != 1234 {
		t.Errorf("first update should return measurement, got %f", out)
	}
	if k.Estimate != 1234 {
		t.Errorf("estimate: got %f", k.Estimate)
	}
}

func TestKalmanSmoothsStepChange(t *testing.T) {
	k := NewKalman(100, 50)
	k.Update(1000)
	out := k.Update(2000)
	if out <= 1000 || out >= 2000 {
		t.Errorf("expected smoothed value between 1000 and 2000, got %f", out)
	}
}

func TestKalmanConvergesOnStableSignal(t *testing.T) {
	k := NewKalman(100, 50)
	for i := 0; i < 50; i++ {
		k.Update(500)
	}
	if math.Abs(k.Estimate-500) > 1 {
		t.Errorf("expected ≈500 after convergence, got %f", k.Estimate)
	}
}

// ---- Store ----

func TestStoreUpdateAndGet(t *testing.T) {
	s := NewStore()
	s.Update("ferroamp", DerMeter, 1500, nil, nil)
	r := s.Get("ferroamp", DerMeter)
	if r == nil {
		t.Fatal("expected reading")
	}
	if r.RawW != 1500 {
		t.Errorf("raw: got %f", r.RawW)
	}
	if r.SmoothedW != 1500 {
		t.Errorf("first smoothed = raw, got %f", r.SmoothedW)
	}
}

func TestStoreKeepsSeparateFiltersPerDriver(t *testing.T) {
	s := NewStore()
	soc := 0.5
	s.Update("a", DerBattery, 100, &soc, nil)
	s.Update("b", DerBattery, 200, &soc, nil)
	s.Update("a", DerPV, -300, nil, nil)

	if r := s.Get("a", DerBattery); r == nil || r.RawW != 100 {
		t.Error("a:battery")
	}
	if r := s.Get("b", DerBattery); r == nil || r.RawW != 200 {
		t.Error("b:battery")
	}
	if r := s.Get("a", DerPV); r == nil || r.RawW != -300 {
		t.Error("a:pv")
	}
	if r := s.Get("b", DerPV); r != nil {
		t.Error("b:pv should not exist")
	}
}

func TestReadingsByTypeAggregates(t *testing.T) {
	s := NewStore()
	s.Update("a", DerBattery, 100, nil, nil)
	s.Update("b", DerBattery, 200, nil, nil)
	s.Update("a", DerMeter, 50, nil, nil)

	bats := s.ReadingsByType(DerBattery)
	if len(bats) != 2 {
		t.Errorf("expected 2 batteries, got %d", len(bats))
	}
	var total float64
	for _, b := range bats {
		total += b.RawW
	}
	if total != 300 {
		t.Errorf("total battery: got %f", total)
	}
}

func TestIsStale(t *testing.T) {
	s := NewStore()
	if !s.IsStale("unknown", DerMeter, time.Second) {
		t.Error("unknown should be stale")
	}
	s.Update("a", DerMeter, 0, nil, nil)
	if s.IsStale("a", DerMeter, time.Second) {
		t.Error("just-updated should be fresh")
	}
}

// ---- DriverHealth ----

func TestHealthDegradesAfter3Errors(t *testing.T) {
	h := &DriverHealth{Name: "t"}
	h.RecordError("e1")
	if h.Status != StatusOk {
		t.Errorf("after 1 error: %v", h.Status)
	}
	h.RecordError("e2")
	h.RecordError("e3")
	if h.Status != StatusDegraded {
		t.Errorf("after 3 errors should be Degraded, got %v", h.Status)
	}
}

func TestHealthRecoversOnSuccess(t *testing.T) {
	h := &DriverHealth{Name: "t"}
	h.RecordError("e1")
	h.RecordError("e2")
	h.RecordError("e3")
	h.RecordSuccess()
	if h.Status != StatusOk {
		t.Errorf("success should reset to Ok: %v", h.Status)
	}
	if h.ConsecutiveErrors != 0 {
		t.Errorf("errors should reset: %d", h.ConsecutiveErrors)
	}
}

func TestHealthOffline(t *testing.T) {
	h := &DriverHealth{Name: "t"}
	h.SetOffline()
	if h.IsOnline() {
		t.Error("offline should not be online")
	}
	h.RecordSuccess()
	if !h.IsOnline() {
		t.Error("success should return to online")
	}
}

// ---- Data pass-through ----

func TestReadingPreservesData(t *testing.T) {
	s := NewStore()
	raw := json.RawMessage(`{"hello":"world"}`)
	s.Update("a", DerMeter, 0, nil, raw)
	r := s.Get("a", DerMeter)
	if string(r.Data) != string(raw) {
		t.Errorf("data roundtrip: got %s", string(r.Data))
	}
}

func TestStoreRejectsInvalidReadings(t *testing.T) {
	s := NewStore()
	s.Update("pv", DerPV, 500, nil, nil)
	if r := s.Get("pv", DerPV); r != nil {
		t.Fatalf("positive pv reading must be rejected, got %+v", r)
	}

	s.Update("pv", DerPV, -1200, nil, nil)
	if r := s.Get("pv", DerPV); r == nil || r.RawW != -1200 {
		t.Fatalf("valid pv reading should be stored, got %+v", r)
	}

	s.Update("pv", DerPV, math.NaN(), nil, nil)
	if r := s.Get("pv", DerPV); r == nil || r.RawW != -1200 {
		t.Fatalf("non-finite update should not overwrite last valid reading, got %+v", r)
	}

	badSoC := 42.0
	s.Update("bat", DerBattery, 0, &badSoC, nil)
	if r := s.Get("bat", DerBattery); r != nil {
		t.Fatalf("battery percent soc must be rejected at telemetry boundary, got %+v", r)
	}
}

func TestEmitMetricRejectsNonFinite(t *testing.T) {
	s := NewStore()
	s.EmitMetric("driver", "bad", math.Inf(1), "", "", "")
	if samples := s.FlushSamples(); len(samples) != 0 {
		t.Fatalf("non-finite metric should be dropped, got %+v", samples)
	}

	s.EmitMetric("driver", "ok", 42, "", "", "")
	samples := s.FlushSamples()
	if len(samples) != 1 || samples[0].Metric != "ok" || samples[0].Value != 42 {
		t.Fatalf("valid metric not buffered as expected: %+v", samples)
	}
}

// TestEmitMetricCarriesUnit verifies the optional unit threads into the live
// snapshot so the UI can group + label metrics (heat-pump drill-in).
func TestEmitMetricCarriesUnit(t *testing.T) {
	s := NewStore()
	s.EmitMetric("hp", "hp_outdoor_temp_c", 7.3, "°C", "", "")
	s.EmitMetric("hp", "hp_compressor_hz", 42, "Hz", "", "")
	s.EmitMetric("hp", "hp_no_unit", 1, "", "", "")

	got := map[string]string{}
	for _, m := range s.LatestMetricsByDriver("hp") {
		got[m.Name] = m.Unit
	}
	if got["hp_outdoor_temp_c"] != "°C" {
		t.Errorf("outdoor temp unit = %q, want °C", got["hp_outdoor_temp_c"])
	}
	if got["hp_compressor_hz"] != "Hz" {
		t.Errorf("compressor unit = %q, want Hz", got["hp_compressor_hz"])
	}
	if got["hp_no_unit"] != "" {
		t.Errorf("no-unit metric unit = %q, want empty", got["hp_no_unit"])
	}
}

// TestEmitMetricCarriesRegister verifies the optional 5th register arg threads
// into the live snapshot (used by the heat-pump drill-in to show each signal's
// source Modbus register) and is omitted when not provided.
func TestEmitMetricCarriesRegister(t *testing.T) {
	s := NewStore()
	s.EmitMetric("hp", "hp_power_w", 84, "W", "1048", "")
	s.EmitMetric("hp", "hp_no_register", 1, "", "", "")

	reg := map[string]string{}
	for _, m := range s.LatestMetricsByDriver("hp") {
		reg[m.Name] = m.Register
	}
	if reg["hp_power_w"] != "1048" {
		t.Errorf("register = %q, want 1048", reg["hp_power_w"])
	}
	if reg["hp_no_register"] != "" {
		t.Errorf("missing register should be empty, got %q", reg["hp_no_register"])
	}
}

// TestEmitMetricCarriesTitle verifies the optional 6th title arg threads into
// the live snapshot (used by the heat-pump drill-in to show a human-readable
// explanation per signal) and is omitted when not provided.
func TestEmitMetricCarriesTitle(t *testing.T) {
	s := NewStore()
	s.EmitMetric("hp", "hp_fr_nluft_bt20", 12.3, "°C", "1234", "Frånluft (BT20)")
	s.EmitMetric("hp", "hp_no_title", 1, "", "", "")

	title := map[string]string{}
	for _, m := range s.LatestMetricsByDriver("hp") {
		title[m.Name] = m.Title
	}
	if title["hp_fr_nluft_bt20"] != "Frånluft (BT20)" {
		t.Errorf("title = %q, want Frånluft (BT20)", title["hp_fr_nluft_bt20"])
	}
	if title["hp_no_title"] != "" {
		t.Errorf("missing title should be empty, got %q", title["hp_no_title"])
	}
}

// ---- DerType ----

func TestDerTypeRoundtrip(t *testing.T) {
	for _, name := range []string{"meter", "pv", "battery", "ev", "v2x_charger", "vehicle"} {
		d, err := ParseDerType(name)
		if err != nil {
			t.Fatal(err)
		}
		if d.String() != name {
			t.Errorf("roundtrip %q: got %q", name, d.String())
		}
	}
	if _, err := ParseDerType("nonsense"); err == nil {
		t.Error("expected parse error")
	}
}

// ---- SoC preservation ----

func TestStorePreservesSoCWhenMissing(t *testing.T) {
	// Devices like Ferroamp ESO publish SoC less often than the
	// power-flow telemetry. In-between ticks have no SoC field — the
	// store must keep the last-known value rather than dropping back
	// to nil, which would confuse the MPC and any UI display.
	s := NewStore()
	soc := 0.97
	s.Update("ferroamp", DerBattery, -1500, &soc, nil)
	r := s.Get("ferroamp", DerBattery)
	if r == nil || r.SoC == nil || *r.SoC != 0.97 {
		t.Fatalf("first update: SoC not stored, got %+v", r)
	}
	if r.SoCUpdatedAt.IsZero() || !r.SoCUpdatedAt.Equal(r.UpdatedAt) {
		t.Fatalf("first update: SoC source time = %v, reading time = %v", r.SoCUpdatedAt, r.UpdatedAt)
	}
	firstSoCUpdatedAt := r.SoCUpdatedAt
	if samples := s.FlushSamples(); len(samples) != 2 || samples[1].Metric != "battery_soc" {
		t.Fatalf("first update samples = %+v, want power plus fresh SoC", samples)
	}
	// Next tick: power update only, no SoC.
	s.Update("ferroamp", DerBattery, -1450, nil, nil)
	r = s.Get("ferroamp", DerBattery)
	if r == nil || r.SoC == nil || *r.SoC != 0.97 {
		t.Errorf("SoC should be preserved across nil-update, got %+v", r)
	}
	if !r.SoCUpdatedAt.Equal(firstSoCUpdatedAt) {
		t.Errorf("power-only update changed SoC source time: got %v want %v", r.SoCUpdatedAt, firstSoCUpdatedAt)
	}
	if samples := s.FlushSamples(); len(samples) != 1 || samples[0].Metric != "battery_w" {
		t.Fatalf("power-only samples = %+v, want no synthetic SoC sample", samples)
	}
	// Fresh SoC overwrites.
	soc2 := 0.95
	s.Update("ferroamp", DerBattery, -1400, &soc2, nil)
	r = s.Get("ferroamp", DerBattery)
	if r == nil || r.SoC == nil || *r.SoC != 0.95 {
		t.Errorf("fresh SoC should overwrite, got %+v", r)
	}
	if r == nil || !r.SoCUpdatedAt.Equal(r.UpdatedAt) {
		t.Fatalf("fresh SoC source time = %v, reading time = %v", r.SoCUpdatedAt, r.UpdatedAt)
	}
	if samples := s.FlushSamples(); len(samples) != 2 || samples[1].Metric != "battery_soc" {
		t.Fatalf("fresh update samples = %+v, want power plus SoC", samples)
	}
}

func TestStoreDropsBatterySoCPastMaxAge(t *testing.T) {
	// A battery driver that keeps emitting power but stops reporting SoC must
	// not keep its last SoC forever. Dispatch, the planner and a battery-boost
	// lease would act on a number that may be far from the real pack.
	s := NewStore()
	setSoCAge := func(at time.Time) {
		s.mu.Lock()
		s.readings[key("bat", DerBattery)].SoCUpdatedAt = at
		s.mu.Unlock()
	}
	soc := 0.40
	s.Update("bat", DerBattery, 2000, &soc, nil)

	within := time.Now().Add(-BatterySoCMaxAge + time.Minute)
	setSoCAge(within)
	s.Update("bat", DerBattery, 2000, nil, nil)
	if r := s.Get("bat", DerBattery); r == nil || r.SoC == nil || *r.SoC != 0.40 || !r.SoCUpdatedAt.Equal(within) {
		t.Fatalf("SoC within max age must carry forward, got %+v", r)
	}

	setSoCAge(time.Now().Add(-BatterySoCMaxAge - time.Second))
	s.Update("bat", DerBattery, 2000, nil, nil)
	if r := s.Get("bat", DerBattery); r == nil || r.SoC != nil || !r.SoCUpdatedAt.IsZero() {
		t.Fatalf("SoC past max age must be unknown, got %+v", r)
	}
	s.Update("bat", DerBattery, 2000, nil, nil)
	if r := s.Get("bat", DerBattery); r == nil || r.SoC != nil {
		t.Fatalf("unknown SoC must stay unknown until a fresh one, got %+v", r)
	}
	fresh := 0.38
	s.Update("bat", DerBattery, 2000, &fresh, nil)
	if r := s.Get("bat", DerBattery); r == nil || r.SoC == nil || *r.SoC != 0.38 {
		t.Fatalf("fresh SoC must restore the reading, got %+v", r)
	}
}

func TestStoreRemoveDropsLatestMetrics(t *testing.T) {
	// A site meter replaced under the same name by a driver that emits no
	// phase currents must not inherit the old meter_lN_a snapshots: they age
	// into "phase currents stale" and block dispatch until Core restarts.
	s := NewStore()
	for _, phase := range []string{"meter_l1_a", "meter_l2_a", "meter_l3_a"} {
		s.EmitMetric("meter", phase, 8, "A", "", "")
	}
	s.EmitMetric("meter2", "meter_l1_a", 5, "A", "", "")

	s.Remove("meter")

	if got := s.LatestMetricsByDriver("meter"); len(got) != 0 {
		t.Fatalf("removed driver kept metric snapshots: %+v", got)
	}
	if _, _, ok := s.LatestMetric("meter", "meter_l1_a"); ok {
		t.Fatal("removed driver still answers LatestMetric")
	}
	if v, _, ok := s.LatestMetric("meter2", "meter_l1_a"); !ok || v != 5 {
		t.Fatalf("another driver's metric was dropped: %v %v", v, ok)
	}
}

func TestStorePreservesVehicleSoCWhenDriverReplaysCache(t *testing.T) {
	s := NewStore()
	freshSoC := 0.61
	s.Update("tesla", DerVehicle, 0, &freshSoC, json.RawMessage(`{"soc_fresh":true}`))
	first := s.Get("tesla", DerVehicle)
	if first == nil || first.SoC == nil || first.SoCUpdatedAt.IsZero() {
		t.Fatalf("fresh vehicle update = %+v", first)
	}
	firstSoCUpdatedAt := first.SoCUpdatedAt
	if samples := s.FlushSamples(); len(samples) != 2 || samples[1].Metric != "vehicle_soc" {
		t.Fatalf("fresh vehicle samples = %+v, want power plus SoC", samples)
	}

	cachedSoC := 0.62 // cached replays must not replace the last proven value
	s.Update("tesla", DerVehicle, 0, &cachedSoC, json.RawMessage(`{"soc_fresh":false}`))
	got := s.Get("tesla", DerVehicle)
	if got == nil || got.SoC == nil || *got.SoC != freshSoC {
		t.Fatalf("cached vehicle replay replaced SoC: %+v", got)
	}
	if !got.SoCUpdatedAt.Equal(firstSoCUpdatedAt) {
		t.Fatalf("cached replay changed SoC observation time: got %v want %v", got.SoCUpdatedAt, firstSoCUpdatedAt)
	}
	if samples := s.FlushSamples(); len(samples) != 1 || samples[0].Metric != "vehicle_w" {
		t.Fatalf("cached vehicle samples = %+v, want no synthetic SoC sample", samples)
	}
}

func TestStoreFailsClosedOnInvalidVehicleSoCFreshness(t *testing.T) {
	for _, data := range []json.RawMessage{
		json.RawMessage(`{"soc_fresh":"yes"}`),
		json.RawMessage(`{"soc_fresh":null}`),
		json.RawMessage(`{`),
	} {
		s := NewStore()
		soc := 0.61
		s.Update("vehicle", DerVehicle, 0, &soc, data)
		got := s.Get("vehicle", DerVehicle)
		if got == nil || got.SoC != nil || !got.SoCUpdatedAt.IsZero() {
			t.Fatalf("invalid freshness %q produced a fresh observation: %+v", data, got)
		}
		if samples := s.FlushSamples(); len(samples) != 1 || samples[0].Metric != "vehicle_w" {
			t.Fatalf("invalid freshness %q samples = %+v, want power only", data, samples)
		}
	}
}

func TestStoreDropsCachedVehicleSoCWithoutFreshPredecessor(t *testing.T) {
	s := NewStore()
	cachedSoC := 0.61
	s.Update("vehicle", DerVehicle, 0, &cachedSoC, json.RawMessage(`{"soc_fresh":false}`))
	got := s.Get("vehicle", DerVehicle)
	if got == nil || got.SoC != nil || !got.SoCUpdatedAt.IsZero() {
		t.Fatalf("cached SoC without a fresh predecessor = %+v, want no SoC", got)
	}
	if samples := s.FlushSamples(); len(samples) != 1 || samples[0].Metric != "vehicle_w" {
		t.Fatalf("cached first samples = %+v, want power only", samples)
	}
}

// Happy path: two online EV drivers charging at 3.6 kW each → sum = 7200.
func TestSumOnlineEVWSumsAllOnline(t *testing.T) {
	s := NewStore()
	s.Update("easee-1", DerEV, 3600, nil, nil)
	s.Update("easee-2", DerEV, 3600, nil, nil)
	s.DriverHealthMut("easee-1").RecordSuccess()
	s.DriverHealthMut("easee-2").RecordSuccess()
	if got := s.SumOnlineEVW(); got != 7200 {
		t.Errorf("want 7200, got %f", got)
	}
}

// A charger that cannot take a command is still drawing. DeviceFault must
// not drop that watts from the house-vs-car split — that is how the phone
// app showed EV at 0 W while the LAN dashboard showed 11 kW.
func TestSumOnlineEVWCountsAFaultedDriver(t *testing.T) {
	s := NewStore()
	s.Update("easee", DerEV, 11400, nil, nil)
	s.DriverHealthMut("easee").RecordSuccess()
	s.SetDriverDeviceFault("easee", true, "setpoint refused")
	if s.DriverHealth("easee").IsOnline() {
		t.Fatal("precondition: a faulted charger is not online for control")
	}
	if got := s.SumOnlineEVW(); got != 11400 {
		t.Errorf("faulted charger draw = %f, want 11400", got)
	}
}

// Offline drivers are excluded. Without this, a driver whose watchdog
// tripped would leak a stale last-known reading into load / grid math
// indefinitely after it stopped actually reporting.
func TestSumOnlineEVWSkipsOfflineDrivers(t *testing.T) {
	s := NewStore()
	s.Update("easee-online", DerEV, 3600, nil, nil)
	s.Update("easee-offline", DerEV, 5000, nil, nil)
	s.DriverHealthMut("easee-online").RecordSuccess()
	// Simulate the watchdog flipping easee-offline to offline after a
	// stale telemetry window — its last reading is still in the store
	// but shouldn't count.
	s.DriverHealthMut("easee-offline").SetOffline()
	if got := s.SumOnlineEVW(); got != 3600 {
		t.Errorf("want 3600 (only online), got %f", got)
	}
}

// One driver's power is read only while it is live: not when it is unknown,
// lacks that type or has gone offline, but still with a device fault.
func TestLivePowerNeedsALiveDriver(t *testing.T) {
	s := NewStore()
	s.Update("easee", DerEV, 3600, nil, nil)
	if _, _, ok := s.LivePower("nobody", DerEV); ok {
		t.Error("an unknown driver has no power")
	}
	s.DriverHealthMut("easee").RecordSuccess()
	if _, _, ok := s.LivePower("easee", DerPV); ok {
		t.Error("a charger has no pv power")
	}
	s.SetDriverDeviceFault("easee", true, "setpoint refused")
	if w, at, ok := s.LivePower("easee", DerEV); !ok || w != 3600 || at.IsZero() {
		t.Errorf("live = %v %v %v, want 3600", w, at, ok)
	}
	s.DriverHealthMut("easee").SetOffline()
	if _, _, ok := s.LivePower("easee", DerEV); ok {
		t.Error("an offline driver's cached reading was used")
	}
}

// Non-EV readings (meter, pv, battery) must never leak into the sum —
// otherwise swapping the type enum order would silently change behaviour.
func TestSumOnlineEVWIgnoresOtherDerTypes(t *testing.T) {
	s := NewStore()
	s.Update("meter", DerMeter, 2000, nil, nil)
	s.Update("pv-1", DerPV, -5000, nil, nil)
	s.Update("bat-1", DerBattery, 1000, nil, nil)
	s.DriverHealthMut("meter").RecordSuccess()
	s.DriverHealthMut("pv-1").RecordSuccess()
	s.DriverHealthMut("bat-1").RecordSuccess()
	if got := s.SumOnlineEVW(); got != 0 {
		t.Errorf("no EV readings, want 0, got %f", got)
	}
}

// Empty store → 0, no panic.
func TestSumOnlineEVWEmptyStore(t *testing.T) {
	if got := NewStore().SumOnlineEVW(); got != 0 {
		t.Errorf("want 0, got %f", got)
	}
}

// Regression: a Kalman residual decaying toward zero produces smoothed
// values like 1e-77 (subnormal). Without the sub-watt floor those leak
// into State.EVChargingW via control/dispatch.go's `evSum > 0` guard,
// then trip the BatteryCoversEV cap (dispatch.go:730) which inverts a
// planned discharge into a charge command, which trips applyPlanSignFloor
// and zeros every battery target — observed live as
// `ev_charging_w: 1.09e-77` blocking a peak-price discharge slot.
func TestSumOnlineEVWFloorsSubWattReadings(t *testing.T) {
	s := NewStore()
	s.Update("easee", DerEV, 1e-77, nil, nil)
	s.DriverHealthMut("easee").RecordSuccess()
	if got := s.SumOnlineEVW(); got != 0 {
		t.Errorf("subnormal EV reading must floor to 0, got %g", got)
	}
	// Negative trash (e.g. 1e-300 sign-flipped by another path) must
	// also clamp — any consumer's `> 0` guard is honest only when the
	// floor is symmetric.
	s.Update("easee", DerEV, -0.5, nil, nil)
	if got := s.SumOnlineEVW(); got != 0 {
		t.Errorf("sub-watt negative EV reading must floor to 0, got %g", got)
	}
	// Sanity: a real charger draw on a fresh store passes through (the
	// Kalman seeds itself from the first measurement, so first-update
	// equality is meaningful; subsequent updates are smoothed and not
	// useful as an exact assertion).
	s2 := NewStore()
	s2.Update("easee", DerEV, 3600, nil, nil)
	s2.DriverHealthMut("easee").RecordSuccess()
	if got := s2.SumOnlineEVW(); got != 3600 {
		t.Errorf("real EV reading must pass through, got %g", got)
	}
}

func TestV2XAcceptsSignedPowerAndVehicleSoC(t *testing.T) {
	s := NewStore()
	soc := 0.58
	s.Update("dc2", DerV2X, -4200, &soc, nil)
	r := s.Get("dc2", DerV2X)
	if r == nil || r.RawW != -4200 || r.SoC == nil || *r.SoC != 0.58 {
		t.Fatalf("v2x signed reading not stored as expected: %+v", r)
	}
	badSoC := 58.0
	s.Update("bad-dc2", DerV2X, 1000, &badSoC, nil)
	if r := s.Get("bad-dc2", DerV2X); r != nil {
		t.Fatalf("v2x percent SoC should be rejected, got %+v", r)
	}
}

func TestSumOnlineV2XWIsSignedAndSkipsOffline(t *testing.T) {
	s := NewStore()
	s.Update("charging", DerV2X, 3000, nil, nil)
	s.Update("discharging", DerV2X, -1200, nil, nil)
	s.Update("offline", DerV2X, 9000, nil, nil)
	s.DriverHealthMut("charging").RecordSuccess()
	s.DriverHealthMut("discharging").RecordSuccess()
	s.DriverHealthMut("offline").SetOffline()
	if got := s.SumOnlineV2XW(); got != 1800 {
		t.Fatalf("signed online V2X sum: got %f, want 1800", got)
	}
}

func TestOnlineLowerWNeedsALivePoll(t *testing.T) {
	s := NewStore()
	s.Update("charger", DerEV, 8000, nil, nil)
	s.DriverHealthMut("charger").RecordSuccess()
	s.Get("charger", DerEV).SmoothedW = 5000
	if w, ok := s.OnlineLowerW("charger", DerEV); !ok || w != 5000 {
		t.Fatalf("got %v %v, want the lower 5000 W", w, ok)
	}
	s.Get("charger", DerEV).RawW = 4000
	if w, ok := s.OnlineLowerW("charger", DerEV); !ok || w != 4000 {
		t.Fatalf("got %v %v, want the lower 4000 W", w, ok)
	}
	s.DriverHealthMut("charger").RecordError("timeout")
	if _, ok := s.OnlineLowerW("charger", DerEV); ok {
		t.Fatal("a reading held after a failed poll counted")
	}
	s.DriverHealthMut("charger").RecordSuccess()
	s.DriverHealthMut("charger").SetOffline()
	if _, ok := s.OnlineLowerW("charger", DerEV); ok {
		t.Fatal("an offline driver's reading counted")
	}
	if _, ok := s.OnlineLowerW("missing", DerEV); ok {
		t.Fatal("a missing reading counted")
	}
}

func TestSumOnlineHigherWSumsTheNamedTypes(t *testing.T) {
	s := NewStore()
	s.Update("battery", DerBattery, -3000, nil, nil)
	s.Update("pv", DerPV, -2000, nil, nil)
	s.Update("ev", DerEV, 7000, nil, nil)
	s.Update("offline", DerBattery, -9000, nil, nil)
	for _, d := range []string{"battery", "pv", "ev"} {
		s.DriverHealthMut(d).RecordSuccess()
	}
	s.DriverHealthMut("offline").SetOffline()
	s.Get("battery", DerBattery).SmoothedW = -1000
	s.Get("pv", DerPV).SmoothedW = -2500
	if got := s.SumOnlineHigherW(DerBattery, DerPV); got != -3000 {
		t.Fatalf("got %v, want -1000 W battery plus -2000 W PV", got)
	}
}

func TestWatchdogPerDriverOverride(t *testing.T) {
	s := NewStore()
	// Two drivers: one with the site-default tolerance, one with a
	// 5-minute override mimicking the Tesla driver.
	tesla := s.DriverHealthMut("tesla")
	tesla.RecordSuccess()
	pixii := s.DriverHealthMut("pixii")
	pixii.RecordSuccess()

	s.SetDriverWatchdogTimeout("tesla", 5*time.Minute)

	// Rewind both LastSuccess to 90 s ago (>60 s site default but
	// <5 min tesla override).
	t90 := time.Now().Add(-90 * time.Second)
	s.health["tesla"].LastSuccess = &t90
	s.health["pixii"].LastSuccess = &t90

	transitions := s.WatchdogScan(60 * time.Second)

	// Pixii should flip offline (uses site default), tesla stays online
	// (override is 5 min).
	flipped := map[string]bool{}
	for _, tr := range transitions {
		flipped[tr.Name] = !tr.Online
	}
	if !flipped["pixii"] {
		t.Errorf("pixii should be flagged stale under 60s site default, got transitions=%+v", transitions)
	}
	if flipped["tesla"] {
		t.Errorf("tesla should remain online under 5-min override at 90s stale; transitions=%+v", transitions)
	}

	// Now push tesla past its 5-min override.
	t6 := time.Now().Add(-6 * time.Minute)
	s.health["tesla"].LastSuccess = &t6
	transitions = s.WatchdogScan(60 * time.Second)
	flipped = map[string]bool{}
	for _, tr := range transitions {
		flipped[tr.Name] = !tr.Online
	}
	if !flipped["tesla"] {
		t.Errorf("tesla should flip stale at 6 min under 5-min override; transitions=%+v", transitions)
	}
}

func TestValidateReadingSiteConventionAndFractions(t *testing.T) {
	soc := 0.55
	if err := ValidateReading(DerPV, -1200, nil); err != nil {
		t.Fatalf("valid PV: %v", err)
	}
	if err := ValidateReading(DerPV, 50, nil); err == nil {
		t.Fatal("positive PV must be rejected")
	}
	if err := ValidateReading(DerEV, -10, nil); err == nil {
		t.Fatal("negative EV must be rejected")
	}
	if err := ValidateReading(DerEV, 4140, nil); err != nil {
		t.Fatalf("charging EV: %v", err)
	}
	if err := ValidateReading(DerBattery, 2000, &soc); err != nil {
		t.Fatalf("battery charge + fraction SoC: %v", err)
	}
	pct := 55.0
	if err := ValidateReading(DerBattery, 0, &pct); err == nil {
		t.Fatal("percent SoC must be rejected at the telemetry boundary")
	}
	neg := -0.01
	if err := ValidateReading(DerBattery, 0, &neg); err == nil {
		t.Fatal("negative SoC must be rejected")
	}
	over := 1.02
	if err := ValidateReading(DerBattery, 0, &over); err == nil {
		t.Fatal("SoC 1.02 must be rejected (not silently folded to 1%)")
	}
	nan := math.NaN()
	if err := ValidateReading(DerMeter, nan, nil); err == nil {
		t.Fatal("NaN power must be rejected")
	}
	if err := ValidateReading(DerBattery, 0, &nan); err == nil {
		t.Fatal("NaN SoC must be rejected")
	}
	inf := math.Inf(1)
	if err := ValidateReading(DerMeter, inf, nil); err == nil {
		t.Fatal("+Inf power must be rejected")
	}
}

// A driver that has just been added, at Core start, after an update or after a
// driver install, has not had time to emit. It was marked stale on the next
// tick and sent its default a second time; on the home box Easee lost its
// charging current 2-4 s after every restart (#1421).
func TestWatchdogGivesANewDriverItsTimeoutBeforeTheFirstReading(t *testing.T) {
	s := NewStore()
	s.EnsureDriverHealth("easee")
	if tr := s.WatchdogScan(60 * time.Second); len(tr) != 0 {
		t.Fatalf("a driver added just now went stale: %+v", tr)
	}
	if !s.DriverHealth("easee").IsOnline() {
		t.Fatal("a driver added just now is offline")
	}

	// A driver that never emits still goes stale once the timeout passes.
	s.health["easee"].StartedAt = time.Now().Add(-61 * time.Second)
	if tr := s.WatchdogScan(60 * time.Second); len(tr) != 1 || tr[0].Online {
		t.Fatalf("a silent driver past its timeout: %+v", tr)
	}

	// A restart removes the record; the replacement starts its own window.
	s.Remove("easee")
	s.EnsureDriverHealth("easee")
	if tr := s.WatchdogScan(60 * time.Second); len(tr) != 0 {
		t.Fatalf("a restarted driver went stale at once: %+v", tr)
	}
}

// The import ceiling's hour counts only readings from a meter that is still
// reporting. A watchdog-offline meter's last value is not a new reading.
func TestOnlineMeterWSkipsOfflineMeter(t *testing.T) {
	s := NewStore()
	if _, _, ok := s.OnlineMeterW("meter"); ok {
		t.Fatal("a meter with no reading reported one")
	}
	s.Update("meter", DerMeter, 7110, nil, nil)
	s.DriverHealthMut("meter").RecordSuccess()
	w, at, ok := s.OnlineMeterW("meter")
	if !ok || w != 7110 || at.IsZero() {
		t.Fatalf("online meter: %v %v %v, want 7110 W", w, at, ok)
	}
	s.DriverHealthMut("meter").SetOffline()
	if _, _, ok := s.OnlineMeterW("meter"); ok {
		t.Fatal("an offline meter's last reading was returned")
	}
}

// A battery's raw power, like the meter's, stops counting once its driver
// goes offline.
func TestOnlineRawWSkipsOfflineBattery(t *testing.T) {
	s := NewStore()
	s.Update("bat", DerBattery, -3000, nil, nil)
	s.DriverHealthMut("bat").RecordSuccess()
	if w, _, ok := s.OnlineRawW("bat", DerBattery); !ok || w != -3000 {
		t.Fatalf("online battery: %v %v, want -3000 W", w, ok)
	}
	if _, _, ok := s.OnlineRawW("bat", DerMeter); ok {
		t.Fatal("a battery driver reported a meter reading")
	}
	s.DriverHealthMut("bat").SetOffline()
	if _, _, ok := s.OnlineRawW("bat", DerBattery); ok {
		t.Fatal("an offline battery's last reading was returned")
	}
}

// The meter's sample comes with its phase data, and both stop once the
// meter goes offline.
func TestOnlineMeterSampleSkipsOfflineMeter(t *testing.T) {
	s := NewStore()
	data := json.RawMessage(`{"l1_a":2.4}`)
	s.Update("meter", DerMeter, 2667, nil, data)
	if _, _, _, ok := s.OnlineMeterSample("meter"); ok {
		t.Fatal("a meter with no health record was returned")
	}
	s.DriverHealthMut("meter").RecordSuccess()
	w, got, at, ok := s.OnlineMeterSample("meter")
	if !ok || w != 2667 || string(got) != string(data) || at.IsZero() {
		t.Fatalf("online meter: %v %s %v %v", w, got, at, ok)
	}
	s.DriverHealthMut("meter").SetOffline()
	if _, _, _, ok := s.OnlineMeterSample("meter"); ok {
		t.Fatal("an offline meter's last sample was returned")
	}
}

// Every reporting driver of one type, and none that went offline.
func TestOnlineRawWByTypeSkipsOfflineDrivers(t *testing.T) {
	s := NewStore()
	for name, w := range map[string]float64{"a": -3000, "b": 1500} {
		s.Update(name, DerBattery, w, nil, nil)
		s.DriverHealthMut(name).RecordSuccess()
	}
	s.Update("charger", DerEV, 4140, nil, nil)
	s.DriverHealthMut("charger").RecordSuccess()
	s.DriverHealthMut("b").SetOffline()
	got := s.OnlineRawWByType(DerBattery)
	if len(got) != 1 || got["a"] != -3000 {
		t.Fatalf("online batteries = %v, want only a at -3000 W", got)
	}
}

// A register that holds the largest float32 as "not available" is finite, so
// only its size tells it from a reading.
func TestImpossiblePowerNeverReachesSmoothing(t *testing.T) {
	const filler = math.MaxFloat32
	for _, tc := range []struct {
		der DerType
		w   float64
	}{{DerMeter, filler}, {DerMeter, -filler}, {DerPV, -filler}, {DerBattery, filler}, {DerEV, filler}, {DerMeter, math.MaxInt32}} {
		if ValidateReading(tc.der, tc.w, nil) == nil {
			t.Errorf("%s: %g W was accepted", tc.der, tc.w)
		}
	}
	s := NewStore()
	s.Update("m", DerMeter, 1200, nil, nil)
	s.Update("m", DerMeter, filler, nil, nil)
	if r := s.Get("m", DerMeter); r == nil || r.RawW != 1200 || r.SmoothedW != 1200 {
		t.Fatalf("reading after a filler value = %+v, want the 1200 W before it", r)
	}
}
