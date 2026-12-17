package state

import (
	"context"
	"database/sql"
	"log/slog"
	"time"
)

// recordedSpan is how much recorded time the clock has to match. It is also
// how long a wrong clock can run before retention takes it for the true one.
const recordedSpan = 7 * 24 * time.Hour

// recordedNow is the time retention counts its ages from: now, less the hours
// with no history among the newest seven recorded days. On a box that never
// stopped it is now. A clock that jumps ahead brings no history with it, so
// the charts keep their age and nothing is deleted or folded early. After a
// true outage the old charts stay for seven more recorded days. Core and box
// restarts change nothing, since only stored history counts. With no history
// before now it is 1970, which no age reaches past.
func (s *Store) recordedNow(ctx context.Context, now time.Time) (time.Time, error) {
	hours := int64(recordedSpan / time.Hour)
	oldest, n := now.UnixMilli()+1, int64(0)
	for ; n < hours; n++ {
		var last sql.NullInt64
		if err := s.history.QueryRowContext(ctx, `SELECT MAX(ms) FROM (
 SELECT MAX(start_ms) AS ms FROM ts_buckets WHERE resolution_ms=? AND start_ms<?
 UNION ALL SELECT MAX(last_ms) FROM history_dashboard WHERE last_ms<?
 UNION ALL SELECT MAX(last_ms) FROM history_dashboard_partial WHERE last_ms<?)`,
			ArchiveResolutionMS, oldest, oldest, oldest).Scan(&last); err != nil {
			return time.Time{}, err
		}
		if !last.Valid {
			break
		}
		oldest = bucketStart(last.Int64, HistoryHourResolutionMS)
	}
	if n == 0 {
		return time.UnixMilli(0), nil
	}
	recorded := now
	if r := time.UnixMilli(oldest + n*HistoryHourResolutionMS); r.Before(now) {
		recorded = r
	}
	s.noteClockAhead(now.Sub(recorded))
	return recorded, nil
}

// noteClockAhead tells health how far the clock runs ahead of the recorded
// history, and the log the first time that passes a day.
func (s *Store) noteClockAhead(ahead time.Duration) {
	s.maintenanceStatusMu.Lock()
	first := ahead > 24*time.Hour && s.maintenanceStatus.ClockAheadMS <= 24*time.Hour.Milliseconds()
	s.maintenanceStatus.ClockAheadMS = ahead.Milliseconds()
	s.maintenanceStatusMu.Unlock()
	if first {
		slog.Warn("the clock is ahead of the stored history; older charts stay until seven more days are recorded", "ahead", ahead.Round(time.Hour))
	}
}
