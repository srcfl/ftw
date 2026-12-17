package main

import (
	"context"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/forecasting"
	"github.com/srcfl/ftw/go/internal/state"
)

// thinIssues applies the archive worker's rule to issues in arrival order.
func thinIssues(issues []forecasting.Issue) []forecasting.Issue {
	var kept []forecasting.Issue
	for i, issue := range issues {
		if i+1 == len(issues) || !forecastIssueSupersedes(issue, issues[i+1]) {
			kept = append(kept, issue)
		}
	}
	return kept
}

// trackedIssues issues forecasts the way a cloudy day replans: every 20 s to
// 3 min, sometimes exactly on a quarter, with weather and series that change.
func trackedIssues(t *testing.T, start time.Time, hours int, seed int64, shift time.Duration) []forecasting.Issue {
	t.Helper()
	r := rand.New(rand.NewSource(seed))
	var out []forecasting.Issue
	origin := start
	missing := map[int]bool{}
	for origin.Before(start.Add(time.Duration(hours) * time.Hour)) {
		f := trackerFixture(origin)
		if r.Intn(20) == 0 {
			// A new weather fetch leaves other hours without PV.
			missing = map[int]bool{r.Intn(30): true, r.Intn(30): true}
		}
		var weather []state.ForecastPoint
		for h := -1; h < 30; h++ {
			if missing[int(origin.Truncate(time.Hour).Add(time.Duration(h)*time.Hour).Unix()/3600%30)] {
				continue // a missing hour leaves its PV unknown
			}
			weather = append(weather, trackerWeather(origin.Truncate(time.Hour).Add(time.Duration(h)*time.Hour), origin)...)
		}
		in := f.Snapshot(origin, weather)
		slots := trackerSlots(origin.Add(-shift).Truncate(15*time.Minute).Add(shift), 96)
		for i := range slots {
			slots[i].LoadW = 500 + float64(r.Intn(3000))
			slots[i].PVW = -float64(r.Intn(4000))
		}
		issued := origin.Add(time.Duration(r.Intn(20)) * time.Second)
		in.Record(slots, slots, nil, "decision", issued.UnixMilli())
		issue := (<-f.queue).issue
		if r.Intn(30) == 0 {
			issue.Series = issue.Series[:len(issue.Series)-1] // a series missing this time
		}
		out = append(out, issue)
		step := time.Duration(20+r.Intn(160)) * time.Second
		next := origin.Add(step)
		if b := next.Truncate(15 * time.Minute); r.Intn(4) == 0 && b.After(origin) {
			next = b // exactly on a quarter boundary
		}
		origin = next
	}
	return out
}

func trackedObservations(start time.Time, hours int, shift time.Duration) []forecasting.Observation {
	var obs []forecasting.Observation
	for at := start.Truncate(15 * time.Minute).Add(shift - time.Hour); at.Before(start.Add(time.Duration(hours+30) * time.Hour)); at = at.Add(15 * time.Minute) {
		end := at.Add(15 * time.Minute).UnixMilli()
		obs = append(obs, forecasting.Observation{StartMS: at.UnixMilli(), EndMS: end, AvailableAtMS: end, PVW: 1500, LoadW: 1200,
			PVKnown: true, LoadKnown: true, Quality: "complete_balance_v1", ConfigVersion: trackerSite().Revision})
	}
	return obs
}

// Scoring, calibration and research read only the newest issue at or before a
// quarter. Dropping the issues in between must leave every error row and
// every research snapshot exactly as it was.
func TestForecastIssueThinningKeepsEveryScoreAndSnapshot(t *testing.T) {
	for _, shift := range []time.Duration{0, 7 * time.Minute} {
		t.Run(shift.String(), func(t *testing.T) { testForecastIssueThinning(t, shift) })
	}
}

// With shift, plan slots start off the quarter, so a lead bucket can end
// inside a quarter of origins.
func testForecastIssueThinning(t *testing.T, shift time.Duration) {
	start := time.Date(2026, 6, 5, 5, 3, 0, 0, time.UTC)
	const hours = 6
	for seed := int64(1); seed <= 3; seed++ {
		all := trackedIssues(t, start, hours, seed, shift)
		kept := thinIssues(all)
		if len(kept)*2 > len(all) {
			t.Fatalf("seed %d: kept %d of %d issues; expected far fewer", seed, len(kept), len(all))
		}
		obs := trackedObservations(start, hours, shift)
		asOf := start.Add(time.Duration(hours+31) * time.Hour).UnixMilli()
		t.Logf("seed %d: kept %d of %d issues", seed, len(kept), len(all))
		want := forecasting.Errors(all, obs, asOf)
		got := forecasting.Errors(kept, obs, asOf)
		if len(want) == 0 {
			t.Fatal("fixture scored nothing")
		}
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("seed %d: thinning changed scores: %d rows before, %d after", seed, len(want), len(got))
		}
		latest := func(issues []forecasting.Issue, at int64) string {
			id := ""
			for _, issue := range issues {
				if issue.IssuedAtMS <= at {
					id = issue.ID
				}
			}
			return id
		}
		for at := start.Truncate(15 * time.Minute); at.Before(start.Add(hours * time.Hour)); at = at.Add(15 * time.Minute) {
			if latest(all, at.UnixMilli()) != latest(kept, at.UnixMilli()) {
				t.Fatalf("seed %d: research snapshot at %s changed", seed, at)
			}
		}
	}
}

func TestForecastIssueSupersedesKeepsWhatScoringNeeds(t *testing.T) {
	at := time.Date(2026, 6, 5, 10, 1, 0, 0, time.UTC)
	issue := func(origin time.Time, issued time.Duration) forecasting.Issue {
		f := trackerFixture(origin)
		in := f.Snapshot(origin, trackerWeather(origin.Truncate(time.Hour), origin))
		slots := trackerSlots(origin.Truncate(15*time.Minute), 8)
		in.Record(slots, slots, nil, "d", origin.Add(issued).UnixMilli())
		return (<-f.queue).issue
	}
	held := issue(at, 0)
	if !forecastIssueSupersedes(held, issue(at.Add(5*time.Minute), 0)) {
		t.Fatal("a newer issue in the same quarter did not replace the held one")
	}
	if forecastIssueSupersedes(held, issue(at.Add(15*time.Minute), 0)) {
		t.Fatal("the last issue before a quarter boundary was dropped")
	}
	if !forecastIssueSupersedes(held, issue(at.Add(13*time.Minute), 60*time.Second)) {
		t.Fatal("an issue out exactly at the boundary belongs to the quarter it ends")
	}
	if forecastIssueSupersedes(held, issue(at.Add(13*time.Minute), 61*time.Second)) {
		t.Fatal("the last issue out before a quarter boundary was dropped")
	}
	other := issue(at.Add(time.Minute), 0)
	other.ConfigVersion = "site-v2"
	if forecastIssueSupersedes(held, other) {
		t.Fatal("a config change dropped the old config's issue")
	}
	fewer := issue(at.Add(time.Minute), 0)
	fewer.Series = fewer.Series[:1]
	if forecastIssueSupersedes(held, fewer) {
		t.Fatal("an issue without a series replaced one that had it")
	}
	unknown := issue(at.Add(time.Minute), 0)
	for i := range unknown.Series[0].Points {
		unknown.Series[0].Points[i].PVKnown = false
	}
	if forecastIssueSupersedes(held, unknown) {
		t.Fatal("an issue with unknown PV replaced one that could be scored")
	}
}

// The worker stores the last issue of each quarter, and the held one once
// its quarter has ended, without waiting for another replan.
func TestForecastArchiveStoresLastIssuePerQuarter(t *testing.T) {
	st, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.InitForecastArchive(ctx); err != nil {
		t.Fatal(err)
	}
	q := time.Now().UTC().Truncate(15 * time.Minute).Add(-30 * time.Minute)
	f := trackerFixture(q)
	clock := make(chan time.Time, 1)
	clock <- q
	f.clock = func() time.Time { now := <-clock; clock <- now; return now }
	f.issueHoldCheck = 10 * time.Millisecond
	f.store = st
	workerCtx, stop := context.WithCancel(ctx)
	f.cancel = stop
	f.wg.Add(1)
	go func() { defer f.wg.Done(); f.run(workerCtx) }()
	defer f.Stop()
	for i, at := range []time.Time{q.Add(time.Minute), q.Add(6 * time.Minute), q.Add(14 * time.Minute), q.Add(16 * time.Minute)} {
		<-clock
		clock <- at
		in := f.Snapshot(at, trackerWeather(at.Truncate(time.Hour), at))
		slots := trackerSlots(at.Truncate(15*time.Minute).Add(15*time.Minute), 4)
		in.Record(slots, slots, nil, fmt.Sprintf("d%d", i), at.UnixMilli())
		for len(f.queue) != 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	stored := func() []string {
		issues, err := st.LoadForecastIssues(ctx, q.Add(-time.Hour).UnixMilli(), q.Add(time.Hour).UnixMilli(), 10)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, issue := range issues {
			out = append(out, issue.DecisionID)
		}
		sort.Strings(out)
		return out
	}
	wait := func(want []string) {
		sort.Strings(want)
		deadline := time.Now().Add(5 * time.Second)
		for {
			got := stored()
			if reflect.DeepEqual(got, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("stored %v, want %v", got, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait([]string{"d2"})
	<-clock
	clock <- q.Add(30 * time.Minute) // the second quarter has ended
	wait([]string{"d2", "d3"})
}
