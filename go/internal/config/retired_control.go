package config

import "encoding/json"

// removedPlannerMode is the planner.mode FTW no longer has. Validate turns
// it into passive_arbitrage on every load and save.
const removedPlannerMode = "cheap_charge"

// retiredControlSettings reads removed control settings from YAML or a
// stored document. The typed Config no longer has a place for them.
//
// planner.legacy_dispatch, and planner.use_energy_dispatch before it, chose a
// path that chased the plan's grid target. Every site now follows the plan's
// energy budget, so both keys are dropped.
//
// batteries.<name>.weight was meant for the removed weighted mode, which never
// received it. It steered nothing, so it is dropped without a notice.
type retiredControlSettings struct {
	Planner *struct {
		LegacyDispatch    any `yaml:"legacy_dispatch" json:"legacy_dispatch"`
		UseEnergyDispatch any `yaml:"use_energy_dispatch" json:"use_energy_dispatch"`
	} `yaml:"planner" json:"planner"`
}

// applyRetiredControl says once which removed setting no longer counts, and
// when Validate is about to turn a removed planner.mode into its replacement.
func (c *Config) applyRetiredControl(legacy retiredControlSettings) {
	if c.Planner != nil && c.Planner.Mode == removedPlannerMode {
		c.Retired = append(c.Retired,
			"planner.mode cheap_charge was removed; FTW plans in passive_arbitrage instead.")
	}
	if p := legacy.Planner; p != nil && (p.LegacyDispatch != nil || p.UseEnergyDispatch != nil) {
		c.Retired = append(c.Retired,
			"planner.legacy_dispatch and planner.use_energy_dispatch were removed; the batteries follow the plan's energy budget.")
	}
}

// storedRetiredControl names the removed control settings a stored document
// still carries.
func storedRetiredControl(saved map[string]json.RawMessage) []string {
	var removed []string
	var planner map[string]json.RawMessage
	if json.Unmarshal(saved["planner"], &planner) == nil {
		for _, key := range []string{"legacy_dispatch", "use_energy_dispatch"} {
			if _, ok := planner[key]; ok {
				removed = append(removed, "planner."+key)
			}
		}
		var mode string
		if json.Unmarshal(planner["mode"], &mode) == nil && mode == removedPlannerMode {
			removed = append(removed, "planner.mode cheap_charge, now passive_arbitrage")
		}
	}
	var batteries map[string]map[string]json.RawMessage
	if json.Unmarshal(saved["batteries"], &batteries) == nil {
		for _, battery := range batteries {
			if _, ok := battery["weight"]; ok {
				removed = append(removed, "battery weights of the removed weighted mode")
				break
			}
		}
	}
	return removed
}
