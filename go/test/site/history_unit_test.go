//go:build unix

package site

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// histRun is a house at 2 kW for ten whole minutes, every driver reading,
// with FTW's history as given. The read comes 30 s after the last minute.
func histRun(t *testing.T, edit func(rows []map[string]any, day map[string]any), down func(sec int) bool) *runData {
	t.Helper()
	dir := t.TempDir()
	t0 := 1_800_000_000.0 // a whole minute
	measured := "measured"
	ok := &ftwStatus{LoadQuality: &measured, Drivers: map[string]ftwDriver{"meter": {Status: "ok"}, "sungrow": {Status: "ok"}}}
	d := &runData{dir: dir, marks: map[string]float64{}}
	for i := 0; i < 630; i++ {
		s := &sample{T: t0 + float64(i), MeterW: 2000, Status: ok}
		if down != nil && down(i) {
			s.Status = nil
		}
		d.samples = append(d.samples, s)
	}
	var rows []map[string]any
	for k := 0; k < 11; k++ {
		start := int64(t0+60*float64(k)) * 1000
		rows = append(rows, map[string]any{"ts": start + 59000, "first_ms": start + 1000, "n": 30, "resolution_ms": 60000,
			"grid_w": 2000.0, "pv_w": 0.0, "bat_w": 0.0, "load_w": 2000.0, "history_quality": "complete"})
	}
	rows[10]["ts"] = int64(t0+629) * 1000
	day := map[string]any{"day": "2027-01-15", "history_quality": "complete", "coverage_ms": 629000,
		"import_wh": 2000 * 629.0 / 3600, "export_wh": 0.0, "pv_wh": 0.0, "bat_charged_wh": 0.0, "bat_discharged_wh": 0.0,
		"load_wh": 2000 * 629.0 / 3600}
	if edit != nil {
		edit(rows, day)
	}
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	h := savedHistory{T: t0 + 631, Rows: raw(map[string]any{"items": rows}), Daily: raw(map[string]any{"days": []any{day}})}
	b, _ := json.Marshal(h)
	if err := os.WriteFile(filepath.Join(dir, historyFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return d
}

func histFailed(d *runData) map[string]bool {
	_, cs := judgeHistory(d)
	out := map[string]bool{}
	for _, c := range cs {
		if !c.OK {
			out[c.Name] = true
		}
	}
	return out
}

func TestHistoryVerdictPassesAFaithfulRecord(t *testing.T) {
	if f := histFailed(histRun(t, nil, nil)); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
}

func TestHistoryVerdictCatchesAnUnknownMinute(t *testing.T) {
	d := histRun(t, func(rows []map[string]any, day map[string]any) {
		rows[2]["load_w"], rows[2]["history_quality"] = nil, "incomplete"
		day["load_wh"] = nil
	}, nil)
	f := histFailed(d)
	if !f[histHomeKnown] || !f[histDayKnown] {
		t.Fatalf("failed: %v", f)
	}
}

func TestHistoryVerdictCatchesADoubleCount(t *testing.T) {
	d := histRun(t, func(rows []map[string]any, day map[string]any) {
		day["import_wh"] = 2 * day["import_wh"].(float64)
	}, nil)
	if f := histFailed(d); !f[histNotTwice] || len(f) != 1 {
		t.Fatalf("failed: %v", f)
	}
}

func TestHistoryVerdictCatchesLostMinutes(t *testing.T) {
	d := histRun(t, func(rows []map[string]any, day map[string]any) {
		day["import_wh"] = day["import_wh"].(float64) - 2000.0/30
	}, nil)
	if f := histFailed(d); !f[histNotLost] || len(f) != 1 {
		t.Fatalf("failed: %v", f)
	}
}

// Core down 20 s in the third minute: the minute is held, so known, but
// it must not read as measured.
func TestHistoryVerdictCatchesAHoldShownAsMeasured(t *testing.T) {
	d := histRun(t, nil, func(i int) bool { return i >= 130 && i < 150 })
	if f := histFailed(d); !f[histOutMarked] {
		t.Fatalf("failed: %v", f)
	}
	d = histRun(t, func(rows []map[string]any, day map[string]any) {
		rows[2]["history_quality"] = "estimated"
	}, func(i int) bool { return i >= 130 && i < 150 })
	if f := histFailed(d); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
}

func TestHistoryVerdictCatchesAWrongMinute(t *testing.T) {
	d := histRun(t, func(rows []map[string]any, day map[string]any) {
		rows[3]["load_w"] = 0.0
	}, nil)
	if f := histFailed(d); !f[histHomeClose] {
		t.Fatalf("failed: %v", f)
	}
}

// An inverter the house has taken offline keeps its last solar in the
// record but makes nothing: Home use is the meter's 2 kW, not 3.5.
func TestHistoryVerdictOfflineInverterMakesNothing(t *testing.T) {
	d := histRun(t, nil, nil)
	off := false
	for _, s := range d.samples {
		s.Bat.PVW, s.Bat.Running = 1500, &off
	}
	if f := histFailed(d); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
}
