package state

import (
	"bytes"
	"compress/flate"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"modernc.org/sqlite"
)

// historySaveInterval is how much of the newest history a power cut can take.
// A stop in good order takes none. Each save is one write and one sync of the
// journal, so this is the trade between detail and wear of an SD card.
const historySaveInterval = 60 * time.Second

// historyStoreInterval is how often history.db gets what the journal holds. A
// longer one writes less. A shorter one leaves less to bring back after a
// crash, and less out of sight of a release that does not know the journal.
const historyStoreInterval = 15 * time.Minute

const (
	// historyStoreDelay is how far into a quarter the one before is stored, so
	// that its last readings have come in.
	historyStoreDelay = 90 * time.Second
	// historyStoreMax stores history also when the readings' own times do not
	// move on.
	historyStoreMax = historyStoreInterval + 5*time.Minute
	// historyRetryMax is the longest rest between two tries at a history.db
	// that refuses writes.
	historyRetryMax = 5 * time.Minute
	// historyStoreBytes ends the transaction early when the pages it changed
	// fill this much memory. They stay there until the commit. A count of rows
	// does not bound them: deleting one day of one series from ts_buckets
	// changes index pages of every series.
	historyStoreBytes = 16 << 20
	// historyWALBytes is how long the WAL may get before its pages go to
	// history.db. Each commit changes many of the same pages, so a longer one
	// writes less.
	historyWALBytes = 64 << 20
)

// liveHistory is what Core holds between two commits to history.db.
//
// SQLite writes every page that changed, at each commit. A home's tick changes
// hundreds of pages by a few bytes, so a commit each 15 seconds wrote some 40
// GB a day for a few MB of readings. Here one transaction stays open for
// historyStoreInterval. Ticks, rollups and caches change its pages in memory,
// readers of the newest rows read through it, and the commit writes each page
// once. Readers wait while SQLite writes, but not while the card syncs.
//
// The journal keeps what the transaction holds, so a crash loses at most
// historySaveInterval. Whenever the transaction is lost, also while Core
// runs, the journal fills a new one. Ticks go on into the journal while
// history.db refuses writes.
type liveHistory struct {
	store *Store
	// saveMu keeps saves and commits apart. Take it before historyWriteMu,
	// which guards everything below.
	saveMu  sync.Mutex
	conn    *sql.Conn
	tx      *sql.Tx // nil from a commit to the next change
	lost    bool    // the next transaction must be filled from the journal
	window  seriesWindow
	journal historyJournal
	// unsaved is what the journal lacks, after the sealed records on their way
	// there.
	unsaved liveRecord
	sealed  [][]byte
	// storedTo is the storeSlot of the newest tick when history.db was last
	// written.
	storedTo, newest int64
	storedAt         time.Time
	// resting keeps ticks from opening a transaction during a checkpoint, so
	// that the WAL can start over. They wait in unsaved.
	resting bool
	// unsynced says that the card refused to sync the WAL.
	unsynced bool
	// Tests replace these two.
	syncWAL  func(path string, again bool) error
	walBytes int64
	// fault is why history.db last refused, until a commit succeeds.
	fault      error
	retryAt    time.Time
	retryDelay time.Duration
	// journalFailed says that the card refused the journal's last write. The
	// next one that lands shows that the card takes writes again.
	journalFailed bool
}

// liveRecord is one journal record, with the new samples of the window.
type liveRecord struct {
	// Tried are commits that failed just before this record, as far as Core
	// could tell. If history.db has one of them after all, it has every record
	// before this one, and none from here on.
	Tried []uuid.UUID    `json:"tried,omitempty"`
	Names []internedName `json:"names,omitempty"`
	Ticks []liveTick     `json:"ticks,omitempty"`
}

type liveTick struct {
	Point        *HistoryPoint       `json:"p,omitempty"`
	Observations []EnergyObservation `json:"o,omitempty"`
}

// internedName is a row of ts_drivers or ts_metrics that samples refer to.
type internedName struct {
	Driver bool   `json:"d,omitempty"`
	ID     int64  `json:"i"`
	Name   string `json:"n"`
	Unit   string `json:"u,omitempty"`
}

// HistoryJournalPath is the journal beside the history database of a state.db.
func HistoryJournalPath(statePath string) string {
	return historyJournalPath(historyDatabasePath(statePath))
}

func historyJournalPath(historyPath string) string {
	return strings.TrimSuffix(historyPath, filepath.Ext(historyPath)) + ".journal"
}

// lastCommitID is the id that the newest commit of a liveHistory left behind.
func lastCommitID(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (uuid.UUID, error) {
	var last string
	err := db.QueryRowContext(ctx, `SELECT batch_id FROM history_receipts ORDER BY sequence DESC LIMIT 1`).Scan(&last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, err
	}
	id, _ := uuid.Parse(last)
	return id, nil
}

func (s *Store) newLiveHistory() (*liveHistory, error) {
	id, err := lastCommitID(context.Background(), s.history)
	if err != nil {
		return nil, err
	}
	l := &liveHistory{store: s, window: newSeriesWindow(), journal: historyJournal{path: historyJournalPath(s.historyPath)}, storedAt: time.Now(), syncWAL: syncWAL, walBytes: historyWALBytes}
	l.journal.start(id)
	return l, l.window.loadLatest(context.Background(), s.history)
}

// recoverHistoryJournal stores what a crash left in the journal.
func (s *Store) recoverHistoryJournal() error {
	l, err := s.newLiveHistory()
	if err != nil {
		return err
	}
	follows, records, size, err := readJournal(l.journal.path)
	if err != nil {
		return err
	}
	if records = unstoredRecords(follows, records, l.journal.id); len(records) == 0 {
		return nil
	}
	began := time.Now()
	l.journal.id, l.journal.size, l.lost = follows, size, true
	defer l.close()
	if err := l.commit(); err != nil {
		return fmt.Errorf("bring back unstored history: %w", err)
	}
	slog.Info("history from before the stop is back from its journal", "records", len(records), "elapsed", time.Since(began).Round(time.Millisecond))
	return nil
}

// close lets go of history.db and the journal. Call commit first.
func (l *liveHistory) close() {
	l.saveMu.Lock()
	defer l.saveMu.Unlock()
	l.store.historyWriteMu.Lock()
	defer l.store.historyWriteMu.Unlock()
	l.drop()
	_ = l.journal.close()
}

// open begins the transaction, and fills it when the last one was lost. The
// caller holds historyWriteMu.
func (l *liveHistory) open(ctx context.Context) error {
	if l.tx != nil {
		return nil
	}
	if l.lost && time.Now().Before(l.retryAt) {
		return l.fault
	}
	err := l.begin(ctx)
	if err == nil && l.lost {
		err = l.fill(ctx)
	}
	if err != nil {
		return l.fail(err)
	}
	l.lost = false
	return nil
}

func (l *liveHistory) begin(ctx context.Context) error {
	if l.conn == nil {
		conn, err := l.store.history.Conn(ctx)
		if err != nil {
			return err
		}
		l.conn = conn
		// Changed pages wait in memory for the commit, and so does what a
		// savepoint may have to put back. Either would otherwise go to the
		// card early. The commit leaves the sync and the checkpoint to settle.
		if _, err := conn.ExecContext(ctx, `PRAGMA cache_spill=OFF; PRAGMA temp_store=MEMORY;
 PRAGMA synchronous=NORMAL; PRAGMA wal_autocheckpoint=0; PRAGMA journal_size_limit=0`); err != nil {
			return err
		}
	}
	tx, err := l.conn.BeginTx(ctx, nil)
	l.tx = tx
	return err
}

// fail gives up the transaction after an error of the disk, and sets how long
// to rest before the next try.
func (l *liveHistory) fail(err error) error {
	l.drop()
	l.fault = err
	l.rest()
	return err
}

// cardHealed ends the rest of history.db once the card took a write again. A
// fault of minutes otherwise left history.db resting for up to
// historyRetryMax after the card was well, with the old error on show. The
// caller holds historyWriteMu.
func (l *liveHistory) cardHealed() {
	if l.fault != nil {
		l.retryDelay, l.retryAt = 0, time.Time{}
	}
}

func (l *liveHistory) rest() {
	l.retryDelay = min(max(2*l.retryDelay, time.Second), historyRetryMax)
	l.retryAt = time.Now().Add(l.retryDelay)
}

// drop gives up the transaction and its connection. SQLite may have rolled the
// transaction back by itself, and a connection that failed starts afresh.
func (l *liveHistory) drop() {
	if l.tx != nil {
		_ = l.tx.Rollback()
		l.tx = nil
	}
	if l.conn != nil {
		_ = l.conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = l.conn.Close()
		l.conn = nil
	}
	clear(l.window.blocks)
	l.lost = true
}

// fill gives a new transaction everything history.db lacks: the journal's
// records, those on their way there, and what came after.
func (l *liveHistory) fill(ctx context.Context) error {
	id, err := lastCommitID(ctx, l.tx)
	if err != nil {
		return err
	}
	var records [][]byte
	if l.journal.size > journalHeader {
		_, saved, _, err := readJournal(l.journal.path)
		if err != nil {
			return err
		}
		at := journalHeader
		for _, data := range saved {
			if at += 8 + int64(len(data)); at > l.journal.size {
				break // sealed, and not yet known to be safe
			}
			records = append(records, data)
		}
		if at < l.journal.size {
			slog.Error("the history journal lost records it had saved", "read", at, "saved", l.journal.size)
		}
	}
	for _, data := range unstoredRecords(l.journal.id, append(records, l.sealed...), id) {
		if err := l.replay(ctx, data); err != nil {
			return err
		}
	}
	// A failed commit seals what it held, so this is always newer.
	if err := l.replayRecord(ctx, l.unsaved); err != nil {
		return err
	}
	return l.window.addAll(ctx, l.tx, l.window.unsaved)
}

// unstoredRecords are the records that a history.db whose last commit is id
// lacks, out of those that came after the commit they follow.
func unstoredRecords(follows uuid.UUID, records [][]byte, id uuid.UUID) [][]byte {
	if follows == id {
		return records
	}
	for i, data := range records {
		if record, _, err := decodeLiveRecord(data); err == nil && slices.Contains(record.Tried, id) {
			return records[i:]
		}
	}
	return nil
}

// replay applies one journal record. One that does not decode is left out: it
// must not keep the ones after it from history.db.
func (l *liveHistory) replay(ctx context.Context, data []byte) error {
	record, samples, err := decodeLiveRecord(data)
	if err != nil {
		slog.Error("history left out a damaged journal record", "err", err)
		return nil
	}
	if err := l.replayRecord(ctx, record); err != nil {
		return err
	}
	return l.window.addAll(ctx, l.tx, samples)
}

func (l *liveHistory) replayRecord(ctx context.Context, record liveRecord) error {
	for _, n := range record.Names {
		if err := storeName(ctx, l.tx, n); err != nil {
			return err
		}
	}
	for _, t := range record.Ticks {
		if err := l.tick(ctx, t); err != nil {
			if l.tx == nil {
				return err
			}
			slog.Error("history left out a tick from its journal", "err", err)
		}
	}
	return nil
}

func (l *liveHistory) tick(ctx context.Context, t liveTick) error {
	return l.savepoint(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := l.store.recordDashboardTx(ctx, tx, t.Point); err != nil {
			return fmt.Errorf("dashboard: %w", err)
		}
		return recordEnergyObservationsTx(tx, t.Observations)
	})
}

// savepoint runs change so that a failure leaves the transaction as it was. If
// the disk failed, the transaction is gone and the journal fills the next one.
func (l *liveHistory) savepoint(ctx context.Context, change func(context.Context, *sql.Tx) error) error {
	if _, err := l.tx.ExecContext(ctx, `SAVEPOINT change`); err != nil {
		return l.fail(err)
	}
	err := change(ctx, l.tx)
	if err == nil {
		if _, err := l.tx.ExecContext(ctx, `RELEASE change`); err != nil {
			return l.fail(err)
		}
		return nil
	}
	if _, undo := l.tx.ExecContext(ctx, `ROLLBACK TO change; RELEASE change`); undo != nil || historyStorageError(err) {
		return l.fail(err)
	}
	return err
}

// historyStorageError reports whether the disk, and not the data, stopped a
// write. It may pass, so the write is worth another try.
func historyStorageError(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code() & 0xff {
	case 5, 6, 7, 8, 9, 10, 11, 13, 14, 15, 26: // busy, locked, no memory, read-only, interrupt, IO, corrupt, full, cannot open, protocol, not a database
		return true
	}
	return false
}

// change runs one write inside the open transaction. The caller holds
// historyWriteMu. A cancelled statement would make SQLite drop the whole
// transaction, so ctx cannot stop a write that has begun.
func (l *liveHistory) change(ctx context.Context, change func(context.Context, *sql.Tx) error) error {
	ctx = context.WithoutCancel(ctx)
	if err := l.open(ctx); err != nil {
		return err
	}
	return l.savepoint(ctx, change)
}

// add takes one tick. Readers see it when add returns; save makes it durable.
// An error means that history.db can never take the tick. A disk that fails
// gives none: the tick is kept, and fault says so.
func (l *liveHistory) add(p *HistoryPoint, samples []Sample, observations []EnergyObservation) error {
	if err := validateHistorySamples(samples); err != nil {
		return err
	}
	if p != nil {
		point, err := normalizeHistoryPoint(*p)
		if err != nil {
			return err
		}
		p = &point
	}
	if err := l.store.hydrateIntern(); err != nil {
		return err
	}
	rs, unnamed := l.store.resolveSamples(samples)
	if unnamed != nil {
		slog.Error("history left out readings it could not name", "readings", len(samples)-len(rs), "err", unnamed)
	}
	l.store.historyWriteMu.Lock()
	defer l.store.historyWriteMu.Unlock()
	ctx := context.Background()
	opened := !l.resting && l.open(ctx) == nil
	// A tick without a point counts too: it ends the energy count until the
	// next one.
	t := liveTick{Point: p, Observations: observations}
	if opened {
		if err := l.tick(ctx, t); err != nil && l.tx != nil {
			return err
		}
	}
	l.unsaved.Ticks = append(l.unsaved.Ticks, t)
	newest := l.newest
	for _, r := range rs {
		if err := l.window.addSample(ctx, l.tx, r); err != nil {
			_ = l.fail(err)
		}
		newest = max(newest, r.ts)
	}
	if p != nil {
		newest = max(newest, p.TsMs)
	}
	if l.newest == 0 {
		l.storedTo = storeSlot(newest)
	}
	l.newest = newest
	return nil
}

// storeSlot changes when a tick of ts makes it time to store history again.
func storeSlot(ts int64) int64 {
	return bucketStart(ts-historyStoreDelay.Milliseconds(), historyStoreInterval.Milliseconds())
}

// full reports that the transaction holds as much as it should. The caller
// holds historyWriteMu.
func (l *liveHistory) full() bool {
	return l.tx != nil && l.cacheBytes() > historyStoreBytes
}

// cacheBytes is the memory that the pages of history.db take on the live
// connection. Clean ones beyond cache_size make room, so this is mostly the
// pages that the transaction changed. The caller holds historyWriteMu.
func (l *liveHistory) cacheBytes() int {
	used := 0
	_ = l.conn.Raw(func(c any) error {
		if st, ok := c.(sqlite.DBStatus); ok {
			used, _, _ = st.Status(sqlite.DBStatusCacheUsed, false)
		}
		return nil
	})
	return used
}

// due reports whether it is time to store history, or history.db is worth
// another try. A new device does not wait, so that a command beside Core finds
// it. Nor does the first commit to a file, which gives it the id that says which
// journal is its own.
func (l *liveHistory) due() bool {
	l.store.historyWriteMu.Lock()
	defer l.store.historyWriteMu.Unlock()
	if time.Now().Before(l.retryAt) {
		return false
	}
	return l.fault != nil || l.journal.id == uuid.Nil || len(l.unsaved.Names) > 0 || storeSlot(l.newest) > l.storedTo || time.Since(l.storedAt) > historyStoreMax
}

func (l *liveHistory) state() (storedAt time.Time, fault error) {
	l.store.historyWriteMu.Lock()
	defer l.store.historyWriteMu.Unlock()
	return l.storedAt, l.fault
}

func (l *liveHistory) hasUnsaved() bool {
	return len(l.unsaved.Names) > 0 || len(l.unsaved.Ticks) > 0 || len(l.window.unsaved) > 0
}

// save makes every tick so far durable in the journal. Readers and other
// writers go on while the card works.
func (l *liveHistory) save() error {
	l.saveMu.Lock()
	defer l.saveMu.Unlock()
	mu := &l.store.historyWriteMu
	mu.Lock()
	defer mu.Unlock()
	for {
		if len(l.sealed) == 0 {
			if err := l.seal(); err != nil || len(l.sealed) == 0 {
				return err
			}
		}
		if err := l.journal.open(); err != nil {
			l.journalFailed = true
			return err
		}
		journal, data := l.journal, l.sealed[0]
		mu.Unlock()
		n, err := journal.append(data)
		mu.Lock()
		if err != nil {
			l.journalFailed = true
			return err
		}
		l.journal.size += n
		l.sealed = l.sealed[1:]
		if l.journalFailed {
			l.journalFailed = false
			l.cardHealed()
		}
	}
}

// seal makes one record of what is unsaved.
func (l *liveHistory) seal() error {
	if !l.hasUnsaved() {
		return nil
	}
	data, err := encodeLiveRecord(l.unsaved, l.window.unsaved)
	if err != nil {
		return err
	}
	l.sealed = append(l.sealed, data)
	l.unsaved = liveRecord{}
	clear(l.window.unsaved)
	return nil
}

// commit stores everything in history.db and starts the journal over.
func (l *liveHistory) commit() error {
	l.saveMu.Lock()
	defer l.saveMu.Unlock()
	mu := &l.store.historyWriteMu
	mu.Lock()
	defer mu.Unlock()
	if l.tx == nil && len(l.sealed) == 0 && !l.hasUnsaved() && l.journal.size <= journalHeader {
		return nil
	}
	ctx := context.Background()
	if err := l.open(ctx); err != nil {
		return err
	}
	id := uuid.New()
	err := l.finish(ctx, id)
	// Until the card has the commit, the journal keeps what is in it. The next
	// record says where the commit ended.
	if err := l.seal(); err != nil {
		slog.Error("history cannot pack its newest readings", "err", err)
	}
	l.unsaved = liveRecord{Tried: append(l.unsaved.Tried, id)}
	if err != nil {
		return l.fail(fmt.Errorf("store history: %w", err)) // it may be in the file all the same
	}
	l.tx = nil
	l.window.stored(seriesHourOf(l.newest))
	stat, err := os.Stat(l.store.historyPath + "-wal")
	long := err == nil && stat.Size() > l.walBytes
	l.lost, l.resting = long, long
	again := l.unsynced
	mu.Unlock()
	err = l.settle(long, again)
	mu.Lock()
	l.resting = false
	if l.unsynced = err != nil; err != nil {
		l.fault = fmt.Errorf("store history: %w", err)
		l.rest()
		return l.fault
	}
	l.unsaved.Tried, l.sealed = nil, nil
	l.journal.start(id)
	l.storedTo = storeSlot(l.newest)
	l.storedAt = time.Now()
	l.fault, l.retryDelay, l.retryAt = nil, 0, time.Time{}
	return nil
}

// settle puts the commits in the WAL on the card, and at times their pages in
// history.db itself. Others go on meanwhile.
func (l *liveHistory) settle(long, again bool) error {
	if err := l.syncWAL(l.store.historyPath+"-wal", again); err != nil || !long {
		return err
	}
	_, err := l.store.history.Exec(`PRAGMA wal_checkpoint(PASSIVE)`)
	return err
}

// syncWAL waits until the WAL is on the card. After a sync that failed, the
// system may take the file for saved although the card never got it, so again
// writes it once more.
func syncWAL(path string, again bool) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	for at := int64(0); again; {
		n, err := f.ReadAt(buf, at)
		if err != nil && err != io.EOF {
			return err
		}
		if _, err := f.WriteAt(buf[:n], at); err != nil {
			return err
		}
		at += int64(n)
		again = err == nil
	}
	return syncData(f)
}

func (l *liveHistory) finish(ctx context.Context, id uuid.UUID) error {
	if err := l.window.store(ctx, l.tx); err != nil {
		return err
	}
	// The receipt says which commit the journal follows.
	if _, err := l.tx.ExecContext(ctx, `DELETE FROM history_receipts`); err != nil {
		return err
	}
	if _, err := l.tx.ExecContext(ctx, `INSERT INTO history_receipts(batch_id,payload_hash) VALUES(?,'')`, id.String()); err != nil {
		return err
	}
	return l.tx.Commit()
}

// record takes one tick and stores it at once, for callers outside the
// collection loop.
func (l *liveHistory) record(p *HistoryPoint, samples []Sample, observations []EnergyObservation) error {
	if err := l.add(p, samples, observations); err != nil {
		return err
	}
	return l.commit()
}

func encodeLiveRecord(record liveRecord, samples map[seriesBlockKey]seriesMetrics) ([]byte, error) {
	head, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	z, err := flate.NewWriter(&out, flate.DefaultCompression)
	if err != nil {
		return nil, err
	}
	// A bytes.Buffer takes every write.
	part := func(b []byte) { _, _ = z.Write(binary.AppendUvarint(nil, uint64(len(b)))); _, _ = z.Write(b) }
	part(head)
	for key, metrics := range samples {
		data, err := encodeSeriesBlock(key.start, metrics)
		if err != nil {
			return nil, err
		}
		part(append(binary.AppendVarint(binary.AppendVarint(nil, key.start), key.driver), data...))
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func decodeLiveRecord(data []byte) (record liveRecord, samples map[seriesBlockKey]seriesMetrics, err error) {
	raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(data)))
	if err != nil {
		return record, nil, err
	}
	r := &blockReader{data: raw}
	if err := json.Unmarshal(r.bytes(r.uvarint()), &record); err != nil {
		return record, nil, err
	}
	samples = map[seriesBlockKey]seriesMetrics{}
	for len(r.data) > 0 {
		p := &blockReader{data: r.bytes(r.uvarint())}
		key := seriesBlockKey{start: p.varint(), driver: p.varint()}
		if r.bad || p.bad {
			return record, nil, errSeriesBlock
		}
		metrics := seriesMetrics{}
		if err := walkSeriesBlock(key.start, p.data, 0, func(metric int64, rows []BucketSummary) error {
			metrics[metric] = rows
			return nil
		}); err != nil {
			return record, nil, err
		}
		samples[key] = metrics
	}
	return record, samples, nil
}

// changeHistory runs change in a transaction on history.db: the open one while
// Core collects, else one of its own. The caller holds historyWriteMu.
func (s *Store) changeHistory(ctx context.Context, change func(context.Context, *sql.Tx) error) error {
	if l := s.live.Load(); l != nil {
		return l.change(ctx, change)
	}
	tx, end, err := s.beginHistoryWrite(ctx)
	if err != nil {
		return err
	}
	defer end()
	if err := change(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// storeHistory is changeHistory for data that came from outside the collection
// loop: it is on disk when this returns.
func (s *Store) storeHistory(change func(context.Context, *sql.Tx) error) error {
	s.historyWriteMu.Lock()
	err := s.changeHistory(context.Background(), change)
	s.historyWriteMu.Unlock()
	if l := s.live.Load(); err == nil && l != nil {
		err = l.commit()
	}
	return err
}

// newestRows are rows read through the open transaction. Close lets the next
// reader or writer in.
type newestRows struct {
	*sql.Rows
	done func()
}

func (r *newestRows) Close() error {
	err := r.Rows.Close()
	r.done()
	return err
}

// queryNewest reads history.db together with what Core has not stored yet. Do
// not ask for more history before the rows are closed: the next call waits.
func (s *Store) queryNewest(ctx context.Context, query string, args ...any) (*newestRows, error) {
	var from historyQueryer = s.history
	done := func() {}
	if l := s.live.Load(); l != nil {
		if err := lockContext(ctx, s.historyWriteMu.TryLock); err != nil {
			return nil, err
		}
		if l.tx != nil {
			from, done = l.tx, sync.OnceFunc(s.historyWriteMu.Unlock)
		} else {
			s.historyWriteMu.Unlock()
		}
	}
	rows, err := from.QueryContext(ctx, query, args...)
	if err != nil {
		done()
		return nil, err
	}
	return &newestRows{rows, done}, nil
}

// newestRow is queryNewest's *sql.Row.
type newestRow struct {
	rows *newestRows
	err  error
}

func (s *Store) queryNewestRow(ctx context.Context, query string, args ...any) newestRow {
	rows, err := s.queryNewest(ctx, query, args...)
	return newestRow{rows, err}
}

func (r newestRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	return r.rows.Close()
}
