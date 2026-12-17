package state

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// fixedClock is for tests that store a few old rows and nothing since, which
// recordedNow would read as a clock that jumped ahead.
func fixedClock(now time.Time) func(context.Context) (time.Time, error) {
	return func(context.Context) (time.Time, error) { return now, nil }
}

// recordHours stores one reading an hour in [from, to).
func recordHours(t *testing.T, s *Store, from, to time.Time) {
	t.Helper()
	var ticks []historyBatch
	for at := from; at.Before(to); at = at.Add(time.Hour) {
		ticks = append(ticks, historyBatch{id: at.String(), hash: "h", payload: historyPayload{
			Samples: []Sample{{Driver: "meter", Metric: "meter_w", TsMs: at.UnixMilli(), Value: 1000}},
		}})
	}
	if _, err := s.recordHistoryBatches(context.Background(), ticks, 0); err != nil {
		t.Fatal(err)
	}
}

func chartRows(t *testing.T, s *Store, before time.Time) (n int) {
	t.Helper()
	if err := s.history.QueryRow(`SELECT (SELECT COUNT(*) FROM ts_buckets WHERE start_ms<?)+(SELECT COUNT(*) FROM history_dashboard WHERE start_ms<?)`,
		before.UnixMilli(), before.UnixMilli()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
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
			if err := s.MaintainPlainHistory(context.Background(), now); err != nil {
				t.Fatal(err)
			}
			before := chartRows(t, s, now)

			wrong := now.Add(ahead)
			if err := s.MaintainPlainHistory(context.Background(), wrong); err != nil {
				t.Fatal(err)
			}
			recordHours(t, s, wrong, wrong.Add(3*time.Hour))
			if err := s.MaintainPlainHistory(context.Background(), wrong.Add(3*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if st := s.HistoryMaintenanceStatus(); st.ClockAheadMS < (ahead - 2*time.Hour).Milliseconds() {
				t.Errorf("health says the clock is %d ms ahead, want about %s", st.ClockAheadMS, ahead)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openLifetimeStore(t, path)
			defer s.Close()
			if err := s.MaintainPlainHistory(context.Background(), wrong.Add(4*time.Hour)); err != nil {
				t.Fatal(err)
			}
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

// A box on a wrong clock for longer than that takes it for the true one. Once
// the clock is right again, the next run lets ticks in without a restart.
func TestTicksReturnAfterAWeekOnAWrongClock(t *testing.T) {
	s := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Hour)
	wrong := now.Add(30 * 24 * time.Hour)
	recordHours(t, s, wrong, wrong.Add(8*24*time.Hour))
	if err := s.MaintainPlainHistory(context.Background(), wrong.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	back := now.Add(8 * 24 * time.Hour)
	p := HistoryPoint{TsMs: back.UnixMilli(), GridW: 1000, JSON: "{}"}
	if err := s.EnqueueTelemetryTick(&p, nil, nil); err == nil {
		t.Fatal("the wrong clock left no cutoff, so this shows nothing")
	}
	if err := s.MaintainPlainHistory(context.Background(), back); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueTelemetryTick(&p, nil, nil); err != nil {
		t.Errorf("a tick at the right time: %v", err)
	}
}

// Retention still works on a right clock: always on, off for a month, and on
// for eight hours a day.
func TestRetentionOnARightClock(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	at := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	old := func(t *testing.T, s *Store) int64 {
		t.Helper()
		if err := s.MaintainPlainHistory(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		var first int64
		if err := s.history.QueryRow(`SELECT MIN(start_ms) FROM ts_buckets WHERE resolution_ms=?`, HistoryResolutionMS).Scan(&first); err != nil {
			t.Fatal(err)
		}
		return int64(now.Sub(time.UnixMilli(first)) / time.Hour)
	}
	t.Run("always on", func(t *testing.T) {
		s := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
		defer s.Close()
		recordHours(t, s, at(10), now)
		if h := old(t, s); h < 167 || h > 169 {
			t.Fatalf("oldest ten-second bucket is %d h old, want 168", h)
		}
		if st := s.HistoryMaintenanceStatus(); st.ClockAheadMS > time.Hour.Milliseconds() {
			t.Fatalf("clock ahead by %d ms on a right clock", st.ClockAheadMS)
		}
	})
	t.Run("off for a month, back for a week", func(t *testing.T) {
		s := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
		defer s.Close()
		recordHours(t, s, at(40), at(38))
		recordHours(t, s, at(8), now)
		if h := old(t, s); h < 167 || h > 169 {
			t.Fatalf("oldest ten-second bucket is %d h old, want 168", h)
		}
	})
	t.Run("eight hours a day", func(t *testing.T) {
		s := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
		defer s.Close()
		for d := 40; d > 0; d-- {
			recordHours(t, s, at(d), at(d).Add(8*time.Hour))
		}
		if h := old(t, s); h < 20*24 || h > 22*24 {
			t.Fatalf("oldest ten-second bucket is %d h old, want the 21 days that hold 168 recorded hours", h)
		}
	})
}
