package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/srcfl/ftw/go/internal/config"
	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A one-phase car (a plug-in hybrid) on a three-phase charger, the field
// site's table and a plan for 4.8 kW, through a night. It takes the order's
// current per phase on L1. Once the meter shows that, the verdict says so
// and the car is never "not following" for doing what it can.
func TestOnePhaseCarThroughANight(t *testing.T) {
	st, f, meanW := chargeThroughANight(t, 1, loadpoint.CarBinding{})
	if st.CarPhases != 1 || f.Reason != "one_phase" || f.Severity != "info" || f.ChargingPhase != "L1" ||
		f.ChargingPhaseMaxW == nil || *f.ChargingPhaseMaxW != 3680 || f.ActualW == nil || *f.ActualW != 3680 {
		t.Fatalf("after a night: car phases %d, mean %.0f W, verdict %s/%s/%s on %q", st.CarPhases, meanW, f.Status, f.Reason, f.Severity, f.ChargingPhase)
	}
}

// A car that takes 7.4 kW on two phases, as its owner said. The meter never
// marks a two-phase car, so without that word it got two thirds of the
// planned 4.8 kW and read as "not following". With it the order makes up
// for the idle phase, and the page names no phase, since only the meter
// could. The car pauses 40 s at each new order, hence the mean.
func TestTwoPhaseCarThroughANight(t *testing.T) {
	st, f, meanW := chargeThroughANight(t, 2, loadpoint.CarBinding{ID: "car", MaxW: 7360, Phases: 2})
	if st.CarPhases != 2 || f.Status != "following" || f.ChargingPhase != "" || meanW < 4400 || meanW > 4900 ||
		f.RequestedW == nil || f.ActualW == nil || math.Abs(*f.RequestedW-*f.ActualW) > 100 {
		t.Fatalf("after a night: car phases %d, mean %.0f W, verdict %s/%s on %q, requested %v", st.CarPhases, meanW, f.Status, f.Reason, f.ChargingPhase, f.RequestedW)
	}
}

// chargeThroughANight runs a car that draws on the first phases phases for
// eight hours and returns its session, the last verdict that waits for
// nothing, and its mean power after the first hour.
func chargeThroughANight(t *testing.T, phases int, car loadpoint.CarBinding) (st loadpoint.State, last ControlFeedback, meanW float64) {
	synctest.Test(t, func(t *testing.T) {
		tel := telemetry.NewStore()
		tel.DriverHealthMut("easee")
		mgr := loadpoint.NewManager()
		steps := []float64{0, 1600, 1900, 2100, 2400, 2600, 2800, 3100, 3300, 3500, 3800,
			4800, 5500, 6200, 6900, 7600, 8300, 9000, 9700, 10400, 11100}
		mgr.Load([]loadpoint.Config{{ID: "garage", DriverName: "easee", MinChargeW: 1600, MaxChargeW: 11100, PhaseMode: "auto", AllowedStepsW: steps}})
		mgr.SetSchedule("garage", loadpoint.Schedule{SoC: .8})
		var orderW float64
		var orderAt time.Time
		drawW := func() float64 {
			if orderW <= 0 || time.Since(orderAt) < 40*time.Second {
				return 0
			}
			return math.Min(math.Floor(orderW/690+.5), 16) * 230 * float64(phases)
		}
		plan := func(now time.Time) (loadpoint.Directive, bool) {
			slot := now.Truncate(15 * time.Minute)
			return loadpoint.Directive{SlotStart: slot, SlotEnd: slot.Add(15 * time.Minute), LoadpointEnergyWh: map[string]float64{"garage": 4800.0 / 4}}, true
		}
		sample := func(string) (loadpoint.EVSample, bool) {
			return loadpoint.EVSample{Connected: true, RequestActive: true, PowerW: drawW(), PowerAt: time.Now()}, true
		}
		send := func(_ context.Context, driver string, payload []byte) error {
			c := tel.BeginCommand(driver, payload, time.Now())
			tel.CompleteCommand(c, "accepted")
			var cmd struct {
				PowerW float64 `json:"power_w"`
			}
			if err := json.Unmarshal(payload, &cmd); err != nil {
				return err
			}
			if cmd.PowerW != orderW {
				orderW, orderAt = cmd.PowerW, time.Now()
			}
			return nil
		}
		ctrl := loadpoint.NewController(mgr, plan, sample, send)
		ctrl.SetSiteFuse(loadpoint.SiteFuse{MaxAmps: 20, Voltage: 230, PhaseCnt: 3})
		ctrl.SetSitePhases(func() (loadpoint.SitePhases, bool) {
			a := [3]float64{1.6, 1.7, 2.3}
			for i := range phases {
				a[i] += drawW() / 230 / float64(phases)
			}
			return loadpoint.SitePhases{A: a, At: time.Now()}, true
		})
		srv := New(&Deps{Tel: tel, Loadpoints: mgr, Cfg: &config.Config{Fuse: config.Fuse{MaxAmps: 20, Voltage: 230, Phases: 3}}, CfgMu: &sync.RWMutex{}})
		changedAt := time.Now()
		drew := -1.0
		const ticks, settled = 8 * 3600 / 5, 3600 / 5
		for i := range ticks {
			ctrl.Tick(context.Background(), time.Now())
			mgr.SetCarBinding("garage", car)
			if w := drawW(); w != drew {
				drew, changedAt = w, time.Now()
			}
			tel.Update("easee", telemetry.DerEV, drawW(), nil, []byte(fmt.Sprintf(
				`{"connected":true,"control_power_observed_at":%q,"control_power_confirmed":true,"power_max_age_s":180}`,
				changedAt.Format(time.RFC3339Nano))))
			time.Sleep(5 * time.Second)
			f := srv.controlFeedback(time.Now())[0]
			if f.Status != "waiting" {
				last = f
			}
			if i >= settled {
				meanW += drawW() / (ticks - settled)
			}
			if f.Status == "not_following" {
				t.Fatalf("at %v a car on %d phases drawing %.0f W of a %.0f W order reads %s/%s", time.Since(changedAt), phases, drawW(), orderW, f.Status, f.Reason)
			}
		}
		st, _ = mgr.State("garage")
	})
	return st, last, meanW
}

// Charge now at full power on a 32 A charger, with a car that takes 16 A on
// two phases, as its owner said. The order is the car's 16 A, and neither the
// car nor the charger is judged by the 32 A it cannot use.
func TestChargeNowWithATwoPhaseCarFollows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tel := telemetry.NewStore()
		tel.DriverHealthMut("ctek")
		mgr := loadpoint.NewManager()
		mgr.Load([]loadpoint.Config{{ID: "garage", DriverName: "ctek", MinChargeW: 4140, MaxChargeW: 22080, PhaseMode: "3p"}})
		var orderW float64
		offerA := func() float64 { return math.Floor(orderW/690 + .5) }
		drawW := func() float64 { return math.Min(offerA(), 16) * 230 * 2 }
		sample := func(string) (loadpoint.EVSample, bool) {
			return loadpoint.EVSample{Connected: true, RequestActive: true, PowerW: drawW(), PowerAt: time.Now()}, true
		}
		send := func(_ context.Context, driver string, payload []byte) error {
			c := tel.BeginCommand(driver, payload, time.Now())
			tel.CompleteCommand(c, "accepted")
			var cmd struct {
				PowerW float64 `json:"power_w"`
			}
			if err := json.Unmarshal(payload, &cmd); err != nil {
				return err
			}
			orderW = cmd.PowerW
			return nil
		}
		noPlan := func(time.Time) (loadpoint.Directive, bool) { return loadpoint.Directive{}, false }
		ctrl := loadpoint.NewController(mgr, noPlan, sample, send)
		ctrl.SetSiteFuse(loadpoint.SiteFuse{MaxAmps: 35, Voltage: 230, PhaseCnt: 3})
		srv := New(&Deps{Tel: tel, Loadpoints: mgr, LoadpointCtrl: ctrl, Cfg: &config.Config{Fuse: config.Fuse{MaxAmps: 35, Voltage: 230, Phases: 3}}, CfgMu: &sync.RWMutex{}})
		ctrl.SetManualHold("garage", loadpoint.ManualHold{PowerW: 22080, Persistent: true})
		var f ControlFeedback
		for range 20 * 60 / 5 {
			ctrl.Tick(context.Background(), time.Now())
			mgr.SetCarBinding("garage", loadpoint.CarBinding{ID: "car", MaxW: 7360, Phases: 2})
			tel.Update("ctek", telemetry.DerEV, drawW(), nil, []byte(fmt.Sprintf(`{"connected":true,"max_a":%v}`, offerA())))
			time.Sleep(5 * time.Second)
			if f = srv.controlFeedback(time.Now())[0]; f.Severity != "info" {
				t.Fatalf("a %.0f W order the car takes %.0f W of reads %s/%s", orderW, drawW(), f.Status, f.Reason)
			}
		}
		if orderW != 11040 || f.Mode != "manual" || f.Status != "following" || f.RequestedA == nil || *f.RequestedA != 16 ||
			f.RequestedW == nil || *f.RequestedW != 7360 {
			t.Fatalf("order %.0f W, verdict %s %s/%s, requested %v W", orderW, f.Mode, f.Status, f.Reason, f.RequestedW)
		}
	})
}
