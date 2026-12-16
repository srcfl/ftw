package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/srcfl/ftw/go/internal/diskcheck"
	"github.com/srcfl/ftw/go/internal/events"
)

const (
	// backupKeep is how many scheduled backups stay. Damage can be weeks old
	// before anyone sees it, so there must be one from before.
	backupKeep = 4
	// backupNightFrom and backupNightTo are the household hours a scheduled
	// backup starts in. One copies the whole history, so it keeps out of the
	// way of the day, and begins before the nightly disk check.
	backupNightFrom, backupNightTo = 1, 5
	// backupGraceDays is how late a backup may be before the owner is told,
	// and before Core stops waiting for a night.
	backupGraceDays = 2
	// backupRetry keeps a backup that failed from running again all night.
	backupRetry       = 12 * time.Hour
	backupPoll        = 5 * time.Minute
	backupScheduleKey = "backup/schedule"
	// backupStopped is the failure of a scheduled backup that never ended.
	backupStopped = "FTW stopped before the backup was done."
)

// backupRecord is what the schedule remembers between starts. The archives
// cannot tell it: they are away with the disk that holds them.
type backupRecord struct {
	Dir string `json:"dir"`
	// SinceMs is when the schedule began with Dir.
	SinceMs   int64  `json:"since_ms"`
	LastMs    int64  `json:"last_ms,omitempty"`
	LastError string `json:"last_error,omitempty"`
	ErrorMs   int64  `json:"error_ms,omitempty"`
	ToldMs    int64  `json:"told_ms,omitempty"`
	// StartedMs is when a scheduled backup began that has not ended. A start
	// of Core that finds it knows Core stopped during that backup.
	StartedMs int64 `json:"started_ms,omitempty"`
}

// The states of backupSchedule.
const (
	backupOff       = "off"         // the owner turned it off
	backupNoDisk    = "no_disk"     // no directory on another disk is chosen
	backupDiskGone  = "disk_absent" // the chosen directory is not on another disk now
	backupScheduled = "scheduled"
	backupOverdue   = "overdue"
)

// backupSchedule is what GET /api/backups says about the backups Core makes
// by itself.
type backupSchedule struct {
	State     string `json:"state"`
	EveryDays int    `json:"every_days"`
	Keep      int    `json:"keep"`
	LastMs    int64  `json:"last_ms,omitempty"`
	NextMs    int64  `json:"next_ms,omitempty"`
	// Detail says what is wrong and what to do, and is empty while all is
	// well.
	Detail string `json:"detail,omitempty"`
}

// backupSettings reads what a settings change replaces while Core runs.
func (s *Server) backupSettings() (dir string, everyDays int) {
	if s.deps.CfgMu != nil {
		s.deps.CfgMu.RLock()
		defer s.deps.CfgMu.RUnlock()
	}
	return s.deps.BackupDir, s.deps.BackupEveryDays
}

func (s *Server) anotherDisk(dir, data string) (bool, error) {
	if s.deps.AnotherDisk != nil {
		return s.deps.AnotherDisk(dir, data)
	}
	return diskcheck.OnAnotherDisk(dir, data)
}

func (s *Server) loadBackupRecord() backupRecord {
	var rec backupRecord
	if s.deps.State != nil {
		if raw, ok := s.deps.State.LoadConfig(backupScheduleKey); ok {
			_ = json.Unmarshal([]byte(raw), &rec)
		}
	}
	return rec
}

func (s *Server) saveBackupRecord(rec backupRecord) {
	raw, err := json.Marshal(rec)
	if err == nil {
		err = s.deps.State.SaveConfig(backupScheduleKey, string(raw))
	}
	if err != nil {
		slog.Warn("remember the backup schedule", "err", err)
	}
}

// backupSchedule reads where the schedule stands at now. It writes nothing.
func (s *Server) backupSchedule(now time.Time) backupSchedule {
	dir, every := s.backupSettings()
	out := backupSchedule{State: backupScheduled, EveryDays: every, Keep: backupKeep}
	rec := s.loadBackupRecord()
	switch {
	case out.EveryDays <= 0:
		out.State = backupOff
		return out
	case dir == "" || s.deps.DataDir == "" || pathWithin(s.deps.DataDir, dir):
		out.State = backupNoDisk
		out.Detail = "Backups are on the same disk as FTW's data and are lost with it. Choose a directory on another disk."
		return out
	}
	if rec.Dir == dir {
		out.LastMs = rec.LastMs
	}
	another, err := s.anotherDisk(dir, s.deps.DataDir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		out.State, out.Detail = backupDiskGone, dir+" does not exist. Connect the backup disk, or create the directory on it."
	case err != nil:
		out.State, out.Detail = backupDiskGone, "The backup directory cannot be read: "+err.Error()
	case !another:
		out.State, out.Detail = backupDiskGone, dir+" is not on another disk than FTW's data. Connect the backup disk, or choose another directory."
	case rec.Dir == dir && rec.LastError != "":
		out.Detail = "The last try failed: " + rec.LastError
	}
	if rec.Dir == dir && rec.lateBy(now, out.EveryDays) > 0 {
		out.State = backupOverdue
	}
	if out.State == backupScheduled && out.LastMs > 0 {
		next := nightAfter(time.UnixMilli(out.LastMs).In(now.Location()).AddDate(0, 0, every))
		out.NextMs = max(next.UnixMilli(), now.UnixMilli())
	}
	return out
}

// lateBy is how long ago the owner should have been told, or less than zero.
func (rec backupRecord) lateBy(now time.Time, everyDays int) time.Duration {
	from := time.UnixMilli(cmp.Or(rec.LastMs, rec.SinceMs))
	return now.Sub(from.AddDate(0, 0, everyDays+backupGraceDays))
}

// nightAfter is the first moment at or after t in the backup hours.
func nightAfter(t time.Time) time.Time {
	switch {
	case t.Hour() < backupNightFrom:
		return time.Date(t.Year(), t.Month(), t.Day(), backupNightFrom, 0, 0, 0, t.Location())
	case t.Hour() >= backupNightTo:
		return time.Date(t.Year(), t.Month(), t.Day()+1, backupNightFrom, 0, 0, 0, t.Location())
	}
	return t
}

// due reports whether a backup should start at now. The first one to a disk
// starts at once, so its owner sees that it works.
func (rec backupRecord) due(now time.Time, everyDays int) bool {
	if rec.ErrorMs > 0 && now.Sub(time.UnixMilli(rec.ErrorMs)) < backupRetry {
		return false
	}
	if rec.LastMs == 0 || rec.lateBy(now, everyDays) > 0 {
		return true
	}
	// Half a day early counts, or each one would start later than the last
	// and drift out of the night.
	from := time.UnixMilli(rec.LastMs).In(now.Location()).AddDate(0, 0, everyDays).Add(-12 * time.Hour)
	return !now.Before(from) && now.Hour() >= backupNightFrom && now.Hour() < backupNightTo
}

// RunBackupSchedule makes backups on another disk by itself until ctx ends.
func (s *Server) RunBackupSchedule(ctx context.Context) {
	tick := time.NewTicker(backupPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.backupTick(ctx, time.Now())
		}
	}
}

func (s *Server) backupTick(ctx context.Context, now time.Time) {
	dir, every := s.backupSettings()
	if s.deps.State == nil || every <= 0 || dir == "" || pathWithin(s.deps.DataDir, dir) {
		return
	}
	rec := s.loadBackupRecord()
	if rec.Dir != dir {
		rec = backupRecord{Dir: dir, SinceMs: now.UnixMilli()}
		s.saveBackupRecord(rec)
	}
	if rec.StartedMs > 0 {
		// Killed for memory, a tester's Core began the same backup five
		// minutes after each start. Such a stop is a failed try.
		slog.Warn("a scheduled backup did not end: FTW stopped during it", "dir", dir, "started", time.UnixMilli(rec.StartedMs))
		rec.LastError, rec.ErrorMs, rec.StartedMs = backupStopped, rec.StartedMs, 0
		s.saveBackupRecord(rec)
	}
	// Create would make the directory, and fill FTW's own disk while the
	// backup disk is out.
	if another, err := s.anotherDisk(dir, s.deps.DataDir); err == nil && another && rec.due(now, every) {
		rec.StartedMs = now.UnixMilli()
		s.saveBackupRecord(rec)
		_, _, err := s.makeBackup(ctx, dir, true)
		rec.StartedMs = 0
		var refused *backupRefusal
		switch {
		case ctx.Err() != nil || (errors.As(err, &refused) && refused.busy):
			// Stopping, or busy; the next tick tries again.
			s.saveBackupRecord(rec)
			return
		case err != nil:
			rec.LastError, rec.ErrorMs = err.Error(), now.UnixMilli()
		default:
			rec = backupRecord{Dir: dir, SinceMs: rec.SinceMs, LastMs: now.UnixMilli()}
			s.pruneBackups(dir)
		}
		s.saveBackupRecord(rec)
	}
	if rec.ToldMs == 0 && rec.lateBy(now, every) > 0 {
		rec.ToldMs = now.UnixMilli()
		s.saveBackupRecord(rec)
		s.tellBackupOverdue(rec, now)
	}
}

func (s *Server) tellBackupOverdue(rec backupRecord, now time.Time) {
	summary := "No backup has been made yet."
	if rec.LastMs > 0 {
		summary = fmt.Sprintf("The last backup is from %s.", time.UnixMilli(rec.LastMs).In(now.Location()).Format("2 January 2006"))
	}
	if detail := s.backupSchedule(now).Detail; detail != "" {
		summary += " " + detail
	}
	slog.Warn("scheduled backup is overdue", "dir", rec.Dir, "detail", summary)
	if s.deps.Events != nil {
		s.deps.Events.Publish(events.BackupOverdue{Summary: summary, At: now})
	}
}

// pruneBackups keeps the newest scheduled backups. It deletes none that the
// owner asked for, and none at all while the disk check finds damage: an old
// one may then be the last with sound data.
func (s *Server) pruneBackups(dir string) {
	if s.deps.DiskCheck != nil && s.deps.DiskCheck().Status == diskcheck.StatusDamaged {
		return
	}
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	archives, err := listBackups(dir)
	if err != nil {
		slog.Warn("list backups", "dir", dir, "err", err)
		return
	}
	kept := 0
	for _, info := range archives {
		if !info.Scheduled {
			continue
		}
		if kept++; kept <= backupKeep {
			continue
		}
		if err := os.Remove(info.Path); err != nil {
			slog.Warn("delete an old scheduled backup", "id", info.ID, "err", err)
			continue
		}
		_ = os.Remove(verificationPath(info.Path))
		slog.Info("deleted an old scheduled backup", "id", info.ID)
	}
}
