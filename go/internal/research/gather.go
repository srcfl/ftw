package research

import (
	"context"
	"time"

	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/state"
)

// Source is the box's stores as an episode reads them. *state.Store is one.
type Source interface {
	LoadForecastObservations(ctx context.Context, since, until int64) ([]forecasting.Observation, error)
	LoadArchivedForecastObservations(ctx context.Context, since, until int64) ([]forecasting.Observation, error)
	LoadHistoryContext(ctx context.Context, sinceMs, untilMs int64, maxPoints int) ([]state.HistoryPoint, error)
	LoadPrices(zone string, sinceMs, untilMs int64) ([]state.PricePoint, error)
	LoadForecasts(sinceMs, untilMs int64) ([]state.ForecastPoint, error)
	LatestForecastIssueAt(ctx context.Context, notBefore, at int64) (forecasting.Issue, bool, error)
	LoadDiagnosticAt(tsMs int64) (*state.DiagnosticRow, error)
	OldestHistoryMS(ctx context.Context) (int64, error)
}

// Gather reads one day's inputs. A store that fails leaves its part empty,
// and Build then judges whether the day still holds enough.
func Gather(ctx context.Context, src Source, day time.Time, base Inputs) (Inputs, error) {
	in := base
	in.Day = day
	// The day is 96 slots of real time, also across a clock change, so end
	// follows the slots and not the wall clock.
	t0 := day.UnixMilli()
	end := t0 + DaySlots*SlotMS

	obs, err := src.LoadForecastObservations(ctx, t0, end)
	if err != nil {
		return in, err
	}
	archived, err := src.LoadArchivedForecastObservations(ctx, t0, end)
	if err != nil {
		return in, err
	}
	in.Observations = append(archived, obs...)

	if in.History, err = src.LoadHistoryContext(ctx, t0, end-1, 0); err != nil {
		return in, err
	}
	if in.Prices, err = src.LoadPrices(in.Zone, t0, end); err != nil {
		return in, err
	}
	if in.Weather, err = src.LoadForecasts(t0, t0+WeatherSlots*SlotMS); err != nil {
		return in, err
	}
	in.Issues = map[int]forecasting.Issue{}
	in.Plans = map[int]PlanRecord{}
	for _, k := range DecisionSlots() {
		if err := ctx.Err(); err != nil {
			return in, err
		}
		at := t0 + int64(k)*SlotMS
		issue, ok, err := src.LatestForecastIssueAt(ctx, at-maxSnapshotAge.Milliseconds(), at)
		if err != nil {
			return in, err
		}
		if ok {
			in.Issues[k] = issue
		}
		row, err := src.LoadDiagnosticAt(at)
		if err != nil {
			return in, err
		}
		if row != nil {
			in.Plans[k] = PlanRecord{ComputedAtMS: row.TsMs, JSON: row.JSON}
		}
	}
	return in, nil
}
