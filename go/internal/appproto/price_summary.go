package appproto

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/srcfl/ftw/go/protocol"
)

// Price summary: stored prices as one row per day or per month.
//
// price.get serves slots and stops at eight days. A year of quarters is some
// 35 000 slots, far more than a bulk bucket carries, so the box does the
// folding: for each local day or month, the mean and the single lowest and
// highest slot, for spot and total alike. The money is what the store holds,
// rounded once here as priceFrom rounds it. Nothing here computes a total.
//
// Each row says how much of itself the store covers, so a day missing its
// morning, or a month the box was off for, reads as such and never as a
// market that went quiet.

// priceRows cuts [fromMs, toMs) into whole days or months in loc, oldest
// first: the first row holds fromMs and the last holds toMs-1. ok is false
// when that takes more than maxRows.
func priceRows(loc *time.Location, per PricePer, fromMs, toMs int64, maxRows int) (rows []PriceSummaryRow, ok bool) {
	next := func(t time.Time) time.Time {
		y, m, d := t.Date()
		if per == protocol.PricePerMonth {
			return time.Date(y, m+1, 1, 0, 0, 0, 0, loc)
		}
		return time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	}
	y, m, d := time.UnixMilli(fromMs).In(loc).Date()
	if per == protocol.PricePerMonth {
		d = 1
	}
	// time.Date and not Add: a day is 23, 24 or 25 hours, and the
	// calendar knows which.
	for start := time.Date(y, m, d, 0, 0, 0, 0, loc); start.UnixMilli() < toMs; start = next(start) {
		if len(rows) == maxRows {
			return nil, false
		}
		rows = append(rows, PriceSummaryRow{StartMs: start.UnixMilli(), EndMs: next(start).UnixMilli()})
	}
	return rows, true
}

// priceFold sums up one price series over one row.
type priceFold struct {
	// weighted is minor units times milliseconds, so a slot counts by its
	// length: an hour from the old market weighs four quarters.
	weighted     float64
	min, max     float64
	minAt, maxAt int64
	seen         bool
}

func (f *priceFold) add(v float64, startMs, ms int64) {
	f.weighted += v * float64(ms)
	// On a tie the earliest slot wins, whatever order they came in.
	if !f.seen || v < f.min || (v == f.min && startMs < f.minAt) {
		f.min, f.minAt = v, startMs
	}
	if !f.seen || v > f.max || (v == f.max && startMs < f.maxAt) {
		f.max, f.maxAt = v, startMs
	}
	f.seen = true
}

// stats rounds once, as priceFrom does, or is nil for a row with no prices.
func (f *priceFold) stats(coveredMs int64) *PriceStats {
	if !f.seen || coveredMs <= 0 {
		return nil
	}
	return &PriceStats{
		MeanMinor:  int64(math.Round(f.weighted / float64(coveredMs))),
		MinMinor:   int64(math.Round(f.min)),
		MaxMinor:   int64(math.Round(f.max)),
		MinStartMs: f.minAt,
		MaxStartMs: f.maxAt,
	}
}

// --------------------------------------------------------------------------
// Serving a query
// --------------------------------------------------------------------------

func (h *Handler) onPriceSummaryGet(ctx context.Context, env Envelope) error {
	if env.ID == nil {
		return nil
	}
	if h.cfg.Prices == nil {
		return h.refuse(env.ID, ErrUnavailable, map[string]any{"subsystem": "prices"})
	}

	var q PriceSummaryGet
	if err := Unmarshal(env.B, &q); err != nil {
		h.log.Warn("undecodable price.summary.get dropped", "err", err)
		return nil
	}
	maxRows, known := protocol.PricePerMaxRows[q.Per]
	if !known {
		return h.refuse(env.ID, ErrUnknownOp, map[string]any{"field": "per"})
	}
	if q.ToMs <= q.FromMs {
		return h.refuse(env.ID, ErrUnknownOp, map[string]any{"field": "toMs"})
	}

	// The rows are cut in the zone hello_ok names, the one every client
	// already draws the box's days in.
	tz := h.cfg.Info.Identity().TZ
	loc, err := time.LoadLocation(tz)
	if err != nil {
		h.log.Warn("price summary has no time zone", "tz", tz, "err", err)
		return h.refuse(env.ID, ErrUnavailable, map[string]any{"subsystem": "clock"})
	}
	// Counted before anything is read: a phone whose clock says 1970 asks
	// for decades, and that costs a refusal, not a scan.
	rows, ok := priceRows(loc, q.Per, q.FromMs, q.ToMs, maxRows)
	if !ok {
		return h.refuse(env.ID, ErrRangeTooLarge, map[string]any{"per": string(q.Per), "maxRows": maxRows})
	}

	folds := make([]struct{ spot, total priceFold }, len(rows))
	err = h.cfg.Prices.Visit(ctx, rows[0].StartMs, rows[len(rows)-1].EndMs, func(p PricePoint) error {
		i := sort.Search(len(rows), func(i int) bool { return rows[i].EndMs > p.StartMs })
		if i == len(rows) || p.StartMs < rows[i].StartMs || p.LenMin <= 0 {
			return nil
		}
		// A slot belongs to the row it starts in. Slots start on the quarter
		// or the hour and so never cross local midnight, but a covered time
		// longer than its row would read as more than whole.
		ms := min(p.StartMs+int64(p.LenMin)*int64(time.Minute/time.Millisecond), rows[i].EndMs) - p.StartMs
		rows[i].CoveredMs += ms
		folds[i].spot.add(p.SpotMinor, p.StartMs, ms)
		folds[i].total.add(p.TotalMinor, p.StartMs, ms)
		return nil
	})
	if err != nil {
		h.log.Warn("price summary unreadable", "err", err)
		return h.refuse(env.ID, ErrUnavailable, map[string]any{"subsystem": "prices"})
	}
	for i := range rows {
		rows[i].Spot = folds[i].spot.stats(rows[i].CoveredMs)
		rows[i].Total = folds[i].total.stats(rows[i].CoveredMs)
	}

	frame, err := h.bulkFrame(MsgPriceSummary, env.ID, PriceSummary{
		Zone:     h.cfg.Prices.Zone(),
		Currency: h.cfg.Prices.Currency(),
		TZ:       tz,
		Per:      q.Per,
		Rows:     rows,
	})
	if err != nil {
		// max_rows keeps the widest answer inside the largest bulk bucket,
		// and a test holds it there. Should that ever break, the caller
		// hears a refusal; an error here would end the session.
		h.log.Warn("price summary does not fit", "err", err)
		return h.refuse(env.ID, ErrRangeTooLarge, map[string]any{"per": string(q.Per), "maxRows": maxRows})
	}
	return h.send(frame)
}
