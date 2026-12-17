package state

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"math"
	"sort"
)

// A series block is one driver's chart detail for one hour: every ten-second
// bucket of every metric, written once and dropped whole when it is too old.
//
// A driver reads all its metrics in one poll, so they share one list of
// observed times. Most metrics repeat the value they had, so a run of repeats
// is one number. A bucket with no sample has no time in the list: a gap stays
// a gap, and a repeat always means that the driver read the value again.
const (
	seriesBlockMS      = HistoryHourResolutionMS
	seriesBlockVersion = 1

	// seriesBlockSkewMS is how far apart two metrics of one poll may be
	// observed and still share their times.
	seriesBlockSkewMS = 50
)

var errSeriesBlock = errors.New("series block is damaged")

// Token kinds in a metric's value stream.
const (
	blockRepeat = iota // the next n buckets hold the previous value only
	blockSteady        // one bucket with one new value
	blockVaried        // one bucket with its envelope, last value and sum
)

// Number formats of a metric's values. Below blockFloat32 the format is the
// count of decimals, and values are whole numbers of that unit.
const (
	blockMaxDecimals = 6
	blockFloat32     = 14
	blockFloat64     = 15
)

var blockUnits = [blockMaxDecimals + 1]float64{1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6}

// encodeSeriesBlock packs rows per metric. Each metric's rows are ordered by
// start and lie in the hour from start.
func encodeSeriesBlock(start int64, metrics map[int64][]BucketSummary) ([]byte, error) {
	ids := make([]int64, 0, len(metrics))
	for id, rows := range metrics {
		if len(rows) > 0 {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var patterns [][]BucketSummary
	of := make([]int, len(ids))
	for i, id := range ids {
		rows := metrics[id]
		previous := int64(-1)
		for _, b := range rows {
			b.ResolutionMS = HistoryResolutionMS
			if err := b.validate(); err != nil {
				return nil, err
			}
			slot := (b.StartMS - start) / HistoryResolutionMS
			if b.StartMS < start || b.StartMS >= start+seriesBlockMS || slot <= previous {
				return nil, errors.New("series block rows are out of order")
			}
			previous = slot
		}
		of[i] = -1
		for p := range patterns {
			if sameBlockTimes(patterns[p], rows) {
				of[i] = p
				break
			}
		}
		if of[i] < 0 {
			of[i] = len(patterns)
			patterns = append(patterns, rows)
		}
	}
	out := []byte{seriesBlockVersion}
	out = binary.AppendUvarint(out, uint64(len(patterns)))
	for _, rows := range patterns {
		times := binary.AppendUvarint(nil, uint64(len(rows)))
		previous := int64(-1)
		for _, b := range rows {
			slot := (b.StartMS - start) / HistoryResolutionMS
			times = binary.AppendUvarint(times, uint64(slot-previous-1))
			times = binary.AppendUvarint(times, uint64(b.N))
			times = binary.AppendUvarint(times, uint64(b.FirstMS-b.StartMS))
			if b.N > 1 {
				times = binary.AppendUvarint(times, uint64(b.LastMS-b.FirstMS))
			}
			previous = slot
		}
		out = binary.AppendUvarint(out, uint64(len(times)))
		out = append(out, times...)
	}
	out = binary.AppendUvarint(out, uint64(len(ids)))
	previous := int64(0)
	for i, id := range ids {
		values := encodeBlockValues(metrics[id])
		out = binary.AppendUvarint(out, uint64(id-previous))
		out = binary.AppendUvarint(out, uint64(of[i]))
		out = binary.AppendUvarint(out, uint64(len(values)))
		out = append(out, values...)
		previous = id
	}
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out)), nil
}

func sameBlockTimes(a, b []BucketSummary) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].StartMS != b[i].StartMS || a[i].N != b[i].N ||
			max(a[i].FirstMS-b[i].FirstMS, b[i].FirstMS-a[i].FirstMS) > seriesBlockSkewMS ||
			max(a[i].LastMS-b[i].LastMS, b[i].LastMS-a[i].LastMS) > seriesBlockSkewMS {
			return false
		}
	}
	return true
}

func steadyBucket(b BucketSummary) bool {
	return b.Min == b.Max && b.Last == b.Min && b.Sum == float64(b.N)*b.Last
}

func encodeBlockValues(rows []BucketSummary) []byte {
	format := blockFormat(rows)
	out := []byte{byte(format)}
	put := func(v, from float64) {
		switch format {
		case blockFloat32:
			out = binary.BigEndian.AppendUint32(out, math.Float32bits(float32(v)))
		case blockFloat64:
			out = binary.BigEndian.AppendUint64(out, math.Float64bits(v))
		default:
			unit := blockUnits[format]
			out = binary.AppendVarint(out, int64(math.Round(v*unit))-int64(math.Round(from*unit)))
		}
	}
	var last float64
	for i := 0; i < len(rows); {
		b := rows[i]
		if i > 0 && steadyBucket(b) && b.Last == last {
			run := i + 1
			for run < len(rows) && steadyBucket(rows[run]) && rows[run].Last == last {
				run++
			}
			out = binary.AppendUvarint(out, uint64(run-i)<<2|blockRepeat)
			i = run
			continue
		}
		if steadyBucket(b) {
			out = binary.AppendUvarint(out, blockSteady)
			put(b.Last, last)
		} else {
			out = binary.AppendUvarint(out, blockVaried)
			put(b.Min, last)
			put(b.Max, b.Min)
			put(b.Last, b.Min)
			if format < blockFloat32 {
				put(b.Sum, float64(b.N)*b.Last)
			} else {
				out = binary.BigEndian.AppendUint64(out, math.Float64bits(b.Sum))
			}
		}
		last = b.Last
		i++
	}
	return out
}

// blockFormat is the smallest number format that gives every value back.
func blockFormat(rows []BucketSummary) int {
	format, single := 0, true
	fits := func(v float64, exact bool) bool {
		for ; format <= blockMaxDecimals; format++ {
			unit := blockUnits[format]
			whole := math.Round(v * unit)
			if math.Abs(whole) >= 1<<51 {
				return false
			}
			back := whole / unit
			// A sum of decimals carries the rounding of its additions.
			if back == v || !exact && math.Abs(back-v) <= 1e-9*math.Max(1, math.Abs(v)) {
				return true
			}
		}
		return false
	}
	decimal := true
	for _, b := range rows {
		for _, v := range []float64{b.Min, b.Max, b.Last} {
			decimal = decimal && fits(v, true)
			single = single && float64(float32(v)) == v
		}
		decimal = decimal && fits(b.Sum, false)
		if !decimal && !single {
			return blockFloat64
		}
	}
	if decimal {
		return format
	}
	return blockFloat32
}

// blockReader reads a block in bounds: damaged bytes give an error, never a
// panic or an invented bucket.
type blockReader struct {
	data []byte
	bad  bool
}

func (r *blockReader) uvarint() uint64 {
	v, n := binary.Uvarint(r.data)
	if n <= 0 {
		r.bad, r.data = true, nil
		return 0
	}
	r.data = r.data[n:]
	return v
}

func (r *blockReader) varint() int64 {
	v, n := binary.Varint(r.data)
	if n <= 0 {
		r.bad, r.data = true, nil
		return 0
	}
	r.data = r.data[n:]
	return v
}

func (r *blockReader) bytes(n uint64) []byte {
	if n > uint64(len(r.data)) {
		r.bad, r.data = true, nil
		return nil
	}
	out := r.data[:n]
	r.data = r.data[n:]
	return out
}

// walkSeriesBlock visits a block's metrics in id order. want picks one metric;
// zero visits them all.
func walkSeriesBlock(start int64, data []byte, want int64, visit func(metric int64, rows []BucketSummary) error) error {
	if len(data) < 5 || data[0] != seriesBlockVersion ||
		binary.BigEndian.Uint32(data[len(data)-4:]) != crc32.ChecksumIEEE(data[:len(data)-4]) {
		return errSeriesBlock
	}
	r := &blockReader{data: data[1 : len(data)-4]}
	const slots = uint64(seriesBlockMS / HistoryResolutionMS)
	patterns := make([][]byte, 0, 4)
	for n := r.uvarint(); n > 0 && !r.bad; n-- {
		patterns = append(patterns, r.bytes(r.uvarint()))
	}
	var id int64
	for n := r.uvarint(); n > 0 && !r.bad; n-- {
		id += int64(r.uvarint())
		pattern := r.uvarint()
		values := r.bytes(r.uvarint())
		if r.bad || pattern >= uint64(len(patterns)) {
			return errSeriesBlock
		}
		if want != 0 && id != want {
			continue
		}
		t := &blockReader{data: patterns[pattern]}
		count := t.uvarint()
		if count > slots {
			return errSeriesBlock
		}
		rows := make([]BucketSummary, count)
		slot := int64(-1)
		for i := range rows {
			skip := t.uvarint()
			if skip >= slots || slot+int64(skip)+1 >= int64(slots) {
				return errSeriesBlock
			}
			slot += int64(skip) + 1
			b := BucketSummary{StartMS: start + slot*HistoryResolutionMS, ResolutionMS: HistoryResolutionMS, N: int64(t.uvarint())}
			b.FirstMS = b.StartMS + int64(t.uvarint())
			b.LastMS = b.FirstMS
			if b.N > 1 {
				b.LastMS += int64(t.uvarint())
			}
			rows[i] = b
		}
		if t.bad || !decodeBlockValues(values, rows) {
			return errSeriesBlock
		}
		for _, b := range rows {
			if b.validate() != nil {
				return errSeriesBlock
			}
		}
		if err := visit(id, rows); err != nil || want != 0 {
			return err
		}
	}
	if r.bad {
		return errSeriesBlock
	}
	return nil
}

func decodeBlockValues(data []byte, rows []BucketSummary) bool {
	if len(data) == 0 {
		return false
	}
	format := int(data[0])
	if format > blockMaxDecimals && format != blockFloat32 && format != blockFloat64 {
		return false
	}
	r := &blockReader{data: data[1:]}
	get := func(from float64) float64 {
		switch format {
		case blockFloat32:
			if b := r.bytes(4); b != nil {
				return float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
			}
			return 0
		case blockFloat64:
			if b := r.bytes(8); b != nil {
				return math.Float64frombits(binary.BigEndian.Uint64(b))
			}
			return 0
		}
		unit := blockUnits[format]
		return float64(int64(math.Round(from*unit))+r.varint()) / unit
	}
	var last float64
	for i := 0; i < len(rows); {
		token := r.uvarint()
		if r.bad {
			return false
		}
		b := &rows[i]
		switch token & 3 {
		case blockRepeat:
			run := token >> 2
			if i == 0 || run == 0 || run > uint64(len(rows)-i) {
				return false
			}
			for range run {
				b := &rows[i]
				b.Min, b.Max, b.Last, b.Sum = last, last, last, float64(b.N)*last
				i++
			}
			continue
		case blockSteady:
			v := get(last)
			b.Min, b.Max, b.Last, b.Sum = v, v, v, float64(b.N)*v
		case blockVaried:
			b.Min = get(last)
			b.Max = get(b.Min)
			b.Last = get(b.Min)
			if format < blockFloat32 {
				b.Sum = get(float64(b.N) * b.Last)
			} else if raw := r.bytes(8); raw != nil {
				b.Sum = math.Float64frombits(binary.BigEndian.Uint64(raw))
			}
		default:
			return false
		}
		last = b.Last
		i++
	}
	return !r.bad && len(r.data) == 0
}
