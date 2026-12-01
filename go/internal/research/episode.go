// Package research builds research episodes and uploads them to
// research.ftw.energy while the owner says yes (see share.go).
//
// An episode is 48 hours from local midnight in 15-minute slots: what the
// house used and the sun gave, the prices, the forecasts and plans the box
// made at each decision hour, what the meters saw, and the site's shape.
// The contract is contract/research-episode-v1.schema.json. Every object in
// it is closed, and the box checks its own output against a list of
// forbidden keys before anything leaves (forbidden.go).
package research

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/state"
)

const (
	SchemaName    = "ftw.research.episode/1"
	SlotMS        = int64(15 * 60 * 1000)
	Slots         = 192
	SimSlots      = 96
	HorizonSlots  = 96
	DecisionEvery = 4 // one forecast and plan snapshot per hour
	DecisionStep  = 8 // the simulator decides every two hours

	// MinCoverage is the share of load and price slots an episode needs.
	MinCoverage = 0.9

	// sigmaPer80 turns a central 80 % band into one standard deviation:
	// the band spans ±1.28155σ, so its width is 2.5631σ.
	sigmaPer80 = 2.5631

	// maxSnapshotAge drops a forecast or plan older than this at its
	// decision slot. A stale snapshot is not what the box decided on.
	maxSnapshotAge = 6 * time.Hour

	weatherCellHeight = 0.5
	weatherCellWidth  = 1.0
)

// DecisionSlots are the snapshot keys: the first slot of each hour in the
// first 24 hours.
func DecisionSlots() []int {
	out := make([]int, 0, SimSlots/DecisionEvery)
	for k := 0; k < SimSlots; k += DecisionEvery {
		out = append(out, k)
	}
	return out
}

// Envelope is one upload.
type Envelope struct {
	Schema     string    `json:"schema"`
	ResearchID string    `json:"research_id"`
	Episodes   []Episode `json:"episodes"`
}

type Episode struct {
	SchemaVersion     int                 `json:"schema_version"`
	EpisodeID         string              `json:"episode_id"`
	Source            string              `json:"source"`
	Regime            string              `json:"regime"`
	Timezone          string              `json:"timezone"`
	CoreVersion       string              `json:"core_version"`
	StartMS           int64               `json:"start_ms"`
	SlotLenMin        int                 `json:"slot_len_min"`
	SimSlots          int                 `json:"sim_slots"`
	HorizonSlots      int                 `json:"horizon_slots"`
	DecisionStride    int                 `json:"decision_stride"`
	DataResolutionMin int                 `json:"data_resolution_min"`
	Coverage          Coverage            `json:"coverage"`
	ActualLoadW       Watts               `json:"actual_load_w"`
	ActualPVW         Watts               `json:"actual_pv_w"`
	PriceBuyOre       Ore                 `json:"price_buy_ore"`
	PriceSellOre      Ore                 `json:"price_sell_ore"`
	ForecastSeries    string              `json:"forecast_series"`
	ForecastIssues    map[string]Snapshot `json:"forecast_issues"`
	ForecastLoadW     Watts               `json:"forecast_load_w"`
	ForecastPVW       Watts               `json:"forecast_pv_w"`
	ForecastLoadSigma Watts               `json:"forecast_load_sigma_w"`
	ForecastPVSigma   Watts               `json:"forecast_pv_sigma_w"`
	Plans             map[string]Plan     `json:"plans"`
	Weather           WeatherForecast     `json:"weather_forecast"`
	Measured          Measured            `json:"measured"`
	Outcome           Outcome             `json:"outcome"`
	Site              Site                `json:"site"`
}

type Coverage struct {
	Load     float64 `json:"load"`
	PV       float64 `json:"pv"`
	Price    float64 `json:"price"`
	Forecast float64 `json:"forecast"`
}

type Snapshot struct {
	OriginOffsetMin int   `json:"origin_offset_min"`
	LoadW           Watts `json:"load_w"`
	PVW             Watts `json:"pv_w"`
	LoadSigmaW      Watts `json:"load_sigma_w"`
	PVSigmaW        Watts `json:"pv_sigma_w"`
}

type Plan struct {
	OriginOffsetMin int        `json:"origin_offset_min"`
	Engine          string     `json:"engine"`
	Status          string     `json:"status"`
	Mode            string     `json:"mode"`
	TotalCostOre    float64    `json:"total_cost_ore"`
	Params          PlanParams `json:"params"`
	BatteryW        Watts      `json:"battery_w"`
	GridW           Watts      `json:"grid_w"`
	SoC             Fraction   `json:"soc"`
	EVW             Watts      `json:"ev_w"`
	PVW             Watts      `json:"pv_w"`
	LoadW           Watts      `json:"load_w"`
	CostOre         Ore        `json:"cost_ore"`
}

type PlanParams struct {
	InitialSoC          float64 `json:"initial_soc"`
	SoCMin              float64 `json:"soc_min"`
	SoCMax              float64 `json:"soc_max"`
	CapacityWh          float64 `json:"capacity_wh"`
	MaxChargeW          float64 `json:"max_charge_w"`
	MaxDischargeW       float64 `json:"max_discharge_w"`
	ChargeEfficiency    float64 `json:"charge_efficiency"`
	DischargeEfficiency float64 `json:"discharge_efficiency"`
	TerminalSoCPrice    float64 `json:"terminal_soc_price_ore_kwh"`
	ExportBonusOreKwh   float64 `json:"export_bonus_ore_kwh"`
	ExportFeeOreKwh     float64 `json:"export_fee_ore_kwh"`
	PVForecastSafetyK   float64 `json:"pv_forecast_safety_k"`
}

type WeatherForecast struct {
	Causal   bool   `json:"causal"`
	TempC    Tenths `json:"temp_c"`
	CloudPct Tenths `json:"cloud_pct"`
	GHIWm2   Watts  `json:"ghi_w_m2"`
}

type Measured struct {
	GridW      Watts    `json:"grid_w"`
	PVW        Watts    `json:"pv_w"`
	BatteryW   Watts    `json:"battery_w"`
	EVW        Watts    `json:"ev_w"`
	BatterySoC Fraction `json:"battery_soc"`
}

type Outcome struct {
	Slots    int     `json:"slots"`
	ImportWh float64 `json:"import_wh"`
	ExportWh float64 `json:"export_wh"`
	CostOre  float64 `json:"cost_ore"`
}

type Site struct {
	MaxImportW   int64        `json:"max_import_w"`
	MaxExportW   int64        `json:"max_export_w"`
	ParamsSource string       `json:"params_source"`
	Battery      Battery      `json:"battery"`
	EV           EV           `json:"ev"`
	DemandCharge DemandCharge `json:"demand_charge"`
	Drivers      []string     `json:"drivers"`
	WeatherCell  *WeatherCell `json:"weather_cell"`
	Meta         Meta         `json:"meta"`
}

type Battery struct {
	CapacityWh          int64    `json:"capacity_wh"`
	InitialSoC          *float64 `json:"initial_soc"`
	MinSoC              float64  `json:"min_soc"`
	MaxSoC              float64  `json:"max_soc"`
	MaxChargeW          int64    `json:"max_charge_w"`
	MaxDischargeW       int64    `json:"max_discharge_w"`
	ChargeEfficiency    float64  `json:"charge_efficiency"`
	DischargeEfficiency float64  `json:"discharge_efficiency"`
}

type EV struct {
	Enabled bool `json:"enabled"`
}

type DemandCharge struct {
	Enabled       bool     `json:"enabled"`
	PricePerKWOre *float64 `json:"price_per_kw_ore,omitempty"`
	TopN          *int     `json:"top_n,omitempty"`
	NightWeight   *float64 `json:"night_weight,omitempty"`
}

type WeatherCell struct {
	SouthDeg  float64 `json:"south_deg"`
	WestDeg   float64 `json:"west_deg"`
	HeightDeg float64 `json:"height_deg"`
	WidthDeg  float64 `json:"width_deg"`
}

type Meta struct {
	Zone            string `json:"zone"`
	Month           int    `json:"month"`
	HasPV           bool   `json:"has_pv"`
	HasBattery      bool   `json:"has_battery"`
	HasEV           bool   `json:"has_ev"`
	HasHeatPump     *bool  `json:"has_heat_pump"`
	HasDemandTariff bool   `json:"has_demand_tariff"`
}

// SiteShape is the site as Core's configuration describes it now. Core
// fills it from config; the episode never reads config itself.
type SiteShape struct {
	FuseW         float64
	MaxExportW    float64
	BatteryWh     float64
	MaxChargeW    float64
	MaxDischargeW float64
	SoCMin        float64
	SoCMax        float64
	ChargeEff     float64
	DischargeEff  float64
	HasPV         bool
	HasEVCharger  bool
	HasHeatPump   *bool
	DemandPerKW   float64
	DemandTopN    int
	DemandNight   float64
	Drivers       []string
	HasLocation   bool
	Latitude      float64
	Longitude     float64
}

// PlanRecord is one stored replan: when it ran and its diagnostic JSON.
type PlanRecord struct {
	ComputedAtMS int64
	JSON         string
}

// Inputs is everything one episode is built from. Gather fills it from the
// box's stores; tests fill it by hand.
type Inputs struct {
	ResearchID   string
	CoreVersion  string
	Zone         string
	Location     *time.Location
	Day          time.Time // local midnight
	Observations []forecasting.Observation
	History      []state.HistoryPoint
	Prices       []state.PricePoint
	Weather      []state.ForecastPoint
	Issues       map[int]forecasting.Issue
	Plans        map[int]PlanRecord
	Site         SiteShape
}

// EpisodeID names an episode by household and local start date.
func EpisodeID(researchID string, day time.Time) string {
	return "ftw-" + researchID[:8] + "-d" + day.Format("20060102")
}

// Build turns inputs into an episode. It returns a reason instead when the
// day has too little load or price data to simulate.
func Build(in Inputs) (Episode, string) {
	if len(in.ResearchID) < 8 || in.Location == nil || in.Zone == "" {
		return Episode{}, "missing identity, timezone or zone"
	}
	t0 := in.Day.UnixMilli()
	ep := Episode{
		SchemaVersion:  1,
		EpisodeID:      EpisodeID(in.ResearchID, in.Day),
		Source:         "ftw_core",
		Regime:         "real_" + strings.ToLower(in.Zone),
		Timezone:       in.Location.String(),
		CoreVersion:    coreVersion(in.CoreVersion),
		StartMS:        t0,
		SlotLenMin:     15,
		SimSlots:       SimSlots,
		HorizonSlots:   HorizonSlots,
		DecisionStride: DecisionStep,
		ForecastIssues: map[string]Snapshot{},
		Plans:          map[string]Plan{},
	}

	measured, houseLoad, resolution := measure(in.History, t0)
	ep.Measured = measured
	ep.DataResolutionMin = resolution

	ep.ActualLoadW, ep.ActualPVW = actuals(in.Observations, t0)
	for i := 0; i < Slots; i++ {
		if math.IsNaN(ep.ActualLoadW[i]) && !math.IsNaN(houseLoad[i]) {
			ep.ActualLoadW[i] = math.Max(houseLoad[i], 0)
		}
		if math.IsNaN(ep.ActualPVW[i]) {
			ep.ActualPVW[i] = measured.PVW[i]
		}
	}
	ep.PriceBuyOre, ep.PriceSellOre = prices(in.Prices, t0)

	ep.Coverage.Load = known(ep.ActualLoadW)
	ep.Coverage.PV = known(ep.ActualPVW)
	ep.Coverage.Price = math.Min(known(ep.PriceBuyOre), known(ep.PriceSellOre))
	if ep.Coverage.Load < MinCoverage {
		return Episode{}, fmt.Sprintf("load covers %.0f %% of the slots", 100*ep.Coverage.Load)
	}
	if ep.Coverage.Price < MinCoverage {
		return Episode{}, fmt.Sprintf("prices cover %.0f %% of the slots", 100*ep.Coverage.Price)
	}

	for _, k := range DecisionSlots() {
		at := t0 + int64(k)*SlotMS
		if issue, ok := in.Issues[k]; ok {
			if snap, ok := snapshot(issue, at); ok {
				ep.ForecastIssues[fmt.Sprint(k)] = snap
			}
		}
		if rec, ok := in.Plans[k]; ok {
			if plan, ok := planAt(rec, at); ok {
				ep.Plans[fmt.Sprint(k)] = plan
			}
		}
	}
	ep.Coverage.Forecast = float64(len(ep.ForecastIssues)) / float64(SimSlots/DecisionEvery)
	ep.ForecastSeries = "champion"
	if len(ep.ForecastIssues) == 0 {
		ep.ForecastSeries = "none"
	}
	ep.ForecastLoadW, ep.ForecastPVW, ep.ForecastLoadSigma, ep.ForecastPVSigma = flatten(ep.ForecastIssues)

	if issue, ok := in.Issues[0]; ok && issue.OriginMS <= t0 {
		ep.Weather = weatherFromIssue(issue, t0)
	} else {
		ep.Weather = weatherFromCache(in.Weather, t0)
	}
	ep.Outcome = outcome(ep)
	ep.Site = site(in, ep)
	round(&ep)
	return ep, ""
}

func coreVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 64 {
		return "unknown"
	}
	for _, r := range v {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '+' || r == '-') {
			return "unknown"
		}
	}
	return v
}

// ---- measured history ----

type acc struct{ sum, n float64 }

func (a *acc) add(v, w float64) { a.sum += v * w; a.n += w }
func (a acc) mean() float64 {
	if a.n <= 0 {
		return math.NaN()
	}
	return a.sum / a.n
}

type slotAcc struct {
	grid, pv, bat, load, ev, soc acc
}

// measure averages history rows into slots. Several tiers can cover the same
// slot (ten-second rows, minute and hour rollups); each slot uses the finest
// tier it has. Hour rows spread over their four slots; day rows are too
// coarse to use. Household load comes back on its own: the schema reports
// load once, as actual_load_w, where it fills slots the truth rows miss.
func measure(rows []state.HistoryPoint, t0 int64) (Measured, Watts, int) {
	const (
		fine = iota
		hour
		tiers
	)
	var buckets [Slots][tiers]slotAcc
	for _, r := range rows {
		res := r.ResolutionMS
		start := r.TsMs
		if res > 1 {
			if r.FirstMS > 0 {
				start = r.FirstMS
			}
			start -= ((start % res) + res) % res
		}
		tier, span := fine, int64(1)
		switch {
		case res <= SlotMS:
			span = 1
		case res <= 3_600_000:
			tier, span = hour, res
		default:
			continue
		}
		w := float64(max(r.N, 1))
		first := floorDiv(start-t0, SlotMS)
		last := first
		if span > 1 {
			last = floorDiv(start+span-1-t0, SlotMS)
		}
		for i := first; i <= last; i++ {
			if i < 0 || i >= Slots {
				continue
			}
			b := &buckets[i][tier]
			m := r.Missing
			if m&state.MissingGrid == 0 {
				b.grid.add(r.GridW, w)
			}
			if m&state.MissingPV == 0 {
				b.pv.add(math.Max(-r.PVW, 0), w)
			}
			if m&state.MissingBattery == 0 {
				b.bat.add(r.BatW, w)
			}
			if m&state.MissingLoad == 0 {
				b.load.add(r.LoadW, w)
			}
			if m&(state.MissingGrid|state.MissingPV|state.MissingBattery|state.MissingLoad) == 0 {
				// Site balance: grid = load + battery + EV/V2X + PV, PV negative.
				b.ev.add(r.GridW-r.PVW-r.BatW-r.LoadW, w)
			}
			if m&state.MissingSoC == 0 && r.BatSoC > 0 {
				b.soc.add(r.BatSoC, w)
			}
		}
	}
	out := Measured{GridW: nanSeries(), PVW: nanSeries(), BatteryW: nanSeries(), EVW: nanSeries(), BatterySoC: Fraction(nanSeries())}
	load := nanSeries()
	resolution := 15
	for i := 0; i < Slots; i++ {
		b := buckets[i][fine]
		if b.grid.n == 0 && b.load.n == 0 && b.pv.n == 0 {
			b = buckets[i][hour]
			if b.grid.n > 0 || b.load.n > 0 {
				resolution = 60
			}
		}
		out.GridW[i], out.PVW[i], out.BatteryW[i] = b.grid.mean(), b.pv.mean(), b.bat.mean()
		out.EVW[i], out.BatterySoC[i] = b.ev.mean(), b.soc.mean()
		load[i] = b.load.mean()
	}
	return out, load, resolution
}

func floorDiv(a, b int64) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return int(q)
}

// ---- actuals, prices ----

// actuals reads the forecast truth rows: household load without battery,
// EV or V2X, and available PV. Where several configurations measured the
// same slot, the newest row wins.
func actuals(rows []forecasting.Observation, t0 int64) (Watts, Watts) {
	load, pv := nanSeries(), nanSeries()
	var loadAt, pvAt [Slots]int64
	for _, o := range rows {
		if o.EndMS-o.StartMS != SlotMS || (o.StartMS-t0)%SlotMS != 0 {
			continue
		}
		i := floorDiv(o.StartMS-t0, SlotMS)
		if i < 0 || i >= Slots {
			continue
		}
		if o.LoadKnown && o.AvailableAtMS >= loadAt[i] && finite(o.LoadW) {
			load[i], loadAt[i] = math.Max(o.LoadW, 0), o.AvailableAtMS
		}
		if o.PVKnown && o.AvailableAtMS >= pvAt[i] && finite(o.PVW) {
			pv[i], pvAt[i] = math.Max(o.PVW, 0), o.AvailableAtMS
		}
	}
	return load, pv
}

// prices spreads price rows of any length over the slots they cover.
func prices(rows []state.PricePoint, t0 int64) (Ore, Ore) {
	buy, sell := Ore(nanSeries()), Ore(nanSeries())
	sorted := append([]state.PricePoint(nil), rows...)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a].FetchedAtMs < sorted[b].FetchedAtMs })
	for _, p := range sorted {
		length := int64(p.SlotLenMin) * 60_000
		if length <= 0 {
			length = 3_600_000
		}
		for at := p.SlotTsMs; at < p.SlotTsMs+length; at += SlotMS {
			i := floorDiv(at-t0, SlotMS)
			if i < 0 || i >= Slots || !finite(p.TotalOreKwh) || !finite(p.SpotOreKwh) {
				continue
			}
			buy[i], sell[i] = p.TotalOreKwh, p.SpotOreKwh
		}
	}
	return buy, sell
}

// ---- forecasts ----

func championSeries(issue forecasting.Issue) (forecasting.Series, bool) {
	for _, s := range issue.Series {
		if s.Name == "champion" {
			return s, true
		}
	}
	return forecasting.Series{}, false
}

// snapshot cuts 96 slots from the decision slot on out of the champion
// series. It refuses an issue made after the decision slot began.
func snapshot(issue forecasting.Issue, at int64) (Snapshot, bool) {
	if issue.IssuedAtMS > at || issue.OriginMS > at || at-issue.IssuedAtMS > maxSnapshotAge.Milliseconds() {
		return Snapshot{}, false
	}
	series, ok := championSeries(issue)
	if !ok {
		return Snapshot{}, false
	}
	snap := Snapshot{
		OriginOffsetMin: int(math.Floor(float64(issue.OriginMS-at) / 60_000)),
		LoadW:           nanN(HorizonSlots), PVW: nanN(HorizonSlots),
		LoadSigmaW: nanN(HorizonSlots), PVSigmaW: nanN(HorizonSlots),
	}
	any := false
	for _, p := range series.Points {
		for j := 0; j < HorizonSlots; j++ {
			s := at + int64(j)*SlotMS
			if s < p.StartMS || s >= p.EndMS {
				continue
			}
			if p.LoadKnown && finite(p.LoadW) {
				load := math.Max(p.LoadW, 0)
				snap.LoadW[j] = load
				snap.LoadSigmaW[j] = sigma(p.LoadBand, math.Max(150, 0.2*load))
				any = true
			}
			if p.PVKnown && finite(p.PVW) {
				pv := math.Max(p.PVW, 0)
				snap.PVW[j] = pv
				snap.PVSigmaW[j] = sigma(p.PVBand, 0.3*pv)
				any = true
			}
		}
	}
	return snap, any
}

func sigma(b forecasting.Band, fallback float64) float64 {
	if finite(b.LowW) && finite(b.HighW) && b.HighW > b.LowW {
		return (b.HighW - b.LowW) / sigmaPer80
	}
	return math.Max(fallback, 0)
}

// flatten lays the snapshots along the episode: slots 0 to 95 from the
// snapshot of their hour, slots 96 to 191 from snapshot 92 as far as it
// reaches.
func flatten(snaps map[string]Snapshot) (load, pv, loadSigma, pvSigma Watts) {
	load, pv, loadSigma, pvSigma = nanSeries(), nanSeries(), nanSeries(), nanSeries()
	for i := 0; i < Slots; i++ {
		k := (i / DecisionEvery) * DecisionEvery
		if i >= SimSlots {
			k = SimSlots - DecisionEvery
		}
		snap, ok := snaps[fmt.Sprint(k)]
		j := i - k
		if !ok || j >= HorizonSlots {
			continue
		}
		load[i], pv[i], loadSigma[i], pvSigma[i] = snap.LoadW[j], snap.PVW[j], snap.LoadSigmaW[j], snap.PVSigmaW[j]
	}
	return load, pv, loadSigma, pvSigma
}

// ---- plans ----

// diagnostic is the part of mpc.Diagnostic an episode carries. Free text,
// loadpoint ids and per-device maps stay out.
type diagnostic struct {
	ComputedAtMs int64   `json:"computed_at_ms"`
	TotalCostOre float64 `json:"total_cost_ore"`
	Solver       *struct {
		Engine string `json:"engine"`
		Status string `json:"status"`
	} `json:"solver"`
	Params struct {
		Mode                string  `json:"mode"`
		InitialSoC          float64 `json:"initial_soc"`
		SoCMin              float64 `json:"soc_min"`
		SoCMax              float64 `json:"soc_max"`
		MaxChargeW          float64 `json:"max_charge_w"`
		MaxDischargeW       float64 `json:"max_discharge_w"`
		ChargeEfficiency    float64 `json:"charge_efficiency"`
		DischargeEfficiency float64 `json:"discharge_efficiency"`
		CapacityWh          float64 `json:"capacity_wh"`
		TerminalSoCPrice    float64 `json:"terminal_soc_price_ore_kwh"`
		ExportBonusOreKwh   float64 `json:"export_bonus_ore_kwh"`
		ExportFeeOreKwh     float64 `json:"export_fee_ore_kwh"`
		PVForecastSafetyK   float64 `json:"pv_forecast_safety_k"`
	} `json:"params"`
	Slots []struct {
		SlotStartMs int64   `json:"slot_start_ms"`
		SlotEndMs   int64   `json:"slot_end_ms"`
		PVW         float64 `json:"pv_w"`
		LoadW       float64 `json:"load_w"`
		BatteryW    float64 `json:"battery_w"`
		GridW       float64 `json:"grid_w"`
		SoC         float64 `json:"soc"`
		CostOre     float64 `json:"cost_ore"`
		LoadpointW  float64 `json:"loadpoint_w"`
	} `json:"slots"`
}

// planAt lays a stored plan on 96 slots from the decision slot on. A plan
// slot longer than 15 minutes repeats its power, splits its cost, and its
// state of charge moves in a straight line, as constant power makes it.
func planAt(rec PlanRecord, at int64) (Plan, bool) {
	if rec.ComputedAtMS > at || at-rec.ComputedAtMS > maxSnapshotAge.Milliseconds() || rec.JSON == "" {
		return Plan{}, false
	}
	var d diagnostic
	if err := json.Unmarshal([]byte(rec.JSON), &d); err != nil || len(d.Slots) == 0 {
		return Plan{}, false
	}
	p := Plan{
		OriginOffsetMin: int(math.Floor(float64(rec.ComputedAtMS-at) / 60_000)),
		Engine:          "unknown", Status: "unknown", Mode: token(d.Params.Mode),
		TotalCostOre: d.TotalCostOre,
		Params: PlanParams{
			InitialSoC: clamp01(d.Params.InitialSoC), SoCMin: clamp01(d.Params.SoCMin), SoCMax: clamp01(d.Params.SoCMax),
			CapacityWh: math.Max(d.Params.CapacityWh, 0), MaxChargeW: math.Max(d.Params.MaxChargeW, 0),
			MaxDischargeW: math.Max(d.Params.MaxDischargeW, 0), ChargeEfficiency: efficiency(d.Params.ChargeEfficiency),
			DischargeEfficiency: efficiency(d.Params.DischargeEfficiency), TerminalSoCPrice: d.Params.TerminalSoCPrice,
			ExportBonusOreKwh: d.Params.ExportBonusOreKwh, ExportFeeOreKwh: d.Params.ExportFeeOreKwh,
			PVForecastSafetyK: d.Params.PVForecastSafetyK,
		},
		BatteryW: nanN(HorizonSlots), GridW: nanN(HorizonSlots), SoC: Fraction(nanN(HorizonSlots)),
		EVW: nanN(HorizonSlots), PVW: nanN(HorizonSlots), LoadW: nanN(HorizonSlots), CostOre: Ore(nanN(HorizonSlots)),
	}
	if d.Solver != nil {
		p.Engine, p.Status = token(d.Solver.Engine), token(d.Solver.Status)
	}
	prevSoC := p.Params.InitialSoC
	any := false
	for _, s := range d.Slots {
		length := s.SlotEndMs - s.SlotStartMs
		startSoC := prevSoC
		prevSoC = s.SoC
		if length <= 0 {
			continue
		}
		for j := 0; j < HorizonSlots; j++ {
			q := at + int64(j)*SlotMS
			if q+SlotMS <= s.SlotStartMs || q >= s.SlotEndMs {
				continue
			}
			from, to := max(q, s.SlotStartMs), min(q+SlotMS, s.SlotEndMs)
			share := float64(to-from) / float64(length)
			p.BatteryW[j], p.GridW[j] = s.BatteryW, s.GridW
			p.EVW[j], p.PVW[j], p.LoadW[j] = s.LoadpointW, math.Max(-s.PVW, 0), s.LoadW
			if math.IsNaN(p.CostOre[j]) {
				p.CostOre[j] = 0
			}
			p.CostOre[j] += s.CostOre * share
			done := float64(to-s.SlotStartMs) / float64(length)
			p.SoC[j] = clamp01(startSoC + (s.SoC-startSoC)*done)
			any = true
		}
	}
	return p, any
}

// token keeps a short code such as a solver name. Anything that is not
// lowercase letters, digits, _ . or - becomes "other", so no free text an
// owner typed can ride along in a code field.
func token(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "unknown"
	}
	if len(s) > 32 {
		return "other"
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-') {
			return "other"
		}
	}
	return s
}

func short(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ---- weather ----

func weatherFromIssue(issue forecasting.Issue, t0 int64) WeatherForecast {
	w := WeatherForecast{Causal: true, TempC: Tenths(nanSeries()), CloudPct: Tenths(nanSeries()), GHIWm2: nanSeries()}
	var tempAt, cloudAt, ghiAt [Slots]int64
	for _, r := range issue.Weather {
		if r.AvailableAtMS > t0 {
			continue
		}
		for at := r.StartMS - (r.StartMS-t0)%SlotMS; at < r.EndMS; at += SlotMS {
			i := floorDiv(at-t0, SlotMS)
			mid := at + SlotMS/2
			if i < 0 || i >= Slots || mid < r.StartMS || mid >= r.EndMS {
				continue
			}
			if r.TempC != nil && finite(*r.TempC) && r.AvailableAtMS >= tempAt[i] {
				w.TempC[i], tempAt[i] = *r.TempC, r.AvailableAtMS
			}
			if r.CloudPct != nil && finite(*r.CloudPct) && r.AvailableAtMS >= cloudAt[i] {
				w.CloudPct[i], cloudAt[i] = math.Min(math.Max(*r.CloudPct, 0), 100), r.AvailableAtMS
			}
			if r.GHIWm2 != nil && finite(*r.GHIWm2) && r.AvailableAtMS >= ghiAt[i] {
				w.GHIWm2[i], ghiAt[i] = math.Max(*r.GHIWm2, 0), r.AvailableAtMS
			}
		}
	}
	return w
}

func weatherFromCache(rows []state.ForecastPoint, t0 int64) WeatherForecast {
	w := WeatherForecast{TempC: Tenths(nanSeries()), CloudPct: Tenths(nanSeries()), GHIWm2: nanSeries()}
	for _, r := range rows {
		length := int64(r.SlotLenMin) * 60_000
		if length <= 0 {
			length = 3_600_000
		}
		for at := r.SlotTsMs; at < r.SlotTsMs+length; at += SlotMS {
			i := floorDiv(at-t0, SlotMS)
			if i < 0 || i >= Slots {
				continue
			}
			if r.TempC != nil && finite(*r.TempC) {
				w.TempC[i] = *r.TempC
			}
			if r.CloudCoverPct != nil && finite(*r.CloudCoverPct) {
				w.CloudPct[i] = math.Min(math.Max(*r.CloudCoverPct, 0), 100)
			}
			if r.SolarWm2 != nil && finite(*r.SolarWm2) {
				w.GHIWm2[i] = math.Max(*r.SolarWm2, 0)
			}
		}
	}
	return w
}

// ---- outcome, site ----

func outcome(ep Episode) Outcome {
	var o Outcome
	for i := 0; i < SimSlots; i++ {
		g, buy, sell := ep.Measured.GridW[i], ep.PriceBuyOre[i], ep.PriceSellOre[i]
		if math.IsNaN(g) || math.IsNaN(buy) || math.IsNaN(sell) {
			continue
		}
		o.Slots++
		kwh := g / 4 / 1000
		if kwh > 0 {
			o.ImportWh += kwh * 1000
			o.CostOre += kwh * buy
		} else {
			o.ExportWh -= kwh * 1000
			o.CostOre += kwh * sell
		}
	}
	return o
}

func site(in Inputs, ep Episode) Site {
	sh := in.Site
	s := Site{
		MaxImportW:   int64(math.Round(math.Max(sh.FuseW, 0))),
		ParamsSource: "config",
		Drivers:      append([]string{}, sh.Drivers...),
		Battery: Battery{
			CapacityWh: int64(math.Round(math.Max(sh.BatteryWh, 0))),
			MinSoC:     clamp01(sh.SoCMin), MaxSoC: clamp01(orDefault(sh.SoCMax, 1)),
			MaxChargeW: int64(math.Round(math.Max(sh.MaxChargeW, 0))), MaxDischargeW: int64(math.Round(math.Max(sh.MaxDischargeW, 0))),
			ChargeEfficiency: efficiency(sh.ChargeEff), DischargeEfficiency: efficiency(sh.DischargeEff),
		},
	}
	s.MaxExportW = s.MaxImportW
	if sh.MaxExportW > 0 {
		s.MaxExportW = int64(math.Round(sh.MaxExportW))
	}
	if plan, ok := ep.Plans["0"]; ok && plan.Params.CapacityWh > 0 {
		pp := plan.Params
		s.ParamsSource = "plan"
		s.Battery.CapacityWh = int64(math.Round(pp.CapacityWh))
		s.Battery.MinSoC, s.Battery.MaxSoC = pp.SoCMin, pp.SoCMax
		s.Battery.MaxChargeW, s.Battery.MaxDischargeW = int64(math.Round(pp.MaxChargeW)), int64(math.Round(pp.MaxDischargeW))
		s.Battery.ChargeEfficiency, s.Battery.DischargeEfficiency = efficiency(pp.ChargeEfficiency), efficiency(pp.DischargeEfficiency)
	}
	if soc := ep.Measured.BatterySoC[0]; !math.IsNaN(soc) {
		v := clamp01(soc)
		s.Battery.InitialSoC = &v
	}
	if sh.DemandPerKW > 0 {
		price, topN, night := sh.DemandPerKW, sh.DemandTopN, sh.DemandNight
		if topN <= 0 {
			topN = 3
		}
		s.DemandCharge = DemandCharge{Enabled: true, PricePerKWOre: &price, TopN: &topN}
		if night > 0 {
			s.DemandCharge.NightWeight = &night
		}
	}
	if sh.HasLocation && math.Abs(sh.Latitude) <= 90 && math.Abs(sh.Longitude) <= 180 && (sh.Latitude != 0 || sh.Longitude != 0) {
		s.WeatherCell = &WeatherCell{
			SouthDeg:  math.Floor(sh.Latitude/weatherCellHeight) * weatherCellHeight,
			WestDeg:   math.Floor(sh.Longitude/weatherCellWidth) * weatherCellWidth,
			HeightDeg: weatherCellHeight, WidthDeg: weatherCellWidth,
		}
	}
	evSeen, pvSeen := false, false
	for i := 0; i < Slots; i++ {
		evSeen = evSeen || ep.Measured.EVW[i] > 1000
		pvSeen = pvSeen || ep.ActualPVW[i] > 100
	}
	s.Meta = Meta{
		Zone:            strings.ToUpper(in.Zone),
		Month:           int(in.Day.Month()),
		HasPV:           sh.HasPV || pvSeen,
		HasBattery:      s.Battery.CapacityWh > 0,
		HasEV:           sh.HasEVCharger || evSeen,
		HasHeatPump:     sh.HasHeatPump,
		HasDemandTariff: s.DemandCharge.Enabled,
	}
	return s
}

func efficiency(v float64) float64 {
	if !finite(v) || v <= 0 || v > 1 {
		return 0.95
	}
	return v
}

func orDefault(v, d float64) float64 {
	if !finite(v) || v <= 0 {
		return d
	}
	return v
}

func clamp01(v float64) float64 {
	if !finite(v) {
		return 0
	}
	return math.Min(math.Max(v, 0), 1)
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func known(xs []float64) float64 {
	n := 0
	for _, x := range xs {
		if !math.IsNaN(x) {
			n++
		}
	}
	return float64(n) / float64(len(xs))
}

func nanN(n int) Watts {
	out := make(Watts, n)
	for i := range out {
		out[i] = math.NaN()
	}
	return out
}

func nanSeries() Watts { return nanN(Slots) }

func round(ep *Episode) {
	ep.Coverage.Load = math.Round(ep.Coverage.Load*1000) / 1000
	ep.Coverage.PV = math.Round(ep.Coverage.PV*1000) / 1000
	ep.Coverage.Price = math.Round(ep.Coverage.Price*1000) / 1000
	ep.Coverage.Forecast = math.Round(ep.Coverage.Forecast*1000) / 1000
	ep.Outcome.ImportWh = math.Round(ep.Outcome.ImportWh)
	ep.Outcome.ExportWh = math.Round(ep.Outcome.ExportWh)
	ep.Outcome.CostOre = math.Round(ep.Outcome.CostOre*100) / 100
	if ep.Site.Battery.InitialSoC != nil {
		v := math.Round(*ep.Site.Battery.InitialSoC*1000) / 1000
		ep.Site.Battery.InitialSoC = &v
	}
	for k, p := range ep.Plans {
		p.TotalCostOre = math.Round(p.TotalCostOre*100) / 100
		ep.Plans[k] = p
	}
}
