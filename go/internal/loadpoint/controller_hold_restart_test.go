package loadpoint

import (
	"context"
	"testing"
	"time"
)

// bootController is one Core process over a state.db that outlives it.
func bootController(t *testing.T, store *sessionMemory, samples map[string]EVSample) (*Controller, *fakeSender) {
	t.Helper()
	m := NewManager()
	m.Load([]Config{holdLoadpoint()})
	m.SetSessionStore(store)
	sender := &fakeSender{}
	plan := PlanFunc(func(time.Time) (Directive, bool) { return Directive{}, false })
	tel := TelemetryFunc(func(driver string) (EVSample, bool) { s, ok := samples[driver]; return s, ok })
	c := NewController(m, plan, tel, sender.Send)
	c.SetSiteFuse(SiteFuse{MaxAmps: 16, Voltage: 230, PhaseCnt: 3})
	c.SetManualHoldSaver(func(id string, h ManualHold, cleared bool) {
		if err := m.PersistManualHold(id, h, cleared); err != nil {
			t.Error(err)
		}
	})
	return c, sender
}

func tickWants(t *testing.T, c *Controller, sender *fakeSender, now time.Time, power float64, unconfirmed bool) {
	t.Helper()
	c.Tick(context.Background(), now)
	if last, ok := lastSetCurrent(sender.calls); !ok || last.power != power {
		t.Fatalf("commands=%+v, want latest power %v", sender.calls, power)
	}
	if st, _ := c.manager.State("garage"); st.ManualRestoreUnconfirmed != unconfirmed {
		t.Fatalf("manual_restore_unconfirmed = %v, want %v", st.ManualRestoreUnconfirmed, unconfirmed)
	}
}

// Charge now ends on Stop, unplug or a full car. A restart is none of them,
// even when the charger reports its identity before its session.
func TestChargeNowWaitsForSessionAfterRestart(t *testing.T) {
	for _, reconnect := range []bool{false, true} {
		store := &sessionMemory{data: map[string]string{}}
		sample := EVSample{Connected: true, RequestActive: true, ConnectionGeneration: 1, DeviceID: "easee:A", SessionID: "session-1"}
		samples := map[string]EVSample{"easee": sample}
		c, sender := bootController(t, store, samples)
		now := time.Now()
		c.SetManualHold("garage", ManualHold{PowerW: 4140, Persistent: true})
		tickWants(t, c, sender, now, 4140, false)

		c, sender = bootController(t, store, samples)
		sample.SessionID = ""
		samples["easee"] = sample
		tickWants(t, c, sender, now.Add(20*time.Second), 0, true)
		if reconnect {
			// A new socket is not a new car; only the session can tell.
			sample.ConnectionGeneration = 2
			samples["easee"] = sample
			tickWants(t, c, sender, now.Add(21*time.Second), 0, true)
		}
		sample.SessionID = "session-1"
		samples["easee"] = sample
		tickWants(t, c, sender, now.Add(22*time.Second), 4140, false)
	}
}

// Most chargers, OCPP included, never report a session ID. The same
// hardware still plugged in resumes at once; an unplug still ends it.
func TestChargeNowWithoutSessionIDResumesAfterRestart(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	sample := EVSample{Connected: true, RequestActive: true, ConnectionGeneration: 1, DeviceID: "rigco:OCPPSIM02"}
	samples := map[string]EVSample{"easee": sample}
	c, sender := bootController(t, store, samples)
	now := time.Now()
	c.SetManualHold("garage", ManualHold{PowerW: 4140, Persistent: true})
	tickWants(t, c, sender, now, 4140, false)

	// After a restart the charger connects before it reports its cable.
	samples["easee"] = EVSample{ConnectionUnknown: true, ConnectionGeneration: 1}
	c, sender = bootController(t, store, samples)
	c.Tick(context.Background(), now.Add(20*time.Second))
	samples["easee"] = sample
	tickWants(t, c, sender, now.Add(21*time.Second), 4140, false)

	// The cable stays out for UnplugGrace.
	sample.Connected = false
	samples["easee"] = sample
	c.Tick(context.Background(), now.Add(22*time.Second))
	c.Tick(context.Background(), now.Add(22*time.Second+UnplugGrace))
	sample.Connected = true
	samples["easee"] = sample
	tickWants(t, c, sender, now.Add(23*time.Second+UnplugGrace), 0, false)
	if h, ok := c.GetManualHold("garage", now); ok {
		t.Fatalf("the next car inherited Charge now: %+v", h)
	}
	c, sender = bootController(t, store, samples)
	tickWants(t, c, sender, now.Add(30*time.Second+UnplugGrace), 0, false)
	if h, ok := c.GetManualHold("garage", now); ok {
		t.Fatalf("Charge now returned after unplug and restart: %+v", h)
	}
}

// A different session after a restart means the car changed while Core
// was down. It must not inherit the earlier Charge now.
func TestChargeNowDoesNotFollowAnotherSessionAfterRestart(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	sample := EVSample{Connected: true, RequestActive: true, DeviceID: "easee:A", SessionID: "session-1"}
	samples := map[string]EVSample{"easee": sample}
	c, sender := bootController(t, store, samples)
	now := time.Now()
	c.SetManualHold("garage", ManualHold{PowerW: 4140, Persistent: true})
	tickWants(t, c, sender, now, 4140, false)

	c, sender = bootController(t, store, samples)
	sample.SessionID = ""
	samples["easee"] = sample
	tickWants(t, c, sender, now.Add(20*time.Second), 0, true)
	sample.SessionID = "session-2"
	samples["easee"] = sample
	tickWants(t, c, sender, now.Add(21*time.Second), 0, true)
	tickWants(t, c, sender, now.Add(22*time.Second), 0, true)
}

// Charge now for a time keeps its end across a restart. It neither stops
// early nor starts its time anew.
func TestChargeNowForATimeKeepsItsEndAfterRestart(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	sample := EVSample{Connected: true, RequestActive: true, ConnectionGeneration: 1, DeviceID: "easee:A"}
	samples := map[string]EVSample{"easee": sample}
	c, sender := bootController(t, store, samples)
	now := time.Now()
	ends := now.Add(2 * time.Hour)
	c.SetManualHold("garage", ManualHold{PowerW: 4140, ExpiresAt: ends})
	tickWants(t, c, sender, now, 4140, false)

	c, sender = bootController(t, store, samples)
	tickWants(t, c, sender, now.Add(20*time.Second), 4140, false)
	if h, ok := c.GetManualHold("garage", now); !ok || !h.ExpiresAt.Equal(ends) {
		t.Fatalf("hold after restart = %+v, held %v, want end %v", h, ok, ends)
	}
	if h, ok := c.GetManualHold("garage", ends); ok {
		t.Fatalf("Charge now outlived its time: %+v", h)
	}
}

// When the time runs out while Core is down the plan has the car, also
// before the charger says who it is. Nothing is left to confirm.
func TestChargeNowForATimeThatRanOutLeavesThePlan(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	sample := EVSample{Connected: true, RequestActive: true, ConnectionGeneration: 1, DeviceID: "easee:A"}
	samples := map[string]EVSample{"easee": sample}
	c, sender := bootController(t, store, samples)
	now := time.Now()
	c.SetManualHold("garage", ManualHold{PowerW: 4140, ExpiresAt: now.Add(30 * time.Millisecond)})
	tickWants(t, c, sender, now, 4140, false)
	time.Sleep(40 * time.Millisecond)

	samples["easee"] = EVSample{ConnectionUnknown: true, ConnectionGeneration: 1}
	c, _ = bootController(t, store, samples)
	for i, s := range []EVSample{samples["easee"], sample} {
		samples["easee"] = s
		later := time.Now()
		c.Tick(context.Background(), later)
		if h, ok := c.GetManualHold("garage", later); ok {
			t.Fatalf("reading %d: an ended Charge now holds the car: %+v", i, h)
		}
		if st, _ := c.manager.State("garage"); st.ManualRestoreUnconfirmed {
			t.Fatalf("reading %d: asks the owner to confirm a Charge now that ended", i)
		}
	}
}

// An agent's hold ends with the process that checked its grant.
func TestAnAgentsHoldDoesNotSurviveARestart(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	sample := EVSample{Connected: true, RequestActive: true, ConnectionGeneration: 1, DeviceID: "easee:A"}
	samples := map[string]EVSample{"easee": sample}
	c, sender := bootController(t, store, samples)
	now := time.Now()
	c.SetManualHold("garage", ManualHold{PowerW: 4140, ExpiresAt: now.Add(time.Hour), SetBy: "agent:a1"})
	tickWants(t, c, sender, now, 4140, false)

	c, _ = bootController(t, store, samples)
	c.Tick(context.Background(), now.Add(20*time.Second))
	if h, ok := c.GetManualHold("garage", now); ok {
		t.Fatalf("an agent's hold came back: %+v", h)
	}
}
