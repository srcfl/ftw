package config

import (
	"fmt"
	"slices"
)

// ChargerCheck is safe to show with live and health reads. Use only fixed
// text here. Neither a device's messages nor settings belong in this view.
type ChargerCheck struct {
	Code    string `json:"code" cbor:"code"`
	Message string `json:"message" cbor:"message"`
	Next    string `json:"next" cbor:"next"`
}

func (f FixedCharger) needsReview(lp Loadpoint) bool {
	if lp.PhaseMode != fmt.Sprintf("%dp", f.Phases) || lp.MinChargeW != lp.MaxChargeW ||
		lp.MaxChargeW < f.RequiredW || (f.SiteMaxW > 0 && lp.MaxChargeW > f.SiteMaxW) ||
		!slices.Contains(lp.AllowedStepsW, lp.MaxChargeW) {
		return true
	}
	for _, w := range lp.AllowedStepsW {
		if w != 0 && w != lp.MaxChargeW {
			return true
		}
	}
	return false
}

// CheckCharging explains a decision, not a measurement. A nil profile means
// an ordinary charger. A nil point means the driver has not been added yet.
func CheckCharging(f *FixedCharger, lp *Loadpoint, reason string, stopped bool) *ChargerCheck {
	if stopped && reason == "site_meter_stale" {
		return &ChargerCheck{"site_meter_stale", "FTW stopped charging because the site meter has no fresh reading.", "Check the meter connection in Settings > Devices."}
	}
	if f != nil {
		switch {
		case f.Problem != "" || f.SetupProblem != "":
			return &ChargerCheck{"check_device", "FTW cannot find a valid charging step for this device.", "Check the charger current and phases in Settings > Devices. Keep the site limits in place."}
		case lp == nil:
			return &ChargerCheck{"add_charger", "A start/stop charger still needs to be added.", "Open Settings > Chargers and choose Add charger. Keep the existing device."}
		case f.needsReview(*lp):
			return &ChargerCheck{"review_step", "The saved settings do not match a charger that can only start or stop.", "Review the full step in Settings > Chargers. Keep the device and site limits in place."}
		}
	}
	if !stopped {
		return nil
	}
	switch reason {
	case "fuse_limit", "import_limit":
		limit := "site power limit"
		if reason == "import_limit" {
			limit = "import limit"
		}
		if f != nil && f.OwnBalancing && f.StartW > 0 && reason == "fuse_limit" {
			return &ChargerCheck{reason, "FTW is waiting for room for this charger's lowest current under the site power limit.", "FTW checks again automatically. If FTW keeps stopping the charger, set the charger's own grid limit at least 1 A below FTW's main fuse."}
		}
		if f != nil {
			return &ChargerCheck{reason, "FTW is waiting for the full charging step to fit under the " + limit + ".", "FTW checks again automatically. Other loads can keep this charger waiting."}
		}
		return &ChargerCheck{reason, "The next charging step does not fit under the " + limit + ".", "FTW checks again automatically."}
	case "charger_limit", "below_phase_minimum":
		if f != nil {
			return &ChargerCheck{"full_step_required", "This charger can only start or stop. The request does not match its full step.", "Review the request under Charge now."}
		}
	case "fuse_cooldown":
		return &ChargerCheck{"fuse_cooldown", "FTW is waiting after a site power limit.", "FTW checks again automatically."}
	case "off_grid":
		return &ChargerCheck{"off_grid", "FTW has paused charging while the home is off grid.", "Check the grid status on Overview."}
	}
	return nil
}
