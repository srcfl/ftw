package main

import (
	"github.com/srcfl/ftw/go/internal/appproto"
	"github.com/srcfl/ftw/go/internal/diskcheck"
	"github.com/srcfl/ftw/go/internal/state"
)

// cardHelp is where an owner reads how to back up and move to a new card.
const cardHelp = "https://github.com/srcfl/ftw/blob/master/docs/backup-and-restore.md#when-ftw-reports-damage-on-the-disk"

// storageHealth tells an assistant, in words for the owner, that the box
// cannot keep what it measures: /api/health's degraded writer and disk check,
// which health.get otherwise leaves out.
func storageHealth(writer func() state.HistoryWriterStatus, disk func() diskcheck.Report) func() *appproto.HealthStorage {
	return func() *appproto.HealthStorage {
		if w := writer(); w.LastError != "" || w.Stuck() {
			since := w.FailingSinceMS
			if since == 0 {
				since = w.BusySinceMS
			}
			return &appproto.HealthStorage{
				State:   appproto.StorageFailing,
				SinceMs: since,
				Says:    "FTW cannot save new readings: the memory card or disk does not take writes. Control keeps running, and FTW keeps the newest readings in memory to save once the card works again.",
				Do:      "If this lasts or comes back, the memory card may be failing. Make a full backup to another disk and replace the card: " + cardHelp + ". logs_tail shows the error.",
			}
		}
		if disk != nil {
			if r := disk(); r.Status == diskcheck.StatusDamaged {
				return &appproto.HealthStorage{
					State:   appproto.StorageDamaged,
					SinceMs: r.CheckedAtMs,
					Says:    "The disk check found damage: " + r.Summary,
					Do:      "Make a full backup to another disk and replace the card: " + cardHelp + ".",
				}
			}
		}
		return nil
	}
}
