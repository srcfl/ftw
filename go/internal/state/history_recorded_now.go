package state

import (
	"context"
	"database/sql"
	"log/slog"
	"time"
)

// recordedSpan is how long history has to run without a gap of more than
// recordedBreak before retention trusts the clock, and recordedReach how much
// of the newest history it looks through for that. So a wrong clock is taken
// for the true one after seven days in a row, or four weeks in all.
const (
	recordedSpan  = 7 * 24 * time.Hour
	recordedBreak = 24 * time.Hour
	recordedReach = 4 * recordedSpan
)

// recordedNow is the time retention counts its ages from: now, less the hours
// with no history back to the newest recordedSpan without a long gap. On a box
// that never stopped it is now. A clock that jumps ahead brings no history with
// it, so the charts keep their age and nothing is deleted or folded early. The
// hours it stamped ahead stay, and a later jump meets them, so each spell
// counts on its own. After a true outage the old charts stay until seven more
// days are recorded. Core and box restarts change nothing, since only stored
// history counts. With no history before now it is 1970, which no age reaches
// past.
func (s *Store) recordedNow(ctx context.Context, now time.Time) (time.Time, error) {
	oldest, total := now.UnixMilli()+1, time.Duration(0)
	for run := time.Duration(0); run < recordedSpan && total < recordedReach; run, total = run+time.Hour, total+time.Hour {
		var last sql.NullInt64
		if err := s.queryNewestRow(ctx, `SELECT MAX(ms) FROM (
 SELECT MAX(start_ms) AS ms FROM ts_buckets WHERE resolution_ms=? AND start_ms<?
 UNION ALL SELECT MAX(start_ms) FROM ts_blocks WHERE start_ms<?
 UNION ALL SELECT MAX(last_ms) FROM history_dashboard WHERE last_ms<?
 UNION ALL SELECT MAX(last_ms) FROM history_dashboard_partial WHERE last_ms<?)`,
			ArchiveResolutionMS, oldest, oldest, oldest, oldest).Scan(&last); err != nil {
			return time.Time{}, err
		}
		if !last.Valid {
			break
		}
		hour := bucketStart(last.Int64, HistoryHourResolutionMS)
		if oldest-hour > (recordedBreak + time.Hour).Milliseconds() {
			run = 0
		}
		oldest = hour
	}
	if total == 0 {
		return time.UnixMilli(0), nil
	}
	recorded := now
	if r := time.UnixMilli(oldest).Add(total); r.Before(now) {
		recorded = r
	}
	s.noteHistoryGap(now.Sub(recorded))
	return recorded, nil
}

// noteHistoryGap tells health how many hours without history retention leaves
// out, and the log the first time that passes a day. A box that was off and a
// clock that is ahead look the same here.
func (s *Store) noteHistoryGap(gap time.Duration) {
	s.maintenanceStatusMu.Lock()
	first := gap > recordedBreak && s.maintenanceStatus.HistoryGapMS <= recordedBreak.Milliseconds()
	s.maintenanceStatus.HistoryGapMS = gap.Milliseconds()
	s.maintenanceStatusMu.Unlock()
	if first {
		slog.Info("history has a gap: the box was off, or its clock is ahead; older charts stay until seven days in a row are recorded", "gap", gap.Round(time.Hour))
	}
}
