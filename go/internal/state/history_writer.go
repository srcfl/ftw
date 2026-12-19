package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
)

const (
	historyQueueTicks      = 128
	historyQueueBytes      = 16 << 20
	historyBatchBytes      = 1 << 20
	historyShutdownTimeout = 20 * time.Second
	// historySaveMaxTicks saves earlier than historySaveInterval when ticks
	// come fast, so that half the queue stays free.
	historySaveMaxTicks = historyQueueTicks / 2
	// historyHeldTicks bounds the ticks that wait in memory while the card
	// takes neither the journal nor history.db: about an hour of a home's.
	// The live history keeps them small; they are saved once the card works
	// again.
	historyHeldTicks = 2048
)

type historyPayload struct {
	Point        *HistoryPoint
	Samples      []Sample
	Observations []EnergyObservation
}

type historyBatch struct {
	id      uint64
	payload historyPayload // until the live history has it
	bytes   int
	newest  int64
}

// HistoryWriterStatus distinguishes volatile admission from a durable tick.
// A full queue rejects a tick explicitly; it never acknowledges it as saved.
type HistoryWriterStatus struct {
	Accepted          uint64 `json:"accepted_ticks"`
	Committed         uint64 `json:"committed_ticks"` // on disk, in the journal or in history.db
	Rejected          uint64 `json:"rejected_ticks"`
	Pending           int    `json:"pending_ticks"`
	Held              int    `json:"held_ticks,omitempty"` // of Pending, in memory while the card refuses
	PendingBytes      int    `json:"pending_bytes"`        // of ticks that wait for their turn
	Sequence          int64  `json:"commit_sequence"`
	LastCommitMS      int64  `json:"last_commit_ms"`
	LastStoreMS       int64  `json:"last_store_ms,omitempty"` // the last commit to history.db
	BusySinceMS       int64  `json:"busy_since_ms,omitempty"` // when the write under way began
	LastMeasurementMS int64  `json:"last_measurement_ms"`
	LastError         string `json:"last_error,omitempty"`
	FailingSinceMS    int64  `json:"failing_since_ms,omitempty"` // when LastError began
	CommitFailures    uint64 `json:"commit_failures"`
	LastFailureMS     int64  `json:"last_failure_ms,omitempty"`
	LastFailureError  string `json:"last_failure_error,omitempty"`
	LastRejectMS      int64  `json:"last_reject_ms,omitempty"`
	LastRejectError   string `json:"last_reject_error,omitempty"`
	Stopping          bool   `json:"stopping"`
}

// Stuck reports that the card has not finished one write for half a minute.
func (st HistoryWriterStatus) Stuck() bool {
	return st.BusySinceMS != 0 && time.Now().UnixMilli()-st.BusySinceMS > 30_000
}

type historyWriter struct {
	store                *Store
	mu                   sync.Mutex
	status               HistoryWriterStatus
	aggregateBeforeMS    int64
	archivedThroughMS    int64 // never below this
	pendingMeasurementMS map[uint64]int64
	// refused counts ticks that were accepted and then could not be stored.
	refused         uint64
	queue           chan historyBatch
	changed         chan struct{}
	done            chan struct{}
	ctx             context.Context
	cancel          context.CancelFunc
	shutdownTimeout time.Duration
	// Tests change these two while the writer runs.
	saveInterval atomic.Int64 // a time.Duration
	saveMaxTicks atomic.Int64
	flushCh      chan struct{}
	flushTarget  atomic.Uint64
}

func newHistoryWriter(s *Store) *historyWriter {
	ctx, cancel := context.WithCancel(context.Background())
	w := &historyWriter{store: s, queue: make(chan historyBatch, historyQueueTicks), changed: make(chan struct{}), done: make(chan struct{}), ctx: ctx, cancel: cancel,
		shutdownTimeout:      historyShutdownTimeout,
		pendingMeasurementMS: map[uint64]int64{}, flushCh: make(chan struct{}, 1)}
	w.saveInterval.Store(int64(historySaveInterval))
	w.saveMaxTicks.Store(historySaveMaxTicks)
	go w.run()
	return w
}

func historyWriteBusy(err error) bool {
	var busy *sqlite.Error
	return errors.As(err, &busy) && (busy.Code()&0xff == 5 || busy.Code()&0xff == 6)
}

// EnqueueTelemetryTick copies a whole tick without waiting on disk. The caller
// must report an error as a collection gap. Successful admission is volatile
// until HistoryWriterStatus reports the commit; FlushHistory waits for that.
func (s *Store) EnqueueTelemetryTick(p *HistoryPoint, samples []Sample, observations []EnergyObservation) error {
	w := s.historyWriter
	if w == nil {
		return errors.New("history writer is unavailable")
	}
	if s.live.Load() == nil {
		return w.reject("history collection has not started")
	}
	if err := validateHistorySamples(samples); err != nil {
		return w.reject(err.Error())
	}
	for _, o := range observations {
		if err := validateEnergyObservation(o); err != nil {
			return w.reject(err.Error())
		}
	}
	// Bound serialization before allocating the copy, including variable strings.
	size := 128
	if p != nil {
		size += len(p.JSON) + 128
	}
	for _, sm := range samples {
		size += 128 + len(sm.Driver) + len(sm.Metric) + len(sm.Unit)
	}
	for _, o := range observations {
		size += 256 + len(o.AssetID) + len(o.DeviceID) + len(o.Label) + len(o.AssetKind) + len(o.Flow)
	}
	if size > historyBatchBytes {
		return w.reject("history tick exceeds the buffer limit")
	}
	encoded, err := json.Marshal(historyPayload{p, samples, observations})
	if err != nil {
		return w.reject("invalid history tick: " + err.Error())
	}
	if len(encoded) > historyBatchBytes {
		return w.reject("history tick exceeds the buffer limit")
	}
	var payload historyPayload
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return w.reject(err.Error())
	}
	b := historyBatch{payload: payload, bytes: max(size, len(encoded))}
	w.mu.Lock()
	defer w.mu.Unlock()
	// The queue bounds the ticks the writer has not taken yet. The ones it
	// took wait in memory for the card, within bounds of their own.
	if w.status.Stopping || w.status.Pending-w.status.Held >= historyQueueTicks || w.status.PendingBytes+b.bytes > historyQueueBytes ||
		w.status.Held >= historyHeldTicks {
		w.status.Rejected++
		w.status.LastRejectMS = time.Now().UnixMilli()
		w.status.LastRejectError = "history queue is full or stopping; tick was not accepted"
		w.signal()
		return errors.New("history queue is full or stopping; tick was not accepted")
	}
	first := int64(1<<63 - 1)
	if p != nil {
		first, b.newest = p.TsMs, p.TsMs
	}
	for _, sm := range samples {
		first, b.newest = min(first, sm.TsMs), max(b.newest, sm.TsMs)
	}
	if first < w.aggregateBeforeMS {
		w.status.Rejected++
		w.status.LastRejectMS = time.Now().UnixMilli()
		w.status.LastRejectError = "history timestamp precedes the archived interval; tick was not accepted"
		w.signal()
		return errors.New(w.status.LastRejectError)
	}
	b.id = w.status.Accepted
	w.pendingMeasurementMS[b.id] = first
	w.status.Accepted++
	w.status.Pending++
	w.status.PendingBytes += b.bytes
	w.queue <- b // capacity was reserved above; never waits on the writer
	w.signal()
	return nil
}

func (w *historyWriter) reject(message string) error {
	w.mu.Lock()
	w.status.Rejected++
	w.status.LastRejectMS = time.Now().UnixMilli()
	w.status.LastRejectError = message
	w.signal()
	w.mu.Unlock()
	return errors.New(message)
}

func (w *historyWriter) signal() { close(w.changed); w.changed = make(chan struct{}) }

func (w *historyWriter) requestFlush(target uint64) {
	for {
		old := w.flushTarget.Load()
		if target <= old || w.flushTarget.CompareAndSwap(old, target) {
			break
		}
	}
	select {
	case w.flushCh <- struct{}{}:
	default:
	}
}

// run takes ticks into the live history as they come, and makes them durable
// together. No tick holds up the ones after it: one that history.db
// can never take is refused, and one that meets a failing disk is kept.
func (w *historyWriter) run() {
	defer close(w.done)
	var l *liveHistory
	var taken []historyBatch
	var since, retryAt time.Time
	take := func(b historyBatch) {
		l = w.store.live.Load() // no tick is accepted before it is there
		err := l.add(b.payload.Point, b.payload.Samples, b.payload.Observations)
		w.mu.Lock()
		w.status.PendingBytes -= b.bytes
		if err == nil {
			w.status.Held++
		}
		w.mu.Unlock()
		b.payload = historyPayload{}
		if err != nil {
			slog.Error("history refused a tick", "err", err)
			w.mu.Lock()
			w.refused++
			w.status.Rejected++
			w.status.LastRejectMS, w.status.LastRejectError = time.Now().UnixMilli(), err.Error()
			w.settled(b)
			w.mu.Unlock()
			return
		}
		if len(taken) == 0 {
			since = time.Now()
		}
		taken = append(taken, b)
	}
	queue := w.queue
	for {
		w.mu.Lock()
		done := w.status.Committed + w.refused
		w.mu.Unlock()
		target := w.flushTarget.Load()
		flush := done < target && done+uint64(len(taken)) >= target
		stopping := queue == nil
		now := time.Now()
		if len(taken) > 0 && !now.Before(retryAt) && (flush || stopping || int64(len(taken)) >= w.saveMaxTicks.Load() || now.Sub(since) >= time.Duration(w.saveInterval.Load())) {
			// At a stop the journal is enough, and one short write. Close
			// stores history once the devices are let go.
			if w.secure(l, taken, !stopping && (flush || l.due())) {
				taken, retryAt = taken[:0], time.Time{}
			} else {
				retryAt = time.Now().Add(time.Second)
			}
			continue
		}
		if stopping && len(taken) == 0 {
			return
		}
		at := since.Add(time.Duration(w.saveInterval.Load()))
		if at.Before(retryAt) || stopping {
			at = retryAt
		}
		timer := time.NewTimer(time.Until(at))
		if len(taken) == 0 {
			timer.Stop()
		}
		select {
		case b, ok := <-queue:
			if ok {
				take(b)
			} else {
				queue = nil
			}
		case <-w.flushCh:
		case <-timer.C:
		case <-w.ctx.Done():
			return
		}
		timer.Stop()
	}
}

// secure puts the taken ticks on disk: in the journal, and at times in
// history.db. Either one is enough, so a fault in one is worked around.
func (w *historyWriter) secure(l *liveHistory, taken []historyBatch, store bool) bool {
	w.mu.Lock()
	w.status.BusySinceMS = time.Now().UnixMilli()
	w.mu.Unlock()
	var err error
	stored := false
	if store {
		err = l.commit()
		stored = err == nil
	}
	if !stored {
		if saveErr := l.save(); saveErr == nil {
			err = nil
		} else if err = l.commit(); err != nil {
			err = errors.Join(saveErr, err)
		}
	}
	storedAt, fault := l.state()
	w.mu.Lock()
	defer w.mu.Unlock()
	defer w.signal()
	now := time.Now().UnixMilli()
	w.status.BusySinceMS = 0
	w.status.LastStoreMS = storedAt.UnixMilli()
	if problem := errors.Join(err, fault); problem != nil {
		if w.status.LastError == "" {
			w.status.FailingSinceMS = now
		}
		if w.status.LastError != problem.Error() {
			slog.Error("history.db does not take measurements; Core keeps them and tries again", "saved_in_journal", err == nil, "err", problem)
		}
		w.status.LastError = problem.Error()
		w.status.CommitFailures++
		w.status.LastFailureMS, w.status.LastFailureError = now, problem.Error()
	} else {
		w.status.LastError, w.status.FailingSinceMS = "", 0
	}
	if err != nil {
		return false
	}
	w.status.Committed += uint64(len(taken))
	w.status.Sequence++
	w.status.LastCommitMS = now
	for _, b := range taken {
		w.status.Held--
		w.settled(b)
		w.status.LastMeasurementMS = max(w.status.LastMeasurementMS, b.newest)
	}
	return true
}

// settled takes one tick off the count of pending ones. The caller holds w.mu.
func (w *historyWriter) settled(b historyBatch) {
	w.status.Pending--
	delete(w.pendingMeasurementMS, b.id)
	w.signal()
}

func (s *Store) HistoryWriterStatus() HistoryWriterStatus {
	if s.historyWriter == nil {
		return HistoryWriterStatus{}
	}
	w := s.historyWriter
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

// behind reports that ticks wait for more than the next save, so other work on
// history.db should let the writer through.
func (st HistoryWriterStatus) behind() bool { return st.Pending > historySaveMaxTicks }

// FlushHistory stores the ticks accepted before this call in history.db. New
// ticks may continue arriving, so a backup cannot wait forever on an active
// household.
func (s *Store) FlushHistory(ctx context.Context) error {
	w := s.historyWriter
	if w == nil {
		return nil
	}
	w.mu.Lock()
	target := w.status.Accepted
	w.mu.Unlock()
	w.requestFlush(target)
	w.mu.Lock()
	for w.status.Committed+w.refused < target {
		changed := w.changed
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
		w.mu.Lock()
	}
	w.mu.Unlock()
	if l := s.live.Load(); l != nil {
		return l.commit()
	}
	return nil
}

func (w *historyWriter) stopAdmission() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.status.Stopping {
		w.status.Stopping = true
		close(w.queue)
		w.signal()
	}
}

func (w *historyWriter) close() error {
	w.stopAdmission()
	timer := time.NewTimer(w.shutdownTimeout)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C: // the card holds a write; the rest of the stop goes on
	}
	w.cancel()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.status.Pending != 0 {
		return fmt.Errorf("history shutdown left %d ticks uncommitted: %s", w.status.Pending, w.status.LastError)
	}
	return nil
}
