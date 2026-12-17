package gridstate

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/telemetry"
)

var t0 = time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)

func on(drivers ...string) []Report {
	var out []Report
	for _, d := range drivers {
		out = append(out, Report{Driver: d, State: OnGrid})
	}
	return out
}

func TestUnknownUntilAnInverterReports(t *testing.T) {
	tr := New()
	if st, changed := tr.Observe(t0, nil); st.State != Unknown || changed {
		t.Fatalf("%+v changed=%v", st, changed)
	}
	if st, changed := tr.Observe(t0.Add(5*time.Second), on("fox")); st.State != OnGrid || !changed {
		t.Fatalf("%+v changed=%v", st, changed)
	}
}

// An islanded inverter must say so for OffGridAfter: a relay trip of 9-20 s
// or one spurious reading is not an outage. The outage is dated from the
// first report.
func TestOffGridAfterTheDebounce(t *testing.T) {
	tr := New()
	tr.Observe(t0, on("fox"))
	off := []Report{{Driver: "fox", State: OffGrid}}
	if st, _ := tr.Observe(t0.Add(5*time.Second), off); st.State != OnGrid {
		t.Fatalf("off at once: %+v", st)
	}
	if st, _ := tr.Observe(t0.Add(25*time.Second), on("fox")); st.State != OnGrid {
		t.Fatalf("a 20 s trip: %+v", st)
	}
	tr.Observe(t0.Add(30*time.Second), off)
	if st, _ := tr.Observe(t0.Add(55*time.Second), off); st.State != OnGrid {
		t.Fatalf("off before 30 s: %+v", st)
	}
	st, changed := tr.Observe(t0.Add(60*time.Second), off)
	if st.State != OffGrid || !changed || st.SinceMs != t0.Add(30*time.Second).UnixMilli() {
		t.Fatalf("%+v changed=%v", st, changed)
	}
}

// The grid is back once every inverter has said so for OnGridAfter; a grid
// that drops again in that minute keeps the site off grid.
func TestOnGridAfterAStableMinute(t *testing.T) {
	tr := New()
	tr.Observe(t0, nil)
	off := []Report{{Driver: "fox", State: OffGrid}}
	tr.Observe(t0, off)
	tr.Observe(t0.Add(OffGridAfter), off)
	if st := tr.Status(); st.State != OffGrid {
		t.Fatalf("%+v", st)
	}
	tr.Observe(t0.Add(time.Minute), on("fox"))
	tr.Observe(t0.Add(time.Minute+30*time.Second), off)
	if st, _ := tr.Observe(t0.Add(2*time.Minute), on("fox")); st.State != OffGrid {
		t.Fatalf("back after a grid that dropped again: %+v", st)
	}
	st, changed := tr.Observe(t0.Add(3*time.Minute), on("fox"))
	if st.State != OnGrid || !changed || st.SinceMs != t0.Add(2*time.Minute).UnixMilli() {
		t.Fatalf("%+v changed=%v", st, changed)
	}
}

// One islanded inverter is enough: the house it feeds is off grid.
func TestOneIslandedInverterIsOffGrid(t *testing.T) {
	tr := New()
	both := []Report{{Driver: "a", State: OnGrid}, {Driver: "b", State: OffGrid}}
	tr.Observe(t0, both)
	if st, _ := tr.Observe(t0.Add(OffGridAfter), both); st.State != OffGrid {
		t.Fatalf("%+v", st)
	}
}

func TestNoFreshReportIsUnknown(t *testing.T) {
	tr := New()
	tr.Observe(t0, on("fox"))
	if st, changed := tr.Observe(t0.Add(time.Second), nil); st.State != Unknown || !changed {
		t.Fatalf("%+v changed=%v", st, changed)
	}
}

// Reports read the inverter stream of a live driver, a device fault
// included, and nothing stale, offline or invalid.
func TestReportsFromTheInverterStream(t *testing.T) {
	s := telemetry.NewStore()
	put := func(name, raw string) {
		r, err := telemetry.ParseInverterReading([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		s.UpdateInverter(name, r, 1)
		s.RecordDriverSuccess(name)
	}
	put("fox", `{"grid_state":"off_grid"}`)
	put("konja", `{"W":-3000,"grid_state":"on_grid"}`)
	put("odd", `{"grid_state":"islanded"}`)
	put("plain", `{"W":1000}`)
	s.SetDriverDeviceFault("fox", true, "inverter fault codes 2432/0/0")
	got := Reports(s, []string{"fox", "konja", "odd", "plain", "missing"}, time.Now())
	want := []Report{{Driver: "fox", State: OffGrid}, {Driver: "konja", State: OnGrid}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("reports %+v, want %+v", got, want)
	}
	if got := Reports(s, []string{"fox"}, time.Now().Add(FreshFor+time.Second)); len(got) != 0 {
		t.Fatalf("a stale report counted: %+v", got)
	}
	s.DriverHealthMut("konja").SetOffline()
	if got := Reports(s, []string{"konja"}, time.Now()); len(got) != 0 {
		t.Fatalf("an offline driver's report counted: %+v", got)
	}
}
