package appproto

import (
	"errors"
	"fmt"
	"testing"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/control"
)

func cmdSetMode(mode string, rev uint64, notValidAfterMs int64, guards []Guard) Cmd {
	return Cmd{
		CmdID:           "0192f2a0-7c1e-7000-8000-0123456789ab",
		Op:              OpSetMode,
		Args:            map[string]any{"mode": mode},
		NotValidAfterMs: notValidAfterMs,
		Expect:          Expect{Rev: rev, Guards: guards},
	}
}

// A mode the box no longer has is refused, not swapped: passive arbitrage may
// charge from the grid and planner_self never did. The refusal names it.
func TestSetModeRefusesARemovedModeAndNamesTheOneToUse(t *testing.T) {
	for _, removed := range []string{"planner_self", "planner_cheap"} {
		h, box, rec, _ := newRig(t)
		subscribe(t, h, rec)
		box.mode = control.ModeIdle
		deliver(t, h, MsgCmd, nil, cmdSetMode(removed, 7, 200_000, nil))
		res := body[CmdResult](t, rec.only(t, MsgCmdResult))
		if res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrUnknownOp ||
			res.Error.Args["value"] != removed || res.Error.Args["use"] != string(control.ModePlannerPassiveArbitrage) {
			t.Fatalf("%s: %+v %+v", removed, res, res.Error)
		}
		if box.mode != control.ModeIdle {
			t.Fatalf("a refused mode changed the box to %q", box.mode)
		}
	}
}

// The ack says the dispatcher took the intent. The result says the driver read
// the value back. Collapsing them would make the app claim knowledge it does
// not have.
func TestSetModeAcksThenConfirmsFromAReadBack(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	ack := body[CmdAck](t, rec.only(t, MsgCmdAck))
	if ack.LeaseID == "" {
		t.Fatal("ack carried no lease")
	}
	if ack.ExpiresAtMs <= 60_000 {
		t.Fatalf("lease expires at %d, which is not in the future", ack.ExpiresAtMs)
	}

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdApplied {
		t.Fatalf("state = %q, want applied", res.State)
	}
	if res.Observed == nil {
		t.Fatal("applied without an observed value; the echo of a request is not confirmation")
	}
	if res.Observed.Src != ObservedSrcCore {
		t.Fatalf("observed src = %q", res.Observed.Src)
	}
	want := modeIndex(h.modes, string(control.ModeCharge))
	if int64(res.Observed.Value) != want {
		t.Fatalf("observed value = %v, want catalogue index %d", res.Observed.Value, want)
	}
	if box.mode != control.ModeCharge {
		t.Fatalf("box mode = %q", box.mode)
	}
}

// A mode change alters what the planner does, so the plan is remade and pushed
// unasked. Otherwise the app shows the old intent beside the new mode and
// neither looks wrong.
func TestAppliedModeChangePushesAFreshPlan(t *testing.T) {
	h, _, rec, _ := newRig(t)
	subscribe(t, h, rec)

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	if !rec.has(MsgPlan) {
		t.Fatalf("no plan followed the mode change; frames were %s", rec.types())
	}
}

// The dispatcher took the intent but nothing read back. Not a failure and not
// a success, and the app has to be able to say exactly that.
func TestNoReadBackIsUnconfirmedNotApplied(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)
	box.onSetMode = func() { box.observedOK = false }

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdUnconfirmed {
		t.Fatalf("state = %q, want unconfirmed", res.State)
	}
	if res.Observed != nil {
		t.Fatal("unconfirmed carried an observed value")
	}
}

// Something else moved the mode between the write and the read. The result
// reports what is true now, not what was asked for.
func TestAReadBackThatDisagreesIsSupersededNotApplied(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)
	box.onSetMode = func() { box.observedMode = control.ModeIdle }

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdSuperseded {
		t.Fatalf("state = %q, want superseded", res.State)
	}
	if res.Observed == nil || int64(res.Observed.Value) != modeIndex(h.modes, string(control.ModeIdle)) {
		t.Fatalf("observed = %+v, want the mode actually running", res.Observed)
	}
}

// A command queued while the phone was in a tunnel must never execute as
// though the user had just pressed the button.
func TestAnExpiredCommandIsRefusedWithoutTouchingTheBox(t *testing.T) {
	h, box, rec, clock := newRig(t)
	subscribe(t, h, rec)

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, clock.uptimeMs-1, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdExpired {
		t.Fatalf("state = %q, want expired", res.State)
	}
	if res.Error == nil || res.Error.Code != ErrCmdExpired {
		t.Fatalf("error = %+v, want %q", res.Error, ErrCmdExpired)
	}
	if box.setModeCalls != 0 {
		t.Fatal("an expired command reached the dispatcher")
	}
	if rec.has(MsgCmdAck) {
		t.Fatal("an expired command was acked")
	}
}

func TestARevMismatchIsAConflict(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 6, 200_000, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrConflict {
		t.Fatalf("result = %+v, want rejected/%s", res, ErrConflict)
	}
	if res.Error.Args["actual"] == nil {
		t.Fatal("E_CONFLICT carried no machine-readable rev; the app cannot resync from prose it does not get")
	}
	if box.setModeCalls != 0 {
		t.Fatal("a conflicting command reached the dispatcher")
	}
}

// Guards are re-evaluated against state as it is now, not as it was when the
// user pressed the button. The world moves between those two moments and that
// gap is where safety lives.
func TestGuardsAreCheckedAgainstFreshState(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	// The app saw 620 permille and asked to charge only below 900.
	guards := []Guard{{Fid: FidBatterySoc, Op: GuardLT, Value: 900}}

	// By the time the command lands the battery has passed the limit.
	box.snap.BatterySoC = 0.95

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, guards))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrPrecondition {
		t.Fatalf("result = %+v, want rejected/%s", res, ErrPrecondition)
	}
	if box.setModeCalls != 0 {
		t.Fatal("a failed precondition still reached the dispatcher")
	}
}

func TestGuardsThatHoldLetTheCommandThrough(t *testing.T) {
	h, _, rec, _ := newRig(t)
	subscribe(t, h, rec)

	guards := []Guard{
		{Fid: FidBatterySoc, Op: GuardLT, Value: 900},
		{Fid: FidGridW, Op: GuardLTE, Value: 5000},
	}
	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, guards))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdApplied {
		t.Fatalf("state = %q, want applied", res.State)
	}
}

// A guard nobody can evaluate is not a guard that passed.
func TestAnUncheckableGuardFails(t *testing.T) {
	cases := []struct {
		name  string
		guard Guard
	}{
		{"field the box does not send", Guard{Fid: Fid(42), Op: GuardLT, Value: 1}},
		{"operator this build does not know", Guard{Fid: FidGridW, Op: "approximately", Value: 1}},
	}
	fields := map[string]int64{fidKey(FidGridW): 1200}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if ok, _ := guardsHold([]Guard{c.guard}, fields); ok {
				t.Fatal("guard passed")
			}
		})
	}
}

// A retry must return the original outcome, not act a second time. That is the
// entire reason the command id exists.
func TestARetryReplaysTheOutcomeAndDoesNotActTwice(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	cmd := cmdSetMode(string(control.ModeCharge), 7, 200_000, nil)
	deliver(t, h, MsgCmd, nil, cmd)
	firstAck := body[CmdAck](t, rec.only(t, MsgCmdAck))
	rec.reset()

	// The client never saw the ack and sends the same command again.
	deliver(t, h, MsgCmd, nil, cmd)

	if box.setModeCalls != 1 {
		t.Fatalf("the dispatcher ran %d times for one command id", box.setModeCalls)
	}
	replayAck := body[CmdAck](t, rec.only(t, MsgCmdAck))
	if replayAck.LeaseID != firstAck.LeaseID {
		t.Fatalf("retry issued a new lease %q, original %q", replayAck.LeaseID, firstAck.LeaseID)
	}
	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdApplied {
		t.Fatalf("retry replayed state %q", res.State)
	}
}

// The table is remembered for a day and then forgotten, so a box that has been
// up for months is not carrying every command it has ever seen.
func TestCommandIdsAreForgottenAfterTheRetentionWindow(t *testing.T) {
	log := NewCmdLog()
	log.remember("app:aBcD1234", "old", CmdAck{CmdID: "old"}, 1_000)
	log.remember("app:wXyZ9876", "other", CmdAck{CmdID: "other"}, 1_000)
	log.remember("app:aBcD1234", "new", CmdAck{CmdID: "new"}, 1_000+CmdRetentionMs+1)

	if _, ok := log.lookup("app:aBcD1234", "old"); ok {
		t.Fatal("a command id outlived the retention window")
	}
	if _, ok := log.lookup("app:wXyZ9876", "other"); ok {
		t.Fatal("another device's command id outlived the retention window")
	}
	if _, ok := log.lookup("app:aBcD1234", "new"); !ok {
		t.Fatal("the fresh command id was pruned")
	}
	if log.size() != 1 {
		t.Fatalf("table holds %d entries, want 1", log.size())
	}
}

// One day less a millisecond is still inside the window.
func TestACommandIdIsKeptForTheWholeDay(t *testing.T) {
	log := NewCmdLog()
	log.remember("app:aBcD1234", "kept", CmdAck{CmdID: "kept"}, 1_000)
	log.remember("app:aBcD1234", "later", CmdAck{CmdID: "later"}, 1_000+CmdRetentionMs)

	if _, ok := log.lookup("app:aBcD1234", "kept"); !ok {
		t.Fatal("a command id was forgotten inside the retention window")
	}
}

// Two sessions of one device can both miss the id and both reach the point of
// acting. Only the first may act; the second gets the first one's record.
func TestOnlyTheFirstToRememberAnIdMayAct(t *testing.T) {
	log := NewCmdLog()
	if _, fresh := log.remember("app:aBcD1234", "x", CmdAck{CmdID: "x", LeaseID: "first"}, 1_000); !fresh {
		t.Fatal("the first remember of an id was not fresh")
	}
	rec, fresh := log.remember("app:aBcD1234", "x", CmdAck{CmdID: "x", LeaseID: "second"}, 1_001)
	if fresh {
		t.Fatal("the second remember of an id was allowed to act")
	}
	if rec.ack.LeaseID != "first" {
		t.Fatalf("the second session got lease %q, want the first one's", rec.ack.LeaseID)
	}
	if _, fresh := log.remember("app:wXyZ9876", "x", CmdAck{CmdID: "x", LeaseID: "other"}, 1_002); !fresh {
		t.Fatal("another device's id was taken as a repeat")
	}
}

// A device that floods the box loses its own oldest ids, never another
// device's.
func TestOneDeviceCannotPushAnothersIdsOut(t *testing.T) {
	log := NewCmdLog()
	log.remember("app:wXyZ9876", "theirs", CmdAck{CmdID: "theirs"}, 1_000)
	for i := 0; i <= CmdLogPerRoot; i++ {
		id := fmt.Sprintf("flood-%d", i)
		log.remember("app:aBcD1234", id, CmdAck{CmdID: id}, int64(2_000+i))
	}

	if _, ok := log.lookup("app:wXyZ9876", "theirs"); !ok {
		t.Fatal("a flood from one device pushed another device's id out")
	}
	if _, ok := log.lookup("app:aBcD1234", "flood-0"); ok {
		t.Fatal("the flooding device kept more ids than its cap")
	}
	if _, ok := log.lookup("app:aBcD1234", fmt.Sprintf("flood-%d", CmdLogPerRoot)); !ok {
		t.Fatal("the newest id was dropped")
	}
	if got := log.size(); got != CmdLogPerRoot+1 {
		t.Fatalf("table holds %d entries, want %d", got, CmdLogPerRoot+1)
	}
}

// A newly stored id survives the cap even when it shares its time with older
// ones, or the command it guards could act twice.
func TestTheCapNeverDropsTheIdJustStored(t *testing.T) {
	log := NewCmdLog()
	for i := 0; i <= CmdLogPerRoot; i++ {
		id := fmt.Sprintf("same-ms-%d", i)
		log.remember("app:aBcD1234", id, CmdAck{CmdID: id}, 1_000)
		if _, ok := log.lookup("app:aBcD1234", id); !ok {
			t.Fatalf("id %d was dropped as it was stored", i)
		}
	}
}

// The command log belongs to the box, so a retry in a new session of the same
// device replays the outcome. Before, each session kept its own log and the
// retry acted a second time.
func TestARetryInAnotherSessionReplaysTheOutcome(t *testing.T) {
	h, box, rec, clock := newRig(t)
	subscribe(t, h, rec)

	cmd := cmdSetMode(string(control.ModeCharge), 7, 200_000, nil)
	deliver(t, h, MsgCmd, nil, cmd)
	firstAck := body[CmdAck](t, rec.only(t, MsgCmdAck))
	h.Close()

	next, nextRec := sessionOf(t, h, ownerCaller(), box, clock)
	deliver(t, next, MsgCmd, nil, cmd)

	if box.setModeCalls != 1 {
		t.Fatalf("the dispatcher ran %d times for one command id", box.setModeCalls)
	}
	if got := body[CmdAck](t, nextRec.only(t, MsgCmdAck)); got.LeaseID != firstAck.LeaseID {
		t.Fatalf("the new session issued lease %q, original %q", got.LeaseID, firstAck.LeaseID)
	}
	if res := body[CmdResult](t, nextRec.only(t, MsgCmdResult)); res.State != CmdApplied {
		t.Fatalf("the new session replayed state %q", res.State)
	}
	if nextRec.has(MsgPlan) {
		t.Fatal("a replay pushed a plan; nothing changed")
	}
}

// Command ids are minted per device. Another device that sends the same id
// means its own intent, and the box acts on it.
func TestAnotherDevicesSameIdIsANewCommand(t *testing.T) {
	h, box, rec, clock := newRig(t)
	subscribe(t, h, rec)

	cmd := cmdSetMode(string(control.ModeCharge), 7, 200_000, nil)
	deliver(t, h, MsgCmd, nil, cmd)

	other := ownerCaller()
	other.Subject = apiauth.KindApp + ":qRsT5678"
	next, nextRec := sessionOf(t, h, other, box, clock)
	deliver(t, next, MsgCmd, nil, cmd)

	if box.setModeCalls != 2 {
		t.Fatalf("the dispatcher ran %d times; another device's id must act", box.setModeCalls)
	}
	if res := body[CmdResult](t, nextRec.only(t, MsgCmdResult)); res.State != CmdApplied {
		t.Fatalf("the other device's command ended %q", res.State)
	}
}

// sessionOf opens a second session on the same box as h, sharing its command
// log, for the device caller names.
func sessionOf(t *testing.T, h *Handler, caller apiauth.Caller, box *fakeBox, clock *fakeClock) (*Handler, *recorder) {
	t.Helper()
	rec := &recorder{}
	cfg := h.cfg
	cfg.Sender = rec
	cfg.Caller = caller
	cfg.Grants = newGrants()
	cfg.NewLeaseID = func() string { return "lease-" + caller.Subject }
	next, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(next.Close)
	subscribe(t, next, rec)
	return next, rec
}

func TestAModeTheBoxDoesNotHaveIsRefused(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	deliver(t, h, MsgCmd, nil, cmdSetMode("planner_telepathy", 7, 200_000, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrUnknownOp {
		t.Fatalf("result = %+v", res)
	}
	if box.setModeCalls != 0 {
		t.Fatal("an invalid mode reached the dispatcher")
	}
}

// A newer app may name an op this box does not have. Unknown here means
// unknown to defaultOps(), and the answer is a rejection rather than silence.
func TestAnUnknownOpIsRejectedNotIgnored(t *testing.T) {
	h, _, rec, _ := newRig(t)
	subscribe(t, h, rec)

	deliver(t, h, MsgCmd, nil, Cmd{
		CmdID:           "0192f2a0-7c1e-7000-8000-0123456789ab",
		Op:              "battery.warm",
		Args:            map[string]any{"watts": 3000},
		NotValidAfterMs: 200_000,
		Expect:          Expect{Rev: 7},
	})

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrUnknownOp {
		t.Fatalf("result = %+v", res)
	}
}

func TestControlRefusingTheModeIsReportedNotSwallowed(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)
	box.setModeErr = errors.New("no battery online")

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	if !rec.has(MsgCmdAck) {
		t.Fatal("the dispatcher took the intent but never acked it")
	}
	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrUnavailable {
		t.Fatalf("result = %+v", res)
	}
}

// Without an idempotency key a retry cannot be made safe, so the command is
// refused rather than run once and hoped about.
func TestACommandWithNoIdIsRefused(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	deliver(t, h, MsgCmd, nil, Cmd{
		Op:              OpSetMode,
		Args:            map[string]any{"mode": string(control.ModeCharge)},
		NotValidAfterMs: 200_000,
		Expect:          Expect{Rev: 7},
	})

	e := body[ErrorBody](t, rec.only(t, MsgError))
	if e.Code != ErrUnknownOp {
		t.Fatalf("code = %q", e.Code)
	}
	if box.setModeCalls != 0 {
		t.Fatal("a command with no id reached the dispatcher")
	}
}

// The box's own invariant is that stale meter data stops dispatch. An
// operation that moves energy does not get to go around it through this door.
func TestDispatchWritesAreRefusedWhileDispatchIsBlocked(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	// site.mode.set is deliberately not a dispatch write, so this test
	// registers a temporary one rather than pretending it is.
	const op = "test.dispatch.write"
	h.ops[op] = opSpec{scope: ScopeDispatchWrite, dispatchWrite: true}

	box.snap.DispatchBlockedBy = []string{"meter.p1"}

	deliver(t, h, MsgCmd, nil, Cmd{
		CmdID:           "0192f2a0-7c1e-7000-8000-0123456789ac",
		Op:              op,
		NotValidAfterMs: 200_000,
		Expect:          Expect{Rev: 7},
	})

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrUnavailable {
		t.Fatalf("result = %+v, want rejected/%s", res, ErrUnavailable)
	}
	if res.Error.Args["dispatchBlockedBy"] == nil {
		t.Fatal("the refusal did not say which source blocked it")
	}
}

// A stale meter must not lock a user out of choosing a safer strategy. The
// dispatch gate in control already refuses to act on the mode until the meter
// is back.
func TestAStaleMeterDoesNotBlockAModeChange(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)
	box.snap.DispatchBlockedBy = []string{"meter.p1"}

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeIdle), 7, 200_000, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdApplied {
		t.Fatalf("state = %q, want applied", res.State)
	}
}

// A viewer's command is refused, and the mode controller is never called.
//
// The scope every operation declares had been declared since defaultOps was
// written and read by nothing, so a guest's command was refused by nothing at
// all. This is that check, pinned in the package the check lives in.
//
// It asserts on the box and not on the error. A test that only read the
// refusal would pass just as happily with the check deleted and the error left
// in place, which is the shape of test this project has already lost rounds
// to.
func TestAViewersCommandNeverReachesTheModeController(t *testing.T) {
	h, box, rec, _ := newRig(t)
	h.cfg.Caller = viewerCaller()
	h.cfg.Grants = newViewerGrants()
	subscribe(t, h, rec)

	before := box.mode
	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected {
		t.Fatalf("state = %q, want rejected", res.State)
	}
	if res.Error == nil || res.Error.Code != ErrScopeDenied {
		t.Fatalf("refusal = %+v, want %s", res.Error, ErrScopeDenied)
	}
	if res.Error.Args["needScope"] != ScopeModeWrite {
		t.Fatalf("refusal args = %v, want the scope it needs", res.Error.Args)
	}

	if box.setModeCalls != 0 {
		t.Fatalf("the mode controller was called %d times by a viewer", box.setModeCalls)
	}
	if box.mode != before {
		t.Fatalf("a viewer moved the box to %q", box.mode)
	}
	if rec.has(MsgCmdAck) {
		t.Fatal("a refused command was acked, so the app was told a lease exists")
	}
}

// The same command from the phone that paired the box, so the test above
// cannot pass on a handler that refuses everything.
func TestAnOwnersCommandStillReachesTheModeController(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	if res := body[CmdResult](t, rec.only(t, MsgCmdResult)); res.State != CmdApplied {
		t.Fatalf("state = %q (%+v), want applied", res.State, res.Error)
	}
	if box.setModeCalls != 1 {
		t.Fatalf("the mode controller was called %d times, want once", box.setModeCalls)
	}
}

// A grant that changed while the phone was connected is obeyed as it now
// reads, on the command lane as well as the HTTP one.
//
// The handshake said owner and the app still believes it — the buttons it drew
// from hello_ok are wrong until it reconnects, and that is the right way
// round: the app drawing a button is presentation and the box refusing it is
// the enforcement. Without this, onCmd could go back to trusting the caller
// its handshake built and no test would notice.
func TestADemotedOwnersCommandNeverReachesTheModeController(t *testing.T) {
	h, box, rec, _ := newRig(t)
	grants := h.cfg.Grants.(*fakeGrants)
	subscribe(t, h, rec)

	grants.setRole(apiauth.RoleViewer)
	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected {
		t.Fatalf("state = %q, want rejected", res.State)
	}
	if res.Error == nil || res.Error.Code != ErrScopeDenied {
		t.Fatalf("refusal = %+v, want %s", res.Error, ErrScopeDenied)
	}
	if res.Error.Args["role"] != apiauth.RoleViewer {
		t.Fatalf("refusal args = %v, want the role on file now", res.Error.Args)
	}
	if box.setModeCalls != 0 {
		t.Fatalf("a demoted owner called the mode controller %d times", box.setModeCalls)
	}
	// A demotion is not a revoke. Ending the session here would tell its
	// holder their access was withdrawn, which is not what happened.
	if rec.has(MsgSessionTerminate) {
		t.Fatal("a demotion ended the session")
	}
}

// A phone locked out mid-session gets no last command through on the strength
// of what its handshake said.
func TestARevokedDevicesCommandIsRefusedAndTheSessionEnds(t *testing.T) {
	h, box, rec, _ := newRig(t)
	grants := h.cfg.Grants.(*fakeGrants)
	subscribe(t, h, rec)

	grants.revoke()
	deliver(t, h, MsgCmd, nil, cmdSetMode(string(control.ModeCharge), 7, 200_000, nil))

	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected {
		t.Fatalf("state = %q, want rejected", res.State)
	}
	if res.Error == nil || res.Error.Code != ErrGrantRevoked {
		t.Fatalf("refusal = %+v, want %s", res.Error, ErrGrantRevoked)
	}
	if box.setModeCalls != 0 {
		t.Fatalf("a revoked phone called the mode controller %d times", box.setModeCalls)
	}
	term := body[SessionTerminate](t, rec.only(t, MsgSessionTerminate))
	if term.Reason != TerminateRevoked {
		t.Fatalf("termination reason %q, want %q", term.Reason, TerminateRevoked)
	}
}

// An ack that cannot leave leaves the command untaken: the box does not act,
// and the retry acts and gets its result, rather than an ack and silence.
func TestAnAckThatCannotLeaveForgetsTheCommand(t *testing.T) {
	h, box, rec, _ := newRig(t)
	subscribe(t, h, rec)

	rec.mu.Lock()
	rec.fail = errors.New("no uplink")
	rec.mu.Unlock()
	cmd := cmdSetMode(string(control.ModeCharge), 7, 200_000, nil)
	env, _ := newEnvelope(MsgCmd, nil, cmd)
	frame, _ := testCodec{}.EncodeFrame(Frame{Lane: LaneControl, Bucket: 512, Envelope: env})
	if err := h.Handle(t.Context(), frame); err == nil {
		t.Fatal("a command whose ack could not leave reported nothing")
	}
	if box.mode == control.ModeCharge {
		t.Fatal("the box acted on a command whose ack never left")
	}

	rec.mu.Lock()
	rec.fail = nil
	rec.mu.Unlock()
	deliver(t, h, MsgCmd, nil, cmd)
	rec.only(t, MsgCmdAck)
	if res := body[CmdResult](t, rec.only(t, MsgCmdResult)); res.State != CmdApplied {
		t.Fatalf("the retry got %q", res.State)
	}
}
