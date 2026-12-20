package consumers

import (
	"errors"
	"math"
	"strconv"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC)

func ms(d time.Duration) int64 { return t0.Add(d).UnixMilli() }
func ptr(v float64) *float64   { return &v }

func TestAnnounceRunningUntil(t *testing.T) {
	s := NewStore()
	var reasons []string
	s.SetOnChange(func(r string) { reasons = append(reasons, r) })
	r, err := s.Announce("heat pump", Announcement{Kind: "heat_pump", Running: true, PowerW: ptr(2800), UntilMs: ms(time.Hour)}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Windows) != 1 || r.Windows[0] != (Window{StartMs: ms(0), EndMs: ms(time.Hour), W: 2800}) {
		t.Fatalf("windows = %+v", r.Windows)
	}
	if r.ExpiresMs != ms(time.Hour) || r.Source != SourceAnnounced || r.Kind != KindHeatPump {
		t.Fatalf("report = %+v", r)
	}
	if len(reasons) != 1 || reasons[0] != "consumer_announced" {
		t.Fatalf("reasons = %v", reasons)
	}
	if got := s.Reports(t0.Add(30 * time.Minute)); len(got) != 1 {
		t.Fatalf("reports before expiry = %d", len(got))
	}
	if got := s.Reports(t0.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("an expired report stays: %+v", got)
	}
}

func TestAnnounceRejects(t *testing.T) {
	cases := map[string]Announcement{
		"kind":            {Kind: "jacuzzi"},
		"power":           {Running: true, PowerW: ptr(-1), UntilMs: ms(time.Hour)},
		"huge power":      {Running: true, PowerW: ptr(MaxW + 1), UntilMs: ms(time.Hour)},
		"NaN power":       {Running: true, PowerW: ptr(math.NaN()), UntilMs: ms(time.Hour)},
		"running no end":  {Running: true, PowerW: ptr(1000)},
		"until past 24 h": {Running: true, PowerW: ptr(1000), UntilMs: ms(25 * time.Hour)},
		"window over":     {Windows: []Window{{StartMs: ms(-2 * time.Hour), EndMs: ms(-time.Hour), W: 1}}},
		"window reversed": {Windows: []Window{{StartMs: ms(2 * time.Hour), EndMs: ms(time.Hour), W: 1}}},
		"window too far":  {Windows: []Window{{StartMs: ms(23 * time.Hour), EndMs: ms(25 * time.Hour), W: 1}}},
		"expires past":    {ExpiresMs: ms(-time.Minute)},
	}
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NewStore().Announce("x", a, t0); !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
	for _, name := range []string{"", "a/b", "tab\there", string(make([]byte, MaxNameLen+1))} {
		if _, err := NewStore().Announce(name, Announcement{}, t0); !errors.Is(err, ErrInvalid) {
			t.Fatalf("name %q: err = %v", name, err)
		}
	}
}

func TestAnnounceNotRunningIgnoresUntil(t *testing.T) {
	r, err := NewStore().Announce("nibe", Announcement{Kind: "heat_pump", PowerW: ptr(0), UntilMs: ms(30 * time.Minute)}, t0)
	if err != nil || r.Running || len(r.Windows) != 0 {
		t.Fatalf("report = %+v, err = %v", r, err)
	}
}

func TestAnnounceLimitAndClear(t *testing.T) {
	s := NewStore()
	for i := 0; i < MaxAnnounced; i++ {
		if _, err := s.Announce(string(rune('a'+i)), Announcement{}, t0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Announce("one too many", Announcement{}, t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.Announce("a", Announcement{Kind: "sauna"}, t0); err != nil {
		t.Fatalf("replacing a held name: %v", err)
	}
	if !s.Clear("a") || s.Clear("a") {
		t.Fatal("Clear reports the wrong hold")
	}
}

func TestConfiguredKindWins(t *testing.T) {
	s := NewStore()
	s.SetKinds(map[string]Kind{"bastu": KindSauna})
	r, err := s.Announce("bastu", Announcement{Kind: "other"}, t0)
	if err != nil || r.Kind != KindSauna {
		t.Fatalf("kind = %q, err = %v", r.Kind, err)
	}
}

func TestApply(t *testing.T) {
	slotStart, slotEnd := ms(time.Hour), ms(time.Hour+15*time.Minute)
	sauna := Report{Name: "bastu", Kind: KindSauna, Windows: []Window{{StartMs: ms(0), EndMs: ms(time.Hour + 7*time.Minute + 30*time.Second), W: 6000}}}
	pump := Report{Name: "pump", Kind: KindHeatPump, Windows: []Window{{StartMs: ms(0), EndMs: ms(2 * time.Hour), W: 2500}}}

	// Half the slot at 6 kW adds 3 kW.
	got := Apply(800, slotStart, slotEnd, []Report{sauna})
	if got.LoadW != 3800 || got.ExtraW != 3000 || got.ByName["bastu"] != 3000 {
		t.Fatalf("sauna = %+v", got)
	}
	// The heat pump is in the forecast already: it raises 800 W to 2.5 kW,
	// and raises nothing when the forecast holds more.
	if got := Apply(800, slotStart, slotEnd, []Report{pump}); got.LoadW != 2500 || got.ExtraW != 1700 {
		t.Fatalf("pump = %+v", got)
	}
	if got := Apply(3000, slotStart, slotEnd, []Report{pump}); got.LoadW != 3000 || got.ExtraW != 0 {
		t.Fatalf("pump under forecast = %+v", got)
	}
	// Both: the sauna adds on top of the raised floor.
	if got := Apply(800, slotStart, slotEnd, []Report{sauna, pump}); got.LoadW != 5500 {
		t.Fatalf("both = %+v", got)
	}
	// One consumer, two sources: the larger counts, once.
	announced := sauna
	announced.Source = SourceAnnounced
	announced.Windows = []Window{{StartMs: ms(0), EndMs: ms(3 * time.Hour), W: 5000}}
	if got := Apply(800, slotStart, slotEnd, []Report{sauna, announced}); got.LoadW != 5800 {
		t.Fatalf("two sources = %+v", got)
	}
	// Outside every window nothing changes.
	if got := Apply(800, ms(3*time.Hour), ms(3*time.Hour+15*time.Minute), []Report{sauna, pump}); got.LoadW != 800 || got.ByName != nil {
		t.Fatalf("outside = %+v", got)
	}
}

func TestAnnounceJSON(t *testing.T) {
	s := NewStore()
	if err := s.AnnounceJSON("bastu", []byte(`{"kind":"sauna","windows":[{"start_ms":`+
		itoa(ms(time.Hour))+`,"end_ms":`+itoa(ms(2*time.Hour))+`,"w":6000}]}`), t0); err != nil {
		t.Fatal(err)
	}
	if got := s.Reports(t0); len(got) != 1 || got[0].Kind != KindSauna {
		t.Fatalf("reports = %+v", got)
	}
	if err := s.AnnounceJSON("bastu", []byte("{"), t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("broken JSON: %v", err)
	}
	if err := s.AnnounceJSON("bastu", nil, t0); err != nil || len(s.Reports(t0)) != 0 {
		t.Fatalf("an empty payload did not clear: %v", err)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
