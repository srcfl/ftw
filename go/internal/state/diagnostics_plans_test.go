package state

import (
	"context"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// planJSON is a snapshot as a large home's planner makes it.
func planJSON(r *rand.Rand, solveMS float64) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"zone":"SE3","solver":{"engine":"energyplan","status":"optimal","solve_ms":%g},"slots":[`, solveMS)
	for i := range 192 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"idx":%d,"slot_start_ms":%d,"slot_len_min":15,"price_ore":%.2f,"spot_ore":%.2f,"confidence":1,"pv_w":%.1f,"load_w":%.1f,"battery_w":%.1f,"grid_w":%.1f,"soc_pct":%.2f,"cost_ore":%.3f,"reason":"charges from solar for the evening peak","loadpoints":{"garage":{"power_w":%d,"soc_pct":%.1f}}}`,
			i, 1_800_000_000_000+i*900_000, 80+r.Float64()*90, 20+r.Float64()*90, r.Float64()*6000, r.Float64()*3000, r.Float64()*5000-2500, r.Float64()*8000-4000, r.Float64()*100, r.Float64()*200, 1380*r.Intn(8), r.Float64()*100)
	}
	b.WriteString(`]}`)
	return b.String()
}

// Core keeps some 150 plans a day from a busy home. As text they took 60 to
// 170 kB each in state.db, and as much in its WAL before that.
func TestADayOfPlansTakesLittleRoom(t *testing.T) {
	st := openTestStore(t)
	size := func() (bytes int) {
		t.Helper()
		if err := st.db.QueryRow(`SELECT page_count*page_size FROM pragma_page_count, pragma_page_size`).Scan(&bytes); err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	r := rand.New(rand.NewSource(1))
	before, text := size(), 0
	for i := range 150 {
		js := planJSON(r, float64(i))
		text += len(js)
		if err := st.SaveDiagnostic(int64(i+1)*576_000, "scheduled", "SE3", 1, 192, js); err != nil {
			t.Fatal(err)
		}
	}
	grown := size() - before
	t.Logf("%.1f MB of plans take %.1f MB in state.db", float64(text)/1e6, float64(grown)/1e6)
	if grown > text/3 {
		t.Errorf("a day of plans, %d bytes, takes %d bytes in state.db", text, grown)
	}
}

// Plans that v0.199 and before stored, with the whole snapshot as text and no
// json_gz, stay in reach beside the new ones until they are a week old. A
// step back to such a release finds the solver part of the new ones in json.
func TestPlansOfTheReleaseBeforeStayInReach(t *testing.T) {
	st := openLifetimeStore(t, filepath.Join(t.TempDir(), "state.db"))
	defer st.Close()
	now := time.Now().UnixMilli()
	hour := time.Hour.Milliseconds()
	old := func(ts int64, js string) {
		t.Helper()
		if _, err := st.db.Exec(`INSERT INTO planner_diagnostics
			(ts_ms, reason, zone, total_cost_ore, horizon_slots, json) VALUES (?,'scheduled','SE3',10,96,?)`, ts, js); err != nil {
			t.Fatal(err)
		}
	}
	old(now-200*hour, `{"v":"too old"}`)
	old(now-5*hour, `{"v":"old 5","solver":{"engine":"energyplan","solve_ms":900}}`)
	old(now-2*hour, `{"v":"old 2","solver":{"engine":"energyplan","solve_ms":70,"fallback":true}}`)
	for ago, js := range map[int64]string{
		3: `{"v":"new 3","solver":{"engine":"energyplan","solve_ms":5000}}`, // before a return to the older release
		1: `{"v":"new 1"}`,
	} {
		if err := st.SaveDiagnostic(now-ago*hour, "manual", "SE3", 20, 192, js); err != nil {
			t.Fatal(err)
		}
	}
	var plain string
	if err := st.db.QueryRow(`SELECT json FROM planner_diagnostics WHERE ts_ms = ?`, now-3*hour).Scan(&plain); err != nil ||
		plain != `{"solver":{"engine":"energyplan","solve_ms":5000}}` {
		t.Errorf("json of a new plan, as v0.199 reads it: %q, %v", plain, err)
	}
	// Retention counts the hours the box recorded, so the box ran the whole time.
	recordHours(t, st, time.UnixMilli(now).Truncate(time.Hour).Add(-9*24*time.Hour), time.UnixMilli(now))
	if err := st.MaintainPlainHistory(context.Background(), time.UnixMilli(now)); err != nil {
		t.Fatal(err)
	}

	var seen []string
	list, err := st.LoadDiagnosticsInRange(0, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list {
		row, err := st.LoadDiagnosticAt(d.TsMs + 1)
		if err != nil || row == nil || row.DiagnosticSummary != d {
			t.Fatalf("%+v: %+v, %v", d, row, err)
		}
		seen = append(seen, row.JSON)
	}
	if got, want := strings.Join(seen, "\n"), `{"v":"new 1"}
{"v":"old 2","solver":{"engine":"energyplan","solve_ms":70,"fallback":true}}
{"v":"new 3","solver":{"engine":"energyplan","solve_ms":5000}}
{"v":"old 5","solver":{"engine":"energyplan","solve_ms":900}}`; got != want {
		t.Errorf("plans, newest first:\n%s\nwant\n%s", got, want)
	}
	if list, err := st.LoadDiagnosticsInRange(0, now, 2); err != nil || len(list) != 2 || list[1].TsMs != now-2*hour {
		t.Errorf("the newest two: %+v, %v", list, err)
	}
	if plans, slowest, fallbacks, err := st.PlannerDay(now - 24*hour); err != nil || plans != 4 || slowest != 5000 || fallbacks != 1 {
		t.Errorf("%d plans, slowest %v, %d fallbacks, %v", plans, slowest, fallbacks, err)
	}
	replans, err := st.PlannerReplans(context.Background(), 0, now, 3)
	if err != nil || len(replans) != 3 || replans[0].Engine != "energyplan" || !replans[1].Fallback || replans[2].Reason != "manual" {
		t.Errorf("replans, oldest first: %+v, %v", replans, err)
	}
}
