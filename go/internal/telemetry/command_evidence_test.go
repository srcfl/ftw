package telemetry

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestCommandEvidenceTracksPhysicalResponse(t *testing.T) {
	s := NewStore()
	start := time.Now()
	c := s.BeginCommand("pixii", []byte(`{"action":"battery","power_w":0}`), start)
	s.CompleteCommand(c, "accepted")
	got, _ := s.CommandEvidence("pixii", "battery")
	if !got.PowerMatchSince.IsZero() {
		t.Fatal("driver acceptance claimed measured success")
	}
	// Writes succeeded, but another writer or internal control changes the setpoint.
	sample := func(at time.Time, data string, power float64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.observeCommand("pixii", DerBattery, power, json.RawMessage(data), at)
	}
	sample(start.Add(time.Second), `{"setpoint_w":-1500,"control_power_w":-1400}`, -1300)
	sample(start.Add(35*time.Second), `{"setpoint_w":-1600,"control_power_w":-1500}`, -1400)
	got, _ = s.CommandEvidence("pixii", "battery")
	if got.ReadbackMismatchSince != start.Add(time.Second) || got.PowerMismatchSince != start.Add(time.Second) || !got.PowerMatchSince.IsZero() {
		t.Fatalf("mismatch evidence: %+v", got)
	}
	// Fresh repeated observations, not polling status, establish recovery.
	sample(start.Add(40*time.Second), `{"setpoint_w":0,"control_power_w":30}`, 30)
	sample(start.Add(52*time.Second), `{"setpoint_w":0,"control_power_w":20}`, 20)
	got, _ = s.CommandEvidence("pixii", "battery")
	if !got.ReadbackMismatchSince.IsZero() || !got.PowerMismatchSince.IsZero() || got.PowerMatchSince != start.Add(40*time.Second) {
		t.Fatalf("recovery: %+v", got)
	}
	sample(start.Add(3*time.Minute), `{"setpoint_w":0,"control_power_w":0}`, 0)
	got, _ = s.CommandEvidence("pixii", "battery")
	if got.PowerMatchSince != start.Add(3*time.Minute) {
		t.Fatal("gap retained proof of live response")
	}
}

func TestCommandEvidenceDoesNotConfuseACWithDCOrMissingPower(t *testing.T) {
	s := NewStore()
	now := time.Now()
	c := s.BeginCommand("hybrid", []byte(`{"action":"battery","power_w":-1000}`), now)
	s.CompleteCommand(c, "accepted")
	s.mu.Lock()
	s.observeCommand("hybrid", DerBattery, -300, json.RawMessage(`{"control_power_w":-990}`), now.Add(time.Second))
	s.mu.Unlock()
	got, _ := s.CommandEvidence("hybrid", "battery")
	if got.PowerMatchSince.IsZero() {
		t.Fatal("compared AC request with DC measurement")
	}
	s.mu.Lock()
	s.observeCommand("hybrid", DerBattery, -1000, json.RawMessage(`{"control_power_available":false}`), now.Add(2*time.Second))
	s.mu.Unlock()
	got, _ = s.CommandEvidence("hybrid", "battery")
	if !got.PowerMatchSince.IsZero() || !got.PowerMismatchSince.IsZero() {
		t.Fatal("missing measurement is not proof or failure")
	}
}

func TestCommandEvidenceLifecycleAndIsolation(t *testing.T) {
	s := NewStore()
	now := time.Now()
	c := s.BeginCommand("hybrid", []byte(`{"action":"battery","power_w":1000}`), now)
	*c.PowerW = 9999
	got, _ := s.CommandEvidence("hybrid", "battery")
	if *got.PowerW != 1000 {
		t.Fatal("caller mutated evidence")
	}
	s.CompleteCommand(c, "accepted")
	next := s.BeginCommand("hybrid", []byte(`{"action":"battery","power_w":1020}`), now.Add(time.Second))
	s.CompleteCommand(c, "failed") // late result from an old call
	got, _ = s.CommandEvidence("hybrid", "battery")
	if got.Result != "pending" || got.Since != now {
		t.Fatalf("late result or small correction: %+v", got)
	}
	s.CompleteCommand(next, "accepted")
	pv := s.BeginCommand("hybrid", []byte(`{"action":"curtail","power_w":-3000}`), now.Add(2*time.Second))
	s.CompleteCommand(pv, "accepted")
	got, _ = s.CommandEvidence("hybrid", "battery")
	if *got.PowerW != 1020 {
		t.Fatal("PV command replaced battery evidence")
	}
	s.EndCommandControl("hybrid", false)
	got, _ = s.CommandEvidence("hybrid", "battery")
	if got.Result != "released" {
		t.Fatal("default retained old command")
	}
	s.Remove("hybrid")
	if _, ok := s.CommandEvidence("hybrid", "battery"); ok {
		t.Fatal("restart retained evidence")
	}
}

func TestCommandEvidencePVIsCeilingAndStalePowerIsNotProof(t *testing.T) {
	s := NewStore()
	now := time.Now()
	c := s.BeginCommand("pv", []byte(`{"action":"curtail","power_w":-3000}`), now)
	s.CompleteCommand(c, "accepted")
	s.mu.Lock()
	s.observeCommand("pv", DerPV, -500, json.RawMessage(`{}`), now.Add(time.Second))
	s.mu.Unlock()
	got, _ := s.CommandEvidence("pv", "pv")
	if !got.PowerMismatchSince.IsZero() {
		t.Fatal("weak sun is not failed curtailment")
	}
	if !got.PowerMatchSince.IsZero() {
		t.Fatal("weak sun alone proved curtailment")
	}
	s.mu.Lock()
	s.observeCommand("pv", DerPV, -500, json.RawMessage(`{"power_observed_at":"2020-01-01T00:00:00Z"}`), now.Add(2*time.Second))
	s.mu.Unlock()
	got, _ = s.CommandEvidence("pv", "pv")
	if !got.PowerMatchSince.IsZero() {
		t.Fatal("stale source claimed proof")
	}
}

func TestCommandEvidenceUsesSourceTimeForResponse(t *testing.T) {
	s := NewStore()
	start := time.Now()
	c := s.BeginCommand("charger", []byte(`{"action":"ev_set_current","power_w":1000}`), start)
	s.CompleteCommand(c, "accepted")
	sample := func(sourceAt, receivedAt time.Time) CommandEvidence {
		data, err := json.Marshal(map[string]any{"power_observed_at": sourceAt.Format(time.RFC3339Nano)})
		if err != nil {
			t.Fatal(err)
		}
		s.mu.Lock()
		s.observeCommand("charger", DerEV, 1000, data, receivedAt)
		s.mu.Unlock()
		got, _ := s.CommandEvidence("charger", "ev")
		return got
	}
	got := sample(start.Add(-time.Second), start.Add(time.Second))
	if !got.PowerMatchSince.IsZero() {
		t.Fatal("a pre-command sample claimed a response")
	}
	first := start.Add(2 * time.Second)
	got = sample(first, start.Add(3*time.Second))
	got = sample(first, start.Add(15*time.Second))
	if !got.PowerMatchSince.Equal(first) || !got.LastObservation.Equal(first) {
		t.Fatalf("repeated cached sample advanced proof: %+v", got)
	}
	last := start.Add(16 * time.Second)
	got = sample(last, start.Add(17*time.Second))
	if !got.PowerMatchSince.Equal(first) || !got.LastObservation.Equal(last) {
		t.Fatalf("fresh source samples did not extend proof: %+v", got)
	}
}

func TestLastMeasuredResponseSurvivesNewCommandButNotRelease(t *testing.T) {
	s := NewStore()
	now := time.Now()
	c := s.BeginCommand("battery", []byte(`{"action":"battery","power_w":1000}`), now)
	s.CompleteCommand(c, "accepted")
	s.mu.Lock()
	s.observeCommand("battery", DerBattery, 1000, []byte(`{}`), now.Add(time.Second))
	s.observeCommand("battery", DerBattery, 1000, []byte(`{}`), now.Add(12*time.Second))
	s.mu.Unlock()
	got, _ := s.CommandEvidence("battery", "battery")
	if !got.LastMeasuredAt.Equal(now.Add(12 * time.Second)) {
		t.Fatalf("missing measured proof: %+v", got)
	}
	c = s.BeginCommand("battery", []byte(`{"action":"battery","power_w":2000}`), now.Add(15*time.Second))
	s.CompleteCommand(c, "accepted")
	next, _ := s.CommandEvidence("battery", "battery")
	if next.LastMeasuredAt != got.LastMeasuredAt || !next.PowerMatchSince.IsZero() {
		t.Fatalf("new command confused past and current proof: %+v", next)
	}
	s.EndCommandControl("battery", false)
	next, _ = s.CommandEvidence("battery", "battery")
	if !next.LastMeasuredAt.IsZero() {
		t.Fatal("intentional release kept loss alarm armed")
	}
}

// An inverter that runs on its battery draws a little over 100 W when asked
// to idle. The owner's tolerance covers that and nothing else.
func TestBatteryIdleTolerance(t *testing.T) {
	for _, tc := range []struct {
		name, action           string
		kind                   DerType
		toleranceW             float64
		order, actual, allowed float64
		mismatch               bool
	}{
		{"default warns at 116 W", "battery", DerBattery, 0, 0, -116, 100, true},
		{"150 W covers 116 W", "battery", DerBattery, 150, 0, -116, 150, false},
		{"charging counts the same", "battery", DerBattery, 150, 0, 116, 150, false},
		{"150 W does not cover 200 W", "battery", DerBattery, 150, 0, -200, 150, true},
		{"a 1000 W order keeps 100 W", "battery", DerBattery, 150, 1000, 880, 100, true},
		{"a 100 W order is not idle", "battery", DerBattery, 150, 100, -20, 100, true},
		{"a charger has no idle tolerance", "ev_set_current", DerEV, 150, 0, 116, 100, true},
		{"never under the default", "battery", DerBattery, 50, 0, -90, 100, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewStore()
			if tc.toleranceW > 0 {
				s.SetBatteryIdleTolerances(map[string]float64{"hybrid": tc.toleranceW})
			}
			start := time.Now()
			order, _ := json.Marshal(map[string]any{"action": tc.action, "power_w": tc.order})
			s.CompleteCommand(s.BeginCommand("hybrid", order, start), "accepted")
			s.mu.Lock()
			s.observeCommand("hybrid", tc.kind, tc.actual, json.RawMessage(`{}`), start.Add(time.Second))
			s.mu.Unlock()
			got, _ := s.CommandEvidence("hybrid", tc.kind.String())
			if got.PowerMismatchSince.IsZero() == tc.mismatch || got.PowerMatchSince.IsZero() != tc.mismatch {
				t.Fatalf("mismatch since %v, match since %v; want mismatch %v", got.PowerMismatchSince, got.PowerMatchSince, tc.mismatch)
			}
			if w := got.ToleranceW(tc.order); w != tc.allowed {
				t.Fatalf("tolerance %v W, want %v W", w, tc.allowed)
			}
		})
	}
}

// The tolerance is a setting: a save applies at once, and a driver restart
// does not lose it.
func TestBatteryIdleToleranceAppliesLiveAndSurvivesRestart(t *testing.T) {
	s := NewStore()
	start := time.Now()
	order := func(at time.Time) {
		s.CompleteCommand(s.BeginCommand("hybrid", []byte(`{"action":"battery","power_w":0}`), at), "accepted")
	}
	sample := func(at time.Time) CommandEvidence {
		s.mu.Lock()
		s.observeCommand("hybrid", DerBattery, -116, json.RawMessage(`{}`), at)
		s.mu.Unlock()
		got, _ := s.CommandEvidence("hybrid", "battery")
		return got
	}
	order(start)
	if got := sample(start.Add(time.Second)); got.PowerMismatchSince.IsZero() {
		t.Fatal("116 W passed under the default")
	}

	setting := map[string]float64{"hybrid": 150}
	s.SetBatteryIdleTolerances(setting)
	setting["hybrid"] = 100 // the store keeps its own copy
	if got, _ := s.CommandEvidence("hybrid", "battery"); got.IdleToleranceW != 150 {
		t.Fatalf("a raised tolerance waits for the next reading: %v W", got.IdleToleranceW)
	}
	if got := sample(start.Add(2 * time.Second)); !got.PowerMismatchSince.IsZero() {
		t.Fatal("a raised tolerance kept the mismatch")
	}

	s.Remove("hybrid")
	order(start.Add(3 * time.Second))
	if got := sample(start.Add(4 * time.Second)); got.IdleToleranceW != 150 || !got.PowerMismatchSince.IsZero() {
		t.Fatalf("a driver restart lost the tolerance: %+v", got)
	}

	// Cleared: the mismatch starts now, not in the past it was allowed in.
	s.SetBatteryIdleTolerances(nil)
	lowered := start.Add(5 * time.Second)
	if got := sample(lowered); got.IdleToleranceW != 0 || !got.PowerMismatchSince.Equal(lowered) {
		t.Fatalf("a cleared tolerance: %v W, mismatch since %v, want from %v", got.IdleToleranceW, got.PowerMismatchSince, lowered)
	}
}

// A driver may declare a default for its inverter. The owner's setting wins,
// clearing it falls back to the driver's, and the driver's goes with its
// generation while the owner's stays.
func TestDriverIdleToleranceDefault(t *testing.T) {
	s := NewStore()
	start := time.Now()
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Second) }
	order := func(driver, action string, n int) {
		s.CompleteCommand(s.BeginCommand(driver, []byte(`{"action":"`+action+`","power_w":0}`), at(n)), "accepted")
	}
	sample := func(driver string, kind DerType, w float64, n int) CommandEvidence {
		s.mu.Lock()
		s.observeCommand(driver, kind, w, json.RawMessage(`{}`), at(n))
		s.mu.Unlock()
		got, _ := s.CommandEvidence(driver, kind.String())
		return got
	}
	source := func(want float64, wantSource string, wantDriver float64) {
		t.Helper()
		w, src, driverW := s.BatteryIdleTolerance("hybrid")
		if w != want || src != wantSource || driverW != wantDriver {
			t.Fatalf("BatteryIdleTolerance = %v %q %v, want %v %q %v", w, src, driverW, want, wantSource, wantDriver)
		}
	}

	source(100, IdleToleranceFromDefault, 0)
	s.SetDriverIdleTolerance("hybrid", 150)
	source(150, IdleToleranceFromDriver, 150)
	order("hybrid", "battery", 0)
	if got := sample("hybrid", DerBattery, -140, 1); got.IdleToleranceW != 150 || !got.PowerMismatchSince.IsZero() {
		t.Fatalf("the driver's 150 W did not cover 140 W: %+v", got)
	}

	s.SetBatteryIdleTolerances(map[string]float64{"hybrid": 200})
	source(200, IdleToleranceFromConfig, 150)
	if got := sample("hybrid", DerBattery, -180, 2); got.IdleToleranceW != 200 || !got.PowerMismatchSince.IsZero() {
		t.Fatalf("the owner's 200 W did not win: %+v", got)
	}

	s.SetBatteryIdleTolerances(nil)
	source(150, IdleToleranceFromDriver, 150)
	if got := sample("hybrid", DerBattery, -180, 3); got.IdleToleranceW != 150 || !got.PowerMismatchSince.Equal(at(3)) {
		t.Fatalf("a cleared setting did not fall back to the driver's 150 W: %+v", got)
	}

	// A replacement starts without the old generation's default; the
	// registry sets the new one. The owner's setting stays.
	s.SetBatteryIdleTolerances(map[string]float64{"hybrid": 300})
	s.RemoveForReplacement("hybrid")
	source(300, IdleToleranceFromConfig, 0)
	s.SetBatteryIdleTolerances(nil)
	source(100, IdleToleranceFromDefault, 0)
	s.SetDriverIdleTolerance("hybrid", 150)
	s.Remove("hybrid")
	source(100, IdleToleranceFromDefault, 0)

	// Zero, negative and NaN clear it.
	for _, w := range []float64{0, -1, math.NaN()} {
		s.SetDriverIdleTolerance("hybrid", 150)
		s.SetDriverIdleTolerance("hybrid", w)
		source(100, IdleToleranceFromDefault, 0)
	}

	// A charger keeps Core's tolerance whatever its driver declares.
	s.SetDriverIdleTolerance("charger", 400)
	order("charger", "ev_set_current", 10)
	if got := sample("charger", DerEV, 116, 11); got.IdleToleranceW != 0 || got.PowerMismatchSince.IsZero() || got.ToleranceW(0) != 100 {
		t.Fatalf("a charger took a battery tolerance: %+v", got)
	}
}

// Core sends a charger its order on every tick. A repeated order must not
// push the one before it out of the response window: a cloud charger may
// still show it for two minutes.
func TestRepeatedOrderKeepsEarlierOrderInForce(t *testing.T) {
	s := NewStore()
	start := time.Now()
	send := func(w string, at time.Time) {
		c := s.BeginCommand("easee", []byte(`{"action":"ev_set_current","power_w":`+w+`}`), at)
		s.CompleteCommand(c, "accepted")
	}
	send("7590", start)
	for i := range 30 {
		send("0", start.Add(time.Duration(10+2*i)*time.Second))
	}
	at := start.Add(70 * time.Second)
	s.mu.Lock()
	s.observeCommand("easee", DerEV, 3130, json.RawMessage(`{}`), at)
	s.mu.Unlock()
	got, _ := s.CommandEvidence("easee", "ev")
	if got.LastGapW == nil || *got.LastGapW != 0 || !got.PowerMismatchSince.IsZero() {
		t.Fatalf("1 min after a cut the earlier 7590 W order was out of force: gap %v, mismatch since %v", got.LastGapW, got.PowerMismatchSince)
	}
}

// A one-phase car takes a third of a three-phase order. The command says
// what it should draw, and the evidence compares the car with that.
func TestExpectedDrawReplacesTheOrder(t *testing.T) {
	s := NewStore()
	start := time.Now()
	c := s.BeginCommand("easee", []byte(`{"action":"ev_set_current","power_w":11100,"expected_w":3700}`), start)
	s.CompleteCommand(c, "accepted")
	s.mu.Lock()
	s.observeCommand("easee", DerEV, 3680, json.RawMessage(`{}`), start.Add(3*time.Minute))
	s.mu.Unlock()
	got, _ := s.CommandEvidence("easee", "ev")
	if got.PowerW == nil || *got.PowerW != 3700 || !got.PowerMismatchSince.IsZero() {
		t.Fatalf("evidence %+v", got)
	}
}
