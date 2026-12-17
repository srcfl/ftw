package backup

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

// Core writes history.db a few times an hour. A backup made in between holds
// the newest energy all the same, and Core starts on it and goes on.
func TestBackupBetweenTwoWritesHoldsTheNewestEnergy(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.db")
	open := func(dir string) *state.Store {
		t.Helper()
		st, err := state.OpenForCore(filepath.Join(dir, "state.db"), filepath.Join(dir, "cold"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		if err := st.EnableHistoryAggregation(); err != nil {
			t.Fatal(err)
		}
		return st
	}
	base := time.Now().UTC().Truncate(15 * time.Minute).UnixMilli()
	tick := func(st *state.Store, i int64) {
		t.Helper()
		at := base + i*1000
		wh, w := float64(1000+i), 3600.0
		p := state.HistoryPoint{TsMs: at, GridW: w, JSON: "{}", Sources: &state.HistorySources{AtMS: at, Topology: "meter", GridW: w}}
		if err := st.EnqueueTelemetryTick(&p, []state.Sample{{Driver: "meter", Metric: "meter_w", TsMs: at, Value: float64(i)}},
			[]state.EnergyObservation{{AssetID: "grid", AssetKind: state.AssetGridMeter, Label: "meter", Flow: state.FlowGridImport, AtMs: at, PowerW: &w, CounterWh: &wh}}); err != nil {
			t.Fatal(err)
		}
	}
	holds := func(when string, st *state.Store, last int64) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			sm, err := st.LatestSample("meter", "meter_w")
			if err == nil && sm.Value == float64(last) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the newest reading is %+v, want %d: %v", when, sm, last, err)
			}
		}
		day, err := st.DailyEnergy(base, base+3600_000)
		if err != nil || day.ImportWh < float64(last)-0.001 || day.ImportWh > float64(last)+0.001 {
			t.Fatalf("%s: %v Wh bought, want %d: %v", when, day.ImportWh, last, err)
		}
		var ledger float64
		points, _, err := st.LoadEnergyHistory(state.EnergyHistoryQuery{AssetID: "grid", SinceMS: base, UntilMS: base + 3600_000, BucketMS: 3600_000, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range points {
			ledger += p.EnergyWh
		}
		if ledger != float64(last) {
			t.Fatalf("%s: the ledger holds %v Wh, want %d", when, ledger, last)
		}
	}
	st := open(root)
	for i := range int64(100) {
		tick(st, i)
	}
	if err := st.FlushHistory(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := int64(100); i < 200; i++ {
		tick(st, i)
	}
	holds("while Core runs", st, 199)
	beside, err := state.OpenBesideCore(path)
	if err != nil {
		t.Fatal(err)
	}
	if sm, err := beside.LatestSample("meter", "meter_w"); err != nil || sm.Value != 99 {
		t.Fatalf("history.db already holds %+v, so this shows nothing: %v", sm, err)
	}
	beside.Close()

	info, err := Create(context.Background(), CreateOptions{State: st, StatePath: path, DataDir: root, OutputDir: filepath.Join(t.TempDir(), "backup")})
	if err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "restored")
	if _, err := restoreFresh(info.Path, to, time.Now()); err != nil {
		t.Fatal(err)
	}
	restored := open(to)
	holds("after the restore", restored, 199)
	for i := int64(199); i < 300; i++ { // the last one once more
		tick(restored, i)
	}
	holds("as the restored Core goes on", restored, 299)
}
