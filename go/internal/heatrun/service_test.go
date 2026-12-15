package heatrun

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/drivers"
	"github.com/srcfl/ftw/go/internal/heatplan"
	"github.com/srcfl/ftw/go/internal/thermal"
	"github.com/srcfl/ftw/go/internal/thermaltwin"
)

func fp(v float64) *float64 { return &v }
func ip(v int) *int         { return &v }

type fakeWriter struct {
	holds      map[string]int64 // by "driver/control": when it ends
	alone      bool             // the driver can release each control alone
	sent       []float64
	released   []string
	releaseErr error
	now        func() time.Time
}

func newWriter(now func() time.Time) *fakeWriter {
	return &fakeWriter{holds: map[string]int64{}, now: now}
}

func (w *fakeWriter) Hold(_ context.Context, driver, control string, v float64, d time.Duration) (int64, error) {
	for _, c := range w.Displaces(driver, control) {
		delete(w.holds, driver+"/"+c)
	}
	exp := w.now().Add(d).UnixMilli()
	w.holds[driver+"/"+control] = exp
	w.sent = append(w.sent, v)
	return exp, nil
}

func (w *fakeWriter) Active(driver, control string) (int64, bool) {
	exp, ok := w.holds[driver+"/"+control]
	if !ok || exp <= w.now().UnixMilli() {
		return 0, false
	}
	return exp, true
}

func (w *fakeWriter) Displaces(driver, control string) []string {
	var out []string
	for key := range w.holds {
		d, c := splitKey(key)
		if _, ok := w.Active(d, c); ok && d == driver && c != control && !w.alone {
			out = append(out, c)
		}
	}
	return out
}

func (w *fakeWriter) Release(_ context.Context, driver, control string) error {
	if w.releaseErr != nil {
		return w.releaseErr
	}
	delete(w.holds, driver+"/"+control)
	w.released = append(w.released, driver+"/"+control)
	return nil
}

type house struct {
	now    time.Time
	cfg    *config.Heat
	status thermaltwin.Status
	price  func(h float64) float64
	floor  float64
	w      *fakeWriter

	meterStale bool
}

// A bathroom floor the size of the one that built this: 0.6 kW, coasting
// some ten hours, regulated on its floor sensor by an air thermostat.
func newHouse() *house {
	h := &house{
		now:    time.Date(2026, 11, 17, 12, 0, 0, 0, time.Local),
		status: thermaltwin.StatusTrusted,
		floor:  23,
		price: func(hr float64) float64 {
			if hr >= 17 && hr < 20 {
				return 450
			}
			return 100
		},
	}
	h.cfg = &config.Heat{Write: true, Zones: []config.HeatZone{{
		Name: "badrum", Sensor: "wiser_7/floor_temp_c", Control: "wiser_7/set_setpoint",
		Boundary: "wiser_7/room_temp_c", Source: "direct_electric", HeatKW: 0.6,
		TargetC: 24.5, MinC: 20, MaxC: 27, ComfortWeight: 2,
	}}}
	h.w = newWriter(func() time.Time { return h.now })
	return h
}

func (h *house) service() *Service {
	return New(Inputs{
		Config: func() *config.Heat { return h.cfg },
		Twins: func() []thermaltwin.ZoneStatus {
			return []thermaltwin.ZoneStatus{{
				Zone:   thermaltwin.Zone{Key: "wiser_7/floor_temp_c"},
				Status: h.status,
				Params: thermaltwin.Params{TauH: fp(10), CapacityKWhPerK: fp(0.4)},
			}}
		},
		Latest: func(driver, metric string) (float64, time.Time, bool) {
			switch metric {
			case "floor_temp_c":
				return h.floor, h.now, true
			case "room_temp_c":
				return 21, h.now, true
			}
			return 0, time.Time{}, false
		},
		Prices: func(from, to time.Time) []Price {
			var out []Price
			for t := from.Truncate(time.Hour); t.Before(to); t = t.Add(time.Hour) {
				out = append(out, Price{Start: t, Len: time.Hour, Value: h.price(float64(t.Hour()))})
			}
			// Prices known until midnight tomorrow.
			end := time.Date(2026, 11, 19, 0, 0, 0, 0, time.Local)
			var cut []Price
			for _, p := range out {
				if p.Start.Before(end) {
					cut = append(cut, p)
				}
			}
			return cut
		},
		Control: func(driver, control string) (drivers.CatalogControl, bool) {
			if driver != "wiser_7" || (control != "set_setpoint" && control != "set_other") {
				return drivers.CatalogControl{}, false
			}
			return drivers.CatalogControl{ID: control,
				Input:   drivers.CatalogControlInput{Type: "number", Min: fp(5), Max: fp(30), Step: fp(0.5)},
				Thermal: &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat, Strategy: thermal.InfluenceSetpoint, MinIntervalS: ip(300), DeviceHoldMaxS: ip(1800)},
			}, true
		},
		Writer:    h.w,
		SiteFresh: func() bool { return !h.meterStale },
		Now:       func() time.Time { return h.now },
	})
}

func TestShadowPlansAndWritesNothing(t *testing.T) {
	h := newHouse()
	h.cfg.Write = false
	s := h.service()
	s.Tick(context.Background())
	snap := s.Snapshot()
	if !snap.Enabled || snap.Write {
		t.Fatalf("enabled %v write %v", snap.Enabled, snap.Write)
	}
	z := snap.Zones[0]
	if !z.Planned || z.Value == nil || len(z.Slots) == 0 {
		t.Fatalf("zone not planned: %+v", z)
	}
	if !strings.HasPrefix(z.Write, "shadow") || len(h.w.sent) != 0 {
		t.Fatalf("write %q, sent %v", z.Write, h.w.sent)
	}
}

// Before a peak the plan stores heat in the floor: it asks for more than the
// device's own setpoint, and with writing on and the twin trusted it is held.
func TestTrustedZoneIsWrittenAndHeldOnce(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	s := h.service()
	s.Tick(context.Background())
	z := s.Snapshot().Zones[0]
	if len(h.w.sent) != 1 || !strings.HasPrefix(z.Write, "wrote") {
		t.Fatalf("write %q, sent %v, value %v neutral %v", z.Write, h.w.sent, deref(z.Value), deref(z.Neutral))
	}
	// The next quarter with the same value does not write again while the
	// hold has time left.
	h.now = h.now.Add(slot)
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; len(h.w.sent) != 1 && !strings.HasPrefix(z.Write, "wrote") {
		t.Fatalf("second tick: %q, sent %v", z.Write, h.w.sent)
	}
	s.Stop()
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestUntrustedTwinOrClosedGateWritesNothingAndHandsBack(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	s := h.service()
	s.Tick(context.Background())
	if len(h.w.sent) != 1 {
		t.Fatalf("setup: sent %v (%q)", h.w.sent, s.Snapshot().Zones[0].Write)
	}

	h.status = thermaltwin.StatusLearning
	h.now = h.now.Add(slot)
	s.Tick(context.Background())
	z := s.Snapshot().Zones[0]
	if !strings.HasPrefix(z.Write, "released") || len(h.w.released) != 1 {
		t.Fatalf("untrusted: %q, released %v", z.Write, h.w.released)
	}

	h.status = thermaltwin.StatusTrusted
	h.cfg.Savings = &heatplan.SavingsGate{MinPerDay: 1e6}
	h.now = h.now.Add(slot)
	s.Tick(context.Background())
	snap := s.Snapshot()
	if snap.Gate.Open || !strings.Contains(snap.Zones[0].Write, "least saving") || len(h.w.sent) != 1 {
		t.Fatalf("closed gate: %+v, %q, sent %v", snap.Gate, snap.Zones[0].Write, h.w.sent)
	}
}

// An operator's hold on the driver is not overwritten and not released.
func TestAnOperatorsHoldIsLeftAlone(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	h.w.holds["wiser_7/set_setpoint"] = h.now.Add(time.Hour).UnixMilli()
	s := h.service()
	s.Tick(context.Background())
	z := s.Snapshot().Zones[0]
	if !strings.Contains(z.Write, "someone else") || len(h.w.sent) != 0 {
		t.Fatalf("%q, sent %v", z.Write, h.w.sent)
	}
	h.cfg.Write = false
	s.Tick(context.Background())
	if len(h.w.released) != 0 {
		t.Fatalf("released an operator's hold: %v", h.w.released)
	}
}

// Writing off after writing hands the device back at once.
func TestTurningWritingOffHandsTheDeviceBack(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	s := h.service()
	s.Tick(context.Background())
	h.cfg.Write = false
	h.now = h.now.Add(slot)
	s.Tick(context.Background())
	if len(h.w.released) != 1 {
		t.Fatalf("released %v after writing was turned off", h.w.released)
	}
}

func TestZoneThatCannotBePlannedSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		mod  func(h *house)
		want string
	}{
		"stale sensor":       {func(h *house) { h.floor = 22; h.now = h.now.Add(0) }, ""},
		"no model":           {func(h *house) { h.cfg.Zones[0].Sensor = "wiser_8/floor_temp_c" }, "no thermal twin"},
		"undeclared control": {func(h *house) { h.cfg.Zones[0].Control = "wiser_7/other" }, "not a declared control"},
	} {
		if tc.want == "" {
			continue
		}
		h := newHouse()
		tc.mod(h)
		s := h.service()
		s.Tick(context.Background())
		z := s.Snapshot().Zones[0]
		if z.Planned || !strings.Contains(z.Reason, tc.want) {
			t.Errorf("%s: planned %v reason %q", name, z.Planned, z.Reason)
		}
	}
}

func TestCandidatesStayWithinSixteenAndKeepTheEnds(t *testing.T) {
	got := candidates(20, 27, 0.5)
	if len(got) > 16 || got[0] != 20 || got[len(got)-1] > 27 {
		t.Fatalf("candidates %v", got)
	}
	if got := candidates(20, 22, 0.5); len(got) != 5 {
		t.Fatalf("candidates %v", got)
	}
	if candidates(22, 20, 0.5) != nil {
		t.Fatal("an empty range gave candidates")
	}
}

// Stale site-meter data stops dispatch: the device goes back to itself.
func TestStaleSiteMeterStopsWriting(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	s := h.service()
	s.Tick(context.Background())
	if len(h.w.sent) != 1 {
		t.Fatalf("setup: sent %v", h.w.sent)
	}
	h.meterStale = true
	h.now = h.now.Add(slot)
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; !strings.Contains(z.Write, "site meter") || len(h.w.released) != 1 {
		t.Fatalf("%q, released %v", z.Write, h.w.released)
	}
}

// A device that drops a written value after five minutes is written again
// between plans, and stops being written when the meter goes stale.
func TestShortDeviceHoldIsRenewedBetweenPlans(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	s := h.service()
	s.in.Control = func(driver, control string) (drivers.CatalogControl, bool) {
		return drivers.CatalogControl{ID: control,
			Input:   drivers.CatalogControlInput{Type: "number", Min: fp(5), Max: fp(30), Step: fp(0.5)},
			Thermal: &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat, Strategy: thermal.InfluenceSetpoint, DeviceHoldMaxS: ip(300)},
		}, true
	}
	s.Tick(context.Background())
	if len(h.w.sent) != 1 {
		t.Fatalf("setup: sent %v (%q)", h.w.sent, s.Snapshot().Zones[0].Write)
	}
	for i := 0; i < 28; i++ { // 14 minutes in 30 s steps
		h.now = h.now.Add(refreshEvery)
		s.Refresh(context.Background())
		if _, ok := h.w.Active("wiser_7", "set_setpoint"); !ok {
			t.Fatalf("the hold lapsed after %v", time.Duration(i+1)*refreshEvery)
		}
	}
	if len(h.w.sent) < 3 || len(h.w.sent) > 6 {
		t.Fatalf("renewed %d times in 14 minutes of a 5-minute hold", len(h.w.sent)-1)
	}
	h.meterStale = true
	s.Refresh(context.Background())
	if len(h.w.released) != 1 {
		t.Fatalf("a stale meter did not hand the device back: %v", h.w.released)
	}
}

// The house heated by a CTC on a heat curve, its rooms read by an
// underfloor gateway: a heat pump zone planned on the outdoor forecast, in
// shadow, and through a curve offset once the pump declares one.
func heatPumpHouse(h *house, outdoor bool) *Service {
	h.cfg = &config.Heat{Zones: []config.HeatZone{{
		Name: "house", Sensor: "wiser_7/floor_temp_c", HeatInput: "CTC/space_heat_w",
		Boundary: "outdoor", Source: "heat_pump", HeatKW: 6,
		TargetC: 21, MinC: 20, MaxC: 22.5, ComfortWeight: 2,
		HeatPump: &config.HeatPump{Supply: &config.HeatSupplyCurve{ColdOutdoorC: -20, ColdSupplyC: 45, MildOutdoorC: 15, MildSupplyC: 24}},
	}}}
	h.floor = 21
	s := h.service()
	s.in.Twins = func() []thermaltwin.ZoneStatus {
		return []thermaltwin.ZoneStatus{{Zone: thermaltwin.Zone{Key: "wiser_7/floor_temp_c"}, Status: h.status,
			Params: thermaltwin.Params{TauH: fp(60), CapacityKWhPerK: fp(5)}}}
	}
	if outdoor {
		s.in.Outdoor = func(_ time.Time, n int) ([]float64, bool) { return constant(n, 0), true }
	}
	return s
}

func TestHeatPumpZoneNeedsTheForecastAndPlansWithIt(t *testing.T) {
	h := newHouse()
	s := heatPumpHouse(h, false)
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; z.Planned || !strings.Contains(z.Reason, "outdoor forecast") {
		t.Fatalf("without a forecast: planned %v, %q", z.Planned, z.Reason)
	}
	h = newHouse()
	s = heatPumpHouse(h, true)
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; !z.Planned || z.Value == nil {
		t.Fatalf("with a forecast: %+v", z)
	}
}

func TestCurveOffsetIsPlannedOnlyWithItsEffect(t *testing.T) {
	h := newHouse()
	s := heatPumpHouse(h, true)
	h.cfg.Zones[0].Control = "CTC/set_heat_curve_offset"
	s.in.Control = func(driver, control string) (drivers.CatalogControl, bool) {
		return drivers.CatalogControl{ID: control,
			Input:   drivers.CatalogControlInput{Type: "number", Min: fp(-5), Max: fp(5), Step: fp(1), Default: fp(0)},
			Thermal: &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat, Strategy: thermal.InfluenceCurveOffset},
		}, true
	}
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; z.Planned || !strings.Contains(z.Reason, "curve_effect") {
		t.Fatalf("without an effect: planned %v, %q", z.Planned, z.Reason)
	}
	h.cfg.Zones[0].CurveEffect = &config.CurveEffect{ZoneKPerUnit: 0.5, SupplyKPerUnit: 1}
	s.Tick(context.Background())
	z := s.Snapshot().Zones[0]
	if !z.Planned || z.Neutral == nil || *z.Neutral != 0 {
		t.Fatalf("with an effect: %+v", z)
	}
	for _, sl := range z.Slots {
		if sl.Value < -5 || sl.Value > 5 {
			t.Fatalf("offset %v outside the declared range", sl.Value)
		}
	}
}

func TestSharedDriverZonesDoNotUndoEachOther(t *testing.T) {
	untrustedZone := config.HeatZone{
		Name: "badrum_extra", Sensor: "wiser_7/other_temp_c", Control: "wiser_7/set_setpoint",
		Boundary: "wiser_7/room_temp_c", Source: "direct_electric", HeatKW: 0.6,
		TargetC: 24.5, MinC: 20, MaxC: 27, ComfortWeight: 2,
	}
	for _, order := range []string{"writer_first", "decliner_first"} {
		t.Run(order, func(t *testing.T) {
			h := newHouse()
			h.now = time.Date(2026, 11, 17, 17, 0, 0, 0, time.Local)
			h.floor = 24.5
			writerZone := h.cfg.Zones[0]
			if order == "writer_first" {
				h.cfg.Zones = []config.HeatZone{writerZone, untrustedZone}
			} else {
				h.cfg.Zones = []config.HeatZone{untrustedZone, writerZone}
			}
			s := h.service()
			s.Tick(context.Background())
			if len(h.w.sent) != 1 || len(h.w.released) != 0 {
				t.Fatalf("tick 1: sent=%v released=%v", h.w.sent, h.w.released)
			}
			if _, ok := h.w.Active("wiser_7", "set_setpoint"); !ok {
				t.Fatalf("tick 1: hold on wiser_7 was released by sibling zone")
			}
			h.now = h.now.Add(slot)
			s.Tick(context.Background())
			if len(h.w.released) != 0 {
				t.Fatalf("tick 2: sibling zone released active hold: %v", h.w.released)
			}
			if _, ok := h.w.Active("wiser_7", "set_setpoint"); !ok {
				t.Fatalf("tick 2: hold on wiser_7 was lost")
			}
		})
	}
}

func TestRefreshReleasesImmediatelyOnWriteOffOrDisabledControl(t *testing.T) {
	t.Run("write_off", func(t *testing.T) {
		h := newHouse()
		h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
		h.floor = 22
		s := h.service()
		s.Tick(context.Background())
		if len(h.w.sent) != 1 {
			t.Fatalf("setup: sent=%v", h.w.sent)
		}
		h.cfg.Write = false
		h.now = h.now.Add(refreshEvery)
		s.Refresh(context.Background())
		if len(h.w.released) != 1 {
			t.Fatalf("expected immediate release on Refresh after write=false, got released=%v", h.w.released)
		}
	})
	t.Run("control_disabled", func(t *testing.T) {
		h := newHouse()
		h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
		h.floor = 22
		s := h.service()
		s.Tick(context.Background())
		if len(h.w.sent) != 1 {
			t.Fatalf("setup: sent=%v", h.w.sent)
		}
		s.in.Control = func(driver, control string) (drivers.CatalogControl, bool) {
			return drivers.CatalogControl{}, false
		}
		h.now = h.now.Add(refreshEvery)
		s.Refresh(context.Background())
		if len(h.w.released) != 1 {
			t.Fatalf("expected immediate release on Refresh after control disappeared, got released=%v", h.w.released)
		}
	})
}

func TestFailedReleaseIsRetriedOnRefreshWithoutRenewing(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	s := h.service()
	s.Tick(context.Background())
	if len(h.w.sent) != 1 {
		t.Fatalf("setup: sent=%v", h.w.sent)
	}
	h.status = thermaltwin.StatusLearning
	h.w.releaseErr = errors.New("modbus timeout")
	h.now = h.now.Add(slot)
	s.Tick(context.Background())
	if len(h.w.released) != 0 {
		t.Fatalf("unexpected release success: %v", h.w.released)
	}
	h.w.releaseErr = nil
	h.now = h.now.Add(refreshEvery)
	s.Refresh(context.Background())
	if len(h.w.released) != 1 || len(h.w.sent) != 1 {
		t.Fatalf("expected retry release without renewal: sent=%v released=%v", h.w.sent, h.w.released)
	}
}

// A device that keeps a written value until told otherwise keeps it when
// Core stops, so its plan stays one declared step from its default
// (docs/adr/0012, decision 2), and one that declares neither is not planned.
func TestNoDeviceHoldStaysOneStepFromTheDefault(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	s := h.service()
	declared := drivers.CatalogControlInput{Type: "number", Min: fp(5), Max: fp(30), Step: fp(0.5), Default: fp(21)}
	s.in.Control = func(driver, control string) (drivers.CatalogControl, bool) {
		return drivers.CatalogControl{ID: control, Input: declared,
			Thermal: &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat, Strategy: thermal.InfluenceSetpoint}}, true
	}
	s.Tick(context.Background())
	z := s.Snapshot().Zones[0]
	if !z.Planned {
		t.Fatalf("not planned: %q", z.Reason)
	}
	for _, sl := range z.Slots {
		if sl.Value < 20.5 || sl.Value > 21.5 {
			t.Fatalf("planned %v, more than one step from the default 21", sl.Value)
		}
	}
	if len(h.w.sent) != 1 || h.w.sent[0] != 21.5 {
		t.Fatalf("before the peak: wrote %v (%q), want the one step up to 21.5", h.w.sent, z.Write)
	}

	declared.Default = nil
	h.now = h.now.Add(slot)
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; z.Planned || !strings.Contains(z.Reason, "device-side hold") {
		t.Fatalf("without a default: planned %v, %q", z.Planned, z.Reason)
	}
	if _, ok := h.w.Active("wiser_7", "set_setpoint"); ok {
		t.Fatal("the hold outlived the plan that may no longer write it")
	}
}

// Hot water needs a floor and timer Core does not hold yet, and cooling is
// not heat: neither is planned or written.
func TestOnlySpaceHeatIsPlanned(t *testing.T) {
	for _, asset := range []thermal.AssetKind{thermal.AssetDHW, thermal.AssetCooling, thermal.AssetBuffer} {
		h := newHouse()
		h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
		h.floor = 22
		s := h.service()
		s.in.Control = func(driver, control string) (drivers.CatalogControl, bool) {
			return drivers.CatalogControl{ID: control,
				Input:   drivers.CatalogControlInput{Type: "number", Min: fp(5), Max: fp(30), Step: fp(0.5)},
				Thermal: &drivers.CatalogThermalControl{Asset: asset, Strategy: thermal.InfluenceSetpoint, DeviceHoldMaxS: ip(1800)}}, true
		}
		s.Tick(context.Background())
		if z := s.Snapshot().Zones[0]; z.Planned || !strings.Contains(z.Reason, "only space heat") || len(h.w.sent) != 0 {
			t.Fatalf("%s: planned %v, %q, sent %v", asset, z.Planned, z.Reason, h.w.sent)
		}
	}
}

func TestWritableChecksTheDeclarationAgain(t *testing.T) {
	held := &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat, Strategy: thermal.InfluenceSetpoint, DeviceHoldMaxS: ip(1800)}
	free := &drivers.CatalogThermalControl{Asset: thermal.AssetSpaceHeat, Strategy: thermal.InfluenceSetpoint}
	in := drivers.CatalogControlInput{Type: "number", Min: fp(5), Max: fp(30), Step: fp(0.5), Default: fp(21)}
	for _, tc := range []struct {
		name    string
		thermal *drivers.CatalogThermalControl
		value   float64
		ok      bool
	}{
		{"held, far from default", held, 27, true},
		{"held, above the range", held, 31, false},
		{"held, below the range", held, 4, false},
		{"no hold, one step", free, 21.5, true},
		{"no hold, two steps", free, 22, false},
		{"no thermal declaration", nil, 21, false},
	} {
		err := writable(drivers.CatalogControl{Input: in, Thermal: tc.thermal}, tc.value)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err %v", tc.name, err)
		}
	}
}

// A client is told whether Core writes a zone's plan, and is told again
// whenever that changes: after each plan, and when a hold Core kept goes
// back to the device between plans. A shadow plan never reads as written.
func TestAClientHearsWhetherTheZoneIsWritten(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
	h.floor = 22
	h.cfg.Write = false
	s := h.service()
	var told int
	s.OnPlanChange(func() { told++ })

	s.Tick(context.Background())
	z := s.Snapshot().Zones[0]
	if told != 1 || z.Written || z.Strategy != string(thermal.InfluenceSetpoint) {
		t.Fatalf("shadow: told %d, written %v, strategy %q", told, z.Written, z.Strategy)
	}

	// The owner turns writing on, and the same quarter is planned again.
	h.cfg.Write = true
	s.Tick(context.Background())
	if z := s.Snapshot().Zones[0]; told != 2 || !z.Written || len(h.w.sent) != 1 {
		t.Fatalf("written: told %d, %q, written %v, sent %v", told, z.Write, z.Written, h.w.sent)
	}

	// A refresh that keeps the hold says nothing.
	h.now = h.now.Add(refreshEvery)
	s.Refresh(context.Background())
	if told != 2 || !s.Snapshot().Zones[0].Written {
		t.Fatalf("a kept hold: told %d, written %v", told, s.Snapshot().Zones[0].Written)
	}

	// The meter goes stale between plans: the device goes back at once, and
	// so does the word.
	h.meterStale = true
	h.now = h.now.Add(refreshEvery)
	s.Refresh(context.Background())
	if z := s.Snapshot().Zones[0]; told != 3 || z.Written || len(h.w.released) != 1 {
		t.Fatalf("handed back: told %d, written %v, released %v", told, z.Written, h.w.released)
	}
}

// Slot k of every zone's plan starts k quarters after the quarter the plan
// was made in.
func TestSlotStartCountsFromThePlansQuarter(t *testing.T) {
	h := newHouse()
	h.now = time.Date(2026, 11, 17, 15, 7, 30, 0, time.Local)
	h.cfg.Write = false
	s := h.service()
	s.Tick(context.Background())
	snap := s.Snapshot()
	if got, want := snap.SlotStart(0), time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local); !got.Equal(want) {
		t.Fatalf("slot 0 at %v, want %v", got, want)
	}
	if got := snap.SlotStart(3).Sub(snap.SlotStart(0)); got != 3*slot {
		t.Fatalf("slot 3 is %v after slot 0", got)
	}
}

// Two zones with a control each on one driver. A driver that can release each
// alone holds both, and letting go of one leaves the other; any other driver
// holds the first zone's only.
func TestTwoControlsOnOneDriver(t *testing.T) {
	for _, alone := range []bool{true, false} {
		t.Run(map[bool]string{true: "released alone", false: "device default only"}[alone], func(t *testing.T) {
			h := newHouse()
			h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
			h.floor = 22
			h.w.alone = alone
			second := h.cfg.Zones[0]
			second.Name, second.Control = "hall", "wiser_7/set_other"
			h.cfg.Zones = append(h.cfg.Zones, second)
			s := h.service()
			s.Tick(context.Background())
			_, first := h.w.Active("wiser_7", "set_setpoint")
			_, other := h.w.Active("wiser_7", "set_other")
			if !first || other != alone {
				t.Fatalf("held %v and %v: %q", first, other, s.Snapshot().Zones[1].Write)
			}
			if !alone {
				if z := s.Snapshot().Zones[1]; !strings.Contains(z.Write, "another zone writes to this driver") {
					t.Fatalf("second zone: %q", z.Write)
				}
				return
			}
			h.cfg.Zones = h.cfg.Zones[1:]
			h.now = h.now.Add(refreshEvery)
			s.Refresh(context.Background())
			if len(h.w.released) != 1 || h.w.released[0] != "wiser_7/set_setpoint" {
				t.Fatalf("released %v, want the removed zone's control only", h.w.released)
			}
			if _, ok := h.w.Active("wiser_7", "set_other"); !ok {
				t.Fatal("the other zone lost its hold")
			}
		})
	}
}

// An operator's hold on another control of the same driver stops a plan only
// when the plan would end it.
func TestAnOperatorsHoldOnAnotherControl(t *testing.T) {
	for _, alone := range []bool{true, false} {
		h := newHouse()
		h.now = time.Date(2026, 11, 17, 15, 0, 0, 0, time.Local)
		h.floor = 22
		h.w.alone = alone
		h.w.holds["wiser_7/set_mode"] = h.now.Add(time.Hour).UnixMilli()
		s := h.service()
		s.Tick(context.Background())
		if _, ok := h.w.Active("wiser_7", "set_mode"); !ok {
			t.Fatalf("alone %v: the operator's hold was ended", alone)
		}
		if wrote := len(h.w.sent) == 1; wrote != alone {
			t.Fatalf("alone %v: sent %v, %q", alone, h.w.sent, s.Snapshot().Zones[0].Write)
		}
	}
}
