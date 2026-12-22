//go:build unix

package site

import (
	"encoding/json"
	"fmt"
	"math"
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

// histHouse is a house of ten whole minutes, second by second, with FTW's
// minute rows the means of what it read and its day the house's totals
// plus extra. sec sets the house and FTW's status in each second.
func histHouse(t *testing.T, sec func(i int, s *sample), row func(k int, r map[string]any), extra map[string]float64) *runData {
	t.Helper()
	d := histRun(t, nil, nil)
	day := map[string]float64{}
	type sums struct{ n, meter, pv, bat, load float64 }
	mins := make([]sums, 11)
	for i, s := range d.samples {
		measured := "measured"
		s.Status = &ftwStatus{LoadQuality: &measured, Drivers: map[string]ftwDriver{"meter": {Status: "ok"}, "sungrow": {Status: "ok"}}}
		sec(i, s)
		pv, bat := inverterW(s)
		day["import_wh"] += math.Max(0, s.MeterW) / 3600
		day["export_wh"] += math.Max(0, -s.MeterW) / 3600
		day["pv_wh"] += pv / 3600
		day["bat_charged_wh"] += math.Max(0, bat) / 3600
		day["bat_discharged_wh"] += math.Max(0, -bat) / 3600
		day["load_wh"] += (s.MeterW + pv - bat) / 3600
		if s.Status != nil {
			m := &mins[i/60]
			m.n++
			m.meter += s.MeterW
			m.pv += pv
			m.bat += bat
			m.load += s.MeterW + pv - bat
		}
	}
	for k, v := range extra {
		day[k] += v
	}
	b, _ := os.ReadFile(filepath.Join(d.dir, historyFile))
	var h savedHistory
	json.Unmarshal(b, &h)
	var rows struct {
		Items []map[string]any `json:"items"`
	}
	json.Unmarshal(h.Rows, &rows)
	for k, r := range rows.Items {
		m := mins[k]
		r["grid_w"], r["pv_w"], r["bat_w"], r["load_w"] = m.meter/m.n, -m.pv/m.n, m.bat/m.n, m.load/m.n
		r["history_quality"] = "estimated" // as Core marks every source minute
		if row != nil {
			row(k, r)
		}
	}
	dayRow := map[string]any{"day": "2027-01-15", "history_quality": "estimated", "coverage_ms": 629000}
	for k, v := range day {
		dayRow[k] = v
	}
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	h.Rows, h.Daily = raw(rows), raw(map[string]any{"days": []any{dayRow}})
	b, _ = json.Marshal(h)
	if err := os.WriteFile(filepath.Join(d.dir, historyFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return d
}

// The inverter goes off for 90 s while its battery gave 2 kW. Core cannot
// tell that from a lost link and holds the discharge for the convention's
// two minutes: the day counts 50 Wh the battery never gave, marked
// estimated. That is a hold, not energy counted twice; twice the import
// still is.
func TestHistoryVerdictAllowsTheConventionsHold(t *testing.T) {
	off := false
	sec := func(i int, s *sample) {
		s.MeterW, s.Bat.BatteryW = 2000, -2000
		if i >= 300 && i < 390 {
			s.MeterW, s.Bat.Running = 4000, &off
			s.Status.Drivers["sungrow"] = ftwDriver{Status: "fault"}
			s.Status.LoadQuality = nil
		}
	}
	held := map[string]float64{"bat_discharged_wh": 2000 * 90 / 3600.0, "load_wh": 2000 * 90 / 3600.0}
	if f := histFailed(histHouse(t, sec, nil, held)); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
	held["import_wh"] = 2000 * 600 / 3600.0
	if f := histFailed(histHouse(t, sec, nil, held)); !f[histNotTwice] || len(f) != 1 {
		t.Fatalf("failed: %v", f)
	}
	// Off for longer than the hold, the day keeps none of it.
	long := func(i int, s *sample) {
		sec(i, s)
		if i >= 300 && i < 450 {
			s.MeterW, s.Bat.Running = 4000, &off
			s.Status.Drivers["sungrow"] = ftwDriver{Status: "fault"}
		}
	}
	held = map[string]float64{"bat_discharged_wh": 2000 * 150 / 3600.0, "load_wh": 2000 * 150 / 3600.0}
	if f := histFailed(histHouse(t, long, nil, held)); !f[histNotTwice] {
		t.Fatalf("failed: %v", f)
	}
}

// Seed 208098: Core answered 0.99 s before the house wrote each second, with
// a reading 0.64 s old. The inverter went off between the two. Core's last
// reading was from before that, so the battery's 5 kW is what it holds; the
// age counted back from the house's second put it after, at 0 W.
func TestHistoryVerdictPlacesAReadingByWhenCoreAnswered(t *testing.T) {
	off := false
	sec := func(i int, s *sample) {
		s.MeterW, s.Bat.BatteryW, s.StatusT = 1000, -5000, s.T-0.99
		age, status := 640.0, "ok"
		if i >= 300 && i < 328 {
			s.MeterW, s.Bat.Running = 6000, &off
		}
		if i > 301 && i < 332 {
			age += 1000 * float64(i-301)
			s.Status.LoadQuality = nil
		}
		if age > 2000 {
			status = "fault"
		}
		s.Status.Drivers["sungrow"] = ftwDriver{Status: status, LastOKAgeMS: &age}
	}
	held := map[string]float64{"bat_discharged_wh": 5000 * 28 / 3600.0, "load_wh": 5000 * 28 / 3600.0}
	if f := histFailed(histHouse(t, sec, nil, held)); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
}

// The inverter's link goes silent for 40 s: its driver still says ok, but
// its reading ages. Its solar steps from 1 to 4 kW meanwhile, so Core
// cannot know Home use in that minute. A battery that stands still while
// silent is held exactly: there Home use must stay known.
func TestHistoryVerdictUnknownWhereAHeldSourceMoved(t *testing.T) {
	silent := func(i int, s *sample) {
		if i >= 190 && i < 230 {
			age := float64(i-189) * 1000
			s.Status.Drivers["sungrow"] = ftwDriver{Status: "ok", LastOKAgeMS: &age}
			s.Status.LoadQuality = nil
		}
	}
	unknown := func(k int, r map[string]any) {
		if k == 3 {
			r["load_w"], r["history_quality"] = nil, "incomplete"
		}
	}
	solar := func(i int, s *sample) {
		s.Bat.PVW, s.MeterW = 1000, 1000
		if i >= 200 {
			s.Bat.PVW, s.MeterW = 4000, -2000
		}
		silent(i, s)
	}
	if f := histFailed(histHouse(t, solar, unknown, nil)); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
	still := func(i int, s *sample) {
		s.Bat.BatteryW, s.MeterW = -1000, 1000
		silent(i, s)
	}
	if f := histFailed(histHouse(t, still, unknown, nil)); !f[histHomeKnown] {
		t.Fatalf("failed: %v", f)
	}
}

// Seed 930006: the charger's link drops for 7 s from 190 s, and the car,
// drawing 7 kW, stops meanwhile. The driver still says ok, and Core holds
// the car's last power until the charger's first meter value after it, so
// it cannot know Home use in that minute. A car that stands still while the
// link is down is held exactly: there Home use must stay known.
func TestHistoryVerdictUnknownWhereACarMovedWhileItsChargerWasOut(t *testing.T) {
	carS := func(stopAt int) func(i int, s *sample) {
		return func(i int, s *sample) {
			s.MeterW = 1000
			if i >= 180 && i < stopAt {
				s.CarW = []float64{7000}
				s.MeterW = 8000
			}
		}
	}
	unknown := func(k int, r map[string]any) {
		if k == 3 {
			r["load_w"], r["history_quality"] = nil, "incomplete"
		}
	}
	reconnect := []houseEventLine{{T: 1_800_000_190, Event: houseEvent{Do: "reconnect", Device: "garage", ForS: 7}}}
	for _, c := range []struct {
		name   string
		stopAt int
		events []houseEventLine
		want   bool // the criterion fails
	}{
		{"the car stops while the link is down", 194, reconnect, false},
		{"the car stops with the link up", 194, nil, true},
		{"the car stops before the link drops", 185, reconnect, true},
	} {
		d := histHouse(t, carS(c.stopAt), unknown, map[string]float64{"load_wh": -7000 * float64(c.stopAt-180) / 3600})
		d.events = c.events
		if f := histFailed(d); f[histHomeKnown] != c.want {
			t.Errorf("%s: failed %v", c.name, f)
		}
	}
}

// Core is down for the last 20 s of a minute while the house draws 8 kW
// more. Its minute row is the mean of what it read, 2 kW: judged against
// the house's 40 s it ran, not the whole minute.
func TestHistoryVerdictJudgesAMinuteOverTheSecondsCoreRan(t *testing.T) {
	sec := func(i int, s *sample) {
		if i >= 220 && i < 240 {
			s.MeterW, s.Status = 10000, nil
		}
	}
	if f := histFailed(histHouse(t, sec, nil, nil)); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
}

// Core's live status has every source a second before a minute begins, but
// its history books the first whole interval on the next tick, inside the
// minute: that minute is rightly unknown. Ten seconds before, it is not.
func TestHistoryVerdictLeavesTheMinuteCoreBookedItsFirstTickIn(t *testing.T) {
	run := func(seen int) *runData {
		d := histRun(t, func(rows []map[string]any, day map[string]any) {
			for _, k := range []int{0, 1} {
				rows[k]["load_w"], rows[k]["history_quality"] = nil, "incomplete"
			}
			day["load_wh"] = nil
		}, nil)
		estimated := "estimated"
		for i, s := range d.samples[:seen] {
			st := *s.Status
			st.LoadQuality = &estimated
			d.samples[i].Status = &st
		}
		return d
	}
	if f := histFailed(run(59)); len(f) != 0 {
		t.Fatalf("every source a second before the minute: failed: %v", f)
	}
	if f := histFailed(run(50)); !f[histHomeKnown] {
		t.Fatalf("every source ten seconds before the minute: failed: %v", f)
	}
}

// Core stops 0.5 s before a minute's end and stays down. The house's last
// second of that minute pairs with Core's status from before the stop, but
// Core's next poll failed: the minute is not whole, and it is not judged.
func TestHistoryVerdictLeavesTheMinuteOfAStopUnjudged(t *testing.T) {
	d := histRun(t, func(rows []map[string]any, day map[string]any) {
		for k := 2; k < len(rows); k++ {
			rows[k]["load_w"], rows[k]["history_quality"] = nil, "incomplete"
		}
		day["load_wh"] = nil
	}, func(sec int) bool { return sec >= 180 })
	d.samples[179].Stopping = true
	if f := histFailed(d); f[histHomeKnown] {
		t.Fatalf("the minute Core stopped in was judged: %v", f)
	}
	// The same minute with Core's next poll answered is judged.
	d.samples[179].Stopping = false
	if f := histFailed(d); !f[histHomeKnown] {
		t.Fatalf("a minute Core ran through was not judged: %v", f)
	}
}

// loadRun marks the house's second whose status Core's next poll did not
// follow.
func TestLoadRunMarksTheSecondBeforeAFailedPoll(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "house"), 0o755); err != nil {
		t.Fatal(err)
	}
	ok := `{"t":%g,"status":{"drivers":{"meter":{"status":"ok"}}}}` + "\n"
	ftw := fmt.Sprintf(ok, 0.8) + fmt.Sprintf(ok, 1.8) + fmt.Sprintf(ok, 2.8) + `{"t":3.8,"status_err":"refused"}` + "\n" + `{"t":4.8,"status_err":"refused"}` + "\n"
	var plant string
	for _, at := range []float64{1.5, 2.5, 3.5, 4.5} {
		plant += fmt.Sprintf(`{"t":%g,"phase_w":[0,0,0],"meter_w":0,"fuse":{"damage":[0,0,0],"blown":[false,false,false]},"devices":{}}`, at) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "ftw.jsonl"), []byte(ftw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "house", "plant.jsonl"), []byte(plant), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := loadRun(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range d.samples {
		got = append(got, fmt.Sprintf("%v/%v", s.Status != nil, s.Stopping))
	}
	if want := "[true/false true/false true/true false/false]"; fmt.Sprint(got) != want {
		t.Fatalf("status/stopping by second: %v, want %s", got, want)
	}
}

// Core stops for 30 s in a 5 kW house. The battery takes over 20 s into
// the stop and runs on its own until 5 s after Core is back. Core books
// the stop with the battery it reads after it, 5 kW, and that change
// through the meter: the day counts 20 s more discharge and less import
// than the house. That is the convention's estimate, not energy counted
// twice.
func TestHistoryVerdictBooksAStopWithTheBatteryAfterIt(t *testing.T) {
	sec := func(i int, s *sample) {
		s.MeterW = 5000
		if i >= 320 && i < 335 {
			s.MeterW, s.Bat.BatteryW = 0, -5000
		}
		if i >= 300 && i < 330 {
			s.Status = nil
		}
	}
	after := map[string]float64{"bat_discharged_wh": 5000 * 20 / 3600.0, "import_wh": -5000 * 20 / 3600.0}
	if f := histFailed(histHouse(t, sec, nil, after)); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
}

// s2-16 on 20 and 21 Dec: the car steps to 11 kW 2 s before a minute's
// end, and Core reads the charger's first meter value 9 s later (OCPP
// every 10 s). The lag books 7 s of the car as Home use in the next
// minute, which the minute's tolerance allows; the run's Home use total
// must leave that minute out as it does the step's own.
func TestHistoryVerdictLeavesAStepsLagOutOfTheTotal(t *testing.T) {
	const carW, stepAt, lagS = 11000.0, 178, 9
	d := histHouse(t, func(i int, s *sample) {
		s.MeterW = 1000
		if i >= stepAt {
			s.CarW = []float64{carW}
			s.MeterW += carW
		}
	}, func(k int, r map[string]any) {
		// Home use as Core books it: the house, plus the car until Core
		// reads it.
		switch {
		case k == 2:
			r["load_w"] = 1000 + carW*float64(60-stepAt%60)/60
		case k == 3:
			r["load_w"] = 1000 + carW*float64(lagS-(60-stepAt%60))/60
		case k > 3:
			r["load_w"] = 1000.0
		}
	}, map[string]float64{"load_wh": -carW*float64(630-stepAt)/3600 + carW*lagS/3600})
	if f := histFailed(d); len(f) != 0 {
		t.Fatalf("failed: %v", f)
	}
}
