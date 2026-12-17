package api

import (
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/gridstate"
)

// The journal keeps the site's grid state, an outage as a warning so its
// span starts at once (#2125).
func TestJournalKeepsTheGridState(t *testing.T) {
	tr := gridstate.New()
	srv := New(&Deps{GridState: tr})
	verdict := func() (string, string) {
		for _, v := range srv.JournalVerdicts(time.Now()) {
			if v.Subject == "site:grid" {
				return v.Status, v.Severity
			}
		}
		t.Fatal("no site:grid verdict")
		return "", ""
	}
	if status, severity := verdict(); status != "unknown" || severity != "info" {
		t.Fatalf("%s %s", status, severity)
	}
	t0 := time.Now()
	off := []gridstate.Report{{Driver: "fox", State: gridstate.OffGrid}}
	tr.Observe(t0, off)
	tr.Observe(t0.Add(gridstate.OffGridAfter), off)
	if status, severity := verdict(); status != "off_grid" || severity != "warning" {
		t.Fatalf("%s %s", status, severity)
	}
}

func TestANilGridTrackerIsUnknown(t *testing.T) {
	var tr *gridstate.Tracker
	if st := tr.Status(); st.State != gridstate.Unknown {
		t.Fatalf("%+v", st)
	}
}
