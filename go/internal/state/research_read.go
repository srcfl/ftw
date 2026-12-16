package state

import (
	"context"
	"database/sql"
	"errors"

	"github.com/srcfl/ftw/go/internal/forecasting"
)

// Reads for research episodes (package research). They only read: nothing
// here changes what the box keeps or for how long.

// LatestForecastIssueAt returns the newest forecast issued in [notBefore, at].
// It reads state.db first, which holds 30 days, then the long archive, which
// holds two years thinned to one run per hour. ok is false when neither has
// one. The long archive counts only once Core has opened it.
func (s *Store) LatestForecastIssueAt(ctx context.Context, notBefore, at int64) (forecasting.Issue, bool, error) {
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT payload FROM forecast_issues
 WHERE issued_at_ms>=? AND issued_at_ms<=? ORDER BY issued_at_ms DESC,id DESC LIMIT 1`, notBefore, at).Scan(&data)
	switch {
	case err == nil:
		issue, _, decodeErr := decodeForecastIssue(data)
		if decodeErr != nil {
			return forecasting.Issue{}, false, decodeErr
		}
		return issue, true, nil
	case !errors.Is(err, sql.ErrNoRows):
		return forecasting.Issue{}, false, err
	}
	arch := s.openedForecastLongArchive()
	if arch == nil {
		return forecasting.Issue{}, false, nil
	}
	var runID string
	err = arch.db.QueryRowContext(ctx, `SELECT run_id FROM fa_runs
 WHERE issued_at_ms>=? AND issued_at_ms<=? ORDER BY issued_at_ms DESC,run_id DESC LIMIT 1`, notBefore, at).Scan(&runID)
	if errors.Is(err, sql.ErrNoRows) {
		return forecasting.Issue{}, false, nil
	}
	if err != nil {
		return forecasting.Issue{}, false, err
	}
	issue, err := arch.LoadIssue(ctx, runID)
	if err != nil {
		return forecasting.Issue{}, false, err
	}
	return issue, true, nil
}

// LoadArchivedForecastObservations returns the long archive's 15-minute
// truth rows in [since, until). It is empty until Core has opened the
// archive. state.db's own rows come from LoadForecastObservations.
func (s *Store) LoadArchivedForecastObservations(ctx context.Context, since, until int64) ([]forecasting.Observation, error) {
	arch := s.openedForecastLongArchive()
	if arch == nil {
		return nil, nil
	}
	rows, err := arch.db.QueryContext(ctx, `SELECT start_ms,end_ms,config_version,available_at_ms,pv_w,load_w,pv_known,load_known,quality
 FROM fa_observations_15m WHERE start_ms>=? AND end_ms<=? ORDER BY start_ms,end_ms,config_version LIMIT ?`,
		since, until, MaxForecastObservations+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []forecasting.Observation
	for rows.Next() {
		if len(out) == MaxForecastObservations {
			return nil, errors.New("archived observation load exceeds memory limit")
		}
		var o forecasting.Observation
		var pvKnown, loadKnown int
		if err := rows.Scan(&o.StartMS, &o.EndMS, &o.ConfigVersion, &o.AvailableAtMS, &o.PVW, &o.LoadW, &pvKnown, &loadKnown, &o.Quality); err != nil {
			return nil, err
		}
		o.PVKnown, o.LoadKnown = pvKnown != 0, loadKnown != 0
		out = append(out, o)
	}
	return out, rows.Err()
}

// OldestHistoryMS is the start of the oldest retained history row, or 0
// when there is none.
func (s *Store) OldestHistoryMS(ctx context.Context) (int64, error) {
	if s.history == nil {
		return 0, nil
	}
	var oldest sql.NullInt64
	if err := s.history.QueryRowContext(ctx, `SELECT MIN(m) FROM (
 SELECT MIN(start_ms) AS m FROM history_dashboard
 UNION ALL SELECT MIN(ts_ms) FROM history_hot)`).Scan(&oldest); err != nil {
		return 0, err
	}
	return oldest.Int64, nil
}

// FirstHistoryMS is the start of the first history row in [sinceMs, untilMs],
// or 0 when there is none. Rows with a flow left out count: the box stored
// what it could measure.
func (s *Store) FirstHistoryMS(ctx context.Context, sinceMs, untilMs int64) (int64, error) {
	if s.history == nil {
		return 0, nil
	}
	var first sql.NullInt64
	err := s.history.QueryRowContext(ctx, `SELECT MIN(m) FROM (
 SELECT MIN(start_ms) AS m FROM history_dashboard WHERE start_ms BETWEEN ?1 AND ?2
 UNION ALL SELECT MIN(start_ms) FROM history_dashboard_partial WHERE start_ms BETWEEN ?1 AND ?2
 UNION ALL SELECT MIN(ts_ms) FROM history_hot WHERE ts_ms BETWEEN ?1 AND ?2)`, sinceMs, untilMs).Scan(&first)
	return first.Int64, err
}

// openedForecastLongArchive is the long archive if Core has opened it. It
// never opens the file: that can take minutes and belongs to the archiver.
func (s *Store) openedForecastLongArchive() *ForecastLongArchive {
	s.forecastLongMu.Lock()
	defer s.forecastLongMu.Unlock()
	if s.forecastLongClosed {
		return nil
	}
	return s.forecastLong
}
