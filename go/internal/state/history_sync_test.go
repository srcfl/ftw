package state

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"
)

// tickCounter writes ticks that are easy to count: the charts hold how many
// came, and the ledger their sum, as each tick moves the meter by one.
type tickCounter struct {
	base int64
	n    int64
}

func (c *tickCounter) tick(t testing.TB, l *liveHistory) {
	t.Helper()
	at := c.base + c.n*100
	if err := l.add(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: at, Value: 1}}, []EnergyObservation{ledgerObservation("meter", AssetGridMeter, FlowGridImport, at, energyPtr(float64(c.n)), nil)}); err != nil {
		t.Fatal(err)
	}
	c.n++
}

func (c *tickCounter) check(t testing.TB, when string, s *Store) {
	t.Helper()
	var wh float64
	if err := s.queryNewestRow(context.Background(), `SELECT SUM(energy_wh) FROM energy_ledger_entries`).Scan(&wh); err != nil || wh != float64(c.n-1) {
		t.Fatalf("%s: %v Wh, want %v: %v", when, wh, c.n-1, err)
	}
	points, err := s.LoadSeriesBucketsOrRaw("meter", "power", c.base, c.base+9999, 0)
	if err != nil || len(points) != 1 || points[0].N != c.n {
		t.Fatalf("%s: %+v, want %d readings: %v", when, points, c.n, err)
	}
}

// The card takes its time to sync. Ticks and readers of the newest rows go on,
// also while the WAL goes to history.db, which then lets the WAL start over.
func TestNobodyWaitsWhileTheCardSyncs(t *testing.T) {
	s := sourceStore(t)
	live := s.live.Load()
	c := tickCounter{base: time.Now().UTC().Truncate(time.Hour).UnixMilli()}
	syncing, release, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
	live.syncWAL = func(path string, again bool) error {
		select {
		case syncing <- struct{}{}:
			<-release
		case <-over:
		}
		return syncWAL(path, again)
	}
	defer close(over)
	for _, long := range []bool{false, true, false} {
		c.tick(t, live)
		if long {
			live.walBytes = 0
		} else {
			live.walBytes = historyWALBytes
		}
		done := make(chan error)
		go func() { done <- live.commit() }()
		<-syncing
		began := time.Now()
		for range 3 {
			c.tick(t, live)
		}
		got, err := s.LatestSample("meter", "power")
		if err != nil || got.TsMs != c.base+(c.n-1)*100 {
			t.Fatalf("the newest reading is %+v during the sync: %v", got, err)
		}
		if long {
			// The ticks wait for the checkpoint, and the rest is there.
			c.n -= 3
			c.check(t, "during the sync before a checkpoint", s)
			c.n += 3
		} else {
			c.check(t, "during the sync", s)
		}
		if took := time.Since(began); took > time.Second {
			t.Fatalf("ticks and readers took %v while the card synced", took)
		}
		release <- struct{}{}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		c.tick(t, live)
		c.check(t, "after the sync", s)
		if err := live.save(); err != nil {
			t.Fatal(err)
		}
		c.check(t, "killed after the sync", crashed(t, s))
	}
	if n := fileSize(t, s.historyPath+"-wal"); n > 1<<20 {
		t.Fatalf("the WAL did not start over after its checkpoint: %d bytes", n)
	}
}

// The power fails between a commit and its sync, or the card refuses the sync.
// How much of the WAL the card has then is anyone's guess.
func TestHistorySurvivesAWALThatTheCardLost(t *testing.T) {
	s := sourceStore(t)
	live := s.live.Load()
	wal := s.historyPath + "-wal"
	c := tickCounter{base: time.Now().UTC().Truncate(time.Hour).UnixMilli()}
	refuse, sizes := false, []int64{}
	var agains []bool
	live.syncWAL = func(path string, again bool) error {
		agains = append(agains, again)
		if refuse {
			sizes = append(sizes, fileSize(t, path))
			return errors.New("the test's card refuses to sync")
		}
		sizes = []int64{fileSize(t, path)}
		return syncWAL(path, again)
	}
	check := func(when string) {
		t.Helper()
		c.check(t, when+": running", s)
		c.check(t, when+": killed", crashed(t, s))
		// Every length that the card may have, and one that ends inside a frame.
		for _, size := range append(slices.Clone(sizes), sizes[len(sizes)-1]-100) {
			if size < sizes[0] {
				continue
			}
			c.check(t, when+": power cut", crashedAt(t, s, size))
		}
	}
	commit := func(works bool) {
		t.Helper()
		refuse, live.retryAt = !works, time.Time{}
		if err := live.commit(); (err == nil) != works {
			t.Fatal(err)
		}
	}
	save := func() {
		t.Helper()
		if err := live.save(); err != nil {
			t.Fatal(err)
		}
	}
	c.tick(t, live)
	commit(true)
	check("stored")
	c.tick(t, live)
	save()
	commit(false)
	check("first refusal")
	c.tick(t, live)
	save()
	check("ticks after it")
	c.tick(t, live)
	commit(false)
	if !live.due() && live.fault == nil {
		t.Fatal("the fault is forgotten")
	}
	save() // what the writer does when a commit fails
	check("second refusal")
	c.tick(t, live)
	commit(true)
	check("the card is back")
	if want := []bool{false, false, true, true}; !slices.Equal(agains, want) {
		t.Fatalf("written once more: %v, want %v", agains, want)
	}
	if n := fileSize(t, wal); n == 0 {
		t.Fatal("no WAL to lose, so this shows nothing")
	}
}

// Writing the WAL once more changes nothing in it.
func TestSyncWALAgainKeepsTheFile(t *testing.T) {
	path := t.TempDir() + "/wal"
	want := make([]byte, 5<<19)
	for i := range want {
		want[i] = byte(i * 7 >> 3)
	}
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syncWAL(path, true); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got, err := io.ReadAll(f); err != nil || !slices.Equal(got, want) {
		t.Fatal("the file changed", err)
	}
}
