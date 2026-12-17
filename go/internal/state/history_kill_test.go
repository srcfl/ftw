//go:build unix

package state

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// killTestStart is 18:00 UTC, so that a run passes midnight.
var killTestStart = time.Date(2026, 3, 9, 18, 0, 0, 0, time.UTC).UnixMilli()

// killTick is tick i of a small home. Its numbers are whole, so that sums do
// not depend on the order they were added in. With jumps, the clock is set back
// 20 minutes now and then, and forward two hours.
func killTick(i int64, jumps bool) (*HistoryPoint, []Sample, []EnergyObservation) {
	at := killTestStart + i*30_000
	if jumps {
		at += -(i/400)*1_201_013 + (i/900)*7_200_401
	}
	samples := []Sample{
		{TsMs: at, Driver: "meter", Metric: "tick", Value: float64(i)},
		{TsMs: at + 60, Driver: "meter", Metric: "state", Value: float64(i / 50)},
		{TsMs: at - 1500, Driver: "inverter", Metric: "pv_w", Value: -float64(100 + i%37)},
	}
	if i%5 == 0 {
		samples = append(samples, Sample{TsMs: at - 700, Driver: "car", Metric: "soc", Value: float64(i % 100)})
	}
	if i > 250 {
		samples = append(samples, Sample{TsMs: at, Driver: "new", Metric: "power", Value: 7})
	}
	pv, grid := float64(-100-i%37), float64(300+i%11)
	p := &HistoryPoint{TsMs: at, GridW: grid, PVW: pv, LoadW: grid - pv, JSON: fmt.Sprintf(`{"tick":%d}`, i)}
	p.Sources = &HistorySources{AtMS: at, Topology: "meter|inverter:pv", GridW: grid, PVW: pv}
	return p, samples, []EnergyObservation{
		ledgerObservation("meter", AssetGridMeter, FlowGridImport, at, energyPtr(killWh(i)), energyPtr(grid)),
		ledgerObservation("inverter", AssetPV, FlowPVGeneration, at-1500, energyPtr(2*killWh(i)), energyPtr(-pv)),
	}
}

// killNow is the latest time that the ticks before n have shown.
func killNow(n int64, jumps bool) time.Time {
	var now int64
	for i := range n {
		p, _, _ := killTick(i, jumps)
		now = max(now, p.TsMs)
	}
	return time.UnixMilli(now)
}

func killWh(i int64) float64 { return float64(1000 + 5*i + i%5) }

// TestHistoryKillHelper is the Core that gets killed.
func TestHistoryKillHelper(t *testing.T) {
	path := os.Getenv("FTW_HISTORY_KILL_PATH")
	if path == "" {
		t.Skip("subprocess helper")
	}
	signal.Ignore(syscall.SIGXFSZ) // a write past the limit then fails, as on a full card
	next, _ := strconv.ParseInt(os.Getenv("FTW_HISTORY_KILL_FROM"), 10, 64)
	seed, _ := strconv.ParseInt(os.Getenv("FTW_HISTORY_KILL_SEED"), 10, 64)
	jumps := os.Getenv("FTW_HISTORY_KILL_JUMPS") != ""
	random := rand.New(rand.NewSource(seed))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatal(err)
	}
	s.historyWriter.saveInterval.Store(int64(time.Duration(random.Intn(6)) * time.Millisecond))
	live := s.live.Load()
	live.saveMu.Lock()
	live.walBytes = int64(random.Intn(1 << 20))
	failing := random.Intn(3) == 0
	dice := rand.New(rand.NewSource(seed))
	live.syncWAL = func(path string, again bool) error {
		stat, err := os.Stat(path)
		if err != nil {
			return err
		}
		time.Sleep(time.Duration(dice.Intn(15)) * time.Millisecond) // a slow card
		if failing && dice.Intn(3) == 0 {
			return errors.New("the test's card refuses to sync")
		}
		if err := syncWAL(path, again); err != nil {
			return err
		}
		fmt.Printf("SYNCED %d\n", stat.Size())
		return nil
	}
	live.saveMu.Unlock()
	full := int64(-1)
	if random.Intn(3) == 0 {
		full = next + int64(random.Intn(60))
	}
	for i := next; ; i++ {
		for s.HistoryWriterStatus().Pending > historyQueueTicks/2 {
			time.Sleep(time.Millisecond)
		}
		if i == full {
			fillDisk(t, s, random)
		}
		if random.Intn(150) == 0 {
			// Once the live history has the ticks before it.
			for s.HistoryWriterStatus().PendingBytes > 0 {
				time.Sleep(time.Millisecond)
			}
			if err := s.MaintainPlainHistory(context.Background(), killNow(i, jumps)); err != nil {
				fmt.Println("maintenance:", err)
			}
		}
		if err := s.EnqueueTelemetryTick(killTick(i, jumps)); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("SAVED %d\n", next+int64(s.HistoryWriterStatus().Committed)-1)
	}
}

// fillDisk lets no file grow past a point inside the journal's next record, for
// a moment. SQLite's files are past it already, so they fail too.
func fillDisk(t *testing.T, s *Store, random *rand.Rand) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	was := limit.Cur
	s.historyWriteMu.Lock()
	limit.Cur = uint64(s.live.Load().journal.size) + uint64(random.Intn(1200))
	s.historyWriteMu.Unlock()
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	fmt.Println("DISK FULL")
	time.AfterFunc(time.Duration(random.Intn(40))*time.Millisecond, func() {
		limit.Cur = was
		_ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit)
	})
}

// killTestRounds is how often each of the two runs below kills Core. Set
// FTW_HISTORY_KILLS for a long run.
func killTestRounds() int {
	if n, err := strconv.Atoi(os.Getenv("FTW_HISTORY_KILLS")); err == nil {
		return n
	}
	return 8
}

// Kill -9 lands anywhere: while Core starts, in a save, in a commit, in
// maintenance, or while the card is full. After the next start, history holds
// every tick up to some tick once, and none after it. That tick is no older
// than the last that Core reported safe.
func TestHistoryHoldsEachTickOnceAfterKills(t *testing.T) {
	for _, jumps := range []bool{false, true} {
		t.Run(fmt.Sprintf("clock jumps %v", jumps), func(t *testing.T) {
			t.Parallel()
			seed := time.Now().UnixNano()
			if v, err := strconv.ParseInt(os.Getenv("FTW_HISTORY_SEED"), 10, 64); err == nil {
				seed = v
			}
			t.Logf("seed %d", seed)
			run := &killRun{jumps: jumps, random: rand.New(rand.NewSource(seed)), did: map[string]int{}}
			for round := range killTestRounds() {
				if round%25 == 0 {
					run.start(t)
				}
				run.round(t, round)
			}
			run.reference.Close()
			t.Logf("%d kills: %v", killTestRounds(), run.did)
		})
	}
}

type killRun struct {
	jumps  bool
	random *rand.Rand
	did    map[string]int

	path      string
	next      int64 // the first tick that history does not hold
	reference *Store
	fed       int64
	starts    []int64 // the ticks before which Core started
	old       []byte  // an earlier history.db
	oldNext   int64
}

func (r *killRun) start(t *testing.T) {
	r.path, r.next, r.old, r.starts = filepath.Join(t.TempDir(), "state.db"), 0, nil, nil
	r.newReference(t)
}

func (r *killRun) newReference(t *testing.T) {
	if r.reference != nil {
		r.reference.Close()
	}
	r.reference, r.fed = liveStore(t, filepath.Join(t.TempDir(), "state.db")), 0
}

// feed brings the reference to tick r.next, with a start in each place where
// Core had one: the time it was away is not measured.
func (r *killRun) feed(t *testing.T) {
	if r.fed > r.next {
		r.newReference(t)
	}
	restart := func() {
		if err := r.reference.Close(); err != nil {
			t.Fatal(err)
		}
		r.reference = liveStore(t, r.reference.mainDBPath)
	}
	var starts []int64
	for _, at := range r.starts {
		if at <= r.next {
			starts = append(starts, at)
		}
	}
	r.starts = append(starts, r.next)
	for {
		for _, at := range r.starts {
			if at == r.fed {
				restart()
				break
			}
		}
		if r.fed == r.next {
			return
		}
		if err := r.reference.live.Load().add(killTick(r.fed, r.jumps)); err != nil {
			t.Fatal(err)
		}
		r.fed++
	}
}

func (r *killRun) round(t *testing.T, round int) {
	saved, output := r.kill(t)
	r.did["disk full"] += strings.Count(output, "DISK FULL")
	r.did["sync refused"] += strings.Count(output, "refuses to sync")
	r.did["WAL started over"] += restarts(output)
	least := max(r.next, saved+1)
	journal := historyJournalPath(historyDatabasePath(r.path))
	switch {
	case r.old != nil && r.random.Intn(12) == 0:
		// The owner puts an older history.db back, beside the newer journal.
		r.did["older file restored"]++
		file := historyDatabasePath(r.path)
		_ = os.Remove(file + "-wal")
		_ = os.Remove(file + "-shm")
		if err := os.WriteFile(file, r.old, 0o600); err != nil {
			t.Fatal(err)
		}
		least = r.oldNext
	case r.random.Intn(2) == 0:
		// The power went too: what was not yet synced is torn.
		if r.tear(t, journal, saved) {
			r.did["torn record"]++
		}
		if r.cutWAL(t, historyDatabasePath(r.path)+"-wal", output) {
			r.did["WAL cut short"]++
		}
	}
	s, err := Open(r.path)
	if err != nil {
		t.Fatalf("round %d: %v", round, err)
	}
	if err := s.EnableHistoryAggregation(); err != nil {
		t.Fatalf("round %d: %v", round, err)
	}
	points, err := s.LoadSeriesBucketsOrRaw("meter", "tick", killTestStart-dayMS, killTestStart+30*dayMS, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.next = 0
	for _, p := range points {
		r.next = max(r.next, int64(p.Max)+1)
	}
	if r.next < least {
		t.Fatalf("round %d: history ends at tick %d, and %d were safe\n%s", round, r.next-1, least-1, output)
	}
	r.compare(t, round, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if r.old == nil || r.random.Intn(10) == 0 {
		if r.old, err = os.ReadFile(historyDatabasePath(r.path)); err != nil {
			t.Fatal(err)
		}
		r.oldNext = r.next
	}
}

// kill runs Core from tick r.next for a moment, and returns the last tick that
// it reported safe.
func (r *killRun) kill(t *testing.T) (saved int64, output string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHistoryKillHelper$")
	cmd.Env = append(os.Environ(), "FTW_HISTORY_KILL_PATH="+r.path, fmt.Sprintf("FTW_HISTORY_KILL_FROM=%d", r.next), fmt.Sprintf("FTW_HISTORY_KILL_SEED=%d", r.random.Int63()))
	if r.jumps {
		cmd.Env = append(cmd.Env, "FTW_HISTORY_KILL_JUMPS=1")
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var other, errs bytes.Buffer
	cmd.Stderr = &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill := func(after time.Duration) { time.AfterFunc(after, func() { _ = cmd.Process.Kill() }) }
	early := r.random.Intn(6) == 0
	if early {
		r.did["killed at the start"]++
		kill(time.Duration(r.random.Intn(60)) * time.Millisecond)
	}
	saved = -1
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		n, ok := strings.CutPrefix(lines.Text(), "SAVED ")
		if !ok {
			other.WriteString(lines.Text() + "\n")
			continue
		}
		v, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			continue
		}
		if saved < r.next && v >= r.next && !early {
			kill(time.Duration(r.random.Intn(150_000)) * time.Microsecond)
		}
		saved = max(saved, v)
	}
	_ = cmd.Wait()
	other.Write(errs.Bytes())
	if saved < r.next && !early {
		t.Fatalf("Core saved nothing from tick %d: %s", r.next, other.String())
	}
	return saved, other.String()
}

// restarts counts how often the synced WAL got shorter.
func restarts(output string) (n int) {
	last := int64(0)
	for _, line := range strings.Split(output, "\n") {
		var size int64
		if _, err := fmt.Sscanf(line, "SYNCED %d", &size); err != nil {
			continue
		}
		if size < last {
			n++
		}
		last = size
	}
	return n
}

// tear damages the journal somewhere after the last record that Core reported
// safe.
func (r *killRun) tear(t *testing.T, path string, saved int64) bool {
	data, err := os.ReadFile(path)
	if err != nil || int64(len(data)) < journalHeader {
		return false
	}
	_, records, _, err := readJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	from := journalHeader
	for _, record := range records {
		content, _, err := decodeLiveRecord(record)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(content.Ticks); n > 0 {
			var tick struct{ Tick int64 }
			if _, err := fmt.Sscanf(content.Ticks[n-1].Point.JSON, `{"tick":%d}`, &tick.Tick); err != nil {
				t.Fatal(err)
			}
			if tick.Tick > saved {
				break
			}
		}
		from += 8 + int64(len(record))
	}
	if from >= int64(len(data)) {
		return false
	}
	at := from + r.random.Int63n(int64(len(data))-from)
	switch r.random.Intn(3) {
	case 0:
		data = data[:at]
	case 1:
		clear(data[at:])
	default:
		r.random.Read(data[at:])
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return true
}

// cutWAL takes away some of what Core had not synced in the WAL.
func (r *killRun) cutWAL(t *testing.T, path, output string) bool {
	at := strings.LastIndex(output, "SYNCED ")
	stat, err := os.Stat(path)
	if at < 0 || err != nil {
		return false
	}
	var synced int64
	if _, err := fmt.Sscanf(output[at:], "SYNCED %d", &synced); err != nil {
		t.Fatal(err)
	}
	if stat.Size() < synced {
		synced = 32 // the WAL started over after a checkpoint, with a synced header
	}
	if stat.Size() <= synced {
		return false
	}
	if err := os.Truncate(path, synced+r.random.Int63n(stat.Size()-synced)); err != nil {
		t.Fatal(err)
	}
	return true
}

// compare checks every table against a store that took the same ticks and was
// never stopped, and the charts and the energy against plain sums.
func (r *killRun) compare(t *testing.T, round int, s *Store) {
	r.feed(t)
	if r.next == 0 {
		return
	}
	for _, store := range []*Store{s, r.reference} {
		if err := store.live.Load().commit(); err != nil {
			t.Fatal(err)
		}
		if err := store.MaintainPlainHistory(context.Background(), killNow(r.next, r.jumps)); err != nil {
			t.Fatal(err)
		}
		if err := store.live.Load().commit(); err != nil {
			t.Fatal(err)
		}
	}
	got, want := historyRows(t, s), historyRows(t, r.reference)
	for name, rows := range want {
		if len(got[name]) != len(rows) {
			t.Fatalf("round %d, %d ticks: %s has %d rows, want %d\ngot  %v\nwant %v", round, r.next, name, len(got[name]), len(rows), tail(got[name]), tail(rows))
		}
		for i := range rows {
			if !nearlyEqual(reflect.ValueOf(got[name][i]), reflect.ValueOf(rows[i])) {
				t.Fatalf("round %d, %d ticks: %s, row %d:\ngot  %v\nwant %v", round, r.next, name, i, got[name][i], rows[i])
			}
		}
	}

	type sum struct {
		n   int64
		sum float64
	}
	charts := map[[2]string]map[int64]sum{}
	from, to := int64(math.MaxInt64), int64(0)
	for i := range r.next {
		_, samples, _ := killTick(i, r.jumps)
		for _, sm := range samples {
			key, bucket := [2]string{sm.Driver, sm.Metric}, bucketStart(sm.TsMs, HistoryResolutionMS)
			if charts[key] == nil {
				charts[key] = map[int64]sum{}
			}
			b := charts[key][bucket]
			charts[key][bucket] = sum{b.n + 1, b.sum + sm.Value}
			from, to = min(from, sm.TsMs), max(to, sm.TsMs)
		}
	}
	for key, buckets := range charts {
		points, err := s.LoadSeriesBucketsOrRaw(key[0], key[1], from, to, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(points) != len(buckets) {
			t.Fatalf("round %d, %d ticks: %v has %d buckets, want %d", round, r.next, key, len(points), len(buckets))
		}
		for _, p := range points {
			if b := buckets[bucketStart(p.TsMs, HistoryResolutionMS)]; b.n != p.N || math.Abs(b.sum-p.V*float64(p.N)) > 1e-6 {
				t.Fatalf("round %d, %d ticks: %v at %d is %d readings of %v, want %+v", round, r.next, key, p.TsMs, p.N, p.V, b)
			}
		}
	}
	if !r.jumps {
		for flow, times := range map[EnergyFlow]float64{FlowGridImport: 1, FlowPVGeneration: 2} {
			var wh float64
			err := s.queryNewestRow(context.Background(), `SELECT COALESCE(SUM(energy_wh),0) FROM energy_ledger_entries WHERE flow=?`, flow).Scan(&wh)
			if want := times * (killWh(r.next-1) - killWh(0)); err != nil || math.Abs(wh-want) > 1e-6 {
				t.Fatalf("round %d, %d ticks: %s is %v Wh, want %v: %v", round, r.next, flow, wh, want, err)
			}
		}
	}
}

// historyRows is every row of history.db but the ids of the file and of its last
// commit, with device history unpacked.
func historyRows(t testing.TB, s *Store) map[string][][]any {
	t.Helper()
	list := func(query string, args ...any) (out [][]any) {
		rows, err := s.history.Query(query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			row, to := make([]any, len(columns)), make([]any, len(columns))
			for i := range row {
				to[i] = &row[i]
			}
			if err := rows.Scan(to...); err != nil {
				t.Fatal(err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	tables := map[string][][]any{}
	for _, row := range list(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name NOT IN ('history_receipts','history_migrations')`) {
		name := row[0].(string)
		order := "rowid"
		if key := list(`SELECT group_concat(name) FROM pragma_table_info(?) WHERE pk>0`, name); key[0][0] != nil {
			order = key[0][0].(string)
		}
		tables[name] = list(`SELECT * FROM ` + name + ` ORDER BY ` + order)
	}
	for _, row := range tables["ts_blocks"] {
		metrics := seriesMetrics{}
		if err := walkSeriesBlock(row[0].(int64), row[2].([]byte), 0, func(metric int64, rows []BucketSummary) error {
			metrics[metric] = rows
			return nil
		}); err != nil {
			t.Fatal(errors.Join(fmt.Errorf("hour %v", row[0]), err))
		}
		row[2] = metrics
	}
	return tables
}

func tail(rows [][]any) [][]any { return rows[max(0, len(rows)-5):] }
