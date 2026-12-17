package main

import (
	"time"

	"github.com/srcfl/ftw/go/internal/forecasting"
)

// A cloudy day can replan a thousand times. Each replan issues a forecast,
// but scoring, calibration, research and the long archive only ever read the
// newest issue at or before a quarter-hour boundary:
//
//   - a forecast error row keeps the newest origin per series, lead bucket and
//     quarter; lead buckets end on whole hours, so that origin is the last one
//     at or before a quarter boundary, and a lead-0 row also needs the issue
//     out by the quarter's start;
//   - research reads the newest issue at or before each decision quarter.
//
// The archive worker therefore holds the newest issue and stores it only when
// a later one could not stand in for it: it is the last of its quarter by
// origin or by issue time, its config or model series differ, or a later
// issue would score fewer of its intervals. The error rows, calibration and
// research episodes come out as before, from far fewer writes.

const forecastIssueQuarterMS = int64(15 * time.Minute / time.Millisecond)

// forecastIssueQuarter numbers the quarter (k*Q, (k+1)*Q]. An origin exactly
// on a boundary is still "at or before" it. Issue times are positive.
func forecastIssueQuarter(ms int64) int64 {
	return (ms - 1) / forecastIssueQuarterMS
}

// forecastIssueQuarterEnd is the boundary after which no later issue can
// share this issue's issue-time quarter.
func forecastIssueQuarterEnd(issuedMS int64) int64 {
	return (forecastIssueQuarter(issuedMS) + 1) * forecastIssueQuarterMS
}

// forecastIssueSupersedes reports whether next makes held redundant: every
// error row held could set, next sets for the same series, lead and interval,
// and next is newer. Anything unclear keeps held.
func forecastIssueSupersedes(held, next forecasting.Issue) bool {
	if next.Validate() != nil || held.ConfigVersion != next.ConfigVersion ||
		next.OriginMS < held.OriginMS || next.IssuedAtMS < held.IssuedAtMS ||
		forecastIssueQuarter(held.OriginMS) != forecastIssueQuarter(next.OriginMS) ||
		forecastIssueQuarter(held.IssuedAtMS) != forecastIssueQuarter(next.IssuedAtMS) ||
		len(held.Series) != len(next.Series) {
		return false
	}
	type span struct{ start, end int64 }
	for i, hs := range held.Series {
		ns := next.Series[i]
		if hs.Name != ns.Name {
			return false
		}
		points := make(map[span]forecasting.Point, len(ns.Points))
		for _, p := range ns.Points {
			if p.PredictionStartMS == 0 && p.StartMS >= next.IssuedAtMS {
				points[span{p.StartMS, p.EndMS}] = p
			}
		}
		for _, p := range hs.Points {
			if p.PredictionStartMS != 0 || p.StartMS < held.IssuedAtMS || (!p.PVKnown && !p.LoadKnown) {
				continue // held scores nothing here
			}
			q, ok := points[span{p.StartMS, p.EndMS}]
			// Slots need not start on a quarter, so the lead bucket can
			// differ even within one quarter of origins.
			if !ok || (p.PVKnown && !q.PVKnown) || (p.LoadKnown && !q.LoadKnown) ||
				forecasting.LeadBucket(held.OriginMS, p.StartMS) != forecasting.LeadBucket(next.OriginMS, p.StartMS) {
				return false
			}
		}
	}
	return true
}
