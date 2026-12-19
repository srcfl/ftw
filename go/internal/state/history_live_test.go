package state

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func readJournalOf(t testing.TB, statePath string) ([][]byte, int64, error) {
	t.Helper()
	path := historyDatabasePath(statePath)
	db, err := sql.Open("sqlite", ReadOnlyDatabaseURI(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := lastCommitID(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	follows, records, size, err := readJournal(historyJournalPath(path))
	return unstoredRecords(follows, records, id), size, err
}

func liveStore(t testing.TB, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	return s
}

// crashed opens what a killed Core would leave: its files as they are now. No
// write may be under way.
func crashed(t testing.TB, s *Store) *Store { return crashedAt(t, s, -1) }

// changeNewest changes rows through the transaction that Core keeps open.
func (s *Store) changeNewest(query string, args ...any) error {
	return s.storeHistory(func(ctx context.Context, tx *sql.Tx) error { _, err := tx.ExecContext(ctx, query, args...); return err })
}

// crashedAt is crashed after a power cut that left the card only so many bytes
// of the WAL.
func crashedAt(t testing.TB, s *Store, wal int64) *Store {
	t.Helper()
	from, to := filepath.Dir(s.mainDBPath), t.TempDir()
	files, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.IsDir() || strings.HasSuffix(f.Name(), "-shm") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(from, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if wal >= 0 && f.Name() == filepath.Base(s.historyPath)+"-wal" {
			data = data[:wal]
		}
		if err := os.WriteFile(filepath.Join(to, f.Name()), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return liveStore(t, filepath.Join(to, filepath.Base(s.mainDBPath)))
}

// sameHistory compares what every kind of reader gets from two stores.
func sameHistory(t testing.TB, when string, got, want *Store, from, to int64) {
	t.Helper()
	check := func(name string, read func(*Store) (any, error)) {
		t.Helper()
		g, err := read(got)
		if err != nil {
			t.Fatalf("%s: %s: %v", when, name, err)
		}
		w, err := read(want)
		if err != nil {
			t.Fatalf("%s: %s of the reference: %v", when, name, err)
		}
		if !nearlyEqual(reflect.ValueOf(g), reflect.ValueOf(w)) {
			t.Fatalf("%s: %s differs:\ngot  %.600s\nwant %.600s", when, name, fmt.Sprintf("%+v", g), fmt.Sprintf("%+v", w))
		}
	}
	for _, series := range [][2]string{{"meter", "meter_power_000_w"}, {"ferroamp", "ferroamp_register_010"}, {"d03", "d03_register_050"}} {
		check("newest "+series[1], func(s *Store) (any, error) { return s.LatestSample(series[0], series[1]) })
		for _, points := range []int{0, 60} {
			check(fmt.Sprintf("chart %s/%d", series[1], points), func(s *Store) (any, error) {
				return s.LoadSeriesBucketsOrRaw(series[0], series[1], from, to, points)
			})
		}
	}
	check("history", func(s *Store) (any, error) { return s.LoadHistory(from, to, 0) })
	check("history by the hour", func(s *Store) (any, error) { return s.LoadHistory(from, to, 12) })
	check("energy", func(s *Store) (any, error) { return s.DailyEnergy(from, to) })
	check("lifetime energy", func(s *Store) (any, error) {
		total, _, err := s.LifetimeEnergy(time.UnixMilli(to))
		return total, err
	})
	check("energy by device", func(s *Store) (any, error) {
		rows, err := s.queryNewest(context.Background(), `SELECT asset_id||flow||bucket_start_ms||source||quality,energy_wh FROM energy_ledger_entries ORDER BY 1`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[string]float64{}
		for rows.Next() {
			var key string
			var wh float64
			if err := rows.Scan(&key, &wh); err != nil {
				return nil, err
			}
			out[key] += wh
		}
		return out, rows.Err()
	})
}

// nearlyEqual allows for sums that were added in another order.
func nearlyEqual(a, b reflect.Value) bool {
	if a.IsValid() != b.IsValid() || a.IsValid() && a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Float64:
		return math.Abs(a.Float()-b.Float()) <= 1e-6*math.Max(1, math.Abs(b.Float()))
	case reflect.Pointer, reflect.Interface:
		return a.IsNil() == b.IsNil() && (a.IsNil() || nearlyEqual(a.Elem(), b.Elem()))
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !nearlyEqual(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.Len() != b.Len() {
			return false
		}
		for _, k := range a.MapKeys() {
			if !nearlyEqual(a.MapIndex(k), b.MapIndex(k)) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for i := range a.NumField() {
			if a.Type().Field(i).IsExported() && !nearlyEqual(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

// Core holds a quarter of an hour of history, saves it to the journal each
// minute and stores it each quarter. Every reader must see what one gets from a store that
// commits each tick, before and after each of these, and after a kill.
func TestReadersSeeTheNewestHistoryAcrossSavesCommitsAndKills(t *testing.T) {
	held, reference := sourceStore(t), sourceStore(t)
	held.historyWriter.saveInterval.Store(int64(time.Hour))
	load, again := newHomeLoad(), newHomeLoad()
	start := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	live := held.live.Load()
	from := start.UnixMilli()
	commits := 0
	for i := 0; i < 320; i++ {
		at := start.Add(time.Duration(i) * 30 * time.Second)
		p, samples, seen := load.tick(at)
		if err := live.add(p, samples, seen); err != nil {
			t.Fatal(err)
		}
		p, samples, seen = again.tick(at)
		if err := reference.RecordTickWithOptionalHistory(p, samples, seen); err != nil {
			t.Fatal(err)
		}
		if i%2 == 1 {
			if live.due() {
				commits++
				if err := live.commit(); err != nil {
					t.Fatal(err)
				}
			} else if err := live.save(); err != nil {
				t.Fatal(err)
			}
		}
		if i%61 == 60 {
			sameHistory(t, at.Format("15:04:05"), held, reference, from, at.UnixMilli())
		}
		if i == 119 || i == 201 {
			a, b := crashed(t, held), crashed(t, reference)
			sameHistory(t, at.Format("after a kill at 15:04:05"), a, b, from, at.UnixMilli())
			more := *load
			more.wh = map[string]float64{}
			for k, v := range load.wh {
				more.wh[k] = v
			}
			next := at.Add(30 * time.Second)
			p, samples, seen := more.tick(next)
			for _, s := range []*Store{a, b} {
				if err := s.RecordTickWithOptionalHistory(p, samples, seen); err != nil {
					t.Fatal(err)
				}
			}
			sameHistory(t, "the tick after a kill", a, b, from, next.UnixMilli())
		}
	}
	if commits != 12 { // the new devices, and the quarters that began
		t.Fatalf("%d commits in under three hours", commits)
	}
	last := start.Add(319 * 30 * time.Second)
	for _, s := range []*Store{held, reference} {
		if err := s.MaintainPlainHistory(context.Background(), start.AddDate(0, 0, 2)); err != nil {
			t.Fatal(err)
		}
	}
	sameHistory(t, "after maintenance", held, reference, from, last.UnixMilli())
	sameHistory(t, "after maintenance, over ten days", held, reference, from-9*dayMS, last.UnixMilli())
}

// A power cut tears the record that was being written. Those before it count.
func TestHistoryJournalEndsAtATornRecord(t *testing.T) {
	s := sourceStore(t)
	live := s.live.Load()
	base := time.Now().UTC().Truncate(time.Hour).UnixMilli()
	for i := int64(0); i < 4; i++ {
		if err := live.add(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: base + i*HistoryResolutionMS, Value: float64(i)}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := live.save(); err != nil {
			t.Fatal(err)
		}
	}
	path := historyJournalPath(s.historyPath)
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	id := live.journal.id
	for name, damage := range map[string]func([]byte) []byte{
		"cut short":         func(b []byte) []byte { return b[:len(b)-3] },
		"wrong bytes":       func(b []byte) []byte { b[len(b)-3] ^= 0xff; return b },
		"older bytes after": func(b []byte) []byte { return append(b[:len(b)-9], bytes.Repeat([]byte{7}, 400)...) },
	} {
		if err := os.WriteFile(path, damage(bytes.Clone(whole)), 0o600); err != nil {
			t.Fatal(err)
		}
		follows, records, _, err := readJournal(path)
		if err != nil || follows != id || len(records) != 3 {
			t.Errorf("%s: %d records, want 3: %v", name, len(records), err)
		}
		after := crashed(t, s)
		if last, err := after.LatestSample("meter", "power"); err != nil || last.Value != 2 {
			t.Errorf("%s: newest %+v, %v", name, last, err)
		}
	}
}

// The journal of another commit, such as one from before a restored backup, is
// no part of this history.
func TestHistoryJournalOfAnotherCommitIsIgnored(t *testing.T) {
	s := sourceStore(t)
	live := s.live.Load()
	base := time.Now().UTC().Truncate(time.Hour).UnixMilli()
	tick := func(i int64) {
		t.Helper()
		if err := live.add(nil, nil, []EnergyObservation{ledgerObservation("meter", AssetGridMeter, FlowGridImport, base+i*1000, energyPtr(float64(i)), nil)}); err != nil {
			t.Fatal(err)
		}
		if err := live.save(); err != nil {
			t.Fatal(err)
		}
	}
	tick(1)
	tick(5)
	old, err := os.ReadFile(historyJournalPath(s.historyPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := live.commit(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(historyJournalPath(s.historyPath), old, 0o600); err != nil {
		t.Fatal(err)
	}
	var wh float64
	if err := crashed(t, s).history.QueryRow(`SELECT SUM(energy_wh) FROM energy_ledger_entries`).Scan(&wh); err != nil || wh != 4 {
		t.Fatalf("%v Wh, want 4: %v", wh, err)
	}
}

// history.db refuses writes for hours. Nothing is lost, nothing comes twice,
// and the status says so.
func TestHistoryGoesOnWhileItsFileRefusesWrites(t *testing.T) {
	s, reference := freshStore(t), sourceStore(t)
	disk := faultyHistory(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.saveInterval.Store(int64(time.Hour))
	load, again := newHomeLoad(), newHomeLoad()
	start := time.Now().UTC().Truncate(time.Hour).Add(-4 * time.Hour)
	for i := 0; i < 130; i++ {
		at := start.Add(time.Duration(i) * 90 * time.Second)
		disk.refuse.Store(i >= 10 && i < 115)
		p, samples, seen := load.tick(at)
		if err := s.EnqueueTelemetryTick(p, samples, seen); err != nil {
			t.Fatalf("%d: %v %+v", i, err, s.HistoryWriterStatus())
		}
		p, samples, seen = again.tick(at)
		if err := reference.RecordTickWithOptionalHistory(p, samples, seen); err != nil {
			t.Fatal(err)
		}
		if i == 90 {
			st := waitForHistory(t, s, "ticks are not safe while history.db refuses", func(st HistoryWriterStatus) bool { return st.Pending == 0 || st.Committed > 30 })
			if st.LastError == "" || st.FailingSinceMS == 0 || st.Rejected != 0 {
				t.Fatalf("status hides the fault: %+v", st)
			}
			got, err := s.LatestSample("meter", "meter_power_000_w")
			want, _ := reference.LatestSample("meter", "meter_power_000_w")
			if err != nil || got != want {
				t.Fatalf("newest reading during the fault: %+v %v, want %+v", got, err, want)
			}
		}
	}
	flushSoon(t, s)
	if st := s.HistoryWriterStatus(); st.Committed != 130 || st.Rejected != 0 {
		t.Fatalf("after the fault: %+v", st)
	}
	sameHistory(t, "after the fault", s, reference, start.UnixMilli(), start.Add(130*90*time.Second).UnixMilli())
}

// The journal cannot be written. Each save then goes to history.db.
func TestHistoryWithoutAJournalStoresEachSave(t *testing.T) {
	s := freshStore(t)
	if err := os.Mkdir(historyJournalPath(s.historyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.saveInterval.Store(int64(0))
	now := time.Now().UnixMilli()
	enqueue(t, s, now, 1)
	enqueue(t, s, now+1, 2)
	waitForHistory(t, s, "ticks wait for a journal", func(st HistoryWriterStatus) bool { return st.Committed == 2 })
	if err := os.Remove(historyJournalPath(s.historyPath)); err != nil {
		t.Fatal(err)
	}
	if got, err := crashed(t, s).LatestSample("live", "power"); err != nil || got.Value != 2 {
		t.Fatalf("%+v %v", got, err)
	}
}

// The card reports an error for a commit that did land. Its ticks must not be
// added once more.
func TestHistoryCommitWithALostAnswerCountsOnce(t *testing.T) {
	s := freshStore(t)
	disk := faultyHistory(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	live := s.live.Load()
	base := time.Now().UTC().Truncate(time.Hour).UnixMilli()
	tick := func(i int64) {
		t.Helper()
		if err := live.add(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: base + i*1000, Value: 1}}, []EnergyObservation{ledgerObservation("meter", AssetGridMeter, FlowGridImport, base+i*1000, energyPtr(float64(i)), nil)}); err != nil {
			t.Fatal(err)
		}
	}
	save := func() {
		t.Helper()
		if err := live.save(); err != nil {
			t.Fatal(err)
		}
	}
	holds := func(when string, s *Store, ticks ...int64) {
		t.Helper()
		var wh float64
		if err := s.queryNewestRow(context.Background(), `SELECT SUM(energy_wh) FROM energy_ledger_entries`).Scan(&wh); err != nil || wh != float64(ticks[len(ticks)-1]) {
			t.Fatalf("%s: %v Wh, want %v: %v", when, wh, ticks[len(ticks)-1], err)
		}
		points, err := s.LoadSeriesBucketsOrRaw("meter", "power", base, base+9999, 0)
		if err != nil || len(points) != 1 || points[0].N != int64(len(ticks)) {
			t.Fatalf("%s: %+v, want %d readings: %v", when, points, len(ticks), err)
		}
	}
	tick(0)
	save()
	tick(1)
	disk.lie.Store(true)
	if err := live.commit(); err == nil {
		t.Fatal("the test's disk told the truth")
	}
	holds("killed right after", crashed(t, s), 0, 1)
	// The next try is refused, so the answer stays unknown while ticks come in.
	tick(2)
	save()
	holds("killed with ticks in the journal", crashed(t, s), 0, 1, 2)
	disk.refuse.Store(true)
	live.retryAt = time.Time{}
	if err := live.commit(); err == nil {
		t.Fatal("the test's disk took a commit")
	}
	tick(3)
	save()
	holds("killed after another try", crashed(t, s), 0, 1, 2, 3)
	disk.refuse.Store(false)
	live.retryAt = time.Time{}
	disk.lie.Store(true)
	if err := live.commit(); err == nil {
		t.Fatal("the test's disk told the truth")
	}
	tick(5)
	save()
	holds("killed after a second lost answer", crashed(t, s), 0, 1, 2, 3, 5)
	live.retryAt = time.Time{}
	if err := live.commit(); err != nil {
		t.Fatal(err)
	}
	tick(7)
	holds("in the running Core", s, 0, 1, 2, 3, 5, 7)
	save()
	holds("killed at the end", crashed(t, s), 0, 1, 2, 3, 5, 7)
}

// A device that first answers while history.db refuses writes is not left out.
func TestHistoryNamesANewDeviceWhileItsFileRefusesWrites(t *testing.T) {
	s := freshStore(t)
	disk := faultyHistory(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	live := s.live.Load()
	base := time.Now().UTC().Truncate(time.Hour).UnixMilli()
	add := func(driver string, at int64) {
		t.Helper()
		if err := live.add(nil, []Sample{{Driver: driver, Metric: driver + "_w", TsMs: base + at, Value: 4, Unit: "W"}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	add("meter", 0)
	disk.refuse.Store(true)
	if err := live.commit(); err == nil {
		t.Fatal("the test's disk took a commit")
	}
	add("car", 1000)
	add("boiler", 2000)
	add("car", 3000)
	if err := live.save(); err != nil {
		t.Fatal(err)
	}
	check := func(when string, s *Store) {
		t.Helper()
		for driver, n := range map[string]int64{"meter": 1, "car": 2, "boiler": 1} {
			points, err := s.LoadSeriesBucketsOrRaw(driver, driver+"_w", base, base+9999, 0)
			if err != nil || len(points) != 1 || points[0].N != n {
				t.Fatalf("%s: %s: %+v %v", when, driver, points, err)
			}
		}
	}
	check("killed", crashed(t, s))
	disk.refuse.Store(false)
	live.retryAt = time.Time{}
	if err := live.commit(); err != nil {
		t.Fatal(err)
	}
	check("running", s)
	check("killed after the commit", crashed(t, s))
}

// Silence is no reading: a value that stays the same across a gap must not
// fill it.
func TestHistoryGapsStayGaps(t *testing.T) {
	s := sourceStore(t)
	live := s.live.Load()
	base := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2).UnixMilli()
	read := map[int64]bool{}
	for at := base; at < base+2*seriesHourMs; at += 5000 {
		if m := (at - base) / 60_000; m >= 10 && m < 35 || m == 70 {
			continue
		}
		read[bucketStart(at, HistoryResolutionMS)] = true
		if err := live.add(nil, []Sample{{Driver: "car", Metric: "soc", TsMs: at, Value: 0.5}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, s *Store) {
		t.Helper()
		points, err := s.LoadSeriesBucketsOrRaw("car", "soc", base, base+2*seriesHourMs-1, 0)
		if err != nil || len(points) != len(read) {
			t.Fatalf("%s: %d points, want %d: %v", when, len(points), len(read), err)
		}
		for _, p := range points {
			if !read[bucketStart(p.TsMs, HistoryResolutionMS)] || p.N != 2 || p.V != 0.5 {
				t.Fatalf("%s: a reading nobody made: %+v", when, p)
			}
		}
	}
	check("held", s)
	if err := live.save(); err != nil {
		t.Fatal(err)
	}
	check("after a kill", crashed(t, s))
	if err := live.commit(); err != nil {
		t.Fatal(err)
	}
	check("stored", s)
}

// A home that comes from the release before has rows of ten seconds and of a
// minute, up to the middle of an hour. Charts go on across the change.
func TestChartsGoOnFromTheReleaseBefore(t *testing.T) {
	upgraded, reference := sourceStore(t), sourceStore(t)
	start := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2).Add(22*time.Hour + 10*time.Minute)
	change := start.Add(3*time.Hour + 25*time.Minute)
	load := newHomeLoad()
	var last int64
	for at := start; at.Before(start.Add(5 * time.Hour)); at = at.Add(2 * time.Minute) {
		_, samples, _ := load.tick(at)
		samples = slices.DeleteFunc(samples, func(sm Sample) bool {
			return !strings.HasSuffix(sm.Metric, "_000_w") && !strings.HasSuffix(sm.Metric, "_050")
		})
		last = at.UnixMilli()
		if at.Before(change) {
			oldReleaseTick(t, upgraded, samples)
		} else if err := upgraded.live.Load().add(nil, samples, nil); err != nil {
			t.Fatal(err)
		}
		if err := reference.live.Load().add(nil, samples, nil); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, a, b *Store, from, to int64, points int) {
		t.Helper()
		for _, series := range [][2]string{{"meter", "meter_power_000_w"}, {"d03", "d03_register_050"}} {
			got, err := a.LoadSeriesBucketsOrRaw(series[0], series[1], from, to, points)
			if err != nil {
				t.Fatal(err)
			}
			want, err := b.LoadSeriesBucketsOrRaw(series[0], series[1], from, to, points)
			if err != nil {
				t.Fatal(err)
			}
			var n, m int64
			for _, p := range got {
				n += p.N
			}
			for _, p := range want {
				m += p.N
			}
			if len(got) != len(want) || n != m || m == 0 {
				t.Fatalf("%s, %s: %d points of %d readings, want %d of %d", when, series[1], len(got), n, len(want), m)
			}
			for i := range got {
				if got[i].N != want[i].N || math.Abs(got[i].V-want[i].V) > 1e-6 || got[i].Min != want[i].Min || got[i].Max != want[i].Max {
					t.Fatalf("%s, %s: point %d is %+v, want %+v", when, series[1], i, got[i], want[i])
				}
			}
		}
	}
	for _, when := range []string{"held", "stored", "after maintenance", "after it once more"} {
		for _, points := range []int{0, 30} {
			check(when, upgraded, reference, start.UnixMilli(), last, points)
			check(when+", one hour", upgraded, reference, change.Truncate(time.Hour).UnixMilli(), change.Truncate(time.Hour).UnixMilli()+seriesHourMs-1, points)
		}
		if when != "held" {
			check(when+", thirty days", upgraded, reference, last-30*dayMS, last, 300)
		}
		for _, s := range []*Store{upgraded, reference} {
			if when == "held" {
				if err := s.live.Load().commit(); err != nil {
					t.Fatal(err)
				}
			} else if err := s.MaintainPlainHistory(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A release that does not know blocks shows a finished day by the hour. The day
// is summed at the first start after it, however long the box was off.
func TestFinishedDayIsSummedAfterAnOutage(t *testing.T) {
	s := sourceStore(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -20)
	for h := range 24 {
		if err := s.RecordTickWithOptionalHistory(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: day.Add(time.Duration(h) * time.Hour).UnixMilli(), Value: 8}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		at    time.Time
		hours int
	}{{day.Add(24*time.Hour - time.Minute), 0}, {day.AddDate(0, 0, 20), 24}} {
		maintain(t, s, c.at)
		var hours int
		if err := s.history.QueryRow(`SELECT COUNT(*) FROM ts_series_hour`).Scan(&hours); err != nil || hours != c.hours {
			t.Fatalf("%d hours on %s, want %d: %v", hours, c.at.Format(time.DateTime), c.hours, err)
		}
	}
}

func TestDamagedHourIsLeftOutOfCharts(t *testing.T) {
	s := sourceStore(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2).UnixMilli()
	for h := int64(0); h < 3; h++ {
		if err := s.RecordTickWithOptionalHistory(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: day + h*seriesHourMs, Value: float64(h)}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.history.Exec(`UPDATE ts_blocks SET data=zeroblob(length(data)) WHERE start_ms=?`, day+seriesHourMs); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"stored", "after maintenance"} {
		points, err := s.LoadSeriesBucketsOrRaw("meter", "power", day, day+dayMS, 0)
		if err != nil || len(points) != 2 || points[0].V != 0 || points[1].V != 2 {
			t.Fatalf("%s: %+v %v", when, points, err)
		}
		if err := s.MaintainPlainHistory(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// Detail goes a day at a time once it is past its keep.
func TestOldBlocksGoAndTheirHoursStay(t *testing.T) {
	s := sourceStore(t)
	now := time.Now().UTC()
	old := now.Add(-plainDetailKeep).Truncate(24 * time.Hour).Add(-13 * time.Hour).UnixMilli()
	for _, at := range []int64{old, now.AddDate(0, 0, -5).UnixMilli()} {
		if err := s.RecordTickWithOptionalHistory(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: at, Value: 8}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := s.maintainHistory(context.Background(), now, fixedClock); err != nil {
			t.Fatal(err)
		}
	}
	var blocks, hours int
	if err := s.queryNewestRow(context.Background(), `SELECT (SELECT COUNT(*) FROM ts_blocks),(SELECT COUNT(*) FROM ts_series_hour)`).Scan(&blocks, &hours); err != nil || blocks != 1 || hours != 2 {
		t.Fatalf("blocks=%d hours=%d %v", blocks, hours, err)
	}
	points, err := s.LoadSeriesBucketsOrRaw("meter", "power", old-dayMS, now.UnixMilli(), 400)
	if err != nil || len(points) != 2 || points[0].N != 1 || points[0].V != 8 {
		t.Fatalf("%+v %v", points, err)
	}
}

func TestCommandBesideCoreReadsHistory(t *testing.T) {
	s := sourceStore(t)
	s.historyWriter.saveInterval.Store(int64(0))
	now := time.Now().UnixMilli()
	for i := int64(0); i < 3; i++ {
		if err := s.EnqueueTelemetryTick(nil, []Sample{{Driver: "meter", Metric: "meter_w", TsMs: now + i, Value: 5}}, nil); err != nil {
			t.Fatal(err)
		}
		waitForHistory(t, s, "tick not saved", func(st HistoryWriterStatus) bool { return st.Committed == uint64(i+1) })
	}
	if s.live.Load().tx == nil {
		t.Fatal("Core holds no transaction, so this proves nothing")
	}
	beside, err := OpenBesideCore(s.mainDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer beside.Close()
	if kinds := beside.InferDerKinds("meter"); len(kinds) != 1 || kinds[0] != "meter" {
		t.Fatalf("a new device is not there: %v", kinds)
	}
	if err := beside.SaveConfig("from_beside", "1"); err != nil {
		t.Fatal(err)
	}
}

// The card refused every write for minutes, so history.db rests long between
// tries. Once the card takes the journal's write again, history.db is tried
// at the next save, not minutes later with the old error on show.
func TestHistoryTriesAgainOnceTheCardTakesWrites(t *testing.T) {
	s := freshStore(t)
	disk := faultyHistory(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.saveInterval.Store(int64(time.Hour))
	live := s.live.Load()
	path := live.journal.path
	broken := filepath.Join(t.TempDir(), "gone", "history.journal")
	card := func(works bool) {
		disk.refuse.Store(!works)
		s.historyWriteMu.Lock()
		_ = live.journal.close()
		live.journal.path = map[bool]string{true: path, false: broken}[works]
		s.historyWriteMu.Unlock()
	}
	base := time.Now().UTC().Truncate(time.Hour).UnixMilli()
	tick := func(i int64) {
		t.Helper()
		if err := live.add(nil, []Sample{{Driver: "meter", Metric: "power", TsMs: base + i*1000, Value: float64(i)}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	tick(0)
	card(false)
	tick(1)
	if err := live.save(); err == nil {
		t.Fatal("the journal took a write on a card that refuses")
	}
	if err := live.commit(); err == nil {
		t.Fatal("history.db took a commit on a card that refuses")
	}
	// Minutes of refusals leave the longest rest.
	s.historyWriteMu.Lock()
	live.retryDelay = historyRetryMax / 2
	live.rest()
	s.historyWriteMu.Unlock()
	if live.due() {
		t.Fatal("history.db is tried while it rests")
	}
	card(true)
	tick(2)
	if err := live.save(); err != nil {
		t.Fatal(err)
	}
	if !live.due() {
		t.Fatal("the card takes writes again, yet history.db rests on")
	}
	if err := live.commit(); err != nil {
		t.Fatal(err)
	}
	if _, fault := live.state(); fault != nil {
		t.Fatalf("the old fault stays: %v", fault)
	}
	if got, err := s.LatestSample("meter", "power"); err != nil || got.Value != 2 {
		t.Fatalf("%+v %v", got, err)
	}
}

// The card takes neither the journal nor history.db for longer than the
// queue holds. The ticks wait in memory and are all saved once it heals.
func TestHistoryHoldsALongFaultInMemory(t *testing.T) {
	s := freshStore(t)
	disk := faultyHistory(t, s)
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.saveInterval.Store(int64(time.Millisecond))
	live := s.live.Load()
	path := live.journal.path
	broken := filepath.Join(t.TempDir(), "gone", "history.journal")
	card := func(works bool) {
		disk.refuse.Store(!works)
		s.historyWriteMu.Lock()
		_ = live.journal.close()
		live.journal.path = map[bool]string{true: path, false: broken}[works]
		s.historyWriteMu.Unlock()
	}
	base := time.Now().UTC().Truncate(time.Hour).UnixMilli()
	card(false)
	const ticks = 3 * historyQueueTicks
	for i := int64(0); i < ticks; i++ {
		enqueue(t, s, base+i*1000, float64(i))
		waitForHistory(t, s, "the writer takes the tick", func(st HistoryWriterStatus) bool { return st.Pending == st.Held })
	}
	if st := s.HistoryWriterStatus(); st.Committed != 0 || st.Held != ticks || st.LastError == "" {
		t.Fatalf("during the fault: %+v", st)
	}
	card(true)
	flushSoon(t, s)
	if st := s.HistoryWriterStatus(); st.Committed != ticks || st.Rejected != 0 || st.Held != 0 || st.Pending != 0 {
		t.Fatalf("after the fault: %+v", st)
	}
	if got, err := s.LatestSample("live", "power"); err != nil || got.Value != ticks-1 {
		t.Fatalf("%+v %v", got, err)
	}
}
