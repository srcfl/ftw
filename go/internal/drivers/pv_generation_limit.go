package drivers

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// PVGenerationLimit proves a generation ceiling in integer watts, with a
// configured release ceiling. It does not describe export or inverter AC caps.
type PVGenerationLimit struct {
	Token      string
	MinW, MaxW float64
}

func (d *LuaDriver) clearPVGenerationLimit() {
	d.pvProofMu.Lock()
	defer d.pvProofMu.Unlock()
	d.pvProofEpoch++
	d.pvProof = PVGenerationLimit{}
}

// Caller holds the VM lock after successful init. The digest comes from the
// same bytes passed to DoString, never a second read of the driver path.
func (d *LuaDriver) refreshPVGenerationLimit() {
	d.pvProofMu.Lock()
	defer d.pvProofMu.Unlock()
	// The second reviewed version adds configured serial identity and a version
	// bump; its generation-limit and release commands are unchanged. The third
	// (2.2.0) changes battery dispatch only: the EnergyHub cap, the measured
	// ESO scale and per-ESO metrics. Its pplim commands are byte for byte the
	// second version's. The fourth (2.2.1) changes only how SoC is read. The
	// fifth (2.3.0) sends one command at a time: a limit the hub cannot take
	// yet waits, the latest one wins, and an accepted limit is repeated once a
	// minute instead of on every tick. The pplim values are unchanged.
	switch d.loadedSourceSHA256 {
	case "c04d137d595ba50b8c6178c82d917b115dbe9a7cbd2cf671ef2660e871f96de3",
		"81de3c2f78618f4a30994b0397f4b6b4b56273a33946ae2d23f75a27698bc399",
		"1d5d15f7867874364efff98016ae2c4d9a29dcef93a9651d09c2597837dc60e9",
		"ff22fc32cd2b8c00b7e616dab614e28aa9d37e74cbb4f4f089b64200320b1699",
		"b1bd6c2ec45a4a5064fe6c272356cfddfa17298788ab2893ec99cb3d5147d5f2":
	default:
		return
	}
	if d.Env.MQTT == nil || d.initConfig["_supports_pv_curtail"] != true {
		return
	}
	w, err := strconv.ParseFloat(fmt.Sprint(d.initConfig["pplim_release_w"]), 64)
	if err != nil || math.IsNaN(w) || math.IsInf(w, 0) || w < 2 || w > math.MaxInt32 {
		return
	}
	w = math.Floor(w)
	d.pvProof = PVGenerationLimit{Token: fmt.Sprintf("%s/%d/%.0f", d.loadedSourceSHA256, d.pvProofEpoch, w), MinW: 2, MaxW: w}
}

func (d *LuaDriver) PVGenerationLimit() PVGenerationLimit {
	d.pvProofMu.RLock()
	defer d.pvProofMu.RUnlock()
	return d.pvProof
}

func (r *Registry) PVGenerationLimit(name string) PVGenerationLimit {
	r.mu.Lock()
	defer r.mu.Unlock()
	rd := r.rec[name]
	if rd == nil || rd.readOnly || rd.cfg.Disabled || rd.cfg.ObserveOnly || rd.cfg.BatteryTelemetryOnly || !rd.cfg.SupportsPVCurtail {
		return PVGenerationLimit{}
	}
	s := rd.controlStatus()
	if s.Blocked || s.RecoveryPending {
		return PVGenerationLimit{}
	}
	l, ok := rd.driver.(*luaRuntime)
	if !ok {
		return PVGenerationLimit{}
	}
	proof := l.PVGenerationLimit()
	if proof.Token != "" {
		proof.Token = fmt.Sprintf("%d/%s", s.Generation, proof.Token)
	}
	return proof
}

// LiftsPVLimit reports whether a successful curtail_disable lifts the running
// driver's PV limit. The Ferroamp driver without pplim_release_w answers with
// success but sends nothing, and the EnergyHub keeps its last limit.
func (r *Registry) LiftsPVLimit(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	rd := r.rec[name]
	if rd == nil {
		return false
	}
	if rd.catalogID != "ferroamp" {
		return true
	}
	// The driver rounds down to whole watts and sends nothing at 0.
	w, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(rd.cfg.Config["pplim_release_w"])), 64)
	return err == nil && w >= 1
}
