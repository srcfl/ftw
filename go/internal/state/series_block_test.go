package state

import (
	"encoding/binary"
	"hash/crc32"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// randomBlock is an hour from a driver whose metrics take every path of the
// format: whole numbers, decimals, odd floats, text-like codes, repeats, gaps,
// several readings in a bucket, and metrics read at times of their own.
func randomBlock(r *rand.Rand, start int64) map[int64][]BucketSummary {
	metrics := map[int64][]BucketSummary{}
	slots := seriesBlockMS / HistoryResolutionMS
	type poll struct{ slot, first, last, n int64 }
	var shared []poll
	for slot := int64(0); slot < slots; slot++ {
		if r.IntN(10) < 7 {
			p := poll{slot: slot, first: r.Int64N(5_000), n: 1 + r.Int64N(5)}
			p.last = p.first
			if p.n > 1 {
				p.last += 1 + r.Int64N(4_900)
			}
			shared = append(shared, p)
		}
	}
	value := []func() float64{
		func() float64 { return float64(r.IntN(3)) },
		func() float64 { return float64(r.IntN(200_000)-100_000) / 10 },
		func() float64 { return float64(r.IntN(1e9)) / 1e6 },
		func() float64 { return float64(float32(r.NormFloat64() * 5_000)) },
		func() float64 { return r.NormFloat64() * 1e12 },
		func() float64 { return 1e300 * r.Float64() },
		func() float64 { return math.Copysign(0, -1) },
	}
	for id := int64(1 + r.IntN(3)); len(metrics) < 40; id += 1 + r.Int64N(300) {
		next, hold := value[r.IntN(len(value))], r.IntN(20)
		v := next()
		var rows []BucketSummary
		for _, p := range shared {
			if r.IntN(50) == 0 {
				continue
			}
			b := BucketSummary{StartMS: start + p.slot*HistoryResolutionMS, ResolutionMS: HistoryResolutionMS, N: p.n}
			b.FirstMS = b.StartMS + p.first
			b.LastMS = b.StartMS + p.last
			b.Min, b.Max = math.Inf(1), math.Inf(-1)
			for range p.n {
				if hold == 0 || r.IntN(hold+1) == 0 {
					v = next()
				}
				b.Min, b.Max, b.Last, b.Sum = min(b.Min, v), max(b.Max, v), v, b.Sum+v
			}
			rows = append(rows, b)
		}
		metrics[id] = rows
	}
	return metrics
}

func TestSeriesBlockGivesEachBucketBack(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	const start = 1_797_465_600_000
	for range 200 {
		want := randomBlock(r, start)
		data, err := encodeSeriesBlock(start, want)
		if err != nil {
			t.Fatal(err)
		}
		got := map[int64][]BucketSummary{}
		if err := walkSeriesBlock(start, data, 0, func(metric int64, rows []BucketSummary) error { got[metric] = rows; return nil }); err != nil {
			t.Fatal(err)
		}
		maps.DeleteFunc(want, func(_ int64, rows []BucketSummary) bool { return len(rows) == 0 })
		if len(got) != len(want) {
			t.Fatalf("%d metrics, want %d", len(got), len(want))
		}
		for metric, rows := range want {
			if len(got[metric]) != len(rows) {
				t.Fatalf("metric %d: %d buckets, want %d", metric, len(got[metric]), len(rows))
			}
			for i, w := range rows {
				g := got[metric][i]
				near := math.Abs(g.Sum-w.Sum) <= 1e-9*max(1, math.Abs(w.Sum)) &&
					max(g.FirstMS-w.FirstMS, w.FirstMS-g.FirstMS) <= seriesBlockSkewMS && max(g.LastMS-w.LastMS, w.LastMS-g.LastMS) <= seriesBlockSkewMS
				g.Sum, g.FirstMS, g.LastMS = w.Sum, w.FirstMS, w.LastMS
				if g != w || !near {
					t.Fatalf("metric %d, bucket %d: %+v, want %+v", metric, i, got[metric][i], w)
				}
			}
			var one []BucketSummary
			if err := walkSeriesBlock(start, data, metric, func(_ int64, rows []BucketSummary) error { one = rows; return nil }); err != nil || !slices.Equal(one, got[metric]) {
				t.Fatalf("metric %d read alone differs: %v", metric, err)
			}
		}
		// Any flipped bit is seen.
		bad := slices.Clone(data)
		bad[r.IntN(len(bad))] ^= 1 << r.IntN(8)
		if err := walkSeriesBlock(start, bad, 0, func(int64, []BucketSummary) error { return nil }); err == nil {
			t.Fatal("a damaged block was read")
		}
	}
}

// A block whose sum is right but whose content is not must give an error or
// valid buckets of its own hour, never a panic.
func FuzzSeriesBlock(f *testing.F) {
	const start = 1_797_465_600_000
	r := rand.New(rand.NewPCG(3, 4))
	for range 3 {
		metrics := randomBlock(r, start)
		for id := range metrics {
			if len(metrics) > 3 {
				delete(metrics, id)
			}
		}
		data, err := encodeSeriesBlock(start, metrics)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data[:len(data)-4])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		data = binary.BigEndian.AppendUint32(slices.Clone(data), crc32.ChecksumIEEE(data))
		_ = walkSeriesBlock(start, data, 0, func(_ int64, rows []BucketSummary) error {
			for _, b := range rows {
				if b.StartMS < start || b.StartMS >= start+seriesBlockMS || b.validate() != nil {
					t.Fatalf("invented bucket %+v", b)
				}
			}
			return nil
		})
	})
}
