package ocpp

// Capability discovery: can this charger be steered, or does it only meter?
//
// OCPP 1.6 chargers advertise feature profiles through the
// SupportedFeatureProfiles configuration key; SmartCharging in that list is
// what makes SetChargingProfile work. 2.0.1 models the same fact as the
// SmartChargingCtrlr component's Available variable. FTW probes once per
// charger (re-trying on every connect/boot until an answer arrives), records
// the raw answer, and derives a tri-state verdict: steerable, telemetry-only,
// or unknown.
//
// The verdict is advisory, never a gate. Commands are still attempted and
// refusals handled empirically by the actuation tracker — a charger that
// misreports its own capabilities cannot lock itself out of control. What the
// verdict buys is honesty up front: the Chargers tab can say "telemetry only"
// before the operator binds a charger the planner will never steer.

import (
	"log/slog"
	"strings"

	ocpp16 "github.com/lorenzodonini/ocpp-go/ocpp1.6"
	"github.com/lorenzodonini/ocpp-go/ocpp1.6/core"
	ocpp201 "github.com/lorenzodonini/ocpp-go/ocpp2.0.1"
	"github.com/lorenzodonini/ocpp-go/ocpp2.0.1/provisioning"
	types201 "github.com/lorenzodonini/ocpp-go/ocpp2.0.1/types"
)

// profilesIncludeSmartCharging reports whether a SupportedFeatureProfiles
// CSV names SmartCharging. Vendors vary in spacing and case.
func profilesIncludeSmartCharging(csv string) bool {
	for _, p := range strings.Split(csv, ",") {
		if strings.EqualFold(strings.TrimSpace(p), "SmartCharging") {
			return true
		}
	}
	return false
}

// probeFeatureProfiles16 asks a 1.6 charge point for its feature profiles.
// Async: the library delivers the confirmation on its own goroutine.
func probeFeatureProfiles16(cs ocpp16.CentralSystem, h *Handler, id string, sockets *socketSessions) {
	alias, err := sockets.currentID(id)
	if err != nil {
		h.probeFinished(id)
		return
	}
	err = cs.GetConfiguration(alias, func(conf *core.GetConfigurationConfirmation, err error) {
		_, _ = boundCall(sockets, alias, func(id string) (bool, error) {
			defer h.probeFinished(id)
			if err != nil || conf == nil {
				slog.Info("ocpp: charger did not answer GetConfiguration — control capability stays unknown",
					"charger", id, "err", err)
				return false, nil
			}
			switches := false
			for _, kv := range conf.ConfigurationKey {
				if kv.Key == "ConnectorSwitch3to1PhaseSupported" && kv.Value != nil {
					switches = isTrue(*kv.Value)
				}
			}
			h.setSwitchesPhases(id, switches)
			for _, kv := range conf.ConfigurationKey {
				if kv.Key == "SupportedFeatureProfiles" && kv.Value != nil {
					h.setControlCapability(id, *kv.Value, profilesIncludeSmartCharging(*kv.Value))
					return true, nil
				}
			}
			slog.Info("ocpp: charger answered GetConfiguration without SupportedFeatureProfiles — control capability stays unknown",
				"charger", id)

			return true, nil
		})
	}, []string{"SupportedFeatureProfiles", "ConnectorSwitch3to1PhaseSupported"})
	if err != nil {
		// The request never left, so no callback will clear the marker.
		h.probeFinished(id)
		slog.Warn("ocpp: GetConfiguration send failed", "charger", id, "err", err)
	}
}

// probeSmartChargingV201 asks a 2.0.1 station whether SmartChargingCtrlr is
// available — the 2.0.1 shape of the SmartCharging feature profile.
func probeSmartChargingV201(csms ocpp201.CSMS, h *Handler, id string, sockets *socketSessions) {
	alias, err := sockets.currentID(id)
	if err != nil {
		h.probeFinished(id)
		return
	}
	err = csms.GetVariables(alias, func(resp *provisioning.GetVariablesResponse, err error) {
		_, _ = boundCall(sockets, alias, func(id string) (bool, error) {
			defer h.probeFinished(id)
			if err != nil || resp == nil || len(resp.GetVariableResult) == 0 {
				slog.Info("ocpp: station did not answer GetVariables — control capability stays unknown",
					"charger", id, "err", err)
				return false, nil
			}
			r := resp.GetVariableResult[0]
			switches := false
			for _, v := range resp.GetVariableResult {
				switch {
				case v.Variable.Name == "Available":
					r = v
				case v.Variable.Name == "Phases3to1" && v.AttributeStatus == provisioning.GetVariableStatusAccepted:
					switches = isTrue(v.AttributeValue)
				}
			}
			h.setSwitchesPhases(id, switches)
			if r.AttributeStatus != provisioning.GetVariableStatusAccepted {
				slog.Info("ocpp: SmartChargingCtrlr not reported — control capability stays unknown",
					"charger", id, "status", r.AttributeStatus)
				return false, nil
			}
			available := isTrue(r.AttributeValue)
			h.setControlCapability(id, "SmartChargingCtrlr.Available="+strings.TrimSpace(r.AttributeValue), available)

			return true, nil
		})
	}, []provisioning.GetVariableData{{
		Component: types201.Component{Name: "SmartChargingCtrlr"},
		Variable:  types201.Variable{Name: "Available"},
	}, {
		Component: types201.Component{Name: "SmartChargingCtrlr"},
		Variable:  types201.Variable{Name: "Phases3to1"},
	}})
	if err != nil {
		h.probeFinished(id)
		slog.Warn("ocpp: GetVariables send failed", "charger", id, "err", err)
	}
}

func isTrue(v string) bool { return strings.EqualFold(strings.TrimSpace(v), "true") }

// setSwitchesPhases records whether a charger can switch from three phases
// to one when a profile names one.
func (h *Handler) setSwitchesPhases(id string, switches bool) {
	h.mu.Lock()
	h.chargersLocked(id).switchesPhases = switches
	h.mu.Unlock()
	if !switches {
		slog.Info("ocpp: charger cannot switch phases — FTW runs it on its wired phases", "charger", id)
	}
}

// SwitchesPhases reports whether a charger, or the charger behind one of its
// outlets, said it can switch from three phases to one. Only such a charger
// drops to one phase when a limit names one: a limit in amps is per phase,
// so any other charger keeps it on every phase the car draws on. A charger
// that has not said so, or not answered, cannot.
func (h *Handler) SwitchesPhases(name string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	id, _ := h.resolveLocked(name)
	s, ok := h.chargers[id]
	return ok && s.switchesPhases
}
