package state

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

const archiveWriteTimeout = time.Second

// errArchiveLock marks a batch that never began, because a chart read or a live
// commit held the history for all of archiveWriteTimeout.
var errArchiveLock = errors.New("a chart read or a live commit held the history")

// archiveBlocked says whether other work kept a batch from being stored. A
// smaller one would wait as long, so the same batch goes again until ctx ends.
func archiveBlocked(err error) bool {
	return historyWriteBusy(err) || errors.Is(err, errArchiveLock)
}

// Maintenance must yield the writer mutex instead of spending the live
// commit's entire budget in SQLite's busy handler. Only the reserved
// connection uses a zero busy timeout; restore it before returning to the pool.
func (s *Store) writeArchiveBatch(ctx context.Context, write func(context.Context, *sql.Tx) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !s.HistoryWriterStatus().behind() {
			err := s.tryArchiveBatch(ctx, nil, write)
			if !archiveBlocked(err) {
				return err
			}
		}
		// No transaction, reader lock or writer mutex survives this pause.
		if err := pauseMaintenance(ctx); err != nil {
			return err
		}
	}
}

func (s *Store) tryArchiveBatch(parent context.Context, prepare, write func(context.Context, *sql.Tx) error) (err error) {
	timing := newHistoryWriteTiming("connection")
	conn, err := s.history.Conn(parent)
	if err != nil {
		return timing.failure(err)
	}
	var busyMS int
	var tx *sql.Tx
	var restoreBusy, viewLocked, writerLocked bool
	defer func() {
		// Capture the operation before rollback, busy-timeout restoration and
		// connection close. Those cleanup steps keep their existing order.
		err = timing.failure(err)
		if tx != nil {
			_ = tx.Rollback()
		}
		if restoreBusy {
			restore, done := context.WithTimeout(context.Background(), time.Second)
			if _, err := conn.ExecContext(restore, fmt.Sprintf("PRAGMA busy_timeout=%d", busyMS)); err != nil {
				// Never lend changed lock behaviour to live work.
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
			done()
		}
		// ErrTxDone can precede SQLite's automatic rollback. Close waits
		// for that rollback before another live or archive writer can enter.
		_ = conn.Close()
		if writerLocked {
			s.historyWriteMu.Unlock()
		}
		if viewLocked {
			s.archiveViewMu.Unlock()
		}
	}()
	timing.next("busy_timeout")
	if err := conn.QueryRowContext(parent, `PRAGMA busy_timeout`).Scan(&busyMS); err != nil {
		return err
	}
	restoreBusy = true
	if _, err := conn.ExecContext(parent, `PRAGMA busy_timeout=0`); err != nil {
		return err
	}
	txCtx, cancelTx := context.WithCancel(parent)
	defer cancelTx()
	timing.next("begin")
	tx, err = conn.BeginTx(txCtx, nil)
	if err != nil {
		return err
	}
	if prepare != nil {
		timing.next("prepare")
		readCtx, cancel := context.WithTimeout(parent, 30*time.Second)
		err := prepare(readCtx, tx)
		cancel()
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(parent, archiveWriteTimeout)
	defer cancel()
	// Tx.Commit uses the context from BeginTx. Arm its deadline only after
	// preparation, so the same short budget also covers the durable commit.
	stopDeadline := context.AfterFunc(ctx, cancelTx)
	defer stopDeadline()
	// Readers may postpone archive writes, but must never make an archive
	// operation wait while holding the live writer mutex.
	timing.next("archive_view_lock")
	if err := lockContext(ctx, s.archiveViewMu.TryLock); err != nil {
		return fmt.Errorf("%w: %w", errArchiveLock, err)
	}
	viewLocked = true
	timing.next("writer_lock")
	if err := lockContext(ctx, s.historyWriteMu.TryLock); err != nil {
		return fmt.Errorf("%w: %w", errArchiveLock, err)
	}
	writerLocked = true
	timing.next("write")
	if err := write(ctx, tx); err != nil {
		return err
	}
	timing.next("commit")
	err = tx.Commit()
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
