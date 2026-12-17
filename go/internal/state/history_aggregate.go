package state

import (
	"encoding/binary"
	"errors"
	"math"
	"sort"
	"time"
)

const (
	HistoryResolutionMS      int64 = 10_000
	ArchiveResolutionMS      int64 = 60_000
	OldArchiveResolutionMS   int64 = 300_000
	AggregateRecentRetention       = 24 * time.Hour
	AggregateMinuteRetention       = 30 * 24 * time.Hour
	AggregateRetention             = 2 * 365 * 24 * time.Hour
)

// Core enables this once before collection starts. Tests and recovery tools
// keep their explicit raw-write API. All reads understand both formats.
func (s *Store) EnableHistoryAggregation() error {
	var through int64
	if err := s.history.QueryRow(`SELECT COALESCE(MAX(through_ms),0) FROM ts_bucket_days`).Scan(&through); err != nil {
		return err
	}
	w := s.historyWriter
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status.Accepted != 0 {
		return errors.New("history aggregation must be enabled before collection")
	}
	live, err := s.newLiveHistory()
	if err != nil {
		return err
	}
	w.aggregateBeforeMS, w.archivedThroughMS = through, through
	s.live.Store(live)
	return nil
}

// Reserve an archive boundary without overtaking an accepted tick. The same
// mutex covers admission; no disk IO runs while holding it.
func (s *Store) reserveAggregateCutoff(cutoff int64) int64 {
	w := s.historyWriter
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ts := range w.pendingMeasurementMS {
		cutoff = min(cutoff, bucketStart(ts, ArchiveResolutionMS))
	}
	// It goes back with a clock that was set back, or every tick until that
	// time comes again would be refused.
	w.aggregateBeforeMS = max(w.archivedThroughMS, cutoff)
	return cutoff
}

// Keep timestamp identities, not raw values, for each hot bucket. Two bytes
// per observed millisecond preserve first-write semantics across ticks and
// restarts. The list is bounded by the 10,000 milliseconds in one bucket.
func addBucketTimestamp(seen []byte, offset int64) ([]byte, bool) {
	n := len(seen) / 2
	i := sort.Search(n, func(i int) bool { return int64(binary.BigEndian.Uint16(seen[2*i:])) >= offset })
	if i < n && int64(binary.BigEndian.Uint16(seen[2*i:])) == offset {
		return seen, false
	}
	seen = append(seen, 0, 0)
	copy(seen[2*i+2:], seen[2*i:])
	binary.BigEndian.PutUint16(seen[2*i:], uint16(offset))
	return seen, true
}

// BucketSummary retains the observed envelope and timestamps. First/Last do
// not imply continuous coverage; missing buckets are never filled. Sum/N is a
// sample-weighted gauge mean, never an energy calculation or a status code.
// The energy ledger consumes the original observations in the same commit.
type BucketSummary struct {
	StartMS      int64
	ResolutionMS int64
	FirstMS      int64
	LastMS       int64
	N            int64
	Sum          float64
	Min          float64
	Max          float64
	Last         float64
}

func bucketStart(ts, width int64) int64 {
	start := ts / width * width
	if ts < 0 && ts%width != 0 {
		start -= width
	}
	return start
}

func (b *BucketSummary) merge(v BucketSummary) {
	if v.N == 0 {
		return
	}
	if b.N == 0 {
		b.FirstMS, b.LastMS, b.Min, b.Max, b.Last = v.FirstMS, v.LastMS, v.Min, v.Max, v.Last
	} else {
		b.FirstMS = min(b.FirstMS, v.FirstMS)
		b.Min, b.Max = min(b.Min, v.Min), max(b.Max, v.Max)
		if v.LastMS >= b.LastMS {
			b.LastMS, b.Last = v.LastMS, v.Last
		}
	}
	b.N += v.N
	b.Sum += v.Sum
}

func (b BucketSummary) validate() error {
	if b.ResolutionMS != HistoryResolutionMS && b.ResolutionMS != ArchiveResolutionMS && b.ResolutionMS != OldArchiveResolutionMS {
		return errors.New("unsupported history resolution")
	}
	if b.N <= 0 || b.StartMS != bucketStart(b.StartMS, b.ResolutionMS) || b.FirstMS < b.StartMS || b.LastMS < b.FirstMS || b.LastMS >= b.StartMS+b.ResolutionMS {
		return errors.New("invalid history bucket bounds")
	}
	for _, v := range []float64{b.Sum, b.Min, b.Max, b.Last} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return errors.New("non-finite history summary")
		}
	}
	if b.Min > b.Max || b.Last < b.Min || b.Last > b.Max {
		return errors.New("invalid history envelope")
	}
	return nil
}
