package ocpp

import (
	"log/slog"
	"sync"
	"time"
)

// repeatLogEvery is how often a line that keeps repeating unchanged is still
// written at Info. A charger is commanded on every control tick, a few
// seconds apart; one line per tick filled the log and wore the SD card.
const repeatLogEvery = 10 * time.Minute

// logGate writes a repeating line at Info when it is new, when its state
// changes, or once per repeatLogEvery with the number of repeats it held
// back; the repeats in between go to Debug.
type logGate struct {
	mu   sync.Mutex
	seen map[string]gateEntry
}

type gateEntry struct {
	state string
	at    time.Time
	quiet int
}

// level answers how to log line about state now, and how many identical
// lines were sent to Debug since the last Info one.
func (g *logGate) level(line, state string, now time.Time) (slog.Level, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seen == nil {
		g.seen = map[string]gateEntry{}
	}
	e, ok := g.seen[line]
	if ok && e.state == state && now.Sub(e.at) < repeatLogEvery && !now.Before(e.at) {
		e.quiet++
		g.seen[line] = e
		return slog.LevelDebug, 0
	}
	g.seen[line] = gateEntry{state: state, at: now}
	return slog.LevelInfo, e.quiet
}
