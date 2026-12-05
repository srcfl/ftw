package mpc

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// DiagnosticSlot joins the per-slot inputs the DP saw with the action
// it chose. One row per horizon slot, indexed from 0 at the slot
// containing "now". The UI renders this as the per-slot explainability
// table so operators can answer "why did the planner charge at 21:00?".
type DiagnosticSlot struct {
	ExecutionStartMs int64 `json:"execution_start_ms,omitempty"`
	Idx              int   `json:"idx"`
	SlotStartMs      int64 `json:"slot_start_ms"`
	SlotEndMs        int64 `json:"slot_end_ms"`
	LenMin           int   `json:"len_min"`

	// Inputs
	PriceOre float64 `json:"price_ore"` // consumer total (spot + tariff + VAT)
	SpotOre  float64 `json:"spot_ore"`  // raw spot — used for export revenue
	PVW      float64 `json:"pv_w"`      // site-signed (≤ 0 when producing)
	LoadW    float64 `json:"load_w"`
	// The slot's grid limits (W, 0 = none). A plan that spills PV holds
	// grid_w at max_export_w; without it the spill cannot be checked.
	MaxImportW float64 `json:"max_import_w,omitempty"`
	MaxExportW float64 `json:"max_export_w,omitempty"`

	// Source and local availability time for the rows consulted to build this
	// slot. Synthetic price rows use their creation time. WeatherRow is not full
	// PV provenance: learned models, defaults, residual correction, blending,
	// and a Go-DP downside adjustment may also shape PVW. These times are not
	// provider issue times or model revisions. InputProvenanceSchema on the
	// parent distinguishes a current row with missing data from a legacy row.
	PriceInputSource        string `json:"price_input_source,omitempty"`
	PriceInputAvailableAtMs int64  `json:"price_input_available_at_ms,omitempty"`
	WeatherRowSource        string `json:"weather_row_source,omitempty"`
	WeatherRowAvailableAtMs int64  `json:"weather_row_available_at_ms,omitempty"`

	// Outputs
	BatteryW        float64 `json:"battery_w"`
	GridW           float64 `json:"grid_w"`
	SoC             float64 `json:"soc"` // 0–1 at END of slot
	CostOre         float64 `json:"cost_ore"`
	Reason          string  `json:"reason"`
	EMSMode         string  `json:"ems_mode"`
	PVLimitW        float64 `json:"pv_limit_w,omitempty"`
	PVCurtailActive bool    `json:"pv_curtail_active,omitempty"`
	PVSpillW        float64 `json:"pv_spill_w,omitempty"`

	// EV outputs — present only when the plan included a loadpoint.
	// `omitempty` + the web renderer's `lpActive` gate mean plans
	// without an EV look identical to the pre-loadpoint diagnostic
	// shape; plans WITH an EV surface two extra columns so the
	// LOAD / BATTERY math in the table is actually complete. Before
	// these fields were plumbed, operators saw `BATTERY -5.6 kW`
	// against `LOAD 1.6 kW` and reasonably assumed the battery was
	// exporting — reality was `LOAD 1.6 + EV 4.0 = 5.6 kW covered`,
	// grid ≈ 0. See issue #174.
	LoadpointW       float64            `json:"loadpoint_w,omitempty"`
	LoadpointSoC     float64            `json:"loadpoint_soc,omitempty"`
	LoadpointPowerW  map[string]float64 `json:"loadpoint_power_w,omitempty"`
	LoadpointSoCByID map[string]float64 `json:"loadpoint_soc_by_id,omitempty"`
	StoragePowerW    map[string]float64 `json:"storage_power_w,omitempty"`
	StorageEnergyWh  map[string]float64 `json:"storage_energy_wh,omitempty"`
}

// DiagnosticParams is a JSON-friendly subset of the Params struct —
// enough for operators to verify the DP was parameterized correctly
// without pulling the whole internal struct.
type DiagnosticParams struct {
	Mode       Mode    `json:"mode"`
	InitialSoC float64 `json:"initial_soc"`
	// InitialSoCUnclamped is the SoC the site reported when it sat outside
	// soc_min…soc_max and InitialSoC above was pulled onto the band edge to
	// let Core plan. Absent on every ordinary replan. The solve used
	// InitialSoC; this is what the battery actually read.
	InitialSoCUnclamped float64  `json:"initial_soc_unclamped,omitempty"`
	SoCMin              float64  `json:"soc_min"`
	SoCMax              float64  `json:"soc_max"`
	PVChargeBonusOreKwh float64  `json:"pv_charge_bonus_ore_kwh,omitempty"`
	SoCLevels           int      `json:"soc_levels"`
	ActionLevels        int      `json:"action_levels"`
	MaxChargeW          float64  `json:"max_charge_w"`
	MaxDischargeW       float64  `json:"max_discharge_w"`
	ChargeEfficiency    float64  `json:"charge_efficiency"`
	DischargeEfficiency float64  `json:"discharge_efficiency"`
	CapacityWh          float64  `json:"capacity_wh"`
	TerminalSoCPrice    float64  `json:"terminal_soc_price_ore_kwh"`
	ExportBonusOreKwh   float64  `json:"export_bonus_ore_kwh"`
	ExportFeeOreKwh     float64  `json:"export_fee_ore_kwh"`
	ExportFloorOreKwh   *float64 `json:"export_floor_ore_kwh,omitempty"`

	// Persisted so a snapshot re-solves under the exact economics the
	// replan used — before these fields the replay bench had to be told
	// the site's spread by hand (#1020).
	MinArbitrageSpreadOreKwh float64 `json:"min_arbitrage_spread_ore_kwh,omitempty"`
	BatteryWearOreKwh        float64 `json:"battery_wear_ore_kwh,omitempty"`
	PVUncertaintyW           float64 `json:"pv_uncertainty_w,omitempty"`
	PVRelativeUncertainty    float64 `json:"pv_relative_uncertainty,omitempty"`
	PVForecastSafetyK        float64 `json:"pv_forecast_safety_k,omitempty"`

	LoadpointSurplusOnly       bool `json:"loadpoint_surplus_only"`
	LoadpointNoBatteryToEV     bool `json:"loadpoint_no_battery_to_ev"`
	LoadpointBlocksBatteryToEV bool `json:"loadpoint_blocks_battery_to_ev"`
}

// Diagnostic is the full post-mortem of the most recent Optimize call.
// Returned by Service.Diagnose for the /api/mpc/diagnose endpoint.
type Diagnostic struct {
	DecisionID            string           `json:"decision_id,omitempty"`
	ComputedAtMs          int64            `json:"computed_at_ms"`
	InputProvenanceSchema int              `json:"input_provenance_schema,omitempty"`
	Zone                  string           `json:"zone"`
	Horizon               int              `json:"horizon_slots"`
	TotalCostOre          float64          `json:"total_cost_ore"`
	Solver                *SolverInfo      `json:"solver,omitempty"`
	DPShadow              *ShadowPlan      `json:"dp_shadow,omitempty"`
	DPEvaluationShadow    *ShadowPlan      `json:"dp_evaluation_shadow,omitempty"`
	CautionOff            bool             `json:"caution_off,omitempty"`
	OptimizerInput        json.RawMessage  `json:"optimizer_input,omitempty"`
	Params                DiagnosticParams `json:"params"`
	Slots                 []DiagnosticSlot `json:"slots"`
	LoadpointID           string           `json:"loadpoint_id,omitempty"`
	LastReplanAtMs        int64            `json:"last_replan_at_ms"`
	LastReason            string           `json:"last_reason"`
}

// Diagnose returns the inputs + outputs of the most recent Optimize
// call, joined per slot. Returns nil until the first successful replan.
//
// The shape matches what the UI renders in the planner inspector so
// operators can audit each slot: "what did the DP see, what did it
// decide, and why". The per-slot `Reason` string already explains the
// decision class; the adjacent inputs show what it was based on.
func (s *Service) Diagnose() *Diagnostic {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.last == nil || len(s.lastSlots) == 0 {
		return nil
	}
	d := buildDiagnostic(s.last, s.lastSlots, s.lastParams, s.Zone,
		s.lastReplanAt.UnixMilli(), s.lastReason)
	return d
}

// buildDiagnostic assembles a Diagnostic from explicit inputs — no
// access to Service state. Used by Diagnose() (holds the read lock
// while calling) and by replan() which passes its locally-captured
// plan/slots/params to guarantee the persisted snapshot + reason are
// atomically paired even when a concurrent replan swaps s.last mid-
// flight.
func buildDiagnostic(plan *Plan, slots []Slot, p Params, zone string,
	replanAtMs int64, reason string) *Diagnostic {
	if plan == nil || len(slots) == 0 {
		return nil
	}
	n := len(slots)
	if len(plan.Actions) < n {
		n = len(plan.Actions)
	}
	out := make([]DiagnosticSlot, n)
	inputProvenanceSchema := 0
	for i := 0; i < n; i++ {
		slot := slots[i]
		if slot.InputProvenanceSchema > inputProvenanceSchema {
			inputProvenanceSchema = slot.InputProvenanceSchema
		}
		action := plan.Actions[i]
		out[i] = DiagnosticSlot{
			Idx:                     i,
			SlotStartMs:             slot.StartMs,
			SlotEndMs:               slot.StartMs + int64(slot.LenMin)*60*1000,
			LenMin:                  slot.LenMin,
			ExecutionStartMs:        slot.ExecutionStartMs,
			PriceOre:                slot.PriceOre,
			SpotOre:                 slot.SpotOre,
			PVW:                     slot.PVW,
			LoadW:                   slot.LoadW,
			MaxImportW:              slot.Limits.MaxImportW,
			MaxExportW:              slot.Limits.MaxExportW,
			PriceInputSource:        slot.PriceInputSource,
			PriceInputAvailableAtMs: slot.PriceInputAvailableAtMs,
			WeatherRowSource:        slot.WeatherRowSource,
			WeatherRowAvailableAtMs: slot.WeatherRowAvailableAtMs,
			BatteryW:                action.BatteryW,
			GridW:                   action.GridW,
			SoC:                     action.SoC,
			CostOre:                 action.CostOre,
			Reason:                  action.Reason,
			EMSMode:                 action.EMSMode,
			PVLimitW:                action.PVLimitW,
			PVCurtailActive:         action.PVCurtailActive,
			PVSpillW:                action.PVSpillW,
			LoadpointW:              action.LoadpointW,
			LoadpointSoC:            action.LoadpointSoC,
			LoadpointPowerW:         action.LoadpointPowerW,
			LoadpointSoCByID:        action.LoadpointSoCByID,
			StoragePowerW:           action.StoragePowerW,
			StorageEnergyWh:         action.StorageEnergyWh,
		}
	}
	loadpointID := ""
	if p.Loadpoint != nil {
		loadpointID = p.Loadpoint.ID
	}
	return &Diagnostic{
		DecisionID:            plan.DecisionID,
		ComputedAtMs:          plan.GeneratedAtMs,
		InputProvenanceSchema: inputProvenanceSchema,
		Zone:                  zone,
		Horizon:               plan.HorizonSlots,
		TotalCostOre:          plan.TotalCostOre,
		Solver:                plan.Solver,
		DPShadow:              plan.DPShadow,
		DPEvaluationShadow:    plan.DPEvaluationShadow,
		CautionOff:            plan.CautionOff,
		OptimizerInput:        append(json.RawMessage(nil), plan.OptimizerInput...),
		Params: DiagnosticParams{
			Mode:                       p.Mode,
			InitialSoC:                 p.InitialSoC,
			InitialSoCUnclamped:        p.InitialSoCUnclamped,
			SoCMin:                     p.SoCMin,
			SoCMax:                     p.SoCMax,
			PVChargeBonusOreKwh:        p.PVChargeBonusOreKwh,
			SoCLevels:                  p.SoCLevels,
			ActionLevels:               p.ActionLevels,
			MaxChargeW:                 p.MaxChargeW,
			MaxDischargeW:              p.MaxDischargeW,
			ChargeEfficiency:           p.ChargeEfficiency,
			DischargeEfficiency:        p.DischargeEfficiency,
			CapacityWh:                 p.CapacityWh,
			TerminalSoCPrice:           p.TerminalSoCPrice,
			ExportBonusOreKwh:          p.ExportBonusOreKwh,
			ExportFeeOreKwh:            p.ExportFeeOreKwh,
			ExportFloorOreKwh:          p.ExportFloorOreKwh,
			MinArbitrageSpreadOreKwh:   p.MinArbitrageSpreadOreKwh,
			BatteryWearOreKwh:          p.BatteryWearOreKwh,
			PVUncertaintyW:             p.PVUncertaintyW,
			PVRelativeUncertainty:      p.PVRelativeUncertainty,
			PVForecastSafetyK:          p.PVForecastSafetyK,
			LoadpointSurplusOnly:       p.Loadpoint != nil && p.Loadpoint.SurplusOnly,
			LoadpointNoBatteryToEV:     p.Loadpoint != nil && p.Loadpoint.NoBatteryToEV,
			LoadpointBlocksBatteryToEV: p.Loadpoint != nil && p.Loadpoint.blocksBatteryToEV(),
		},
		LoadpointID:    loadpointID,
		Slots:          out,
		LastReplanAtMs: replanAtMs,
		LastReason:     reason,
	}
}

// RestoreDiagnostic loads a persisted snapshot into the in-memory plan cache.
// Plans with physical device maps or PV control remain visible archives until
// a new solve validates current inputs. Legacy aggregate plans can execute
// while fresh; restore alone never grants a physical plan execution permission.
func (s *Service) RestoreDiagnostic(d *Diagnostic, now time.Time, reason string) bool {
	if s == nil || d == nil || len(d.Slots) == 0 {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	plan, slots, params, replanAt, ok := planFromDiagnostic(d)
	if !ok {
		return false
	}
	if now.Sub(time.UnixMilli(plan.GeneratedAtMs)) > MaxPlanAge {
		return false
	}
	nowMs := now.UnixMilli()
	inWindow := false
	for _, a := range plan.Actions {
		endMs := a.SlotStartMs + int64(a.SlotLenMin)*60*1000
		if nowMs >= a.ExecutionStart() && nowMs < endMs {
			inWindow = true
			break
		}
	}
	if !inWindow {
		return false
	}
	if d.LoadpointID == "" {
		for _, a := range plan.Actions {
			if a.LoadpointW > 0 {
				return false
			}
		}
	}
	if reason == "" {
		reason = "restored_diagnostic"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Defaults.Mode != "" && params.Mode != "" && params.Mode != s.Defaults.Mode {
		return false
	}
	// Merge fields that exist in the current binary's Defaults but
	// could be missing-or-zero in a persisted snapshot written by an
	// older binary. Without this merge, a deploy that adds a new Params
	// field lets the restored snapshot's zero overwrite the operator's
	// intended default until the next successful replan rebuilds params
	// from s.Defaults.
	if params.PVChargeBonusOreKwh == 0 && s.Defaults.PVChargeBonusOreKwh > 0 {
		params.PVChargeBonusOreKwh = s.Defaults.PVChargeBonusOreKwh
	}
	// The snapshot does not store the caps. Derive them from the restored
	// params, as dispatch did before the caps lived on the plan.
	s.setLivePVSurplusSoCCapsLocked(plan.Actions, params)
	s.last = plan
	s.lastSlots = slots
	s.lastParams = params
	s.lastLoadpointID = d.LoadpointID
	s.lastReplanAt = replanAt
	s.lastReason = reason
	return true
}

func planFromDiagnostic(d *Diagnostic) (*Plan, []Slot, Params, time.Time, bool) {
	if d == nil || d.InputProvenanceSchema < 0 || d.InputProvenanceSchema > inputProvenanceSchemaVersion {
		return nil, nil, Params{}, time.Time{}, false
	}
	identified := d.DecisionID != ""
	if identified {
		parsed, err := uuid.Parse(d.DecisionID)
		if err != nil || parsed == uuid.Nil || parsed.Variant() != uuid.RFC4122 || d.DecisionID != parsed.String() {
			return nil, nil, Params{}, time.Time{}, false
		}
	}
	generatedAtMs := d.ComputedAtMs
	if generatedAtMs <= 0 {
		generatedAtMs = d.LastReplanAtMs
	}
	if generatedAtMs <= 0 {
		return nil, nil, Params{}, time.Time{}, false
	}
	replanAtMs := d.LastReplanAtMs
	if replanAtMs <= 0 {
		replanAtMs = generatedAtMs
	}
	params := Params{
		Mode:                d.Params.Mode,
		InitialSoC:          d.Params.InitialSoC,
		InitialSoCUnclamped: d.Params.InitialSoCUnclamped,
		SoCMin:              d.Params.SoCMin,
		SoCMax:              d.Params.SoCMax,
		PVChargeBonusOreKwh: d.Params.PVChargeBonusOreKwh,
		SoCLevels:           d.Params.SoCLevels,
		ActionLevels:        d.Params.ActionLevels,
		MaxChargeW:          d.Params.MaxChargeW,
		MaxDischargeW:       d.Params.MaxDischargeW,
		ChargeEfficiency:    d.Params.ChargeEfficiency,
		DischargeEfficiency: d.Params.DischargeEfficiency,
		CapacityWh:          d.Params.CapacityWh,
		TerminalSoCPrice:    d.Params.TerminalSoCPrice,
		ExportBonusOreKwh:   d.Params.ExportBonusOreKwh,
		ExportFeeOreKwh:     d.Params.ExportFeeOreKwh,
		ExportFloorOreKwh:   d.Params.ExportFloorOreKwh,

		MinArbitrageSpreadOreKwh: d.Params.MinArbitrageSpreadOreKwh,
		BatteryWearOreKwh:        d.Params.BatteryWearOreKwh,
		PVUncertaintyW:           d.Params.PVUncertaintyW,
		PVRelativeUncertainty:    d.Params.PVRelativeUncertainty,
		PVForecastSafetyK:        d.Params.PVForecastSafetyK,
	}
	if params.Mode == "" {
		params.Mode = ModeSelfConsumption
	}
	slots := make([]Slot, 0, len(d.Slots))
	actions := make([]Action, 0, len(d.Slots))
	for _, ds := range d.Slots {
		if ds.SlotStartMs <= 0 {
			if identified {
				return nil, nil, Params{}, time.Time{}, false
			}
			continue
		}
		lenMin := ds.LenMin
		if !identified && lenMin <= 0 && ds.SlotEndMs > ds.SlotStartMs {
			lenMin = int((ds.SlotEndMs - ds.SlotStartMs) / 60000)
		}
		if lenMin <= 0 {
			if identified {
				return nil, nil, Params{}, time.Time{}, false
			}
			continue
		}
		slots = append(slots, Slot{
			StartMs:                 ds.SlotStartMs,
			LenMin:                  lenMin,
			ExecutionStartMs:        ds.ExecutionStartMs,
			PriceOre:                ds.PriceOre,
			SpotOre:                 ds.SpotOre,
			PVW:                     ds.PVW,
			LoadW:                   ds.LoadW,
			Limits:                  PowerLimits{MaxImportW: ds.MaxImportW, MaxExportW: ds.MaxExportW},
			InputProvenanceSchema:   d.InputProvenanceSchema,
			PriceInputSource:        ds.PriceInputSource,
			PriceInputAvailableAtMs: ds.PriceInputAvailableAtMs,
			WeatherRowSource:        ds.WeatherRowSource,
			WeatherRowAvailableAtMs: ds.WeatherRowAvailableAtMs,
		})
		action := Action{
			SlotStartMs:      ds.SlotStartMs,
			SlotLenMin:       lenMin,
			ExecutionStartMs: ds.ExecutionStartMs,
			PriceOre:         ds.PriceOre,
			SpotOre:          ds.SpotOre,
			PVW:              ds.PVW,
			LoadW:            ds.LoadW,
			BatteryW:         ds.BatteryW,
			GridW:            ds.GridW,
			SoC:              ds.SoC,
			CostOre:          ds.CostOre,
			Reason:           ds.Reason,
			EMSMode:          ds.EMSMode,
			PVLimitW:         ds.PVLimitW,
			PVCurtailActive:  ds.PVCurtailActive,
			PVSpillW:         ds.PVSpillW,
			LoadpointW:       ds.LoadpointW,
			LoadpointSoC:     ds.LoadpointSoC,
			LoadpointPowerW:  ds.LoadpointPowerW,
			LoadpointSoCByID: ds.LoadpointSoCByID,
			StoragePowerW:    ds.StoragePowerW,
			StorageEnergyWh:  ds.StorageEnergyWh,
		}
		if identified && ds.SlotEndMs > 0 {
			slotEndMs, err := checkedSlotEndMs(action.SlotStartMs, action.SlotLenMin)
			if err != nil || ds.SlotEndMs != slotEndMs {
				return nil, nil, Params{}, time.Time{}, false
			}
		}
		actions = append(actions, action)
	}
	if len(actions) == 0 {
		return nil, nil, Params{}, time.Time{}, false
	}
	if identified {
		if err := validatePlanSlotAlignment(slots, actions); err != nil {
			return nil, nil, Params{}, time.Time{}, false
		}
	}
	horizon := d.Horizon
	if horizon <= 0 {
		horizon = len(actions)
	}
	plan := &Plan{
		DecisionID:         d.DecisionID,
		GeneratedAtMs:      generatedAtMs,
		Mode:               params.Mode,
		HorizonSlots:       horizon,
		CapacityWh:         params.CapacityWh,
		InitialSoC:         params.InitialSoC,
		TotalCostOre:       d.TotalCostOre,
		Actions:            actions,
		Solver:             d.Solver,
		DPShadow:           d.DPShadow,
		DPEvaluationShadow: d.DPEvaluationShadow,
		CautionOff:         d.CautionOff,
		OptimizerInput:     append(json.RawMessage(nil), d.OptimizerInput...),
	}
	return plan, slots, params, time.UnixMilli(replanAtMs), true
}
