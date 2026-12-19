package main

import (
	"context"
	"time"

	"github.com/srcfl/ftw/go/internal/events"
	"github.com/srcfl/ftw/go/internal/state"
)

// cardFaultNotice is how long history.db refuses writes before the owner is
// told: a busy card can refuse one save, a failing one refuses them all.
const cardFaultNotice = 2 * time.Minute

// cardFaultWords tell the owner what a card that refuses writes means.
const cardFaultWords = "FTW cannot save new readings: the memory card does not take writes, and it may be failing. " +
	"Control keeps running. Make a full backup to another disk and replace the card if this lasts or comes back."

// cardWatch tells the owner once per fault that the card refuses writes, by
// the disk_damaged notice the nightly disk check also uses.
type cardWatch struct{ told bool }

// check reports whether to tell the owner now.
func (c *cardWatch) check(now time.Time, w state.HistoryWriterStatus) bool {
	if w.LastError == "" || w.FailingSinceMS == 0 {
		c.told = false
		return false
	}
	if c.told || now.UnixMilli()-w.FailingSinceMS < cardFaultNotice.Milliseconds() {
		return false
	}
	c.told = true
	return true
}

func watchCard(ctx context.Context, writer func() state.HistoryWriterStatus, bus *events.Bus) {
	var c cardWatch
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if c.check(now, writer()) {
				bus.Publish(events.DiskDamaged{Summary: cardFaultWords, At: now})
			}
		}
	}
}
