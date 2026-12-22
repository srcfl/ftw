package appproto

import (
	"sort"
	"sync"
)

// CmdRetentionMs is how long a command id is remembered.
//
// Twenty-four hours. Long enough that a phone which lost its connection
// mid-command and retried the next morning gets the original outcome back
// instead of acting a second time; short enough that the table stays small.
// Measured in box uptime like everything else here.
const CmdRetentionMs int64 = 24 * 60 * 60 * 1000

// LeaseMs is how long a dispatcher lease stays valid.
const LeaseMs int64 = 15 * 60 * 1000

// opSpec is what an operation needs before it may run.
type opSpec struct {
	// scope the grant must carry.
	scope string
	// dispatchWrite marks operations that move energy. Those are refused
	// while the box's own dispatch gate is blocked — the safety invariant
	// is that stale meter data stops dispatch, and an operation that would
	// dispatch must not slip past it through a different door.
	//
	// Setting the site mode is deliberately not one of these. The mode is
	// state the box holds; the dispatch gate already refuses to act on it
	// until the meter is back, and refusing the mode change too would leave
	// a user unable to pick a safer strategy precisely when a meter is sick.
	dispatchWrite bool
}

// defaultOps is every operation this box will accept. A handler holds its own
// copy so nothing rewrites a package-wide table underneath a live session.
func defaultOps() map[string]opSpec {
	return map[string]opSpec{
		OpSetMode: {scope: ScopeModeWrite, dispatchWrite: false},
		// Household planner prefs can switch which planner mode is driving,
		// which is state the box holds. The plan that comes out of them still
		// meets the dispatch gate before anything moves, so a sick meter must
		// not lock the household out of holding more reserve.
		OpPlannerPrefsSet: {scope: ScopeModeWrite, dispatchWrite: false},
		// The household clock is setup the box holds, and a goal read on the
		// wrong clock is wrong whatever the meter says.
		OpSiteTimeZonePropose: {scope: ScopeSetupWrite, dispatchWrite: false},
		// A standby's takeover moves control of the home, so it needs the
		// dispatch scope. It cannot wait for the dispatch gate: a standby
		// that holds keeps that gate shut until it takes over.
		OpStandbySet: {scope: ScopeDispatchWrite, dispatchWrite: false},
		// The loadpoint pair moves energy — a manual hold commands the
		// charger and a boost opens the battery-to-EV path — so both sit
		// behind the dispatch gate. A box with no loadpoint controller
		// answers E_UNAVAILABLE, the session's word for the HTTP 503 the
		// same routes give.
		OpLoadpointHold:  {scope: ScopeDispatchWrite, dispatchWrite: true},
		OpLoadpointBoost: {scope: ScopeDispatchWrite, dispatchWrite: true},
		// So do a battery or solar hold and the battery's self-test.
		OpBatteryHold:          {scope: ScopeDispatchWrite, dispatchWrite: true},
		OpPVHold:               {scope: ScopeDispatchWrite, dispatchWrite: true},
		OpBatterySelfTestStart: {scope: ScopeDispatchWrite, dispatchWrite: true},
		// The limits are state the box holds, and a sick meter is no reason
		// to keep a limit too high.
		OpSiteLimitsSet: {scope: ScopeDispatchWrite, dispatchWrite: false},
		// The two loadpoint settings carry the same scope — their HTTP
		// routes are priced Actuate, and a viewer must not change what the
		// car may draw — but not the dispatch gate, for the mode's reason:
		// each is state the box holds, and the planner output it reshapes
		// still meets the gate before anything moves. Refusing a corrected
		// charge level or a PV-only toggle while a meter is sick would keep
		// the plan wrong for exactly as long as the box cannot act on it.
		OpLoadpointSoCSet:         {scope: ScopeDispatchWrite, dispatchWrite: false},
		OpLoadpointSurplusOnlySet: {scope: ScopeDispatchWrite, dispatchWrite: false},
		// Cars (docs/cars.md). A car's goal, its level and which car is on a
		// charger are a phone's to set, as the charger settings above are,
		// and for the same reason none waits for the dispatch gate. The list
		// of cars is the owner's alone: ftw.cars.write is in no other role.
		OpBatteryGoalSet:    {scope: ScopeDispatchWrite},
		OpBatteryReserveSet: {scope: ScopeDispatchWrite},
		OpBatterySocBandSet: {scope: ScopeDispatchWrite},
		OpCarGoalSet:        {scope: ScopeDispatchWrite, dispatchWrite: false},
		OpCarSoCSet:         {scope: ScopeDispatchWrite, dispatchWrite: false},
		OpSessionCarSet:     {scope: ScopeDispatchWrite, dispatchWrite: false},
		OpCarAdd:            {scope: ScopeCarsWrite, dispatchWrite: false},
		OpCarUpdate:         {scope: ScopeCarsWrite, dispatchWrite: false},
		OpCarRemove:         {scope: ScopeCarsWrite, dispatchWrite: false},
	}
}

// cmdRecord is one remembered outcome.
type cmdRecord struct {
	ack CmdAck
	// result is nil until the driver has read the value back. A retry
	// arriving in that window gets the ack again and keeps waiting, which
	// is the truth: the box has the intent and the hardware has not
	// confirmed.
	result   *CmdResult
	storedAt int64
}

// cmdKey names one intent: the device at the root of the caller's enrolment
// and the command id that device minted. Two devices may mint the same id, and
// each still means its own intent.
type cmdKey struct {
	root  string
	cmdID string
}

// CmdLogPerRoot caps how many command ids one root device keeps.
//
// A person sends a few commands a day, and a slider a few a second while it
// moves. A thousand in a day is far above both. The cap bounds memory when one
// enrolled device floods the box, and it evicts only that device's oldest
// ids, so no device can push another's out of the log.
const CmdLogPerRoot = 1024

// CmdLog is the box's idempotency table.
//
// One per box, shared by every app session. A session lives as long as its
// socket, and a phone that loses its socket mid-command retries in a new one;
// a table that died with the first session would let that retry act again.
// Kept in memory and measured in box uptime, as every age here is.
type CmdLog struct {
	mu      sync.Mutex
	entries map[cmdKey]*cmdRecord
}

// NewCmdLog makes an empty table.
func NewCmdLog() *CmdLog {
	return &CmdLog{entries: make(map[cmdKey]*cmdRecord)}
}

// lookup returns a remembered outcome, if the box has seen this id from this
// root device before.
func (l *CmdLog) lookup(root, cmdID string) (*cmdRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.entries[cmdKey{root, cmdID}]
	if !ok {
		return nil, false
	}
	copied := *rec
	return &copied, true
}

// remember stores an ack unless the id is already there, and prunes anything
// past the retention window.
//
// Two sessions of one root device can pass lookup with the same id at the same
// moment. Only the first to get here stores its ack and may act; the other
// receives the stored record and must replay it instead.
func (l *CmdLog) remember(root, cmdID string, ack CmdAck, uptimeMs int64) (*cmdRecord, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	for k, rec := range l.entries {
		if uptimeMs-rec.storedAt > CmdRetentionMs {
			delete(l.entries, k)
		}
	}

	key := cmdKey{root, cmdID}
	if rec, ok := l.entries[key]; ok {
		copied := *rec
		return &copied, false
	}
	l.entries[key] = &cmdRecord{ack: ack, storedAt: uptimeMs}
	l.capRoot(key)
	return nil, true
}

// capRoot drops one root device's oldest id, other than the one just stored,
// when that device holds more than CmdLogPerRoot. Ids arrive one at a time, so
// one drop is enough.
func (l *CmdLog) capRoot(fresh cmdKey) {
	held := 0
	var oldest cmdKey
	var oldestAt int64
	for k, rec := range l.entries {
		if k.root != fresh.root {
			continue
		}
		held++
		if k != fresh && (oldest == (cmdKey{}) || rec.storedAt < oldestAt) {
			oldest, oldestAt = k, rec.storedAt
		}
	}
	if held > CmdLogPerRoot {
		delete(l.entries, oldest)
	}
}

// forget drops a command id the box took but never acted on, so a retry
// acts.
func (l *CmdLog) forget(root, cmdID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, cmdKey{root, cmdID})
}

// settle attaches the outcome to a remembered command.
func (l *CmdLog) settle(root, cmdID string, res CmdResult) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if rec, ok := l.entries[cmdKey{root, cmdID}]; ok {
		copied := res
		rec.result = &copied
	}
}

// size is for tests: the table must not grow without bound.
func (l *CmdLog) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// guardsHold re-evaluates every guard against state as it is now.
//
// Now, not as it was when the user pressed the button. The comparison uses the
// same integers the telemetry stream sends, so a guard written against what
// the app displayed means what the person who wrote it thought it meant.
//
// An unknown field id fails. A guard nobody can evaluate is not a guard that
// passed.
func guardsHold(guards []Guard, fields map[string]int64) (bool, Guard) {
	for _, g := range guards {
		v, ok := fields[fidKey(g.Fid)]
		if !ok {
			return false, g
		}
		fv := float64(v)
		pass := false
		switch g.Op {
		case GuardLT:
			pass = fv < g.Value
		case GuardLTE:
			pass = fv <= g.Value
		case GuardGT:
			pass = fv > g.Value
		case GuardGTE:
			pass = fv >= g.Value
		default:
			// An operator this box does not know cannot be checked, and an
			// unchecked precondition is the one thing a guard must never be.
			pass = false
		}
		if !pass {
			return false, g
		}
	}
	return true, Guard{}
}

// sortedGuardFids is only for error args, so the app can name the guard that
// failed without the box writing a sentence.
func sortedGuardFids(guards []Guard) []int64 {
	out := make([]int64, 0, len(guards))
	for _, g := range guards {
		out = append(out, int64(g.Fid))
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
