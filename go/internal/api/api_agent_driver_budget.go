package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

// Assistants may run trials on one driver file for at most three hours in
// any 24. Each trial is held to an hour; without this, an assistant could
// revert and start again every hour and keep a draft running for good. The
// spans live next to the drafts, so neither a revert nor a restart resets
// them. The owner's own drafts are not counted.
const (
	trialBudget       = 3 * time.Hour
	trialBudgetWindow = 24 * time.Hour
	// The name does not end in .json, so start-up does not take it for a
	// draft record.
	trialBudgetFile = "assistant-trials.budget"
	// trialBudgetAll stands for every file, after a budget file that
	// could not be read.
	trialBudgetAll = "*"
)

// trialSpan is the time one assistant trial ran, or may run, on one file.
type trialSpan struct {
	File    string `json:"file"`
	StartMS int64  `json:"start_ms"`
	EndMS   int64  `json:"end_ms"`
}

func (s *Server) trialBudgetPath() string {
	return filepath.Join(s.draftDir(), trialBudgetFile)
}

// readTrialSpans returns the recorded spans. A file that cannot be read
// counts as a full budget used just now on every file, so a damaged file
// never grants more time. The caller holds driverUpdateMu.
func (s *Server) readTrialSpans(now time.Time) []trialSpan {
	raw, err := os.ReadFile(s.trialBudgetPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var spans []trialSpan
	if err == nil && json.Unmarshal(raw, &spans) == nil {
		return spans
	}
	slog.Warn("assistant trial budget could not be read; counting it as used", "err", err)
	return []trialSpan{{File: trialBudgetAll, StartMS: now.Add(-trialBudget).UnixMilli(), EndMS: now.UnixMilli()}}
}

// writeTrialSpans keeps the spans that still count. The caller holds
// driverUpdateMu.
func (s *Server) writeTrialSpans(spans []trialSpan, now time.Time) error {
	from := now.Add(-trialBudgetWindow).UnixMilli()
	spans = slices.DeleteFunc(slices.Clone(spans), func(span trialSpan) bool { return span.EndMS <= from })
	raw, err := json.Marshal(spans)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.draftDir(), 0o750); err != nil {
		return err
	}
	return replaceFileMode(s.trialBudgetPath(), raw, 0o600)
}

// trialTimeUsed is the trial time on file in the 24 hours before at. Time
// after at does not count: a trial that ended early is closed at its end.
func trialTimeUsed(spans []trialSpan, file string, at time.Time) time.Duration {
	from, to := at.Add(-trialBudgetWindow).UnixMilli(), at.UnixMilli()
	var used int64
	for _, span := range spans {
		if span.File != file && span.File != trialBudgetAll {
			continue
		}
		if start, end := max(span.StartMS, from), min(span.EndMS, to); end > start {
			used += end - start
		}
	}
	return time.Duration(used) * time.Millisecond
}

// trialFitsAt is the first time a trial of want fits in file's budget, when
// no other trial runs before then.
func trialFitsAt(spans []trialSpan, file string, now time.Time, want time.Duration) time.Time {
	excess := trialTimeUsed(spans, file, now) + want - trialBudget
	if excess <= 0 {
		return now
	}
	// Time frees up as the oldest spans leave the window, oldest first.
	from := now.Add(-trialBudgetWindow).UnixMilli()
	var counted []trialSpan
	for _, span := range spans {
		if span.File != file && span.File != trialBudgetAll {
			continue
		}
		if start, end := max(span.StartMS, from), min(span.EndMS, now.UnixMilli()); end > start {
			counted = append(counted, trialSpan{StartMS: start, EndMS: end})
		}
	}
	sort.Slice(counted, func(i, j int) bool { return counted[i].StartMS < counted[j].StartMS })
	need := excess.Milliseconds()
	for _, span := range counted {
		if length := span.EndMS - span.StartMS; need > length {
			need -= length
			continue
		}
		return time.UnixMilli(span.StartMS + need).Add(trialBudgetWindow)
	}
	return now.Add(trialBudgetWindow)
}

// closeTrialBudget ends the span of the trial that started at startMS on
// file. The caller holds driverUpdateMu.
func (s *Server) closeTrialBudget(file string, startMS int64, at time.Time) {
	if s.deps.UserDriverDir == "" || startMS == 0 {
		return
	}
	spans := s.readTrialSpans(at)
	changed := false
	for i := range spans {
		if spans[i].File == file && spans[i].StartMS == startMS && spans[i].EndMS > at.UnixMilli() {
			spans[i].EndMS = at.UnixMilli()
			changed = true
		}
	}
	if !changed {
		return
	}
	if err := s.writeTrialSpans(spans, at); err != nil {
		// The span keeps its planned end, which counts more, not less.
		slog.Warn("assistant trial budget could not be updated", "file", file, "err", err)
	}
}
