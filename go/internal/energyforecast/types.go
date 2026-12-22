// Package energyforecast adapts Core's observations and issued weather to the
// versioned Energyplan forecast worker. All learned model code stays in Rust.
package energyforecast

import (
	"context"
	"encoding/json"
)

const ProtocolVersion = 1
const MaxPayloadBytes = 2 * 1024 * 1024
const MaxStateBytes = 1024 * 1024
const MaxObservations = 4096
const MaxHorizon = 512

// RoundTripper must stop I/O when the context expires. The existing MPC
// ProcessTransport satisfies this interface without a package dependency.
type RoundTripper interface {
	RoundTrip(context.Context, []byte) ([]byte, error)
}

type PVConfig struct {
	LatitudeDeg  float64  `json:"latitude_deg"`
	LongitudeDeg float64  `json:"longitude_deg"`
	ACLimitW     *float64 `json:"ac_limit_w,omitempty"`
}

type LoadConfig struct{}

type Config struct {
	PV   *PVConfig   `json:"pv,omitempty"`
	Load *LoadConfig `json:"load,omitempty"`
}

type RequestContext struct {
	RequestID      string          `json:"request_id"`
	SiteID         string          `json:"site_id"`
	ConfigRevision string          `json:"config_revision"`
	OriginMs       int64           `json:"origin_ms"`
	Config         Config          `json:"config"`
	State          json.RawMessage `json:"state,omitempty"`
}

// Interval is a full UTC quarter for observations. Predictions may cover a
// future portion within one UTC quarter, including the remainder after origin.
type Interval struct {
	ValidStartMs int64 `json:"valid_start_ms"`
	ValidEndMs   int64 `json:"valid_end_ms"`
}

// Features describe the civil schedule and the weather available at origin.
// LocalDay counts civil dates since 1970; Monday is weekday zero. Calendar
// features describe the containing quarter, including for partial predictions.
type Features struct {
	LocalDay             int64    `json:"local_day"`
	LocalWeekday         int      `json:"local_weekday"`
	LocalMinute          int      `json:"local_minute"`
	Home                 *bool    `json:"home,omitempty"`
	GHIWm2               *float64 `json:"ghi_w_m2,omitempty"`
	CloudPct             *float64 `json:"cloud_pct,omitempty"`
	TempC                *float64 `json:"temp_c,omitempty"`
	WeatherAvailableAtMs *int64   `json:"weather_available_at_ms,omitempty"`
}

type ObservationQuality string

const (
	QualityGood       ObservationQuality = "good"
	QualityMissing    ObservationQuality = "missing"
	QualityStale      ObservationQuality = "stale"
	QualityIncomplete ObservationQuality = "incomplete"
	QualityCurtailed  ObservationQuality = "curtailed"
	QualityClipped    ObservationQuality = "clipped"
)

// Observation uses interval-mean, generation-positive PV watts. Core converts
// its site-sign PV before this boundary. Missing power stays absent, not zero.
// Ordinary inverter AC clipping is Good; Clipped means a censored sensor reading.
type Observation struct {
	Interval
	Features
	AvailableAtMs  int64              `json:"available_at_ms"`
	HouseholdLoadW *float64           `json:"household_load_w,omitempty"`
	PVAvailableW   *float64           `json:"pv_available_w,omitempty"`
	LoadQuality    ObservationQuality `json:"load_quality"`
	PVQuality      ObservationQuality `json:"pv_quality"`
	// Parts and HouseholdPhaseW need FeatureLoadParts.
	Parts           []QuarterPart `json:"parts,omitempty"`
	HouseholdPhaseW *[3]float64   `json:"household_phase_w,omitempty"`
}

// FeatureLoadParts is the handshake feature for the parts of the load.
const FeatureLoadParts = "load_parts"

// MaxParts bounds the parts in one request.
const MaxParts = 16

// PartSpec is a part of the household load that Core measures or hears
// about apart from the house. Every part is inside household_load_w.
type PartSpec struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Phases     []int    `json:"phases,omitempty"`
	RunMinutes *float64 `json:"run_minutes,omitempty"`
}

// QuarterPart is a part's mean over a whole quarter. A part not measured
// over all of it is left out, not sent as zero.
type QuarterPart struct {
	ID     string      `json:"id"`
	W      float64     `json:"w"`
	PhaseW *[3]float64 `json:"phase_w,omitempty"`
	// Announced says the part's own forecast covered the quarter.
	Announced bool `json:"announced,omitempty"`
}

// Run is a finished run of a part, as measured.
type Run struct {
	ID       string    `json:"id"`
	StartMs  int64     `json:"start_ms"`
	EndMs    int64     `json:"end_ms"`
	EnergyWh float64   `json:"energy_wh"`
	ProfileW []float64 `json:"profile_w,omitempty"`
}

// PartLive is a part at the forecast origin.
type PartLive struct {
	ID          string      `json:"id"`
	AtMs        int64       `json:"at_ms"`
	W           float64     `json:"w"`
	PhaseW      *[3]float64 `json:"phase_w,omitempty"`
	RunStartMs  *int64      `json:"run_start_ms,omitempty"`
	RunEnergyWh *float64    `json:"run_energy_wh,omitempty"`
	RecentW     *float64    `json:"recent_w,omitempty"`
}

type PartWindow struct {
	StartMs int64   `json:"start_ms"`
	EndMs   int64   `json:"end_ms"`
	W       float64 `json:"w"`
}

// PartForecast is a part's own forecast. With UntilMs it is a whole plan.
type PartForecast struct {
	ID      string       `json:"id"`
	Windows []PartWindow `json:"windows"`
	UntilMs *int64       `json:"until_ms,omitempty"`
}

type HorizonSlot struct {
	Interval
	Features
}

type UpdateRequest struct {
	RequestContext
	Observations []Observation `json:"observations"`
	// Parts lists every part, even none, when the worker has
	// FeatureLoadParts: a part left out is forgotten.
	Parts *[]PartSpec `json:"parts,omitempty"`
	Runs  []Run       `json:"runs,omitempty"`
}
type PredictRequest struct {
	RequestContext
	Horizon       []HorizonSlot  `json:"horizon"`
	Parts         *[]PartSpec    `json:"parts,omitempty"`
	PartsLive     []PartLive     `json:"parts_live,omitempty"`
	PartsForecast []PartForecast `json:"parts_forecast,omitempty"`
}

// ResetRequest starts a new learning period for one signal. OriginMs is the
// current request time; LearningStartedMs also permits replay of a saved intent.
type ResetRequest struct {
	RequestContext
	Signal            string `json:"signal"`
	LearningStartedMs int64  `json:"learning_started_ms"`
}

type ReplyContext struct {
	Op                  string          `json:"op"`
	Version             int             `json:"version"`
	Action              string          `json:"action"`
	RequestID           string          `json:"request_id"`
	SiteID              string          `json:"site_id"`
	ConfigRevision      string          `json:"config_revision"`
	OriginMs            int64           `json:"origin_ms"`
	OK                  bool            `json:"ok"`
	Error               json.RawMessage `json:"error,omitempty"`
	ModelRevision       uint64          `json:"model_revision"`
	LatestTrainingMs    LatestInput     `json:"latest_training_ms"`
	LatestInputMs       LatestInput     `json:"latest_input_ms"`
	LatestAvailableAtMs LatestInput     `json:"latest_available_at_ms"`
}

type UpdateCount struct {
	Applied int `json:"applied"`
	Skipped int `json:"skipped"`
}
type UpdateCounts struct {
	PV   *UpdateCount `json:"pv,omitempty"`
	Load *UpdateCount `json:"load,omitempty"`
}
type UpdateReply struct {
	ReplyContext
	State       json.RawMessage `json:"state"`
	Updates     UpdateCounts    `json:"updates"`
	Parts       []PartSummary   `json:"parts,omitempty"`
	RestPhases  *RestPhases     `json:"rest_phases,omitempty"`
	RunsLearned int             `json:"runs_learned,omitempty"`
}

// PartSummary is what the worker has learned about a part.
type PartSummary struct {
	ID              string   `json:"id"`
	Runs            int      `json:"runs"`
	TypicalMinutes  *float64 `json:"typical_minutes"`
	TypicalW        *float64 `json:"typical_w"`
	HabitQuarters   float64  `json:"habit_quarters"`
	HeatingWPerDegC float64  `json:"heating_w_per_degc"`
	SkillQuarters   float64  `json:"skill_quarters"`
	HabitMAEW       *float64 `json:"habit_mae_w"`
	FlatMAEW        *float64 `json:"flat_mae_w"`
}

// RestPhases is how the rest of the household splits across the phases.
type RestPhases struct {
	Share    [3]float64 `json:"share"`
	Quarters float64    `json:"quarters"`
}

// SlotParts is the parts over one prediction interval. The household is
// the load estimate less HabitW, at least zero, plus W.
type SlotParts struct {
	W             float64      `json:"w"`
	HabitW        float64      `json:"habit_w"`
	PhaseW        [3]float64   `json:"phase_w"`
	UnknownPhaseW float64      `json:"unknown_phase_w"`
	RestShare     [3]float64   `json:"rest_share"`
	ByPart        []PartAmount `json:"by_part"`
}

// PartAmount is one part's expected draw and what of it the house forecast
// already holds.
type PartAmount struct {
	ID     string  `json:"id"`
	W      float64 `json:"w"`
	HabitW float64 `json:"habit_w"`
}
type ResetReply struct {
	ReplyContext
	State             json.RawMessage `json:"state"`
	Signal            string          `json:"signal"`
	LearningStartedMs int64           `json:"learning_started_ms"`
}
type LatestInput struct {
	PV   *int64 `json:"pv,omitempty"`
	Load *int64 `json:"load,omitempty"`
}

// Estimate bounds are provisional model output, not calibrated quantiles.
// Unknown is explicit and cannot turn into a zero-watt forecast on decode.
type Estimate struct {
	Known       bool     `json:"known"`
	PointW      *float64 `json:"point_w,omitempty"`
	LowerW      *float64 `json:"lower_w,omitempty"`
	UpperW      *float64 `json:"upper_w,omitempty"`
	Quality     string   `json:"quality"`
	Uncertainty string   `json:"uncertainty"`
	Coverage    float64  `json:"coverage"`
}

type Prediction struct {
	Interval
	PV    *Estimate  `json:"pv,omitempty"`
	Load  *Estimate  `json:"load,omitempty"`
	Parts *SlotParts `json:"parts,omitempty"`
}
type PredictReply struct {
	ReplyContext
	Predictions []Prediction `json:"predictions"`
}
