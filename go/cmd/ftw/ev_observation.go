package main

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/srcfl/ftw/go/internal/loadpoint"
	"github.com/srcfl/ftw/go/internal/ocpp"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// A missing or stale cloud response is not an unplug. Keep the last session
// until a fresh, valid reading reports the connection has ended.
func currentEVSample(r *telemetry.DerReading, health *telemetry.DriverHealth, watchdog time.Duration, now time.Time, ocppOnline bool, deviceID string) (loadpoint.EVSample, bool) {
	if watchdog <= 0 {
		watchdog = time.Minute
	}
	if r == nil || r.UpdatedAt.IsZero() || now.Sub(r.UpdatedAt) > watchdog {
		return loadpoint.EVSample{}, false
	}
	var d struct {
		ConnectionGeneration uint64   `json:"connection_generation"`
		ConnectionUnknown    bool     `json:"connection_unknown"`
		Connected            *bool    `json:"connected"`
		SessionWh            *float64 `json:"session_wh"`
		RequestActive        *bool    `json:"request_active"`
		SessionID            string   `json:"session_id"`
		PowerAt              string   `json:"power_observed_at"`
		PowerMaxAgeS         int      `json:"power_max_age_s"`
		EnergyAt             string   `json:"energy_observed_at"`
		LimitA               *float64 `json:"current_limit_a"`
		LimitedBy            string   `json:"current_limited_by"`
	}
	if json.Unmarshal(r.Data, &d) != nil || (d.SessionWh != nil && *d.SessionWh < 0) {
		return loadpoint.EVSample{}, false
	}
	if d.ConnectionUnknown {
		return loadpoint.EVSample{ConnectionUnknown: true, ConnectionGeneration: d.ConnectionGeneration}, true
	}
	if d.Connected == nil || (!ocppOnline && (health == nil || !health.TelemetryLive())) {
		return loadpoint.EVSample{}, false
	}
	active := true
	if d.RequestActive != nil {
		active = *d.RequestActive
	}
	sample := loadpoint.EVSample{ConnectionGeneration: d.ConnectionGeneration, PowerW: r.RawW,
		PowerAt: r.UpdatedAt, PowerMaxAge: time.Duration(min(max(d.PowerMaxAgeS, 0), 180)) * time.Second, Connected: *d.Connected, RequestKnown: d.RequestActive != nil, RequestActive: active, DeviceID: deviceID, SessionID: d.SessionID,
		SessionWhUnavailable: d.SessionWh == nil, LoadBalancerHold: loadpoint.LoadBalancerHoldsStart(d.LimitA, d.LimitedBy)}
	_, powerKnown := telemetry.ControlPowerObservation(sample.PowerW, r.Data, r.UpdatedAt)
	sample.PowerUnavailable = !powerKnown
	if d.SessionWh != nil {
		sample.SessionWh = *d.SessionWh
	}
	if d.PowerAt != "" {
		at, err := time.Parse(time.RFC3339Nano, d.PowerAt)
		sample.PowerAt = at
		sample.PowerUnavailable = sample.PowerUnavailable || err != nil || at.After(now.Add(time.Second)) || (now.Sub(at) > sample.PowerWindow() && r.RawW > 0)
	}
	if d.EnergyAt != "" {
		at, err := time.Parse(time.RFC3339Nano, d.EnergyAt)
		sample.EnergyAt = at
		sample.SessionWhUnavailable = sample.SessionWhUnavailable || err != nil || at.After(now.Add(time.Second))
	}
	return sample, true
}

// OCPP has no driver registry entry. Only the current adopted charger's
// BootNotification supplies hardware identity; its dialled name is an address.
func currentOCPPDeviceID(h *ocpp.Handler, name string) string {
	ident, ok := h.CurrentIdentity(name)
	if !ok || ident.Serial == "" {
		return ""
	}
	dev := ocppDevice(name, ident)
	return state.ResolveDeviceID(dev.Make, dev.Serial, "", "")
}

// ocppDevice is the device a loadpoint name stands for. An outlet of a
// dual-outlet charger ("<id>:<n>") is keyed by the box's identity plus its
// connector: stable hardware identity, and apart from the other outlet, so
// two cars on one box keep their own saved offer, energy and history.
func ocppDevice(name string, ident ocpp.ChargerIdentity) state.Device {
	serial, endpoint := ident.Serial, "ocpp://"+ident.ID
	if ident.Connector > 0 {
		suffix := "#connector-" + strconv.Itoa(ident.Connector)
		if serial != "" {
			serial += suffix
		}
		endpoint += suffix
	}
	return state.Device{DriverName: name, Make: ident.Vendor, Serial: serial, Endpoint: endpoint}
}
