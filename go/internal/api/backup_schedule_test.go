package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/backup"
	"github.com/srcfl/ftw/go/internal/diskcheck"
	"github.com/srcfl/ftw/go/internal/events"
	"github.com/srcfl/ftw/go/internal/state"
)

type scheduleRig struct {
	srv   *Server
	dir   string
	told  []string
	disk  string // what the chosen directory lies on: "usb", "same" or "gone"
	check diskcheck.Report
}

func newScheduleRig(t *testing.T) *scheduleRig {
	t.Helper()
	dataDir := t.TempDir()
	r := &scheduleRig{dir: filepath.Join(t.TempDir(), "usb"), disk: "usb"}
	if err := os.Mkdir(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte("site: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dataDir, "state.db")
	st, err := state.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	bus := events.NewBus()
	bus.Subscribe(events.KindBackupOverdue, func(e events.Event) {
		r.told = append(r.told, e.(events.BackupOverdue).Summary)
	})
	r.srv = New(&Deps{
		State: st, StatePath: statePath, DataDir: dataDir, ConfigPath: filepath.Join(dataDir, "config.yaml"),
		BackupDir: r.dir, BackupEveryDays: 7, Version: "test", Events: bus,
		DiskCheck: func() diskcheck.Report { return r.check },
		AnotherDisk: func(string, string) (bool, error) {
			if r.disk == "gone" {
				return false, os.ErrNotExist
			}
			return r.disk == "usb", nil
		},
	})
	return r
}

func (r *scheduleRig) archives(t *testing.T) []backup.Info {
	t.Helper()
	list, err := listBackups(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func (r *scheduleRig) remember(t *testing.T, last time.Time) {
	t.Helper()
	r.srv.saveBackupRecord(backupRecord{Dir: r.dir, SinceMs: last.UnixMilli(), LastMs: last.UnixMilli()})
}

// The owner chose a disk and sees at once that it works; after that the
// backups come at night, a week apart.
func TestScheduleBacksUpToANewDiskAtOnceAndThenAtNight(t *testing.T) {
	r := newScheduleRig(t)
	afternoon := time.Now()
	r.srv.backupTick(context.Background(), afternoon)
	got := r.archives(t)
	if len(got) != 1 || !got[0].Scheduled || !got[0].Verified {
		t.Fatalf("first: %+v", got)
	}
	r.srv.backupTick(context.Background(), afternoon.Add(time.Hour))
	if n := len(r.archives(t)); n != 1 {
		t.Fatalf("%d archives an hour later", n)
	}

	last := time.Date(2026, 12, 7, 2, 0, 0, 0, time.Local)
	rec := backupRecord{Dir: r.dir, SinceMs: last.UnixMilli(), LastMs: last.UnixMilli()}
	for _, c := range []struct {
		at   time.Time
		want bool
	}{
		{last.AddDate(0, 0, 6), false},
		{last.AddDate(0, 0, 7), true},
		{last.AddDate(0, 0, 7).Add(-time.Hour), true}, // the same night, no drift
		{last.AddDate(0, 0, 7).Add(10 * time.Hour), false},
		{last.AddDate(0, 0, 8), true},
		{last.AddDate(0, 0, 9).Add(10 * time.Hour), true}, // late: any hour
	} {
		if got := rec.due(c.at, 7); got != c.want {
			t.Errorf("due at %s = %v, want %v", c.at.Format("2 Jan 15:04"), got, c.want)
		}
	}
	if got := (backupRecord{LastMs: last.UnixMilli()}).due(last.AddDate(0, 0, 1), 1); !got {
		t.Error("a nightly backup skipped a night")
	}
}

// With the backup disk out, its mount point is an ordinary directory on the
// box's own card. A backup there would fill the card and protect nothing.
func TestScheduleWritesNothingWhileTheDiskIsOut(t *testing.T) {
	for _, disk := range []string{"same", "gone"} {
		r := newScheduleRig(t)
		r.disk = disk
		start := time.Now()
		r.srv.backupTick(context.Background(), start)
		r.srv.backupTick(context.Background(), start.AddDate(0, 0, 8))
		if got := r.srv.backupSchedule(start); got.State != backupDiskGone || got.Detail == "" {
			t.Errorf("%s: %+v", disk, got)
		}
		if len(r.told) != 0 {
			t.Errorf("%s: told early: %q", disk, r.told)
		}
		r.srv.backupTick(context.Background(), start.AddDate(0, 0, 10))
		r.srv.backupTick(context.Background(), start.AddDate(0, 0, 11))
		if len(r.told) != 1 || !strings.Contains(r.told[0], "No backup has been made yet. "+r.dir) {
			t.Errorf("%s: told %q, want one notice", disk, r.told)
		}
		if n := len(r.archives(t)); n != 0 {
			t.Errorf("%s: %d archives", disk, n)
		}
		if got := r.srv.backupSchedule(start.AddDate(0, 0, 10)); got.State != backupOverdue {
			t.Errorf("%s: %+v, want overdue", disk, got)
		}
		// The disk comes back: the backup is made at once and a later
		// absence is told again.
		r.disk = "usb"
		r.srv.backupTick(context.Background(), start.AddDate(0, 0, 11))
		if n := len(r.archives(t)); n != 1 {
			t.Errorf("%s: %d archives after the disk came back", disk, n)
		}
		if r.srv.loadBackupRecord().ToldMs != 0 {
			t.Errorf("%s: a later absence would stay silent", disk)
		}
	}
}

func TestScheduleOffOrWithoutADiskDoesNothing(t *testing.T) {
	r := newScheduleRig(t)
	r.srv.deps.BackupEveryDays = 0
	r.srv.backupTick(context.Background(), time.Now())
	if got := r.srv.backupSchedule(time.Now()); got.State != backupOff || got.Detail != "" {
		t.Errorf("off: %+v", got)
	}
	r.srv.deps.BackupEveryDays = 7
	r.srv.deps.BackupDir = filepath.Join(r.srv.deps.DataDir, "backups")
	r.srv.backupTick(context.Background(), time.Now())
	if got := r.srv.backupSchedule(time.Now()); got.State != backupNoDisk || got.Detail == "" {
		t.Errorf("default directory: %+v", got)
	}
	if list, _ := listBackups(r.srv.deps.BackupDir); len(list) != 0 || len(r.archives(t)) != 0 {
		t.Errorf("made backups: %+v", list)
	}
}

// A backup that cannot work must say so. Core also refuses one while it is
// busy, and only that is passed over in silence.
func TestScheduleRemembersAFailureAndWaits(t *testing.T) {
	for name, breakIt := range map[string]func(*scheduleRig){
		"refused": func(r *scheduleRig) { r.srv.deps.ColdDir = "/cold" },
		"failed": func(r *scheduleRig) {
			r.srv.deps.BackupDir = filepath.Join(r.dir, "file")
			if err := os.WriteFile(r.srv.deps.BackupDir, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		r := newScheduleRig(t)
		now := time.Now()
		breakIt(r)
		r.srv.backupTick(context.Background(), now)
		rec := r.srv.loadBackupRecord()
		if rec.LastError == "" || rec.LastMs != 0 {
			t.Errorf("%s: %+v", name, rec)
		}
		if rec.due(now.Add(time.Hour), 7) || !rec.due(now.Add(13*time.Hour), 7) {
			t.Errorf("%s: want one try per half day", name)
		}
		if got := r.srv.backupSchedule(now); !strings.Contains(got.Detail, "The last try failed: ") {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func fakeArchive(t *testing.T, dir string, at time.Time, scheduled bool) string {
	t.Helper()
	id := "ftw-full-backup-" + at.UTC().Format("20060102T150405.000Z") + ".ftwbak"
	path := filepath.Join(dir, id)
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeVerification(path, backup.Info{ID: id, CreatedAt: at, SizeBytes: 1, Verified: true, Scheduled: scheduled}); err != nil {
		t.Fatal(err)
	}
	return id
}

// Damage can be weeks old before it shows. While the disk check reports it,
// the oldest backup may be the only sound one.
func TestPruneKeepsTheOwnersBackupsAndAllOfThemWhileTheDiskIsDamaged(t *testing.T) {
	r := newScheduleRig(t)
	now := time.Now()
	own := fakeArchive(t, r.dir, now.AddDate(-1, 0, 0), false)
	var ids []string
	for week := range 6 {
		ids = append(ids, fakeArchive(t, r.dir, now.AddDate(0, 0, -7*week), true))
	}
	r.check.Status = diskcheck.StatusDamaged
	r.srv.pruneBackups(r.dir)
	if n := len(r.archives(t)); n != 7 {
		t.Fatalf("%d archives left on a damaged disk, want all 7", n)
	}
	r.check.Status = diskcheck.StatusOK
	r.srv.pruneBackups(r.dir)
	var left []string
	for _, info := range r.archives(t) {
		left = append(left, info.ID)
	}
	if want := append(ids[:backupKeep:backupKeep], own); strings.Join(left, " ") != strings.Join(want, " ") {
		t.Errorf("left %v, want %v", left, want)
	}
	if entries, _ := os.ReadDir(r.dir); len(entries) != 2*(backupKeep+1) {
		t.Errorf("%d files left, want each archive and its record", len(entries))
	}
}

func TestBackupListSaysWhereTheScheduleStands(t *testing.T) {
	r := newScheduleRig(t)
	// The API carries milliseconds: compare against what it can say, or a
	// run in the backup hours sees next a few hundred microseconds early.
	last := time.Now().AddDate(0, 0, -2).Truncate(time.Millisecond)
	r.remember(t, last)
	for _, c := range []struct {
		disk     string
		state    string
		onDevice bool
	}{{"usb", backupScheduled, false}, {"same", backupDiskGone, true}} {
		r.disk = c.disk
		w := httptest.NewRecorder()
		r.srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/backups", nil))
		var body struct {
			OnDevice bool           `json:"on_device"`
			Schedule backupSchedule `json:"schedule"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 {
			t.Fatal(w.Code, err)
		}
		if body.Schedule.State != c.state || body.OnDevice != c.onDevice || body.Schedule.LastMs != last.UnixMilli() {
			t.Errorf("%s: %+v", c.disk, body)
		}
		if next := time.UnixMilli(body.Schedule.NextMs); c.disk == "usb" && (next.Hour() < backupNightFrom || next.Hour() >= backupNightTo || next.Before(last.AddDate(0, 0, 7))) {
			t.Errorf("next %s", next)
		}
	}
}

// A busy box is no failure: an update that runs must not silence the backup
// for half a day.
func TestScheduleTriesAgainSoonWhenCoreIsBusy(t *testing.T) {
	r := newScheduleRig(t)
	r.srv.versionUpdateMu.Lock()
	r.srv.backupTick(context.Background(), time.Now())
	r.srv.versionUpdateMu.Unlock()
	if rec := r.srv.loadBackupRecord(); rec.LastError != "" {
		t.Fatalf("%+v", rec)
	}
	r.srv.backupTick(context.Background(), time.Now())
	if n := len(r.archives(t)); n != 1 {
		t.Fatalf("%d archives", n)
	}
}

// A tester's Core was killed for memory during its first backup, began it
// again five minutes after each start, and was killed again. A Core that
// stops during a backup has failed that try.
func TestScheduleCountsAStopDuringABackupAsAFailedTry(t *testing.T) {
	r := newScheduleRig(t)
	maintenance := &sync.Mutex{}
	r.srv.deps.DataMaintenanceMu = maintenance
	started := time.Now()

	// Hold the backup at its start and read what a Core killed then leaves.
	maintenance.Lock()
	done := make(chan struct{})
	go func() { defer close(done); r.srv.backupTick(context.Background(), started) }()
	var killed backupRecord
	for deadline := time.Now().Add(10 * time.Second); killed.StartedMs == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			maintenance.Unlock()
			t.Fatal("the schedule began a backup without noting it")
		}
		killed = r.srv.loadBackupRecord()
	}
	maintenance.Unlock()
	<-done
	if rec := r.srv.loadBackupRecord(); rec.StartedMs != 0 || rec.LastMs != started.UnixMilli() || len(r.archives(t)) != 1 {
		t.Fatalf("after a backup that ended: %+v", rec)
	}

	// The next start of Core finds the backup it began and never ended.
	r.srv.saveBackupRecord(killed)
	restarted := started.Add(6 * time.Minute)
	r.srv.backupTick(context.Background(), restarted)
	rec := r.srv.loadBackupRecord()
	if len(r.archives(t)) != 1 || rec.StartedMs != 0 || rec.LastError != backupStopped || rec.ErrorMs != started.UnixMilli() {
		t.Fatalf("after a stop during the backup: %+v, %d archives", rec, len(r.archives(t)))
	}
	if got := r.srv.backupSchedule(restarted); got.Detail != "The last try failed: "+backupStopped {
		t.Fatalf("schedule: %+v", got)
	}
	r.srv.backupTick(context.Background(), started.Add(11*time.Hour))
	if n := len(r.archives(t)); n != 1 {
		t.Fatalf("%d archives within half a day of the stop", n)
	}
	r.srv.backupTick(context.Background(), started.Add(13*time.Hour))
	if rec := r.srv.loadBackupRecord(); len(r.archives(t)) != 2 || rec.LastError != "" || rec.StartedMs != 0 {
		t.Fatalf("half a day later: %+v, %d archives", rec, len(r.archives(t)))
	}
}

// Stopping Core on purpose ends a backup, and the next start begins it again.
func TestScheduleDoesNotCountAStopOnPurpose(t *testing.T) {
	r := newScheduleRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.srv.backupTick(ctx, time.Now())
	if rec := r.srv.loadBackupRecord(); rec.StartedMs != 0 || rec.LastError != "" {
		t.Fatalf("%+v", rec)
	}
}
