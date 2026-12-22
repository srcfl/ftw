package main

import (
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/srcfl/ftw/go/internal/consumers"
	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/mpc"
)

// forecastSourcePick is one signal's source, chosen from paired errors of the
// Energyplan and legacy forecasts in the same issue. An empty Source leaves
// the choice to the worker's quality label.
type forecastSourcePick struct {
	Source                     string
	Samples, Hours, Days       int
	EnergyplanMAEW, LegacyMAEW float64
}

type forecastSourceChoice struct {
	PV   [6]forecastSourcePick
	Load [6]forecastSourcePick
	// Parts compares the household with the worker's parts in it (Source
	// "parts") against the house forecast alone ("house"), at each lead.
	Parts [6]partsSourcePick
}

// partsSourcePick is the measured choice for the parts of the load. An empty
// Source uses the worker's parts.
type partsSourcePick struct {
	Source               string
	Samples, Hours, Days int
	PartsMAEW, HouseMAEW float64
}

// One sunny or unusual day must not pick the source: require scored hours
// spread over several days and a clear gap. Evidence older than a week is
// dropped because both models keep learning.
const (
	forecastChoiceWindow   = 7 * 24 * time.Hour
	forecastChoiceMinHours = 48
	forecastChoiceMinDays  = 3
	forecastChoiceMargin   = 0.1
)

func chooseForecastSources(history []forecasting.ErrorSample, cohort string, origin int64) forecastSourceChoice {
	since := origin - forecastChoiceWindow.Milliseconds()
	var byLead [6][]forecasting.ErrorSample
	for _, e := range history {
		if e.ConfigVersion == cohort && e.StartMS >= since && e.AvailableAtMS <= origin && e.Lead >= 0 && e.Lead < len(byLead) {
			byLead[e.Lead] = append(byLead[e.Lead], e)
		}
	}
	var choice forecastSourceChoice
	// A source that wins tomorrow can still lose in the next hour. Each
	// horizon needs its own measured gap and sufficient independent hours.
	for lead, samples := range byLead {
		choice.PV[lead] = pickForecastSource(forecasting.PoolFrozenSeries(samples, "energyplan", "legacy_shadow", "pv_daylight"))
		choice.Load[lead] = pickForecastSource(forecasting.PoolFrozenSeries(samples, "energyplan", "legacy_shadow", "load"))
		choice.Parts[lead] = pickPartsSource(forecasting.PoolFrozenSeries(samples, "parts", "champion", "load"))
	}
	return choice
}

func pickForecastSource(m forecasting.PooledPairMetric) forecastSourcePick {
	pick := forecastSourcePick{Samples: m.Samples, Hours: m.Hours, Days: m.Days,
		EnergyplanMAEW: m.ChampionMAEW, LegacyMAEW: m.CandidateMAEW}
	if pick.Hours < forecastChoiceMinHours || pick.Days < forecastChoiceMinDays {
		return pick
	}
	switch {
	case pick.EnergyplanMAEW < pick.LegacyMAEW*(1-forecastChoiceMargin):
		pick.Source = "energyplan"
	case pick.LegacyMAEW < pick.EnergyplanMAEW*(1-forecastChoiceMargin):
		pick.Source = "legacy"
	}
	return pick
}

// pickPartsSource keeps the worker's parts unless a week of paired errors
// shows the house forecast alone clearly better.
func pickPartsSource(m forecasting.PooledPairMetric) partsSourcePick {
	pick := partsSourcePick{Samples: m.Samples, Hours: m.Hours, Days: m.Days, PartsMAEW: m.ChampionMAEW, HouseMAEW: m.CandidateMAEW}
	if pick.Hours >= forecastChoiceMinHours && pick.Days >= forecastChoiceMinDays &&
		pick.HouseMAEW < pick.PartsMAEW*(1-forecastChoiceMargin) {
		pick.Source = "house"
	}
	return pick
}

// planParts is what the plan counts of the parts in each slot. Where they
// scored worse, it keeps the house forecast they were scored against and
// counts only what a part announced: the owner or the part's own controller
// said so, and that must reach the plan whatever the learned parts scored.
func planParts(choice forecastSourceChoice, originMs int64, slots []mpc.Slot, parts, announced []consumers.SlotForecast) []consumers.SlotForecast {
	out := slices.Clone(parts)
	for i, s := range slots {
		if choice.Parts[forecasting.LeadBucket(originMs, s.StartMs)].Source == "house" {
			out[i] = announced[i]
		}
	}
	return out
}

var forecastLeadNames = [6]string{"0-1h", "1-3h", "3-6h", "6-12h", "12-24h", "24h+"}

// partsScore is the parts' choice as the consumers API shows it: the leads
// with paired samples.
func partsScore(choice forecastSourceChoice) []consumers.LeadScore {
	var out []consumers.LeadScore
	for lead, pick := range choice.Parts {
		if pick.Samples == 0 {
			continue
		}
		source := "energyplan"
		if pick.Source == "house" {
			source = "core"
		}
		out = append(out, consumers.LeadScore{Lead: forecastLeadNames[lead], Hours: pick.Hours, Days: pick.Days,
			PartsMAEW: math.Round(pick.PartsMAEW), HouseMAEW: math.Round(pick.HouseMAEW), Source: source})
	}
	return out
}

// forecastSeriesOf names the archived series that holds a source's own
// forecast.
func forecastSeriesOf(source string) string {
	if source == "energyplan" {
		return "energyplan"
	}
	return "legacy_shadow"
}

// forecastMixSeries names the forecast that takes PV from one series and load
// from another.
func forecastMixSeries(pv, load string) string {
	if pv == load {
		return pv
	}
	return "mix:" + pv + "+" + load
}

// riskEvidence holds each source's own errors and both mixes of them, scored
// on the same issues. A slot's margin then describes the sources it plans
// with, whichever sources earlier plans used.
func riskEvidence(history []forecasting.ErrorSample) []forecasting.ErrorSample {
	own := make([]forecasting.ErrorSample, 0, len(history))
	for _, e := range history {
		if e.Series == "energyplan" || e.Series == "legacy_shadow" {
			own = append(own, e)
		}
	}
	out := append([]forecasting.ErrorSample(nil), own...)
	for _, mix := range [][2]string{{"energyplan", "legacy_shadow"}, {"legacy_shadow", "energyplan"}} {
		out = append(out, forecasting.ComposeFrozenSeries(own, mix[0], mix[1], forecastMixSeries(mix[0], mix[1]))...)
	}
	return out
}

// noteSourceChoice logs when measured errors move a signal to another source.
func (f *forecastTracker) noteSourceChoice(c forecastSourceChoice) {
	f.mu.Lock()
	old := f.sourceChoice
	f.sourceChoice = c
	f.mu.Unlock()
	note := func(signal string, lead int, before, pick forecastSourcePick) {
		if before.Source == pick.Source {
			return
		}
		source := pick.Source
		if source == "" {
			source = "quality_rule"
		}
		slog.Info("forecast source chosen", "signal", signal, "lead_bucket", lead, "source", source, "hours", pick.Hours,
			"days", pick.Days, "energyplan_mae_w", int(pick.EnergyplanMAEW), "legacy_mae_w", int(pick.LegacyMAEW))
	}
	for lead, pick := range c.PV {
		note("pv", lead, old.PV[lead], pick)
	}
	for lead, pick := range c.Load {
		note("load", lead, old.Load[lead], pick)
	}
}
