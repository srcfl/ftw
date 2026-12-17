package state

import (
	"context"
	"database/sql"
)

// writeArchiveBatch runs one step of maintenance. Keep each step small: live
// ticks and readers of the newest rows wait for it.
func (s *Store) writeArchiveBatch(ctx context.Context, write func(context.Context, *sql.Tx) error) error {
	for s.HistoryWriterStatus().behind() {
		if err := pauseMaintenance(ctx); err != nil {
			return err
		}
	}
	full, err := s.tryArchiveBatch(ctx, write)
	if err == nil && full {
		err = s.live.Load().commit()
	}
	return err
}

func (s *Store) tryArchiveBatch(ctx context.Context, write func(context.Context, *sql.Tx) error) (full bool, err error) {
	// Readers may postpone archive writes, but must never make an archive
	// operation wait while holding the live writer mutex.
	if err := lockContext(ctx, s.archiveViewMu.TryLock); err != nil {
		return false, err
	}
	defer s.archiveViewMu.Unlock()
	if err := lockContext(ctx, s.historyWriteMu.TryLock); err != nil {
		return false, err
	}
	defer s.historyWriteMu.Unlock()
	if err := s.changeHistory(ctx, write); err != nil {
		return false, err
	}
	l := s.live.Load()
	return l != nil && l.full(ctx), nil
}
