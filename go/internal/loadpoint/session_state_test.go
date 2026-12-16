package loadpoint

import (
	"errors"
	"math"
	"testing"
	"time"
)

type sessionMemory struct {
	data map[string]string
	fail bool
}

func (s *sessionMemory) LoadConfig(k string) (string, bool) { v, ok := s.data[k]; return v, ok }
func (s *sessionMemory) SaveConfig(k, v string) error {
	if s.fail {
		return errors.New("disk full")
	}
	s.data[k] = v
	return nil
}
func sessionManager(store SessionStore, id, driver string) *Manager {
	m := NewManager()
	m.Load([]Config{{ID: id, DriverName: driver, VehicleCapacityWh: 60000}})
	m.SetSessionStore(store)
	return m
}
func TestConfirmedSoCSurvivesRestartOnlyForSameHardwareSession(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "connection-1")
	m.SetCurrentSoC("garage", .84)
	if s, _ := m.State("garage"); s.SoCRetention != "session" {
		t.Fatalf("not saved: %+v", s)
	}
	// Renaming the configured driver and loadpoint does not change hardware.
	m = sessionManager(store, "renamed", "renamed-driver")
	m.ObserveSession("renamed", true, 4300, 9600, true, "easee:ABC", "connection-1")
	if s, _ := m.State("renamed"); math.Abs(s.CurrentSoC-.849) > 1e-9 || s.SoCSource == "assumed" {
		t.Fatalf("same session failed to restore: %+v", s)
	}
	for _, tc := range []struct {
		name, device, session string
		wh                    float64
	}{
		{"new session", "easee:ABC", "connection-2", 9600},
		{"new charger", "easee:OTHER", "connection-1", 9600},
		{"no session", "easee:ABC", "", 9600},
		{"endpoint identity", "ep:192.168.1.40", "connection-1", 9600},
		{"counter reset", "easee:ABC", "connection-1", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := sessionManager(store, "garage", "charger")
			m.ObserveSession("garage", true, 0, tc.wh, true, tc.device, tc.session)
			if s, _ := m.State("garage"); s.SoCSource != "assumed" {
				t.Fatalf("restored wrong car: %+v", s)
			}
		})
	}
}

func TestConfirmedSoCSurvivesFirstSessionProofWhenChargingStarts(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 0, 0, true, "easee:A", "")
	m.SetCurrentSoC("garage", .12)
	if s, _ := m.State("garage"); s.SoCRetention != "unavailable" {
		t.Fatalf("unverified session was saved: %+v", s)
	}
	m.ObserveSession("garage", true, 4300, 600, true, "easee:A", "session-1")
	if s, _ := m.State("garage"); math.Abs(s.CurrentSoC-.129) > 1e-9 || s.SoCSource == "assumed" || s.SoCRetention != "session" {
		t.Fatalf("charging lost the level entered while waiting: %+v", s)
	}
	m = sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 4300, 600, true, "easee:A", "session-1")
	if s, _ := m.State("garage"); math.Abs(s.CurrentSoC-.129) > 1e-9 || s.SoCSource == "assumed" {
		t.Fatalf("verified level did not survive restart: %+v", s)
	}
}

func TestFirstSessionProofDoesNotCrossConnectionChanges(t *testing.T) {
	for _, change := range []string{"unplug", "hardware", "counter_regression"} {
		t.Run(change, func(t *testing.T) {
			m := sessionManager(&sessionMemory{data: map[string]string{}}, "garage", "charger")
			m.ObserveSession("garage", true, 0, 1000, true, "easee:A", "")
			m.SetCurrentSoC("garage", .12)
			device, wh := "easee:A", 1600.0
			switch change {
			case "unplug":
				m.ObserveSession("garage", false, 0, 1000, false, "easee:A", "")
			case "hardware":
				device = "easee:B"
			case "counter_regression":
				wh = 500
			}
			m.ObserveSession("garage", true, 4300, wh, true, device, "session-1")
			if s, _ := m.State("garage"); s.SoCSource != "assumed" {
				t.Fatalf("level followed %s: %+v", change, s)
			}
		})
	}
}

func TestUnseenReconnectResetsConfirmedSoC(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	m.observeConnectionProof("garage", 1, false)
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	m.SetCurrentSoC("garage", .84)
	// A charger returns after an outage. No unplug sample reached core.
	m.observeConnectionProof("garage", 2, false)
	m.ObserveSession("garage", true, 4300, 12000, true, "easee:ABC", "session-2")
	if s, _ := m.State("garage"); s.SoCSource != "assumed" {
		t.Fatalf("previous car level leaked: %+v", s)
	}
}

func TestConfirmedSoCDoesNotSurviveUnplugDuringSocketReconnect(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	m.observeConnectionProof("garage", 1, false)
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	m.SetCurrentSoC("garage", .40)
	m.observeConnectionProof("garage", 2, false)
	m.ObserveSession("garage", false, 0, 9000, false, "easee:ABC", "")
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	if s, _ := m.State("garage"); s.SoCSource != "assumed" {
		t.Fatalf("level survived an observed unplug: %+v", s)
	}
}

func TestConfirmedSoCSurvivesSameSessionSocketReconnect(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m.SetNowFn(func() time.Time { return now })
	m.observeConnectionProof("garage", 1, false)
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	if !m.SetCurrentSoC("garage", .40) {
		t.Fatal("could not set the owner-entered SoC")
	}
	m.SetTarget("garage", .80, time.Time{})

	// The socket reconnects without a fresh physical unplug. The driver proves
	// the same charger and session again. The session starts from the owner's
	// 40% level and continues toward the 80% target.
	m.observeConnectionProof("garage", 2, false)
	if s, _ := m.State("garage"); s.SoCSource != "assumed" || s.SoCRetention != "unavailable" {
		t.Fatalf("lost connection still exposed a confirmed level: %+v", s)
	}
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	s, _ := m.State("garage")
	if s.TargetSoC != .80 || s.SoCSource == "assumed" || s.SoCRetention != "session" || math.Abs(s.CurrentSoC-.40) > 1e-9 {
		t.Fatalf("same-session reconnect did not restore the owner's 40%% start toward 80%%: %+v", s)
	}
	now = now.Add(time.Second)
	m.ObserveSession("garage", true, 4300, 12000, true, "easee:ABC", "session-1")

	s, _ = m.State("garage")
	want := .40 + 3000*DefaultChargeEfficiency/60000
	if s.SoCSource == "assumed" || s.SoCRetention != "session" || math.Abs(s.CurrentSoC-want) > 1e-9 {
		t.Fatalf("same-session reconnect lost the owner-entered SoC: got %+v, want current_soc=%v", s, want)
	}
}

func TestConfirmedSoCDoesNotSurviveDifferentChargerReconnect(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	m.observeConnectionProof("garage", 1, false)
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	m.SetCurrentSoC("garage", .40)
	m.observeConnectionProof("garage", 2, false)
	m.ObserveSession("garage", true, 4300, 12000, true, "easee:OTHER", "session-1")
	if s, _ := m.State("garage"); s.SoCSource != "assumed" {
		t.Fatalf("level followed a different charger: %+v", s)
	}
}

func TestConfirmedSoCDoesNotSurviveConfigChangeDuringSocketReconnect(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	m.observeConnectionProof("garage", 1, false)
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	m.SetCurrentSoC("garage", .40)
	m.observeConnectionProof("garage", 2, false)
	m.Load([]Config{{ID: "garage", DriverName: "replacement", VehicleCapacityWh: 60000}})
	m.ObserveSession("garage", true, 4300, 12000, true, "easee:ABC", "session-1")
	if s, _ := m.State("garage"); s.SoCSource != "assumed" {
		t.Fatalf("level survived a loadpoint config change: %+v", s)
	}
}
func TestObservedUnplugErasesConfirmedSoC(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	m.SetCurrentSoC("garage", .84)
	m.ObserveSession("garage", false, 0, 0, false, "easee:ABC", "")
	m = sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 0, 9000, true, "easee:ABC", "session-1")
	if s, _ := m.State("garage"); s.SoCSource != "assumed" {
		t.Fatalf("unplug resurrected old level: %+v", s)
	}
}
func TestSessionSaveFailureIsVisibleAndRetryable(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}, fail: true}
	m := sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
	m.SetCurrentSoC("garage", .84)
	if s, _ := m.State("garage"); s.SoCRetention != "error" || math.Abs(s.CurrentSoC-.84) > 1e-9 {
		t.Fatalf("failed write hidden: %+v", s)
	}
	store.fail = false
	m.SetCurrentSoC("garage", .84)
	if s, _ := m.State("garage"); s.SoCRetention != "session" {
		t.Fatalf("retry failed: %+v", s)
	}
}
func TestUnknownSessionKeepsManualLevelOnlyInMemory(t *testing.T) {
	m := sessionManager(&sessionMemory{data: map[string]string{}}, "garage", "charger")
	m.Observe("garage", true, 4300, 9000, true)
	m.SetCurrentSoC("garage", .84)
	m.Observe("garage", true, 4300, 9600, true)
	if s, _ := m.State("garage"); s.SoCRetention != "unavailable" || math.Abs(s.CurrentSoC-.849) > 1e-9 {
		t.Fatalf("unsupported charger lost input: %+v", s)
	}
}

func TestCapacityChangeKeepsCurrentLevelAndConfidence(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		m := sessionManager(&sessionMemory{data: map[string]string{}}, "garage", "charger")
		m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
		if confirmed {
			m.SetCurrentSoC("garage", .84)
		}
		before, _ := m.State("garage")
		m.Load([]Config{{ID: "garage", DriverName: "charger", VehicleCapacityWh: 100000}})
		m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "session-1")
		after, _ := m.State("garage")
		if math.Abs(after.CurrentSoC-before.CurrentSoC) > 1e-9 || after.SoCSource != before.SoCSource {
			t.Fatalf("capacity changed level or confidence: before=%+v after=%+v", before, after)
		}
		m.ObserveSession("garage", true, 4300, 10000, true, "easee:ABC", "session-1")
		after, _ = m.State("garage")
		if math.Abs(after.CurrentSoC-before.CurrentSoC-.009) > 1e-9 {
			t.Fatalf("new capacity not used: %+v", after)
		}
	}
}

func TestNewSessionAfterOutageDropsPriorCarCapacity(t *testing.T) {
	m := sessionManager(nil, "garage", "charger")
	m.ObserveSession("garage", true, 4300, 1000, true, "easee:ABC", "session-1")
	m.SetSessionCapacityWh("garage", 100000)
	m.ObserveSession("garage", true, 4300, 2000, true, "easee:ABC", "session-2")
	if s, _ := m.State("garage"); s.VehicleCapacityWh != 60000 {
		t.Fatalf("prior car leaked after an unseen reconnect: %+v", s)
	}
}

func TestFirstReadingUnpluggedTombstonesStoredSession(t *testing.T) {
	store := &sessionMemory{data: map[string]string{}}
	m := sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 4300, 1000, true, "easee:ABC", "session-1")
	m.SetCurrentSoC("garage", .84)
	m = sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", false, 0, 0, false, "easee:ABC", "")
	m = sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 0, 1000, true, "easee:ABC", "session-1")
	if s, _ := m.State("garage"); s.SoCSource != "assumed" {
		t.Fatalf("cold unplug failed to clear stored session: %+v", s)
	}
}

// Version 1 stored an AC-only anchor. Keep the confirmed level while applying
// charging losses only to energy delivered after that saved confirmation.
func TestLegacySessionAnchorMigratesWithoutChangingConfirmedSoC(t *testing.T) {
	store := &sessionMemory{data: map[string]string{sessionKey("easee:ABC"): `{"version":1,"device_id":"easee:ABC","session_id":"connection-1","anchor_soc":0.69,"confirmed_at_wh":9000,"capacity_wh":60000}`}}
	m := sessionManager(store, "garage", "charger")
	m.ObserveSession("garage", true, 4300, 9000, true, "easee:ABC", "connection-1")
	s, _ := m.State("garage")
	if math.Abs(s.CurrentSoC-.84) > 1e-9 {
		t.Fatalf("migration changed confirmation: %v", s.CurrentSoC)
	}
	m.ObserveSession("garage", true, 4300, 9600, true, "easee:ABC", "connection-1")
	s, _ = m.State("garage")
	if math.Abs(s.CurrentSoC-.849) > 1e-9 {
		t.Fatalf("post-confirmation loss missing: %v", s.CurrentSoC)
	}
}
