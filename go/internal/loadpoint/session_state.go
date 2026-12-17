package loadpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/events"
	"github.com/srcfl/ftw/go/internal/units"
)

// SessionStore is implemented by state.Store. The charger hardware identity,
// never a loadpoint or driver name, keys the saved record.
type SessionStore interface {
	LoadConfig(key string) (string, bool)
	SaveConfig(key, value string) error
}

type savedSession struct {
	Version            int       `json:"version"`
	DeviceID           string    `json:"device_id"`
	SessionID          string    `json:"session_id"`
	AnchorSoC          float64   `json:"anchor_soc"`
	ConfirmedAtWh      float64   `json:"confirmed_at_wh"`
	CapacityWh         float64   `json:"capacity_wh"`
	EstimatedWh        *float64  `json:"estimated_wh,omitempty"`
	EstimatedAt        time.Time `json:"estimated_at,omitempty"`
	CompletionNotified bool      `json:"completion_notified,omitempty"`
}

// reconnectSoCState keeps a confirmed level only until the charger proves
// whether a lost socket returned to the same physical session. It is
// deliberately in-memory: an unknown connection must not make an old level
// usable until the next hardware proof matches both identities.
type reconnectSoCState struct {
	deviceID          string
	sessionID         string
	anchorSoC         float64
	confirmedAt       time.Time
	vehicleCapacityWh float64
	baseCapacityWh    float64
	configGeneration  uint64
	capacityFromCar   bool
	vehicleAnchored   bool
}

// refreshReconnectSoC keeps an explicit correction made while the socket is
// unproved as the value to restore if that same physical session returns.
// Caller holds Manager.mu.
func refreshReconnectSoC(lp *loadpointRuntime) {
	pending := lp.reconnectSoC
	if pending == nil || pending.vehicleCapacityWh <= 0 {
		return
	}
	delivered := lp.deliveredWhSession * DefaultChargeEfficiency / pending.vehicleCapacityWh
	pending.anchorSoC = lp.currentSoC - delivered
	pending.confirmedAt = lp.socConfirmedAt
	pending.vehicleAnchored = lp.vehicleAnchored
}

func sessionKey(deviceID string) string {
	h := sha256.Sum256([]byte(deviceID))
	return "ev_session:" + hex.EncodeToString(h[:])
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// SetSessionStore wires durable storage before the controller starts. A
// missing store or hardware session identity leaves SoC usable in memory and
// reports soc_retention=unavailable; it never guesses a prior car's level.
func (m *Manager) SetSessionStore(store SessionStore) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessionStore = store
}

// ObserveSession accepts the same reading as Observe plus hardware-issued
// identity. The caller must use fresh telemetry from the currently running
// device. SessionID must identify one physical connection across process
// restart and change after disconnect; missing or ambiguous IDs are empty.
// Endpoint addresses, YAML names and timestamps invented by core are not IDs.
func (m *Manager) ObserveSession(id string, pluggedIn bool, powerW, deliveredWh float64, requestActive bool, deviceID, sessionID string) {
	now := m.now()
	m.ObserveSample(id, EVSample{PowerAt: now, EnergyAt: now, Connected: pluggedIn, PowerW: powerW, SessionWh: deliveredWh, RequestActive: requestActive, DeviceID: deviceID, SessionID: sessionID})
}

// ObserveSample retains measurement time and missing-counter state from the
// driver. Missing data cannot reset a session or erase a confirmed level.
func (m *Manager) ObserveSample(id string, sample EVSample) {
	pluggedIn, powerW, deliveredWh, requestActive, deviceID, sessionID := sample.Connected, sample.PowerW, sample.SessionWh, sample.RequestActive, sample.DeviceID, sample.SessionID
	if sample.PowerUnavailable {
		powerW = 0
		requestActive = true
	}
	m.sessionMu.Lock()
	var fired []events.Event
	var bus *events.Bus
	defer func() {
		m.sessionMu.Unlock()
		for _, event := range fired {
			bus.Publish(event)
		}
	}()
	deviceID, sessionID = strings.TrimSpace(deviceID), strings.TrimSpace(sessionID)
	// Endpoint identity can move to another charger without its name changing.
	if strings.HasPrefix(deviceID, "ep:") {
		deviceID = ""
	}
	if !sample.SessionWhUnavailable && (!finite(deliveredWh) || deliveredWh < 0) {
		return
	}

	m.mu.Lock()
	lp := m.byID[id]
	if lp == nil {
		m.mu.Unlock()
		return
	}
	m.refreshSessionCommitLocked(lp)
	previousDevice, previousSession := lp.sessionDeviceID, lp.sessionID
	wasPlugged := lp.pluggedIn
	regressed := pluggedIn && lp.pluggedIn && lp.energy != nil && lp.energy.counterRegressed(sample)
	var reconnectSoC *reconnectSoCState
	if pending := lp.reconnectSoC; pending != nil {
		switch {
		case !pluggedIn || regressed || pending.configGeneration != lp.configGeneration:
			lp.reconnectSoC = nil
		case deviceID != "" && deviceID != pending.deviceID:
			lp.reconnectSoC = nil
		case sessionID != "" && sessionID != pending.sessionID:
			lp.reconnectSoC = nil
		case deviceID == pending.deviceID && sessionID == pending.sessionID:
			reconnectSoC = pending
			lp.reconnectSoC = nil
		}
	}
	firstSessionProof := deviceID != "" && previousDevice == deviceID && previousSession == "" && sessionID != "" &&
		lp.pluggedIn && pluggedIn && !regressed
	changed := previousDevice != deviceID || (previousSession != sessionID && !firstSessionProof)
	// A changed session can arrive after an unseen unplug while core was
	// offline. Run the ordinary plug-in reset even if connected stayed true.
	if changed || regressed {
		lp.finishGoalChecked = false
		lp.finishGoalSaved = time.Time{}
		lp.finishGoalRetention = "unavailable"
		m.nextSessionGeneration++
		lp.sessionGeneration = m.nextSessionGeneration
		lp.pluggedIn = false
		lp.energy = nil
		lp.chargingSteadySince = time.Time{}
		lp.stoppedSince = time.Time{}
		lp.steadyRunArmed = false
		if lp.capacityFromCar {
			lp.VehicleCapacityWh = lp.baseCapacityWh
			lp.capacityFromCar = false
			lp.baseCapacityWh = 0
		}
	}
	lp.sessionDeviceID, lp.sessionID = deviceID, sessionID
	if lp.energy == nil {
		lp.energy = &sessionEnergy{}
	}
	if !pluggedIn {
		lp.energy = &sessionEnergy{}
	}
	counterWasKnown := lp.energy.counterKnown
	deliveredWh = lp.energy.observe(sample, m.now())
	if !counterWasKnown && lp.energy.counterKnown && lp.socConfirmed && lp.pluggedIn && lp.VehicleCapacityWh > 0 {
		// The first counter may include energy from before the owner entered
		// a level. Keep that correction while joining the measured time line.
		baseline := lp.energy.counterWh - lp.energy.integralAt(lp.energy.counterAt)
		lp.sessionPluginSoC -= baseline * DefaultChargeEfficiency / lp.VehicleCapacityWh
	}
	if changed {
		lp.chargingPeriodSince = time.Time{}
	}
	observeChargingPeriod(lp, sample, m.now())
	lp.powerWindow = sample.PowerWindow()
	lp.powerAt = sample.PowerAt
	if lp.powerAt.IsZero() {
		lp.powerAt = m.now()
	}
	lp.powerUnavailable = sample.PowerUnavailable
	confirmed := lp.socConfirmed && lp.pluggedIn
	m.mu.Unlock()

	if (!pluggedIn && (wasPlugged || changed)) || regressed {
		// Tombstone the hardware record. A later reconnect cannot resurrect a
		// level from before an observed unplug or a session-counter reset.
		if m.sessionStore != nil {
			for _, knownDevice := range []string{previousDevice, deviceID} {
				if knownDevice != "" {
					_ = m.sessionStore.SaveConfig(sessionKey(knownDevice), "{}")
				}
			}
		}
	}
	var restore *savedSession
	if pluggedIn && !confirmed && !regressed && !sample.SessionWhUnavailable && deviceID != "" && sessionID != "" && m.sessionStore != nil {
		if raw, ok := m.sessionStore.LoadConfig(sessionKey(deviceID)); ok {
			var saved savedSession
			if json.Unmarshal([]byte(raw), &saved) == nil && (saved.Version == 1 || saved.Version == 2) &&
				saved.DeviceID == deviceID && saved.SessionID == sessionID &&
				finite(saved.AnchorSoC) && finite(saved.ConfirmedAtWh) && saved.ConfirmedAtWh >= 0 &&
				sample.SessionWh >= saved.ConfirmedAtWh && finite(saved.CapacityWh) && saved.CapacityWh > 0 {
				efficiency := DefaultChargeEfficiency
				if saved.Version == 1 {
					efficiency = 1
				}
				confirmationWh := saved.ConfirmedAtWh
				if saved.EstimatedWh != nil && !saved.EstimatedAt.IsZero() && finite(*saved.EstimatedWh) && *saved.EstimatedWh >= confirmationWh {
					confirmationWh = *saved.EstimatedWh
				}
				atConfirmation := saved.AnchorSoC + confirmationWh*efficiency/saved.CapacityWh
				// Preserve the last confirmed level when migrating the old AC-only estimate.
				saved.AnchorSoC = atConfirmation - confirmationWh*DefaultChargeEfficiency/saved.CapacityWh
				if atConfirmation >= 0 && atConfirmation <= 1 {
					restore = &saved
				}
			}
		}
	}
	fired, bus = m.observe(id, pluggedIn, powerW, deliveredWh, requestActive)
	m.mu.Lock()
	lp = m.byID[id]
	persistReconnectSoC := false
	if restore != nil && lp.pluggedIn && lp.VehicleCapacityWh == restore.CapacityWh {
		if restore.EstimatedWh != nil && finite(*restore.EstimatedWh) && *restore.EstimatedWh >= restore.ConfirmedAtWh && !restore.EstimatedAt.IsZero() {
			lp.energy.floorWh, lp.energy.floorAt = *restore.EstimatedWh, restore.EstimatedAt
			deliveredWh = lp.energy.observe(sample, m.now())
			lp.deliveredWhSession = deliveredWh
		}
		lp.sessionPluginSoC = restore.AnchorSoC
		lp.currentSoC = estimateSoC(restore.AnchorSoC, deliveredWh, restore.CapacityWh)
		lp.socConfirmed = true
		lp.completionNotified = restore.CompletionNotified
		lp.socRetention = "session"
	} else if !lp.socConfirmed || deviceID == "" || sessionID == "" || m.sessionStore == nil {
		lp.socRetention = "unavailable"
	}
	if reconnectSoC != nil && lp.pluggedIn && lp.configGeneration == reconnectSoC.configGeneration {
		capacityMatches := lp.VehicleCapacityWh == reconnectSoC.vehicleCapacityWh
		if reconnectSoC.capacityFromCar {
			capacityMatches = lp.VehicleCapacityWh == reconnectSoC.baseCapacityWh
		}
		if capacityMatches {
			if reconnectSoC.capacityFromCar {
				lp.VehicleCapacityWh = reconnectSoC.vehicleCapacityWh
				lp.baseCapacityWh = reconnectSoC.baseCapacityWh
				lp.capacityFromCar = true
			}
			lp.sessionPluginSoC = reconnectSoC.anchorSoC
			lp.currentSoC = estimateSoC(reconnectSoC.anchorSoC, deliveredWh, reconnectSoC.vehicleCapacityWh)
			lp.socConfirmed = true
			lp.socConfirmedAt = reconnectSoC.confirmedAt
			lp.vehicleAnchored = reconnectSoC.vehicleAnchored
			lp.socRetention = "unavailable"
			persistReconnectSoC = true
		}
	}
	// Bound unsaved progress without writing state.db on every control tick.
	// At 75 kWh, 30 Wh is 0.036 percentage points after charging loss. A stop,
	// user correction or failed save still gets an immediate checkpoint.
	progressChanged := lp.deliveredWhSession != lp.lastSavedEnergyWh
	checkpointDue := math.Abs(lp.deliveredWhSession-lp.lastSavedEnergyWh) >= 30 ||
		m.now().Sub(lp.lastSavedEnergyAt) >= 30*time.Second || lp.currentPowerW == 0
	saveProgress := lp.socConfirmed && lp.sessionID != "" && lp.energy.counterKnown &&
		(lp.socRetention != "session" || (lp.energy.source == "power" && progressChanged && checkpointDue))
	m.mu.Unlock()
	if persistReconnectSoC || saveProgress {
		m.persistSession(id)
	}
	if firstSessionProof && confirmed {
		// The driver can first verify a session when charging starts. Preserve
		// the level the owner entered while waiting and now make it durable.
		m.persistSession(id)
	}
	m.retainFinishGoal(id)
	_ = m.flushManualHold(id)
}

// Caller holds Manager.mu and sessionMu. Only the memory-only writer exposes
// committed snapshots. An older anchor must not confirm a newer user edit.
func (m *Manager) refreshSessionCommitLocked(lp *loadpointRuntime) {
	reader, ok := m.sessionStore.(interface {
		CommittedConfig(string) (string, uint64, bool)
	})
	if !ok || !lp.socConfirmed || lp.sessionDeviceID == "" || lp.sessionID == "" {
		return
	}
	raw, committedSeq, found := reader.CommittedConfig(sessionKey(lp.sessionDeviceID))
	if !found || committedSeq == 0 || committedSeq <= lp.lastSessionCommitSeq {
		return
	}
	var saved savedSession
	if json.Unmarshal([]byte(raw), &saved) != nil || saved.Version != 2 || saved.DeviceID != lp.sessionDeviceID ||
		saved.SessionID != lp.sessionID || saved.AnchorSoC != lp.sessionPluginSoC || saved.CapacityWh != lp.VehicleCapacityWh {
		return
	}
	wh := saved.ConfirmedAtWh
	if saved.EstimatedWh != nil && *saved.EstimatedWh > wh {
		wh = *saved.EstimatedWh
	}
	lp.lastSavedEnergyWh, lp.lastSavedEnergyAt = wh, m.now()
	lp.lastSessionCommitSeq = committedSeq
	lp.socRetention = "session"
}

// persistSession runs outside Manager.mu, but sessionMu serializes it with
// observations, unplug and user edits. A slow write cannot block API reads or
// allow an older edit to overwrite a newer one.
func (m *Manager) persistSession(id string) {
	m.mu.RLock()
	lp := m.byID[id]
	if lp == nil {
		m.mu.RUnlock()
		return
	}
	record := savedSession{Version: 2, DeviceID: lp.sessionDeviceID, SessionID: lp.sessionID,
		AnchorSoC: lp.sessionPluginSoC, ConfirmedAtWh: lp.deliveredWhSession,
		CapacityWh: lp.VehicleCapacityWh, CompletionNotified: lp.completionNotified}
	if lp.energy != nil && lp.energy.counterKnown {
		record.ConfirmedAtWh = lp.energy.counterWh
		if lp.deliveredWhSession > lp.energy.counterWh {
			value := lp.deliveredWhSession
			record.EstimatedWh = &value
			record.EstimatedAt = lp.energy.floorAt
			if lp.energy.coverageAt.After(record.EstimatedAt) {
				record.EstimatedAt = lp.energy.coverageAt
			}
		}
	}
	eligible := lp.pluggedIn && lp.socConfirmed && lp.energy != nil && lp.energy.counterKnown && record.DeviceID != "" && record.SessionID != "" &&
		finite(record.AnchorSoC) && finite(record.ConfirmedAtWh) && record.ConfirmedAtWh >= 0 &&
		finite(record.CapacityWh) && record.CapacityWh > 0
	m.mu.RUnlock()
	retention := "unavailable"
	if eligible && m.sessionStore != nil {
		b, err := json.Marshal(record)
		if err == nil {
			err = m.sessionStore.SaveConfig(sessionKey(record.DeviceID), string(b))
		}
		retention = "session"
		if err != nil {
			retention = "error"
			if persistencePending(err) {
				retention = "pending"
			}
		}
	}
	m.mu.Lock()
	if lp := m.byID[id]; lp != nil {
		lp.socRetention = retention
		if retention == "session" {
			lp.lastSavedEnergyWh = lp.deliveredWhSession
			lp.lastSavedEnergyAt = m.now()
		}
	}
	m.mu.Unlock()
}

// observeConnectionProof handles a lost socket without inventing a cable
// edge or refreshing the last physical observation. A fresh Boot alone does
// not prove the same car. Charge now keeps its power and checks the next
// hardware proof (restoreManualHoldForSession).
func (m *Manager) observeConnectionProof(id string, generation uint64, unknown bool) {
	m.sessionMu.Lock()
	defer m.sessionMu.Unlock()
	m.mu.Lock()
	lp := m.byID[id]
	if lp == nil {
		m.mu.Unlock()
		return
	}
	changed := generation != 0 && lp.connectionGeneration != 0 && generation != lp.connectionGeneration
	if generation != 0 {
		lp.connectionGeneration = generation
	}
	if unknown || changed {
		// A fresh cached power sample cannot prove charging across a lost
		// connection. Reset this even when no session identity is known.
		lp.chargingPeriodSince = time.Time{}
	}
	if (!unknown && !changed) || (!changed && lp.sessionDeviceID == "" && lp.sessionID == "") {
		m.mu.Unlock()
		return
	}
	previousDevice := lp.sessionDeviceID
	if lp.socConfirmed && lp.sessionDeviceID != "" && lp.sessionID != "" {
		lp.reconnectSoC = &reconnectSoCState{
			deviceID: lp.sessionDeviceID, sessionID: lp.sessionID,
			anchorSoC: lp.sessionPluginSoC, confirmedAt: lp.socConfirmedAt,
			vehicleCapacityWh: lp.VehicleCapacityWh, baseCapacityWh: lp.baseCapacityWh,
			configGeneration: lp.configGeneration, capacityFromCar: lp.capacityFromCar,
			vehicleAnchored: lp.vehicleAnchored,
		}
	}
	lp.sessionDeviceID, lp.sessionID = "", ""
	m.nextSessionGeneration++
	lp.sessionGeneration = m.nextSessionGeneration
	lp.socConfirmed = false
	lp.socRetention = "unavailable"
	if lp.capacityFromCar {
		lp.VehicleCapacityWh = lp.baseCapacityWh
		lp.capacityFromCar = false
		lp.baseCapacityWh = 0
	}
	anchor := lp.PluginSoC
	if anchor <= 0 {
		anchor = units.DefaultPluginSoC
	}
	lp.sessionPluginSoC = anchor
	lp.currentSoC = estimateSoC(anchor, lp.deliveredWhSession, lp.VehicleCapacityWh)
	lp.chargingSteadySince = time.Time{}
	lp.stoppedSince = time.Time{}
	lp.steadyRunArmed = false
	lp.notRequestingSince = time.Time{}
	lp.chargingDeclined = false
	lp.declineRetriedAt = time.Time{}
	lp.completionNotified = false
	m.mu.Unlock()
	if m.sessionStore != nil && previousDevice != "" {
		_ = m.sessionStore.SaveConfig(sessionKey(previousDevice), "{}")
	}
}
