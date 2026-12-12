package config

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// FixedCharger describes a driver that can only start at its full setting
// or stop. It is derived for setup and diagnostics, never saved as authority.
type FixedCharger struct {
	Amps         int     `json:"amps"`
	Phases       int     `json:"phases"`
	RequiredW    float64 `json:"required_w"`
	StepW        float64 `json:"step_w"`
	Problem      string  `json:"problem,omitempty"`
	SiteMaxW     float64 `json:"site_max_w,omitempty"`
	SetupProblem string  `json:"setup_problem,omitempty"`
}

// FixedChargers follows the signed drivers' configuration, not the name
// an owner gives a charger. A site may have both kinds of MQTT charger.
func (c *Config) FixedChargers() map[string]FixedCharger {
	var out map[string]FixedCharger
	for _, d := range c.Drivers {
		if d.Disabled || d.Name == "" {
			continue
		}
		maxA, phases, defaultA := 80, 3, 0
		switch filepath.Base(d.Lua) {
		case "home_assistant_charger.lua":
			if d.Config["on_off"] != true {
				continue
			}
		case "myenergi_zappi.lua":
			maxA, phases, defaultA = 32, 1, 32
		default:
			continue
		}
		number := func(key string, defaultValue int) int {
			v := d.Config[key]
			if v == nil || v == "" {
				return defaultValue
			}
			n, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
			if err != nil || n < 1 || n > 80 || math.Trunc(n) != n {
				return 0
			}
			return int(n)
		}
		amps := number("max_a", defaultA)
		phases = number("phases", phases)
		f := FixedCharger{Amps: amps, Phases: phases}
		v := c.Fuse.Voltage
		if v <= 0 {
			v = 230
		}
		switch {
		case amps < 6 || amps > maxA || (phases != 1 && phases != 3):
			f.Problem = "Check the maximum current and charging phases in Settings > Devices against the charger."
		case c.Fuse.Phases == 1 && phases == 3:
			f.Problem = "The charger uses three phases but the site has one. Check the installation settings."
		case c.Fuse.MaxAmps > 0 && float64(amps) > c.Fuse.MaxAmps:
			f.Problem = fmt.Sprintf("The charger needs %d A per phase and the site allows %g A. Check the charger setting and its actual limit.", amps, c.Fuse.MaxAmps)
		default:
			// Both drivers test the order at 230 V AND check the current cap
			// computed at site voltage. Their setup guide budgets at least 240 V.
			a := float64(amps * phases)
			f.RequiredW = math.Ceil(a * math.Max(230, v))
			f.StepW = math.Ceil(a * math.Max(240, v))
			// A saved full step can already start the charger. Keep it when
			// only the minimum needs repair, even on a 16 A service.
			for _, lp := range c.Loadpoints {
				if lp.DriverName == d.Name && lp.PhaseMode == fmt.Sprintf("%dp", phases) &&
					lp.MaxChargeW >= f.RequiredW && lp.MaxChargeW < f.StepW &&
					slices.Equal(lp.AllowedStepsW, []float64{0, lp.MaxChargeW}) {
					f.StepW = lp.MaxChargeW
				}
			}
			// The planning allowance is optional. On a service rated for
			// exactly the driver's full current it may exceed the site limit.
			// Never offer a step below what the driver can actually start.
			siteW := math.Floor(c.Fuse.MaxAmps) * v * float64(phases)
			if c.Fuse.MaxAmps > 0 && f.StepW >= siteW {
				f.SiteMaxW = siteW
				switch {
				case f.RequiredW > siteW:
					f.SetupProblem = fmt.Sprintf("The charger needs at least %g W. The site allows %g W on these phases. Check the charger's current and phase settings. Keep the site limits in place.", f.RequiredW, siteW)
				case f.StepW > siteW:
					f.StepW = f.RequiredW
				}
			}
		}
		if out == nil {
			out = make(map[string]FixedCharger)
		}
		out[d.Name] = f
	}
	return out
}

const fixedWarning = "Start/stop charger "

func (c *Config) warnFixedChargers() {
	fixed := c.FixedChargers()
	warnings := make([]string, 0, len(c.LoadpointWarnings))
	for _, w := range c.LoadpointWarnings {
		if !strings.HasPrefix(w, fixedWarning) {
			warnings = append(warnings, w)
		}
	}
	for _, lp := range c.Loadpoints {
		f, ok := fixed[lp.DriverName]
		if !ok {
			continue
		}
		problem := f.Problem
		if problem == "" {
			valid := lp.PhaseMode == fmt.Sprintf("%dp", f.Phases) && lp.MinChargeW == lp.MaxChargeW && lp.MaxChargeW >= f.RequiredW
			for _, w := range lp.AllowedStepsW {
				if w != 0 && w != lp.MaxChargeW {
					valid = false
				}
			}
			if !valid || !slices.Contains(lp.AllowedStepsW, lp.MaxChargeW) || (f.SiteMaxW > 0 && lp.MinChargeW > f.SiteMaxW) {
				if f.SetupProblem != "" {
					problem = f.SetupProblem
				} else if f.SiteMaxW > 0 && lp.MaxChargeW > f.SiteMaxW {
					problem = fmt.Sprintf("The saved %g W step exceeds the site's %g W limit. Review the %g W step in Settings > Chargers.", lp.MaxChargeW, f.SiteMaxW, f.StepW)
				} else {
					problem = fmt.Sprintf("The driver needs at least %g W and %d A per phase. Review the single %g W step in Settings > Chargers. Current maximum %g W.", f.RequiredW, f.Amps, f.StepW, lp.MaxChargeW)
				}
			}
		}
		if problem != "" {
			warnings = append(warnings, fmt.Sprintf("%s%q. %s", fixedWarning, lp.ID, problem))
		}
	}
	c.LoadpointWarnings = warnings
}
