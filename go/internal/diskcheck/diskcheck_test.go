package diskcheck

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
)

func TestCheckerReportsNewDamageOnce(t *testing.T) {
	found := []state.DatabaseCheck{{Name: "state.db"}, {Name: "history.db"}}
	var told []Report
	c := &Checker{
		Databases: func(context.Context) []state.DatabaseCheck { return found },
		OnDamage:  func(r Report) { told = append(told, r) },
	}
	if got := c.Report(); got.Status != StatusPending {
		t.Fatalf("before the first check: %+v", got)
	}
	c.checks = []func(context.Context) result{c.checkDatabases}
	ctx := context.Background()
	c.Check(ctx)
	if got := c.Report(); got.Status != StatusOK || got.CheckedAtMs == 0 || len(told) != 0 {
		t.Fatalf("sound: %+v, told %d", got, len(told))
	}

	found[1].Damage = "Tree 5 page 12: btreeInitPage() returns error code 11"
	c.Check(ctx)
	c.Check(ctx) // the next night says the same
	got := c.Report()
	if got.Status != StatusDamaged || len(got.Problems) != 1 || len(told) != 1 {
		t.Fatalf("damaged: %+v, told %d times", got, len(told))
	}
	if !strings.Contains(got.Summary, "history.db") || !strings.Contains(got.Summary, "Copy a full backup to another disk") {
		t.Fatalf("summary %q", got.Summary)
	}

	found[0].Damage = "database disk image is malformed"
	c.Check(ctx)
	if len(told) != 2 {
		t.Fatalf("a second damaged database was told %d times", len(told))
	}

	found[0].Damage, found[1].Damage = "", ""
	c.Check(ctx)
	if got := c.Report(); got.Status != StatusOK || got.Summary != "" {
		t.Fatalf("repaired: %+v", got)
	}
}

func TestACheckThatCouldNotFinishIsNotDamage(t *testing.T) {
	c := &Checker{Databases: func(context.Context) []state.DatabaseCheck {
		return []state.DatabaseCheck{{Name: "history.db", Err: errors.New("database is locked")}}
	}}
	c.checks = []func(context.Context) result{c.checkDatabases}
	c.Check(context.Background())
	got := c.Report()
	if got.Status != StatusOK || len(got.NotChecked) != 1 || got.NotChecked[0] != "history.db: database is locked" {
		t.Fatalf("%+v", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := got.CheckedAtMs
	c.Check(ctx)
	if got := c.Report(); got.CheckedAtMs != before {
		t.Fatal("a stopped check replaced the last report")
	}
}

func TestUntilNight(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Skip(err)
	}
	for _, c := range []struct {
		now  string
		want time.Duration
	}{
		{"2026-12-14 02:30", time.Hour},
		{"2026-12-14 03:30", 24 * time.Hour},
		{"2026-12-14 13:30", 14 * time.Hour},
		{"2026-10-24 13:30", 15 * time.Hour}, // summer time ends that night
	} {
		now, err := time.ParseInLocation("2006-01-02 15:04", c.now, zone)
		if err != nil {
			t.Fatal(err)
		}
		if got := untilNight(now); got != c.want {
			t.Errorf("%s: %v, want %v", c.now, got, c.want)
		}
	}
}
