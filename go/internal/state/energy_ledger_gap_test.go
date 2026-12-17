package state

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestCounterReturnAfterLongGapCommitsWholeTick(t *testing.T) {
	s := freshStore(t)
	// An old hardware identity can return at startup. A legitimate meter outage
	// has the same shape: preserve the counter delta across every touched bucket.
	from := int64(1_800_000_000_000/EnergyLedgerBucketMS*EnergyLedgerBucketMS + 60_000)
	to := from + int64(24*time.Hour/time.Millisecond) + 60_000
	observations := []EnergyObservation{
		ledgerObservation("returning-battery", AssetBattery, FlowBatteryCharge, from, energyPtr(100), energyPtr(0)),
		ledgerObservation("returning-battery", AssetBattery, FlowBatteryDischarge, from, energyPtr(100), energyPtr(0)),
		ledgerObservation("returning-grid", AssetGridMeter, FlowGridImport, from, energyPtr(100), energyPtr(0)),
		ledgerObservation("returning-grid", AssetGridMeter, FlowGridExport, from, energyPtr(100), energyPtr(0)),
		ledgerObservation("returning-pv", AssetPV, FlowPVGeneration, from, energyPtr(100), energyPtr(0)),
	}
	if err := s.RecordTickWithOptionalHistory(&HistoryPoint{TsMs: from}, nil, observations); err != nil {
		t.Fatal(err)
	}
	for i := range observations {
		observations[i].AtMs, observations[i].CounterWh = to, energyPtr(7300)
	}
	samples := make([]Sample, 161)
	for i := range samples {
		samples[i] = Sample{TsMs: to, Driver: "returning-meter", Metric: fmt.Sprintf("metric-%d", i), Value: float64(i)}
	}
	point := &HistoryPoint{TsMs: to, JSON: "{}"}
	invalid := append(append([]EnergyObservation(nil), observations...), ledgerObservation("invalid", AssetBattery, FlowBatteryCharge, to, energyPtr(-1), nil))
	if err := s.RecordTickWithOptionalHistory(point, samples, invalid); err == nil {
		t.Fatal("invalid last observation committed a partial tick")
	}
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM history_hot`:                                                     1,
		`SELECT COUNT(*) FROM ts_samples`:                                                      0,
		`SELECT COUNT(*) FROM energy_ledger_entries WHERE provenance='counter_gap'`:            0,
		`SELECT COUNT(*) FROM energy_ledger_cursors WHERE cursor_kind='counter' AND value=100`: 5,
	} {
		var got int
		if err := s.history.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatalf("rollback %s = %d, want %d: %v", query, got, want, err)
		}
	}
	if err := s.RecordTickWithOptionalHistory(point, samples, observations); err != nil {
		t.Fatalf("full tick after a day-long counter gap: %v", err)
	}
	// The same tick once more must not apply the recovered energy a second time.
	if err := s.RecordTickWithOptionalHistory(point, samples, observations); err != nil {
		t.Fatal(err)
	}
	var total, first, last, counter float64
	var buckets, count, history, scalar, allBuckets, counters int
	if err := s.history.QueryRow(`WITH entries AS (SELECT * FROM energy_ledger_entries WHERE provenance='counter_gap' AND asset_id='returning-battery' AND flow='battery_charge')
 SELECT COUNT(*), SUM(energy_wh), SUM(sample_count),
 (SELECT energy_wh FROM entries ORDER BY bucket_start_ms ASC LIMIT 1),
 (SELECT energy_wh FROM entries ORDER BY bucket_start_ms DESC LIMIT 1) FROM entries`).Scan(&buckets, &total, &count, &first, &last); err != nil {
		t.Fatal(err)
	}
	if err := s.history.QueryRow(`SELECT value FROM energy_ledger_cursors WHERE asset_id='returning-battery' AND flow='battery_charge' AND cursor_kind='counter'`).Scan(&counter); err != nil {
		t.Fatal(err)
	}
	for query, dest := range map[string]*int{
		`SELECT COUNT(*) FROM history_hot`:                                                      &history,
		`SELECT COUNT(*) FROM ts_samples`:                                                       &scalar,
		`SELECT COUNT(*) FROM energy_ledger_entries WHERE provenance='counter_gap'`:             &allBuckets,
		`SELECT COUNT(*) FROM energy_ledger_cursors WHERE cursor_kind='counter' AND value=7300`: &counters,
	} {
		if err := s.history.QueryRow(query).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	duration := float64(to - from)
	if buckets != 289 || allBuckets != 5*289 || counters != 5 || count != 289 || math.Abs(total-7200) > 1e-8 || math.Abs(first-7200*240_000/duration) > 1e-10 || math.Abs(last-7200*120_000/duration) > 1e-10 || counter != 7300 || history != 2 || scalar != 161 {
		t.Fatalf("gap result buckets=%d/%d counters=%d total=%v count=%d edge=%v/%v cursor=%v history=%d samples=%d", buckets, allBuckets, counters, total, count, first, last, counter, history, scalar)
	}
}

// A gap of half a year has no shape to keep. Its rows stay few, its energy
// stays whole, and each day gets its share.
func TestCounterReturnAfterHalfAYearWritesFewRows(t *testing.T) {
	s := freshStore(t)
	day := 24 * time.Hour.Milliseconds()
	from := int64(1_800_000_000_000)/day*day + 7*time.Hour.Milliseconds() + 61_000
	to := from + 182*day + 5*time.Hour.Milliseconds()
	tick := func(at int64, wh float64) {
		t.Helper()
		if err := s.RecordTickWithOptionalHistory(nil, nil, []EnergyObservation{ledgerObservation("meter", AssetGridMeter, FlowGridImport, at, energyPtr(wh), energyPtr(0))}); err != nil {
			t.Fatal(err)
		}
	}
	tick(from, 100)
	tick(to, 100+182_000)
	var rows int
	var total float64
	if err := s.history.QueryRow(`SELECT COUNT(*),SUM(energy_wh) FROM energy_ledger_entries WHERE provenance='counter_gap'`).Scan(&rows, &total); err != nil {
		t.Fatal(err)
	}
	if rows > 2000 || math.Abs(total-182_000) > 1e-6 {
		t.Fatalf("rows=%d energy=%v", rows, total)
	}
	perMS := 182_000 / float64(to-from)
	for d := from / day * day; d < to; d += day {
		var got float64
		if err := s.history.QueryRow(`SELECT COALESCE(SUM(energy_wh),0) FROM energy_ledger_entries WHERE provenance='counter_gap' AND bucket_start_ms>=? AND bucket_start_ms<?`, d, d+day).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := perMS * float64(min(to, d+day)-max(from, d)); math.Abs(got-want) > 1e-6 {
			t.Fatalf("day %d has %v Wh, want %v", (d-from)/day, got, want)
		}
	}
}
