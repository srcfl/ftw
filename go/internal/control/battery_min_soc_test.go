package control

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

// The inverter's on-grid minimum is the discharge floor when its driver
// reports it, whatever the config says; with none reported the config's floor
// holds as before. The fixtures use unrelated levels so no value passes
// because it is one the code knows.

func importCeilingSiteWithFloor(soc, configFloor float64, device *float64) (*State, func([]DispatchTarget) []DispatchTarget) {
	store, st, caps := setupPerPhaseSite(3, 230, 8000, 11.6, 11.6, 11.6, soc, 10000)
	st.SiteFuseAmps = 25
	st.PeakImportCeilingW = 5000
	lim := st.DriverLimits["bat"]
	lim.SoCMin = configFloor
	st.DriverLimits["bat"] = lim
	if device != nil {
		data, _ := json.Marshal(map[string]any{"min_soc_on_grid_fract": *device})
		s := soc
		store.Update("bat", telemetry.DerBattery, 0, &s, data)
		store.DriverHealthMut("bat").RecordSuccess()
	}
	return st, func(targets []DispatchTarget) []DispatchTarget {
		return applyDispatchSafetyPipeline(targets, store, st, caps, 25*230*3, dispatchSafetyOptions{})
	}
}

func fp(v float64) *float64 { return &v }

func TestDeviceOnGridMinimumRaisesTheDischargeFloor(t *testing.T) {
	for _, tc := range []struct{ soc, config, device float64 }{
		{0.28, 0.12, 0.31},
		{0.43, 0.10, 0.47},
	} {
		t.Run(fmt.Sprintf("soc %v config %v device %v", tc.soc, tc.config, tc.device), func(t *testing.T) {
			// Above the config's floor, below the inverter's.
			_, withDevice := importCeilingSiteWithFloor(tc.soc, tc.config, fp(tc.device))
			if out := withDevice([]DispatchTarget{{Driver: "bat"}}); out[0].TargetW < 0 {
				t.Fatalf("discharged %.0f W at SoC %v under the inverter's own minimum %v", out[0].TargetW, tc.soc, tc.device)
			}
			// Without the inverter's value the config's floor lets it discharge.
			_, noDevice := importCeilingSiteWithFloor(tc.soc, tc.config, nil)
			if out := noDevice([]DispatchTarget{{Driver: "bat"}}); out[0].TargetW > -2999 {
				t.Fatalf("config floor %v alone: got %.0f W, want a discharge", tc.config, out[0].TargetW)
			}
		})
	}
}

// The inverter is the source of truth in both directions: a lower value than
// the config frees energy the config would have held back.
func TestDeviceOnGridMinimumBelowTheConfigWins(t *testing.T) {
	_, run := importCeilingSiteWithFloor(0.22, 0.40, fp(0.18))
	if out := run([]DispatchTarget{{Driver: "bat"}}); out[0].TargetW > -2999 {
		t.Fatalf("inverter minimum 0.18, config 0.40, SoC 0.22: got %.0f W, want a discharge", out[0].TargetW)
	}
	_, run = importCeilingSiteWithFloor(0.22, 0.40, nil)
	if out := run([]DispatchTarget{{Driver: "bat"}}); out[0].TargetW < 0 {
		t.Fatalf("config 0.40 alone, SoC 0.22: discharged %.0f W", out[0].TargetW)
	}
}

// A change on the inverter reaches the next tick: effLimits is rebuilt from
// the reading every time.
func TestDeviceOnGridMinimumFollowsTheLatestReading(t *testing.T) {
	store, st, caps := setupPerPhaseSite(3, 230, 8000, 11.6, 11.6, 11.6, 0.35, 10000)
	st.SiteFuseAmps = 25
	st.PeakImportCeilingW = 5000
	set := func(floor float64) {
		data, _ := json.Marshal(map[string]any{"min_soc_on_grid_fract": floor})
		soc := 0.35
		store.Update("bat", telemetry.DerBattery, 0, &soc, data)
		store.DriverHealthMut("bat").RecordSuccess()
	}
	run := func() float64 {
		return applyDispatchSafetyPipeline([]DispatchTarget{{Driver: "bat"}}, store, st, caps, 25*230*3, dispatchSafetyOptions{})[0].TargetW
	}
	set(0.20)
	if w := run(); w > -2999 {
		t.Fatalf("minimum 0.20 at SoC 0.35: got %.0f W, want a discharge", w)
	}
	set(0.38)
	if w := run(); w < 0 {
		t.Fatalf("minimum raised to 0.38 on the inverter: still discharged %.0f W", w)
	}
	set(0.20)
	if w := run(); w > -2999 {
		t.Fatalf("minimum lowered again: got %.0f W, want a discharge", w)
	}
}

// A level at or above the charge ceiling leaves no band; it is not used and
// the config's floor keeps working.
func TestDeviceOnGridMinimumAtTheCeilingIsIgnored(t *testing.T) {
	store, st, caps := setupPerPhaseSite(3, 230, 8000, 11.6, 11.6, 11.6, 0.50, 10000)
	st.SiteFuseAmps = 25
	st.PeakImportCeilingW = 5000
	lim := st.DriverLimits["bat"]
	lim.SoCMin, lim.SoCMax, lim.SoCMaxSet = 0.10, 0.90, true
	st.DriverLimits["bat"] = lim
	data, _ := json.Marshal(map[string]any{"min_soc_on_grid_fract": 0.95})
	soc := 0.50
	store.Update("bat", telemetry.DerBattery, 0, &soc, data)
	store.DriverHealthMut("bat").RecordSuccess()
	out := applyDispatchSafetyPipeline([]DispatchTarget{{Driver: "bat"}}, store, st, caps, 25*230*3, dispatchSafetyOptions{})
	if out[0].TargetW > -2999 {
		t.Fatalf("an unusable inverter minimum blocked the discharge: %.0f W", out[0].TargetW)
	}
	if got := st.limits()["bat"].SoCMin; got != 0.10 {
		t.Fatalf("limits SoCMin = %v; want the config's 0.10", got)
	}
}

// DriverLimits stays the config's own baseline: the override lives in the
// effective map only.
func TestDeviceMinimumDoesNotRewriteConfigLimits(t *testing.T) {
	st, run := importCeilingSiteWithFloor(0.50, 0.12, fp(0.33))
	run([]DispatchTarget{{Driver: "bat"}})
	if got := st.DriverLimits["bat"].SoCMin; got != 0.12 {
		t.Fatalf("DriverLimits SoCMin = %v; want the config's 0.12", got)
	}
	if got := st.limits()["bat"].SoCMin; got != 0.33 {
		t.Fatalf("effective SoCMin = %v; want the inverter's 0.33", got)
	}
}
