// Package fullcharge keeps the time since each battery was last full and says
// when it is due a full charge, for the owner's "Full charge at least every
// N days" (batteries.<name>.full_charge_days).
//
// A battery that never reaches 100 % drifts: the BMS balances its cells near
// the top, and sets the charge level right there. In winter FTW's plans can
// leave a battery under the top for weeks. Pylontech's manual asks for a full
// charge every three months, and owners with older packs see the need every
// other week.
//
// This package only keeps the record and the decision. The planner finds the
// cheapest hours (mpc.CheapestFullCharge) and holds them in the plan, and
// dispatch keeps the battery at the top until it is done.
package fullcharge

import (
	"encoding/json"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/internal/state"
)

const (
	// HoldTime is how long a battery is kept at the top for a full charge to
	// count.
	HoldTime = 2 * time.Hour
	// WindowLength is what the planner sets aside: the hold and an hour for
	// a battery that takes the last percent slowly.
	WindowLength = HoldTime + time.Hour
	// maxWindow is the longest a window is stretched for a battery that is
	// close and still on its way.
	maxWindow = 6 * time.Hour
	// stretch is one extension.
	stretch = 30 * time.Minute
	// searchAhead is how long before the due time FTW starts to look for
	// cheap hours. A day of prices always comes out within it.
	searchAhead = 36 * time.Hour
	// enoughPrices is how far ahead prices must reach to choose before a
	// full charge is due.
	enoughPrices = 20 * time.Hour
	// searchAgain is the wait after a search that failed, and noHoursAgain
	// after one that found no hours that reach the top.
	searchAgain  = time.Hour
	noHoursAgain = 3 * time.Hour

	// atTop is how close to full counts as full, and leftTop how far a
	// battery may drop during the hold.
	atTop   = 0.01
	leftTop = 0.02
	// A battery that is told to charge near the top and takes nothing for
	// refusedFor is as full as its BMS lets it get. One high cell stops the
	// charge early in a pack out of balance.
	refusedFrom   = 0.05
	refusedFor    = 10 * time.Minute
	refusedOrderW = 200
	refusedTakesW = 50
	// closeToTop is where stretching a window still makes sense.
	closeToTop = 0.10
	// unseenFor ends a hold for a battery FTW has lost sight of.
	unseenFor = 15 * time.Minute
	// saveEvery limits writes while a battery stays full for days.
	saveEvery = 24 * time.Hour
)

// Battery is one battery as a control tick sees it.
type Battery struct {
	// Driver names the battery, as the owner's setting and stored history do.
	Driver string
	// Device is the hardware's identity (state.ResolveDeviceID), empty until
	// the driver has read it.
	Device string
	Days   int // the owner's setting; 0 is off
	// Ready says FTW controls the battery and its charge level is fresh.
	Ready bool
	SoC   float64
	// Full is the highest level the battery's own device allows, 1 when it
	// reports none.
	Full float64
	// OrderedW is what FTW last ordered and ActualW what the battery does.
	OrderedW, ActualW float64
	// TakesNoCharge is the driver saying that the battery accepts none now.
	TakesNoCharge bool
}

// Record is what is kept for one battery. It is found by the driver's name,
// since the hardware is not known in the first seconds after a start, and
// belongs to Device (identifyLocked).
type Record struct {
	Device string `json:"device,omitempty"`
	// LastFullMs is when the battery last completed a full charge, and
	// LastFullSoC the level it was held at. Zero is never seen.
	LastFullMs  int64   `json:"last_full_ms,omitempty"`
	LastFullSoC float64 `json:"last_full_soc,omitempty"`
	// Failed counts windows in a row that ended without a full charge,
	// ReachedSoC is how far the last one got, and RetryMs when the next may
	// start.
	Failed     int     `json:"failed,omitempty"`
	ReachedSoC float64 `json:"reached_soc,omitempty"`
	RetryMs    int64   `json:"retry_ms,omitempty"`
}

// Window is the planned full charge.
type Window struct {
	mpc.FullChargeWindow
	// ChosenMs is when it was chosen: a full charge after it completes it.
	ChosenMs int64 `json:"chosen_ms"`
}

type stored struct {
	Batteries map[string]Record `json:"batteries"`
	Window    *Window           `json:"window,omitempty"`
}

// live is what one run of FTW knows about a battery, never saved. A restart
// starts the hold over: what the battery did meanwhile is not known.
type live struct {
	battery      Battery
	seen         time.Time
	heldSince    time.Time // when it reached the top it is held at now
	topSoC       float64
	peakSoC      float64 // highest in the current window
	refusedSince time.Time
	savedFullMs  int64
}

// Input is one control tick.
type Input struct {
	Batteries []Battery
	// CanPlan is whether a planner mode runs the batteries on the grid.
	CanPlan bool
	// Blocked is whether an owner's band keeps the planned window from the
	// top.
	Blocked bool
	// PricesUntil is how far the published plan reaches.
	PricesUntil time.Time
}

// Search is a request for the cheapest hours.
type Search struct {
	Drivers []string
	By      time.Time
}

// Output is what the caller does after a tick.
type Output struct {
	// Search is set when hours are to be chosen. The caller answers with
	// Found.
	Search *Search
	// Unknown is batteries with no record yet. The caller answers with Seed.
	Unknown []Battery
	// WindowChanged asks for SetFullCharge and a new plan, Save for the
	// record to be stored.
	WindowChanged, Save bool
}

// Keeper holds the records and the planned window. It is safe for concurrent
// use.
type Keeper struct {
	mu         sync.Mutex
	records    map[string]Record
	window     *Window
	live       map[string]*live
	searching  bool
	nextSearch time.Time
	noHours    bool // the last search found no hours that reach the top
	started    time.Time
}

// New restores a keeper from what Stored returned earlier. An unreadable
// record starts over.
func New(raw string) *Keeper {
	k := &Keeper{records: map[string]Record{}, live: map[string]*live{}}
	if raw == "" {
		return k
	}
	var s stored
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		slog.Warn("full charge: ignoring the stored record", "err", err)
		return k
	}
	if s.Batteries != nil {
		k.records = s.Batteries
	}
	k.window = s.Window
	return k
}

// Stored is the record to keep across a restart.
func (k *Keeper) Stored() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	raw, err := json.Marshal(stored{Batteries: k.records, Window: k.window})
	if err != nil {
		slog.Error("full charge: record not stored", "err", err)
		return ""
	}
	return string(raw)
}

// Window is the planned full charge for the planner, nil when there is none.
func (k *Keeper) Window() *mpc.FullChargeWindow {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.window == nil {
		return nil
	}
	w := k.window.FullChargeWindow
	w.Drivers = slices.Clone(w.Drivers)
	return &w
}

// Seed gives a battery without a record the time stored history last shows
// it full; the zero time is never.
func (k *Keeper) Seed(driver string, lastFull time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.records[driver]; ok {
		return
	}
	r := Record{}
	if !lastFull.IsZero() {
		r.LastFullMs, r.LastFullSoC = lastFull.UnixMilli(), 1
	}
	k.records[driver] = r
}

// Found answers a Search. A nil window is a search that found none; noHours
// says it looked and no start reaches the top. It reports whether the window
// is taken: the setting can have been turned off meanwhile.
func (k *Keeper) Found(w *mpc.FullChargeWindow, noHours bool, now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.searching = false
	k.noHours = noHours
	if w == nil || k.window != nil || len(k.dueLocked(now)) == 0 {
		k.nextSearch = now.Add(searchAgain)
		if noHours {
			k.nextSearch = now.Add(noHoursAgain)
		}
		return false
	}
	k.window = &Window{FullChargeWindow: *w, ChosenMs: now.UnixMilli()}
	for _, l := range k.live {
		l.peakSoC = 0
	}
	return true
}

// Holds is the batteries in the planned window that are not done: their
// ceiling is lifted to the top. The value says whether the battery is also
// kept from discharging now.
func (k *Keeper) Holds(now time.Time) map[string]bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.window == nil {
		return nil
	}
	ms := now.UnixMilli()
	out := map[string]bool{}
	for _, l := range k.live {
		if k.inWindowLocked(l) && !k.doneLocked(l.battery.Driver) {
			out[l.battery.Driver] = ms >= k.window.FromMs && ms < k.window.UntilMs
		}
	}
	return out
}

// Step takes one control tick.
func (k *Keeper) Step(now time.Time, in Input) Output {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out Output
	if k.started.IsZero() {
		k.started = now
	}
	k.updateLocked(now, in.Batteries, &out)
	k.stepWindowLocked(now, in, &out)
	if k.window != nil || k.searching || !in.CanPlan || len(out.Unknown) > 0 || now.Before(k.nextSearch) {
		return out
	}
	due := k.dueLocked(now)
	if len(due) == 0 {
		return out
	}
	by := time.UnixMilli(math.MaxInt64)
	for _, l := range due {
		if at := k.dueAtLocked(l); at.Before(by) {
			by = at
		}
	}
	// Before it is due, wait for a day of prices rather than take the best
	// of a short evening.
	if by.After(now) && in.PricesUntil.Before(by) && in.PricesUntil.Before(now.Add(enoughPrices)) {
		return out
	}
	if !in.PricesUntil.After(now) {
		return out
	}
	k.searching = true
	search := Search{By: by}
	// Every battery with the setting takes part, so one window does for all.
	for _, l := range k.live {
		if l.battery.Days > 0 && l.battery.Ready {
			search.Drivers = append(search.Drivers, l.battery.Driver)
		}
	}
	slices.Sort(search.Drivers)
	out.Search = &search
	return out
}

// identifyLocked makes sure a record is this hardware's: a replaced battery
// starts over, and one whose driver was renamed takes its record along. It
// reports whether the record changed. An address can move to other hardware,
// so an identity made of one says nothing.
func (k *Keeper) identifyLocked(l *live, rec *Record, configured []Battery) bool {
	id := l.battery.Device
	if id == "" || id == rec.Device || strings.HasPrefix(id, "ep:") {
		return false
	}
	switch {
	case state.RelateDeviceIDs(rec.Device, id) == state.DeviceIDConflict:
		slog.Info("full charge: other hardware than before, starting over", "driver", l.battery.Driver)
		*rec = Record{}
		l.heldSince = time.Time{}
	case rec.Device != "" && strings.HasPrefix(id, "mac:"):
		return false // the serial number is not read yet
	}
	rec.Device = id
	for name, other := range k.records {
		if other.Device != id || slices.ContainsFunc(configured, func(b Battery) bool { return b.Driver == name }) {
			continue
		}
		if other.LastFullMs > rec.LastFullMs {
			*rec = other
		}
		delete(k.records, name)
	}
	return true
}

func (k *Keeper) updateLocked(now time.Time, batteries []Battery, out *Output) {
	present := map[string]bool{}
	for _, b := range batteries {
		if b.Driver == "" || b.Days <= 0 {
			continue
		}
		present[b.Driver] = true
		l := k.live[b.Driver]
		if l == nil {
			l = &live{seen: now}
			k.live[b.Driver] = l
		}
		l.battery = b
		rec, known := k.records[b.Driver]
		if !known {
			out.Unknown = append(out.Unknown, b)
			continue
		}
		if k.identifyLocked(l, &rec, batteries) {
			k.records[b.Driver] = rec
			out.Save = true
		}
		// Nobody saw the battery stay at the top, or the clock was set.
		if now.Sub(l.seen).Abs() > unseenFor {
			l.heldSince = time.Time{}
		}
		if !b.Ready {
			continue
		}
		l.seen = now
		l.peakSoC = max(l.peakSoC, b.SoC)
		if k.trackLocked(now, l, &rec) {
			out.Save = true
		}
		k.records[b.Driver] = rec
	}
	for name := range k.live {
		if !present[name] {
			delete(k.live, name)
		}
	}
}

// trackLocked follows one battery at and off the top, and reports whether
// there is something to save.
func (k *Keeper) trackLocked(now time.Time, l *live, rec *Record) (save bool) {
	b := l.battery
	refusing := b.SoC >= b.Full-refusedFrom && math.Abs(b.ActualW) < refusedTakesW &&
		(b.OrderedW >= refusedOrderW || b.TakesNoCharge)
	if !refusing {
		l.refusedSince = time.Time{}
	} else if l.refusedSince.IsZero() {
		l.refusedSince = now
	}
	top := b.SoC >= b.Full-atTop-1e-9 || refusing && now.Sub(l.refusedSince) >= refusedFor

	if l.heldSince.IsZero() {
		if top {
			l.heldSince, l.topSoC = now, b.SoC
		}
		return false
	}
	l.topSoC = max(l.topSoC, b.SoC)
	if b.SoC < l.topSoC-leftTop-1e-9 {
		l.heldSince = time.Time{}
		return false
	}
	if now.Sub(l.heldSince) < HoldTime {
		return false
	}
	first := rec.LastFullMs < l.heldSince.UnixMilli()
	rec.LastFullMs, rec.LastFullSoC = now.UnixMilli(), l.topSoC
	rec.Failed, rec.RetryMs, rec.ReachedSoC = 0, 0, 0
	if first {
		slog.Info("full charge done", "driver", b.Driver, "soc", l.topSoC,
			"held_since", l.heldSince.UTC())
	}
	if first || rec.LastFullMs-l.savedFullMs >= saveEvery.Milliseconds() {
		l.savedFullMs = rec.LastFullMs
		return true
	}
	return false
}

func (k *Keeper) stepWindowLocked(now time.Time, in Input, out *Output) {
	if k.window == nil {
		return
	}
	drop := func(why string) {
		slog.Info("full charge window dropped", "reason", why)
		k.window = nil
		out.WindowChanged, out.Save = true, true
	}
	if !in.CanPlan {
		drop("no planner mode runs the batteries on the grid")
		return
	}
	if in.Blocked {
		drop("an owner's band keeps the battery lower")
		return
	}
	var left []*live
	taking := 0
	for _, l := range k.live {
		if !k.inWindowLocked(l) {
			continue
		}
		taking++
		if !k.doneLocked(l.battery.Driver) {
			left = append(left, l)
		}
	}
	if taking == 0 {
		// The tick after a start has no batteries yet; the window's end
		// clears it if none come back.
		if len(in.Batteries) > 0 || now.UnixMilli() >= k.window.UntilMs {
			drop("no battery with the setting takes part")
		}
		return
	}
	if len(left) == 0 {
		k.window = nil
		out.WindowChanged, out.Save = true, true
		return
	}
	// The planner holds the batteries the window names. One that is done, or
	// whose setting was turned off, leaves it and is planned as usual.
	if len(left) < len(k.window.Drivers) {
		k.window.Drivers = nil
		for _, l := range left {
			k.window.Drivers = append(k.window.Drivers, l.battery.Driver)
		}
		slices.Sort(k.window.Drivers)
		out.WindowChanged, out.Save = true, true
	}
	if now.UnixMilli() < k.window.UntilMs {
		return
	}
	if k.started.UnixMilli() >= k.window.UntilMs {
		drop("FTW was not running when it ended")
		return
	}
	if now.Sub(time.UnixMilli(k.window.FromMs))+stretch <= maxWindow &&
		slices.ContainsFunc(left, func(l *live) bool {
			return l.battery.Ready && l.battery.SoC >= l.battery.Full-closeToTop
		}) {
		k.window.UntilMs = now.Add(stretch).Truncate(time.Minute).UnixMilli()
		out.WindowChanged, out.Save = true, true
		return
	}
	for _, l := range left {
		rec := k.records[l.battery.Driver]
		rec.Failed++
		rec.ReachedSoC = l.peakSoC
		days := min(1<<min(rec.Failed-1, 10), max(1, l.battery.Days))
		rec.RetryMs = now.Add(time.Duration(days) * 24 * time.Hour).UnixMilli()
		k.records[l.battery.Driver] = rec
		slog.Warn("full charge not reached", "driver", l.battery.Driver, "reached_soc", l.peakSoC,
			"failed", rec.Failed, "retry", time.UnixMilli(rec.RetryMs).UTC())
	}
	k.window = nil
	out.WindowChanged, out.Save = true, true
}

func (k *Keeper) inWindowLocked(l *live) bool {
	return slices.Contains(k.window.Drivers, l.battery.Driver)
}

func (k *Keeper) doneLocked(driver string) bool {
	return k.window != nil && k.records[driver].LastFullMs >= k.window.ChosenMs
}

func (k *Keeper) dueAtLocked(l *live) time.Time {
	rec := k.records[l.battery.Driver]
	if rec.LastFullMs == 0 {
		return time.UnixMilli(rec.RetryMs)
	}
	due := time.UnixMilli(rec.LastFullMs).Add(time.Duration(l.battery.Days) * 24 * time.Hour)
	if retry := time.UnixMilli(rec.RetryMs); retry.After(due) {
		return retry
	}
	return due
}

// dueLocked is the batteries to find hours for now.
func (k *Keeper) dueLocked(now time.Time) []*live {
	var out []*live
	for name, l := range k.live {
		rec, known := k.records[name]
		if known && l.battery.Ready && now.UnixMilli() >= rec.RetryMs && !now.Before(k.dueAtLocked(l).Add(-searchAhead)) {
			out = append(out, l)
		}
	}
	return out
}

// Status is one battery's full charge for the API.
type Status struct {
	Driver string `json:"driver"`
	Days   int    `json:"days"`
	// State is one of the State constants.
	State string `json:"state"`
	// LastFullMs is null when FTW has never seen the battery full.
	LastFullMs  *int64  `json:"last_full_ms"`
	LastFullSoC float64 `json:"last_full_soc,omitempty"`
	// DueMs is null for one never seen full: it is due now.
	DueMs *int64 `json:"due_ms"`
	// FromMs, UntilMs and CostOre are the planned window.
	FromMs  *int64   `json:"from_ms,omitempty"`
	UntilMs *int64   `json:"until_ms,omitempty"`
	CostOre *float64 `json:"cost_ore,omitempty"`
	// HeldMs is how long the battery has been at the top, of HoldMs.
	HeldMs int64 `json:"held_ms,omitempty"`
	HoldMs int64 `json:"hold_ms"`
	// Failed, ReachedSoC and RetryMs describe the last window that ended
	// without a full charge.
	Failed     int     `json:"failed,omitempty"`
	ReachedSoC float64 `json:"reached_soc,omitempty"`
	RetryMs    *int64  `json:"retry_ms,omitempty"`
}

const (
	StateNotDue   = "not_due"  // nothing to do until DueMs
	StateLooking  = "looking"  // due, hours not chosen yet
	StateNoHours  = "no_hours" // due, and no hours in the plan reach the top
	StateNoPlan   = "no_plan"  // due, and no planner mode runs the batteries
	StatePlanned  = "planned"
	StateCharging = "charging" // in the window, not at the top yet
	StateHolding  = "holding"
	StateRetry    = "retry" // the last window failed; waiting for RetryMs
)

// Status is every battery with the setting on, by driver name.
func (k *Keeper) Status(now time.Time, canPlan bool) []Status {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := []Status{}
	ms := func(v int64) *int64 { return &v }
	for _, name := range slices.Sorted(maps.Keys(k.live)) {
		l := k.live[name]
		rec, known := k.records[name]
		s := Status{Driver: name, Days: l.battery.Days, HoldMs: HoldTime.Milliseconds(),
			Failed: rec.Failed, ReachedSoC: rec.ReachedSoC, State: StateNotDue}
		if rec.LastFullMs != 0 {
			s.LastFullMs, s.LastFullSoC = ms(rec.LastFullMs), rec.LastFullSoC
		}
		if at := k.dueAtLocked(l).UnixMilli(); known && at > 0 {
			s.DueMs = ms(at)
		}
		if rec.RetryMs > now.UnixMilli() {
			s.RetryMs = ms(rec.RetryMs)
		}
		if !l.heldSince.IsZero() {
			s.HeldMs = max(0, now.Sub(l.heldSince).Milliseconds())
		}
		switch {
		case k.window != nil && k.inWindowLocked(l) && !k.doneLocked(name):
			w := k.window
			cost := w.CostOre
			s.FromMs, s.UntilMs, s.CostOre = ms(w.FromMs), ms(w.UntilMs), &cost
			switch {
			case !l.heldSince.IsZero():
				s.State = StateHolding
			case now.UnixMilli() >= w.FromMs:
				s.State = StateCharging
			default:
				s.State = StatePlanned
			}
		case s.RetryMs != nil:
			s.State = StateRetry
		case known && now.Before(k.dueAtLocked(l)):
		case !canPlan:
			s.State = StateNoPlan
		case k.noHours:
			s.State = StateNoHours
		default:
			s.State = StateLooking
		}
		out = append(out, s)
	}
	return out
}
