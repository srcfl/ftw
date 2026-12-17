package state

import (
	"context"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"
)

// What a large home may write to its card in a day for history, and how often
// the card may have to sync. Before the journal it was 35 GB and 14,400.
const (
	historyDayBytes = 75_000_000
	historyDaySyncs = 1_700
)

// TestHistoryWriteBudget runs a large home's readings through the live path
// and counts what goes to the card. Set FTW_BUDGET_HOURS for a longer run.
func TestHistoryWriteBudget(t *testing.T) {
	s := sourceStore(t)
	live := s.live.Load()
	load := newHomeLoad()
	hours, saveEvery := 2, historySaveInterval
	if v, err := strconv.Atoi(os.Getenv("FTW_BUDGET_HOURS")); err == nil {
		hours = v
	}
	if v, err := time.ParseDuration(os.Getenv("FTW_BUDGET_SAVE")); err == nil {
		saveEvery = v
	}
	start := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2)
	var db *writeMeter
	var syncs, journal int64
	var busy time.Duration
	live.syncWAL = func(string, bool) error { syncs++; return nil }
	lastSave := start
	// The first hour fills an empty file; the home is measured after it.
	for at := start; at.Before(start.Add(time.Duration(hours+1)*time.Hour + 4*time.Minute)); at = at.Add(homeTickMS * time.Millisecond) {
		if db == nil && at.After(start.Add(time.Hour+4*time.Minute)) {
			db = newWriteMeter(t, s.historyPath, false)
			syncs, journal, busy = 0, 0, 0
		}
		if at.Minute() == 30 && at.Second() < 3 {
			if err := s.MaintainPlainHistory(context.Background(), at); err != nil {
				t.Fatal(err)
			}
		}
		p, samples, seen := load.tick(at)
		began := time.Now()
		if err := live.add(p, samples, seen); err != nil {
			t.Fatal(err)
		}
		if at.Sub(lastSave) >= saveEvery {
			lastSave = at
			if live.due() {
				if err := live.commit(); err != nil {
					t.Fatal(err)
				}
				if db != nil {
					db.look(t)
				}
			} else {
				before := live.journal.size
				if err := live.save(); err != nil {
					t.Fatal(err)
				}
				journal += (live.journal.size-before+dbPage-1)/dbPage*dbPage + dbPage
				syncs++
			}
		}
		busy += time.Since(began)
	}
	perDay := func(n int64) int64 { return n * 24 / int64(hours) }
	bytes, syncs := perDay(db.Bytes()+journal), perDay(db.Flushes+syncs)
	mb := func(n int64) float64 { return float64(n) / 1e6 }
	t.Logf("%d hours, saved each %v, stored each %v: history.db %.1f MB a day (%d commits, %d WAL pages, %d pages checkpointed), journal %.1f MB a day, in all %.1f MB; %d syncs a day; %.2f ms a tick",
		hours, saveEvery, historyStoreInterval, mb(perDay(db.Bytes())), db.Commits, db.Frames, db.Pages, mb(perDay(journal)), mb(bytes), syncs, float64(busy.Microseconds())/1000/float64(hours*1200))
	tables := db.tables(t, s.history)
	var names []string
	for name := range tables {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return tables[names[i]] > tables[names[j]] })
	for _, name := range names {
		t.Logf("%6.1f pages a commit  %s", float64(tables[name])/float64(db.Commits), name)
	}
	if saveEvery == historySaveInterval && (bytes > historyDayBytes || syncs > historyDaySyncs) {
		t.Errorf("history writes %.1f MB with %d syncs a day, more than the %.0f MB and %d it may", mb(bytes), syncs, mb(historyDayBytes), historyDaySyncs)
	}
}
