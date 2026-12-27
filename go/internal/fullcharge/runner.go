package fullcharge

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
	"github.com/srcfl/ftw/go/internal/telemetry"
)

// stateKey keeps the records and the planned window across a restart.
const stateKey = "battery_full_charge"

const (
	// MinDays and MaxDays bound the owner's interval.
	MinDays, MaxDays = 7, 180
	// historySpan is how far back stored history is searched for a battery's
	// last full charge: the longest interval an owner can pick. It is read
	// historyPart at a time, latest first.
	historySpan = MaxDays * 24 * time.Hour
	historyPart = 30 * 24 * time.Hour
	// searchTimeout bounds one search for the cheapest hours. It takes under
	// a second on a desktop; an older box gets time.
	searchTimeout = 2 * time.Minute
	// fullInHistory is the level that counts as full in an hour of history.
	fullInHistory = 0.985
)

// Runner connects a Keeper to the running site: the control tick feeds it,
// the planner finds and holds the hours, and state.db keeps the record.
type Runner struct {
	*Keeper
	ctx  context.Context
	stop context.CancelFunc
	mpc  *mpc.Service
	st   *state.Store
	work sync.WaitGroup
	busy chan struct{} // one search or lookup at a time
	// nextLookUp is when a history read that failed is tried again. Only
	// the holder of busy touches it.
	nextLookUp time.Time
	// handing keeps the planner's window and the stored record in step with
	// the keeper: the tick and a search hand over at the same time, and the
	// last to do it must have read the latest.
	handing sync.Mutex
}

// NewRunner restores the stored record and gives a planned window back to the
// planner. svc is nil on a site without a planner.
func NewRunner(ctx context.Context, st *state.Store, svc *mpc.Service) *Runner {
	raw, _ := st.LoadConfig(stateKey)
	r := &Runner{Keeper: New(raw), mpc: svc, st: st, busy: make(chan struct{}, 1)}
	r.ctx, r.stop = context.WithCancel(ctx)
	if svc != nil {
		svc.SetFullCharge(r.Window())
	}
	return r
}

// Close stops work off the control tick and returns when it is done.
func (r *Runner) Close() {
	r.stop()
	r.work.Wait()
}

// ReadBattery is one battery as telemetry shows it now. days is the owner's
// setting and orderedW FTW's last order.
func ReadBattery(tel *telemetry.Store, driver string, days int, orderedW float64, now time.Time) Battery {
	b := Battery{Driver: driver, Days: days, Full: 1, OrderedW: orderedW}
	if r, ok := tel.ControllableBattery(driver, now); ok {
		b.Ready, b.SoC, b.ActualW, b.Full, b.TakesNoCharge = true, r.SoC, r.W, r.Ceiling, r.TakesNoCharge
	}
	return b
}

// Tick takes one control tick and starts the work it asks for. plannerRuns is
// whether a planner mode runs the batteries on the grid.
func (r *Runner) Tick(now time.Time, batteries []Battery, plannerRuns bool) {
	in := Input{Batteries: batteries, CanPlan: plannerRuns && r.mpc != nil}
	if r.mpc != nil {
		in.PricesUntil = r.mpc.PlannedUntil()
		if w := r.Window(); w != nil {
			in.Blocked = r.mpc.FullChargeBlocked(*w, now)
		}
	}
	out := r.Step(now, in)
	if out.WindowChanged {
		r.replan()
	}
	if out.Save {
		r.save()
	}
	if len(out.Unknown) > 0 {
		r.start(func() { r.lookUp(out.Unknown, now) })
	}
	if out.Search != nil {
		search := *out.Search
		if !r.start(func() { r.search(search, now) }) {
			r.Found(nil, false, now)
		}
	}
}

// start runs work off the control tick, one at a time, and reports whether
// it did.
func (r *Runner) start(work func()) bool {
	select {
	case r.busy <- struct{}{}:
	default:
		return false
	}
	r.work.Add(1)
	go func() {
		defer r.work.Done()
		defer func() { <-r.busy }()
		work()
	}()
	return true
}

// replan hands the window to the planner and asks for a plan with it.
func (r *Runner) replan() {
	if r.mpc != nil {
		r.handing.Lock()
		r.mpc.SetFullCharge(r.Window())
		r.handing.Unlock()
		r.mpc.RequestReplan("full_charge")
	}
}

func (r *Runner) save() {
	r.handing.Lock()
	defer r.handing.Unlock()
	if raw := r.Stored(); raw != "" {
		if err := r.st.SaveConfig(stateKey, raw); err != nil {
			slog.Warn("full charge: record not saved", "err", err)
		}
	}
}

func (r *Runner) search(s Search, now time.Time) {
	ctx, cancel := context.WithTimeout(r.ctx, searchTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			slog.Error("full charge: search panicked", "panic", p)
			r.Found(nil, false, now)
		}
	}()
	w, err := r.mpc.CheapestFullCharge(ctx, s.Drivers, WindowLength, s.By, now)
	if err != nil {
		slog.Info("full charge due, no hours chosen", "drivers", s.Drivers, "err", err)
		r.Found(nil, errors.Is(err, mpc.ErrNoFullChargeWindow), now)
		return
	}
	if r.Found(&w, false, now) {
		slog.Info("full charge planned", "drivers", w.Drivers, "from", time.UnixMilli(w.FromMs).UTC(),
			"until", time.UnixMilli(w.UntilMs).UTC(), "cost_ore", w.CostOre)
		r.replan()
		r.save()
	}
}

// lookUp finds each battery's last full charge in stored history, so turning
// the setting on does not charge a battery that was full yesterday. One whose
// history cannot be read stays unknown and is tried again later.
func (r *Runner) lookUp(batteries []Battery, now time.Time) {
	if now.Before(r.nextLookUp) {
		return
	}
	for _, b := range batteries {
		last, err := r.lastFull(b.Driver, now)
		if err != nil {
			slog.Warn("full charge: history not read", "driver", b.Driver, "err", err)
			r.nextLookUp = now.Add(searchAgain)
			continue
		}
		slog.Info("full charge: looked for the last one in stored history", "driver", b.Driver, "found", !last.IsZero(), "at", last.UTC())
		r.Seed(b.Driver, last)
		r.save()
	}
}

func (r *Runner) lastFull(driver string, now time.Time) (time.Time, error) {
	for ago := time.Duration(0); ago < historySpan; ago += historyPart {
		until := now.Add(-ago)
		if ago > 0 {
			until = until.Add(2 * time.Hour) // a full charge across two parts
		}
		from := now.Add(-ago - historyPart)
		points, err := r.st.LoadSeriesBucketsContext(r.ctx, driver, telemetry.DerBattery.String()+"_soc",
			from.UnixMilli(), until.UnixMilli(), int(until.Sub(from)/time.Hour))
		if err != nil {
			return time.Time{}, err
		}
		if last := lastFullIn(points); !last.IsZero() {
			return last, nil
		}
	}
	return time.Time{}, nil
}

// lastFullIn is the end of the latest stretch of hourly charge levels, two
// hours or more, that stayed at the top.
func lastFullIn(points []state.SeriesPoint) time.Time {
	var last time.Time
	run, previous := 0, int64(0)
	for _, p := range points {
		level := p.Min
		if level > 1.5 { // stored in percent
			level /= 100
		}
		if level < fullInHistory {
			run = 0
			continue
		}
		if run > 0 && p.TsMs-previous > (2*time.Hour).Milliseconds() {
			run = 0
		}
		run, previous = run+1, p.TsMs
		if run >= 2 {
			last = time.UnixMilli(p.TsMs)
		}
	}
	return last
}
