package state

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// fixedClock is for tests that store a few old rows and nothing since, which
// recordedNow would read as a clock that jumped ahead.
func fixedClock(_ context.Context, now time.Time) (time.Time, error) { return now, nil }

// recordHours stores one reading an hour in [from, to).
func recordHours(t *testing.T, s *Store, from, to time.Time) {
	t.Helper()
	l := s.live.Load()
	if l == nil {
		var err error
		if l, err = s.newLiveHistory(); err != nil {
			t.Fatal(err)
		}
		defer l.close()
	}
	for at := from; at.Before(to); at = at.Add(time.Hour) {
		if err := l.add(nil, []Sample{{Driver: "meter", Metric: "meter_w", TsMs: at.UnixMilli(), Value: 1000}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.commit(); err != nil {
		t.Fatal(err)
	}
}

func chartRows(t *testing.T, s *Store, before time.Time) (n int) {
	t.Helper()
	if err := s.history.QueryRow(`SELECT (SELECT COUNT(*) FROM ts_buckets WHERE start_ms<?1)+(SELECT COUNT(*) FROM ts_blocks WHERE start_ms<?1)+(SELECT COUNT(*) FROM history_dashboard WHERE start_ms<?1)`,
		before.UnixMilli()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// maintain runs retention and stores what it did, as the checks read the file.
func maintain(t *testing.T, s *Store, now time.Time) {
	t.Helper()
	if err := s.MaintainPlainHistory(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if err := s.FlushHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A clock ahead by a day, two days or six years must not cost the box its
// charts: not at the run right after start, not once the wrong clock has
// stored ticks of its own, and not after a restart on the wrong clock.
func TestClockAheadDeletesNoHistory(t *testing.T) {
	for _, ahead := range []time.Duration{24 * time.Hour, 48 * time.Hour, 6 * 365 * 24 * time.Hour} {
		t.Run(ahead.String(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.db")
			s := openLifetimeStore(t, path)
			now := time.Now().UTC().Truncate(time.Hour)
			recordHours(t, s, now.Add(-6*24*time.Hour), now)
			for h := 1; h <= 6; h++ {
				p := HistoryPoint{TsMs: now.Add(-time.Duration(h) * time.Hour).UnixMilli(), GridW: 1000, JSON: "{}"}
				if err := s.RecordTickWithOptionalHistory(&p, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			maintain(t, s, now)
			before := chartRows(t, s, now)

			wrong := now.Add(ahead)
			maintain(t, s, wrong)
			recordHours(t, s, wrong, wrong.Add(3*time.Hour))
			maintain(t, s, wrong.Add(3*time.Hour))
			if st := s.HistoryMaintenanceStatus(); st.HistoryGapMS < (ahead - 2*time.Hour).Milliseconds() {
				t.Errorf("health says the history has a gap of %d ms, want about %s", st.HistoryGapMS, ahead)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openLifetimeStore(t, path)
			defer s.Close()
			maintain(t, s, wrong.Add(4*time.Hour))
			if after := chartRows(t, s, now); after < before {
				t.Errorf("%d chart rows, then %d", before, after)
			}
			// NTP sets the clock back.
			p := HistoryPoint{TsMs: now.Add(4 * time.Hour).UnixMilli(), GridW: 1000, JSON: "{}"}
			if err := s.EnqueueTelemetryTick(&p, nil, nil); err != nil {
				t.Errorf("a tick at the right time after the clock came back: %v", err)
			}
		})
	}
}

// What a wrong clock stamps ahead stays in history. A second spell on it must
// not count those hours as its own: together they were over a week and took
// every minute older than 90 days by the wrong clock.
func TestSpellsOnAWrongClockDoNotAddUp(t *testing.T) {
	s := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
	defer s.Close()
	now, ahead := time.Now().UTC().Truncate(time.Hour), 6*365*24*time.Hour
	recordHours(t, s, now.Add(-20*24*time.Hour), now)
	maintain(t, s, now)
	minutes := func() (n int) {
		if err := s.history.QueryRow(`SELECT COUNT(*) FROM ts_buckets WHERE resolution_ms=? AND start_ms<?`, ArchiveResolutionMS, now.UnixMilli()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := minutes()
	for _, hours := range []time.Duration{97 * time.Hour, 86 * time.Hour} {
		recordHours(t, s, now.Add(ahead), now.Add(ahead+hours))
		maintain(t, s, now.Add(ahead+hours))
		if after := minutes(); after < before {
			t.Fatalf("%d minutes, then %d after %s on a wrong clock", before, after, hours)
		}
		// The clock is right again for two days.
		now = now.Add(hours + 48*time.Hour)
		recordHours(t, s, now.Add(-48*time.Hour), now)
		maintain(t, s, now)
		before = minutes()
	}
}

// Ticks from a clock that was set back land in site chart minutes rolled
// before. They add to the minute, also when the roll is cut off half way.
func TestLateTicksAddToARolledSiteChart(t *testing.T) {
	s := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
	defer s.Close()
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Hour)
	tick := func(at time.Time, w float64) {
		t.Helper()
		p := HistoryPoint{TsMs: at.UnixMilli(), GridW: w, PVW: -w, BatW: w / 2, LoadW: w / 2, BatSoC: w / 2000, JSON: fmt.Sprint(w)}
		if err := s.EnqueueTelemetryTick(&p, nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.FlushHistory(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for h := 40; h > 0; h-- {
		tick(now.Add(-time.Duration(h)*time.Hour), 1000)
	}
	maintain(t, s, now)
	back := now.Add(-28 * time.Hour)
	maintain(t, s, back)
	tick(back.Add(time.Second), 200)
	tick(back.Add(20*time.Second), 300)

	if err := s.changeNewest(`CREATE TRIGGER cut BEFORE DELETE ON history_dashboard BEGIN SELECT RAISE(ABORT,'cut off'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.MaintainPlainHistory(ctx, now); err == nil {
		t.Fatal("the roll was not cut off, so this shows nothing")
	}
	if err := s.changeNewest(`DROP TRIGGER cut`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		maintain(t, s, now)
		var rows, n int64
		var p HistoryPoint
		if err := s.history.QueryRow(`SELECT COUNT(*),SUM(n),SUM(grid_w),SUM(pv_w),SUM(bat_w),SUM(load_w),SUM(bat_soc),MAX(json) FROM history_dashboard WHERE start_ms>=? AND start_ms<?`,
			back.UnixMilli(), back.Add(time.Minute).UnixMilli()).Scan(&rows, &n, &p.GridW, &p.PVW, &p.BatW, &p.LoadW, &p.BatSoC, &p.JSON); err != nil {
			t.Fatal(err)
		}
		if rows != 1 || n != 3 || p.GridW != 500 || p.PVW != -500 || p.BatW != 250 || p.LoadW != 250 || p.BatSoC != 0.25 || p.JSON != "300" {
			t.Fatalf("%d rows of %d ticks: %+v, want one of 3 with their mean, 500 W", rows, n, p)
		}
	}
}

// The same for energy older than two years: a late minute adds its Wh to the
// quarter it belongs to.
func TestLateEnergyAddsToARolledQuarter(t *testing.T) {
	s := freshStore(t)
	quarter := (15 * time.Minute).Milliseconds()
	for _, table := range []string{"history_site_energy", sourceEnergyTable} {
		wh := ",10,20,30,40,50,60,70"
		if table == sourceEnergyTable {
			wh += ",80,90"
		}
		for _, row := range []string{
			fmt.Sprintf("(0,%d,0,60000,60000,1%s)", quarter, wh),
			fmt.Sprintf("(120000,%d,120000,180000,60000,1%s)", ArchiveResolutionMS, wh),
		} {
			if _, err := s.history.Exec(`INSERT INTO ` + table + ` VALUES` + row); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := s.rollSiteEnergy(context.Background(), 2*quarter); err != nil {
				t.Fatal(err)
			}
			sum := "import_wh+export_wh+pv_wh+bat_charge_wh+bat_discharge_wh+load_wh+ev_wh"
			want := 560.
			if table == sourceEnergyTable {
				sum, want = sum+"+ev_charge_wh+ev_discharge_wh", 900
			}
			var rows, last, covered, n int64
			var got float64
			if err := s.history.QueryRow(`SELECT COUNT(*),SUM(last_ms),SUM(covered_ms),SUM(n),SUM(`+sum+`) FROM `+table).Scan(&rows, &last, &covered, &n, &got); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || last != 180000 || covered != 120000 || n != 2 || got != want {
				t.Fatalf("%s: %d rows to %d ms, %d ms covered, %d intervals, %g Wh; want one with %g", table, rows, last, covered, n, got, want)
			}
		}
	}
}

// A box on a wrong clock for longer than that takes it for the true one. Once
// the clock is right again, the next run lets ticks in without a restart.
func TestTicksReturnAfterAWeekOnAWrongClock(t *testing.T) {
	s := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Hour)
	wrong := now.Add(30 * 24 * time.Hour)
	recordHours(t, s, wrong, wrong.Add(8*24*time.Hour))
	maintain(t, s, wrong.Add(8*24*time.Hour))
	back := now.Add(8 * 24 * time.Hour)
	p := HistoryPoint{TsMs: back.UnixMilli(), GridW: 1000, JSON: "{}"}
	if err := s.EnqueueTelemetryTick(&p, nil, nil); err == nil {
		t.Fatal("the wrong clock left no cutoff, so this shows nothing")
	}
	maintain(t, s, back)
	if err := s.EnqueueTelemetryTick(&p, nil, nil); err != nil {
		t.Errorf("a tick at the right time: %v", err)
	}
}

// Retention still works on a right clock: always on, off for a month, and on
// for eight hours a day. It counts 90 days of blocks, and seven of the ten-second
// rows that an older release left.
func TestRetentionOnARightClock(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	at := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	for _, c := range []struct {
		name         string
		record       func(*Store)
		block, older int // days
	}{
		{"always on", func(s *Store) { recordHours(t, s, at(100), now) }, 90, 7},
		{"off for a month, back for a week", func(s *Store) {
			recordHours(t, s, at(140), at(138))
			recordHours(t, s, at(40), at(38))
			recordHours(t, s, at(8), now)
		}, 40, 7},
		{"eight hours a day", func(s *Store) {
			for d := 120; d > 0; d-- {
				recordHours(t, s, at(d), at(d).Add(8*time.Hour))
			}
		}, 90 + 14, 21},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
			defer s.Close()
			for d := 25; d > 0; d-- {
				seedBuckets(t, s, 1, at(d), at(d).Add(time.Hour))
			}
			c.record(s)
			maintain(t, s, now)
			if err := s.FlushHistory(context.Background()); err != nil {
				t.Fatal(err)
			}
			var block, older int64
			if err := s.history.QueryRow(`SELECT (SELECT MIN(start_ms) FROM ts_blocks),(SELECT MIN(start_ms) FROM ts_buckets WHERE resolution_ms=?)`, HistoryResolutionMS).Scan(&block, &older); err != nil {
				t.Fatal(err)
			}
			for what, got := range map[string][2]int{"block": {int(now.Sub(time.UnixMilli(block)).Hours()), c.block}, "ten-second row": {int(now.Sub(time.UnixMilli(older)).Hours()), c.older}} {
				if got[0] < got[1]*24 || got[0] > (got[1]+1)*24 {
					t.Errorf("the oldest %s is %d h old, want %d days and the rest of that day", what, got[0], got[1])
				}
			}
			if st := s.HistoryMaintenanceStatus(); c.name == "always on" && st.HistoryGapMS != 0 {
				t.Errorf("a gap of %d ms in history without one", st.HistoryGapMS)
			}
		})
	}
}
