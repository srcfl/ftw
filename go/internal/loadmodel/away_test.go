package loadmodel

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

func TestAwayEndsByItselfAtTheReturn(t *testing.T) {
	left := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	back := left.AddDate(0, 0, 4)
	now := left
	s := NewService(nil, telemetry.NewStore(), "site", 4000, 0)
	s.Clock = func() time.Time { return now }
	at := func(want Profile) {
		t.Helper()
		if got := s.Profile(); got != want {
			t.Fatalf("at %s the profile is %s, want %s", now, got, want)
		}
	}
	at(ProfileHome)
	if err := s.SetProfileUntil(ProfileAway, back); err != nil {
		t.Fatal(err)
	}
	at(ProfileAway)
	// A plan made now crosses the return, and the hours before it were home.
	for _, c := range []struct {
		at   time.Time
		away bool
	}{{left.Add(-time.Minute), false}, {left, true}, {back.Add(-time.Minute), true}, {back, false}} {
		if got := s.Away().At(c.at); got != c.away {
			t.Fatalf("away at %s = %v", c.at, got)
		}
		home := s.Snapshot().Profiles[ProfileHome]
		if got := s.Predict(c.at) < home.Predict(c.at, HeatingReferenceC); got != c.away {
			t.Fatalf("at %s the forecast is lower than home: %v, want %v", c.at, got, c.away)
		}
	}
	// Moving the return keeps the departure.
	now = left.AddDate(0, 0, 1)
	back = back.AddDate(0, 0, 1)
	if err := s.SetProfileUntil(ProfileAway, back); err != nil {
		t.Fatal(err)
	}
	if !s.Away().At(left) || !s.Away().At(back.Add(-time.Minute)) {
		t.Fatal("a later return lost part of the time away")
	}
	now = back
	at(ProfileHome)

	// Home early, and away again with no end.
	if err := s.SetProfile(ProfileAway); err != nil {
		t.Fatal(err)
	}
	now = now.AddDate(0, 3, 0)
	at(ProfileAway)
	if err := s.SetProfile(ProfileHome); err != nil {
		t.Fatal(err)
	}
	at(ProfileHome)
	if !s.Away().At(now.Add(-time.Minute)) {
		t.Fatal("coming home rewrote the hours the house was empty")
	}
}

func TestAwaySurvivesRestartsAndOlderReleases(t *testing.T) {
	left := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	period := func(until time.Time) string {
		js, _ := json.Marshal(Away{FromMS: left.UnixMilli(), UntilMS: until.UnixMilli()})
		return string(js)
	}
	for _, c := range []struct {
		name, profile, away string
		want                bool
	}{
		{"a new box", "", "", false},
		{"still away", "away", period(left.AddDate(0, 0, 9)), true},
		{"the return passed while the box was off", "away", period(left.AddDate(0, 0, 1)), false},
		{"away set by an older release", "away", "", true},
		{"home set by an older release", "home", period(left.AddDate(0, 0, 9)), false},
		{"a damaged period", "away", "{", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := openTestDB(t)
			for key, v := range map[string]string{profileStateKey: c.profile, awayStateKey: c.away} {
				if v != "" {
					if err := st.SaveConfig(key, v); err != nil {
						t.Fatal(err)
					}
				}
			}
			s := &Service{Store: st, Clock: func() time.Time { return left.AddDate(0, 0, 2) }}
			s.restoreAway()
			if got := s.Away().At(s.Clock()); got != c.want {
				t.Fatalf("away = %v, want %v", got, c.want)
			}
		})
	}

	st := openTestDB(t)
	s := NewService(st, telemetry.NewStore(), "site", 4000, 0)
	until := time.Now().Add(48 * time.Hour)
	if err := s.SetProfileUntil(ProfileAway, until); err != nil {
		t.Fatal(err)
	}
	again := NewService(st, telemetry.NewStore(), "site", 4000, 0)
	if again.Snapshot().Away != s.Snapshot().Away || !again.Away().At(until.Add(-time.Minute)) || again.Away().At(until) {
		t.Fatalf("restart changed the time away: %+v, want %+v", again.Snapshot().Away, s.Snapshot().Away)
	}
	if v, _ := st.LoadConfig(profileStateKey); v != "away" {
		t.Fatalf("an older release would read %q", v)
	}
}

func TestReturnInsideAnIntervalTrainsNeitherProfile(t *testing.T) {
	st := householdStore(t)
	s := NewService(st, telemetry.NewStore(), "site", 4000, 0)
	base, q := trainingBase(), TrainingInterval
	s.Clock = func() time.Time { return base.Add(-time.Minute) }
	if err := s.SetProfileUntil(ProfileAway, base.Add(q+5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	s.sampleAt(base.Add(-time.Millisecond))
	recordHousehold(t, st, base, base.Add(3*q), func(at time.Time) state.HistorySources {
		if at.Before(base.Add(q + 5*time.Minute)) {
			return state.HistorySources{GridW: 200}
		}
		return state.HistorySources{GridW: 1500}
	})
	s.sampleAt(base.Add(3*q + time.Minute))
	snap := s.Snapshot()
	home, away := snap.Profiles[ProfileHome], snap.Profiles[ProfileAway]
	if home.Samples != 1 || away.Samples != 1 {
		t.Fatalf("samples home=%d away=%d, want one whole quarter each", home.Samples, away.Samples)
	}
	if h, a := home.Bucket[home.hourOfWeek(base)].Mean, away.Bucket[away.hourOfWeek(base)].Mean; math.Abs(h-1500) > 1 || math.Abs(a-200) > 1 {
		t.Fatalf("home learned %v W and away %v W", h, a)
	}
}

// The research export writes a snapshot. When a house stands empty stays on
// the box.
func TestSnapshotNeverSaysWhenTheHouseIsEmpty(t *testing.T) {
	s := NewService(nil, telemetry.NewStore(), "site", 4000, 0)
	if err := s.SetProfileUntil(ProfileAway, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	js, err := json.Marshal(s.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(js), "from_ms") || strings.Contains(string(js), "until_ms") {
		t.Fatal("the exported snapshot names the time away")
	}
}

// Training saves every quarter-hour. A save that began before the owner chose
// must not put the old profile back on disk.
func TestSavingDuringAChoiceKeepsTheChoice(t *testing.T) {
	st := openTestDB(t)
	s := NewService(st, telemetry.NewStore(), "site", 4000, 0)
	done := make(chan error, 1)
	go func() {
		var err error
		for i := 0; i < 40 && err == nil; i++ {
			err = s.persist()
		}
		done <- err
	}()
	want := ProfileHome
	for i := 0; i < 20; i++ {
		want = map[Profile]Profile{ProfileHome: ProfileAway, ProfileAway: ProfileHome}[want]
		if err := s.SetProfile(want); err != nil {
			t.Fatal(err)
		}
		if v, _ := st.LoadConfig(profileStateKey); v != string(want) {
			t.Fatalf("stored %q right after the owner chose %q", v, want)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if again := NewService(st, telemetry.NewStore(), "site", 4000, 0); again.Profile() != want {
		t.Fatalf("after a restart the profile is %s, want %s", again.Profile(), want)
	}
}
