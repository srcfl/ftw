package appproto

import (
	"errors"
	"testing"
	"time"
	_ "time/tzdata" // the binary embeds it too, so the zone resolves as on a box

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/protocol"
)

const (
	quarterMs = int64(15 * 60_000)
	hourMs    = int64(60 * 60_000)
)

// stockholm is the zone newPriceRig's box names in hello_ok.
func stockholm(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// slotsBetween is a run of slots of one length from fromMs up to toMs, at one
// price.
func slotsBetween(fromMs, toMs, lenMs int64, spot, total float64) []PricePoint {
	var out []PricePoint
	for at := fromMs; at < toMs; at += lenMs {
		out = append(out, PricePoint{StartMs: at, LenMin: int(lenMs / 60_000), SpotMinor: spot, TotalMinor: total})
	}
	return out
}

func askSummary(t *testing.T, h *Handler, rec *recorder, id uint32, q PriceSummaryGet) PriceSummary {
	t.Helper()
	rec.reset()
	deliver(t, h, MsgPriceSummaryGet, ptrU32(id), q)
	f := rec.only(t, MsgPriceSummary)
	if f.env.ID == nil || *f.env.ID != id {
		t.Fatalf("price.summary did not echo the request id: %v", f.env.ID)
	}
	if f.lane != LaneBulk {
		t.Fatalf("price.summary went out on lane %d; an answer whose size varies belongs on bulk", f.lane)
	}
	return body[PriceSummary](t, f)
}

func refusal(t *testing.T, rec *recorder, id uint32) ErrorBody {
	t.Helper()
	e := rec.only(t, MsgError)
	if e.env.ID == nil || *e.env.ID != id {
		t.Fatalf("the error is not addressed to request %d", id)
	}
	if rec.has(MsgSessionTerminate) {
		t.Fatal("a refused summary ended the session")
	}
	return body[ErrorBody](t, e)
}

// A day is local midnight to local midnight, so the day the clocks go forward
// is 23 hours and the day they go back is 25. Rows cut every 24 hours would put
// an hour of one day's prices under the next, and call a whole day partial.
func TestPriceSummaryCutsDaysAtLocalMidnightAcrossDST(t *testing.T) {
	loc := stockholm(t)
	for _, tc := range []struct {
		name  string
		first time.Time
		hours []int64
	}{
		{"spring", time.Date(2026, 3, 28, 0, 0, 0, 0, loc), []int64{24, 23, 24}},
		{"autumn", time.Date(2026, 10, 24, 0, 0, 0, 0, loc), []int64{24, 25, 24}},
	} {
		from, to := tc.first.UnixMilli(), tc.first.AddDate(0, 0, 3).UnixMilli()
		h, rec, _ := newPriceRig(t, &fakePrices{zone: "SE3", currency: "SEK",
			points: slotsBetween(from, to, quarterMs, 42, 91)})

		s := askSummary(t, h, rec, 1, PriceSummaryGet{FromMs: from, ToMs: to, Per: protocol.PricePerDay})

		if s.TZ != "Europe/Stockholm" || s.Per != protocol.PricePerDay || s.Zone != "SE3" || s.Currency != "SEK" {
			t.Fatalf("%s: labels %q %q %q %q", tc.name, s.TZ, s.Per, s.Zone, s.Currency)
		}
		if len(s.Rows) != 3 {
			t.Fatalf("%s: %d rows, want 3", tc.name, len(s.Rows))
		}
		for i, r := range s.Rows {
			if want := tc.first.AddDate(0, 0, i).UnixMilli(); r.StartMs != want {
				t.Errorf("%s: row %d starts at %v, want local midnight %v", tc.name, i,
					time.UnixMilli(r.StartMs).In(loc), time.UnixMilli(want).In(loc))
			}
			if span := r.EndMs - r.StartMs; span != tc.hours[i]*hourMs {
				t.Errorf("%s: row %d is %d h, want %d", tc.name, i, span/hourMs, tc.hours[i])
			}
			if r.CoveredMs != r.EndMs-r.StartMs {
				t.Errorf("%s: row %d covers %d of %d ms though every quarter is stored", tc.name, i, r.CoveredMs, r.EndMs-r.StartMs)
			}
			if r.Spot == nil || r.Spot.MeanMinor != 42 || r.Total == nil || r.Total.MeanMinor != 91 {
				t.Errorf("%s: row %d is %+v / %+v", tc.name, i, r.Spot, r.Total)
			}
		}
	}
}

// One failed midday fetch leaves the morning and the evening. The row says
// how much it covers, and its mean is over the hours it has, not 24.
func TestPriceSummaryPartialDaySaysHowMuchItCovers(t *testing.T) {
	loc := stockholm(t)
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, loc).UnixMilli()
	morning := slotsBetween(day, day+6*hourMs, quarterMs, 10, 60)             // 00:00–06:00
	evening := slotsBetween(day+12*hourMs, day+24*hourMs, quarterMs, 40, 100) // 12:00–24:00
	h, rec, _ := newPriceRig(t, &fakePrices{zone: "SE3", currency: "SEK", points: append(morning, evening...)})

	s := askSummary(t, h, rec, 2, PriceSummaryGet{FromMs: day, ToMs: day + 24*hourMs, Per: protocol.PricePerDay})

	r := s.Rows[0]
	if r.CoveredMs != 18*hourMs {
		t.Fatalf("the row covers %d h, want the 18 h stored", r.CoveredMs/hourMs)
	}
	// (6 h at 10 + 12 h at 40) / 18 h = 30. Over 24 h it would read 22.5.
	if r.Spot.MeanMinor != 30 || r.Total.MeanMinor != 87 {
		t.Fatalf("means %d/%d, want 30/87 over the covered hours", r.Spot.MeanMinor, r.Total.MeanMinor)
	}
	// Every morning quarter ties for lowest and every evening one for
	// highest; the earliest of each wins.
	if r.Spot.MinMinor != 10 || r.Spot.MinStartMs != day {
		t.Errorf("lowest %d at %d, want 10 at the first quarter", r.Spot.MinMinor, r.Spot.MinStartMs)
	}
	if r.Spot.MaxMinor != 40 || r.Spot.MaxStartMs != day+12*hourMs {
		t.Errorf("highest %d at %d, want 40 at 12:00", r.Spot.MaxMinor, r.Spot.MaxStartMs)
	}
}

// A day the box holds nothing for is still a row, with no figures, so the app
// draws a gap where the box was off instead of joining its neighbours.
func TestPriceSummaryDayWithNoPricesIsARowWithoutFigures(t *testing.T) {
	loc := stockholm(t)
	first := time.Date(2026, 11, 10, 0, 0, 0, 0, loc)
	d := func(i int) int64 { return first.AddDate(0, 0, i).UnixMilli() }
	points := append(slotsBetween(d(0), d(1), quarterMs, 42, 91), slotsBetween(d(2), d(3), quarterMs, 50, 99)...)
	h, rec, _ := newPriceRig(t, &fakePrices{zone: "SE3", currency: "SEK", points: points})

	rec.reset()
	deliver(t, h, MsgPriceSummaryGet, ptrU32(3), PriceSummaryGet{FromMs: d(0), ToMs: d(3), Per: protocol.PricePerDay})
	f := rec.only(t, MsgPriceSummary)
	s := body[PriceSummary](t, f)

	if len(s.Rows) != 3 {
		t.Fatalf("%d rows, want 3: an empty day is still a day", len(s.Rows))
	}
	gap := s.Rows[1]
	if gap.StartMs != d(1) || gap.EndMs != d(2) || gap.CoveredMs != 0 || gap.Spot != nil || gap.Total != nil {
		t.Fatalf("the empty day reads %+v", gap)
	}
	// Absent, not zero: a zero mean is a price.
	raw := body[map[string]any](t, f)
	row := raw["rows"].([]any)[1].(map[any]any)
	if _, ok := row["spot"]; ok {
		t.Fatal("the empty day carries a spot key; a client would read zeroes as prices")
	}
	if s.Rows[0].Spot.MeanMinor != 42 || s.Rows[2].Spot.MeanMinor != 50 {
		t.Fatalf("the days either side read %d and %d", s.Rows[0].Spot.MeanMinor, s.Rows[2].Spot.MeanMinor)
	}
}

// Negative prices are a real market. They round the way price.get rounds
// them, half away from zero, so the lowest quarter here and in price.get is
// the same number.
func TestPriceSummaryNegativePrices(t *testing.T) {
	loc := stockholm(t)
	day := time.Date(2026, 5, 3, 0, 0, 0, 0, loc).UnixMilli()
	points := append(
		slotsBetween(day, day+12*hourMs, quarterMs, 5, 80),
		slotsBetween(day+12*hourMs, day+24*hourMs, quarterMs, -20.5, 54.4)...)
	h, rec, _ := newPriceRig(t, &fakePrices{zone: "SE3", currency: "SEK", points: points})

	s := askSummary(t, h, rec, 4, PriceSummaryGet{FromMs: day, ToMs: day + 24*hourMs, Per: protocol.PricePerDay})

	spot := s.Rows[0].Spot
	// (5 - 20.5) / 2 = -7.75.
	if spot.MeanMinor != -8 {
		t.Errorf("mean %d, want -8", spot.MeanMinor)
	}
	if spot.MinMinor != -21 || spot.MinStartMs != day+12*hourMs {
		t.Errorf("lowest %d at %d, want -21 at 12:00", spot.MinMinor, spot.MinStartMs)
	}
	if spot.MaxMinor != 5 || spot.MaxStartMs != day {
		t.Errorf("highest %d at %d, want 5 at 00:00", spot.MaxMinor, spot.MaxStartMs)
	}
	if total := s.Rows[0].Total; total.MeanMinor != 67 || total.MinMinor != 54 || total.MaxMinor != 80 {
		t.Errorf("total %+v, want mean 67, lowest 54, highest 80", total)
	}
}

// A month is the first local midnight to the next, and the window widens to
// whole months. A box that ran before October 2025 holds hours from the old
// market and quarters from the new one; a slot counts by its length, so an
// hour weighs four quarters.
func TestPriceSummaryMonths(t *testing.T) {
	loc := stockholm(t)
	sep := time.Date(2025, 9, 1, 0, 0, 0, 0, loc).UnixMilli()
	sep11 := time.Date(2025, 9, 11, 0, 0, 0, 0, loc).UnixMilli()
	oct := time.Date(2025, 10, 1, 0, 0, 0, 0, loc).UnixMilli()
	nov := time.Date(2025, 11, 1, 0, 0, 0, 0, loc).UnixMilli()
	points := slotsBetween(sep, sep11, hourMs, 100, 200)                     // ten days of hours
	points = append(points, slotsBetween(sep11, oct, quarterMs, 40, 140)...) // twenty of quarters
	points = append(points, slotsBetween(oct, nov, quarterMs, 60, 160)...)
	store := &fakePrices{zone: "SE3", currency: "SEK", points: points}
	h, rec, _ := newPriceRig(t, store)

	// Asked from mid-September to some time on 31 October.
	mid := time.Date(2025, 9, 15, 13, 0, 0, 0, loc).UnixMilli()
	s := askSummary(t, h, rec, 5, PriceSummaryGet{FromMs: mid, ToMs: nov - hourMs, Per: protocol.PricePerMonth})

	if len(s.Rows) != 2 || s.Rows[0].StartMs != sep || s.Rows[0].EndMs != oct || s.Rows[1].StartMs != oct || s.Rows[1].EndMs != nov {
		t.Fatalf("rows %+v, want September and October whole", s.Rows)
	}
	if store.askedFrom != sep || store.askedTo != nov {
		t.Fatalf("the store was asked for [%d, %d), want the two months whole", store.askedFrom, store.askedTo)
	}
	// (240 h at 100 + 480 h at 40) / 720 h = 60. Counting slots would say 46.7.
	if got := s.Rows[0].Spot.MeanMinor; got != 60 {
		t.Errorf("September's mean is %d, want 60 weighed by time", got)
	}
	if s.Rows[0].CoveredMs != 30*24*hourMs {
		t.Errorf("September covers %d h of 720", s.Rows[0].CoveredMs/hourMs)
	}
	// October ends on the night the clocks go back: 745 hours.
	if span := s.Rows[1].EndMs - s.Rows[1].StartMs; span != 745*hourMs || s.Rows[1].CoveredMs != span {
		t.Errorf("October is %d h and covers %d h, want 745 of 745", span/hourMs, s.Rows[1].CoveredMs/hourMs)
	}
	if got := s.Rows[1].Total; got.MeanMinor != 160 || got.MinStartMs != oct || got.MaxStartMs != oct {
		t.Errorf("October's total is %+v", got)
	}
}

// A day row is a whole day even when the window opens mid-afternoon: the
// first row holds fromMs and the last holds toMs-1.
func TestPriceSummaryWidensTheWindowToWholeDays(t *testing.T) {
	loc := stockholm(t)
	nov10 := time.Date(2026, 11, 10, 0, 0, 0, 0, loc).UnixMilli()
	nov13 := time.Date(2026, 11, 13, 0, 0, 0, 0, loc).UnixMilli()
	store := &fakePrices{zone: "SE3", currency: "SEK", points: slotsBetween(nov10, nov13, quarterMs, 42, 91)}
	h, rec, _ := newPriceRig(t, store)

	from := time.Date(2026, 11, 10, 14, 30, 0, 0, loc).UnixMilli()
	to := time.Date(2026, 11, 12, 9, 0, 0, 0, loc).UnixMilli()
	s := askSummary(t, h, rec, 6, PriceSummaryGet{FromMs: from, ToMs: to, Per: protocol.PricePerDay})

	if len(s.Rows) != 3 || s.Rows[0].StartMs != nov10 || s.Rows[2].EndMs != nov13 {
		t.Fatalf("rows %+v, want 10, 11 and 12 November whole", s.Rows)
	}
	if store.askedFrom != nov10 || store.askedTo != nov13 {
		t.Fatalf("the store was asked for [%d, %d), want the three days whole", store.askedFrom, store.askedTo)
	}
	if s.Rows[0].CoveredMs != 24*hourMs {
		t.Fatalf("the first day covers %d h; it was cut at the window", s.Rows[0].CoveredMs/hourMs)
	}

	// A window ending exactly at midnight does not reach the next day.
	s = askSummary(t, h, rec, 7, PriceSummaryGet{FromMs: nov10, ToMs: nov13, Per: protocol.PricePerDay})
	if len(s.Rows) != 3 {
		t.Fatalf("%d rows for three whole days", len(s.Rows))
	}
}

// The bound is counted before the store is read. A phone whose clock says
// 1970 costs a refusal, not a scan of every row the box holds.
func TestPriceSummaryRefusesMoreRowsThanTheRegistryAllows(t *testing.T) {
	loc := stockholm(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
	store := &fakePrices{zone: "SE3", currency: "SEK"}
	h, rec, _ := newPriceRig(t, store)

	for _, tc := range []struct {
		per  PricePer
		ok   time.Time
		over time.Time
	}{
		{protocol.PricePerDay, start.AddDate(0, 0, 62), start.AddDate(0, 0, 63)},
		{protocol.PricePerMonth, start.AddDate(0, 24, 0), start.AddDate(0, 25, 0)},
	} {
		maxRows := protocol.PricePerMaxRows[tc.per]
		s := askSummary(t, h, rec, 8, PriceSummaryGet{FromMs: start.UnixMilli(), ToMs: tc.ok.UnixMilli(), Per: tc.per})
		if len(s.Rows) != maxRows {
			t.Fatalf("%s: %d rows, want the %d allowed", tc.per, len(s.Rows), maxRows)
		}

		for _, from := range []int64{start.UnixMilli(), 0} {
			store.askedFrom, store.askedTo = -1, -1
			rec.reset()
			deliver(t, h, MsgPriceSummaryGet, ptrU32(9), PriceSummaryGet{FromMs: from, ToMs: tc.over.UnixMilli(), Per: tc.per})
			b := refusal(t, rec, 9)
			if b.Code != ErrRangeTooLarge || b.Args["maxRows"] != uint64(maxRows) || b.Args["per"] != string(tc.per) {
				t.Fatalf("%s from %d: refused with %s %v", tc.per, from, b.Code, b.Args)
			}
			if store.askedFrom != -1 {
				t.Fatalf("%s from %d: the store was read before the refusal", tc.per, from)
			}
		}
	}
}

// max_rows is what keeps the widest answer inside the largest bulk bucket. A
// body past it used to take the session down with it. Every money figure here
// needs the widest integer CBOR has, which no market will.
func TestTheWidestPriceSummaryFitsABulkBucket(t *testing.T) {
	loc := stockholm(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
	for _, per := range []PricePer{protocol.PricePerDay, protocol.PricePerMonth} {
		maxRows := protocol.PricePerMaxRows[per]
		var points []PricePoint
		for i := range maxRows {
			at := start.AddDate(0, 0, i)
			if per == protocol.PricePerMonth {
				at = start.AddDate(0, i, 0)
			}
			// Two slots, so the lowest and highest are not one slot.
			points = append(points,
				PricePoint{StartMs: at.UnixMilli(), LenMin: 60, SpotMinor: -5e12, TotalMinor: -5e12},
				PricePoint{StartMs: at.UnixMilli() + hourMs, LenMin: 60, SpotMinor: 5e12, TotalMinor: 6e12})
		}
		h, rec, _ := newPriceRig(t, &fakePrices{zone: "SE3", currency: "SEK", points: points})

		end := start.AddDate(0, 0, maxRows)
		if per == protocol.PricePerMonth {
			end = start.AddDate(0, maxRows, 0)
		}
		rec.reset()
		deliver(t, h, MsgPriceSummaryGet, ptrU32(10), PriceSummaryGet{FromMs: start.UnixMilli(), ToMs: end.UnixMilli(), Per: per})
		f := rec.only(t, MsgPriceSummary)
		raw, err := EncodeEnvelope(f.env)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d rows in %d bytes, a %d byte bucket", per, maxRows, len(raw), f.size)
		if s := body[PriceSummary](t, f); len(s.Rows) != maxRows || s.Rows[0].Spot.MaxMinor != 5e12 {
			t.Fatalf("%s: %d rows, first %+v", per, len(s.Rows), s.Rows[0].Spot)
		}
	}
}

func TestPriceSummaryRefusesWhatItCannotRead(t *testing.T) {
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, stockholm(t)).UnixMilli()
	h, rec, _ := newPriceRig(t, &fakePrices{zone: "SE3", currency: "SEK"})

	for id, tc := range map[uint32]struct {
		q     PriceSummaryGet
		field string
	}{
		11: {PriceSummaryGet{FromMs: day, ToMs: day + 7*24*hourMs, Per: "week"}, "per"},
		12: {PriceSummaryGet{FromMs: day, ToMs: day + 7*24*hourMs}, "per"},
		13: {PriceSummaryGet{FromMs: day, ToMs: day, Per: protocol.PricePerDay}, "toMs"},
	} {
		rec.reset()
		deliver(t, h, MsgPriceSummaryGet, ptrU32(id), tc.q)
		if b := refusal(t, rec, id); b.Code != ErrUnknownOp || b.Args["field"] != tc.field {
			t.Errorf("%+v: refused with %s %v, want %s on %s", tc.q, b.Code, b.Args, ErrUnknownOp, tc.field)
		}
	}
}

// No price service, or a store that fails, is one view the app cannot draw,
// not a reason to end the session.
func TestPriceSummaryUnavailable(t *testing.T) {
	day := time.Date(2026, 11, 10, 0, 0, 0, 0, stockholm(t)).UnixMilli()
	q := PriceSummaryGet{FromMs: day, ToMs: day + 24*hourMs, Per: protocol.PricePerDay}

	h, _, rec, _ := newRig(t)
	subscribe(t, h, rec)
	deliver(t, h, MsgPriceSummaryGet, ptrU32(14), q)
	if b := refusal(t, rec, 14); b.Code != ErrUnavailable {
		t.Fatalf("no price service answered %s", b.Code)
	}

	h, rec, _ = newPriceRig(t, &fakePrices{zone: "SE3", currency: "SEK", err: errors.New("database is locked")})
	rec.reset()
	deliver(t, h, MsgPriceSummaryGet, ptrU32(15), q)
	if b := refusal(t, rec, 15); b.Code != ErrUnavailable || b.Args["subsystem"] != "prices" {
		t.Fatalf("a failed read answered %s %v", b.Code, b.Args)
	}
}

// An agent reads the summary under ftw.plan.read, as it reads price.get.
func TestAnAgentReadsThePriceSummaryUnderPlanRead(t *testing.T) {
	r := newAgentRig(t)
	q := PriceSummaryGet{FromMs: r.ms(), ToMs: r.ms() + 24*hourMs, Per: protocol.PricePerDay}

	row, _ := r.grant(apiauth.RoleAgent, []string{protocol.ScopeLiveRead}, nil, protocol.Caps{}, time.Hour, protocol.Principal{Client: "ChatGPT"})
	h, rec := r.agentSession(row)
	deliver(t, h, MsgPriceSummaryGet, ptrU32(1), q)
	if got := errCode(t, rec); got != ErrScopeDenied {
		t.Fatalf("without plan.read: %s", got)
	}

	// The rig has no price service, so getting past the gate reads as
	// E_UNAVAILABLE rather than a summary.
	h, rec = r.agentSession(r.controlAgent())
	deliver(t, h, MsgPriceSummaryGet, ptrU32(2), q)
	if got := errCode(t, rec); got != ErrUnavailable {
		t.Fatalf("with plan.read: %s", got)
	}
}
