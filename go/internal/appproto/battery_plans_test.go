package appproto

import (
	"errors"
	"testing"
	"time"

	"github.com/srcfl/ftw/go/internal/apiauth"
	"github.com/srcfl/ftw/go/internal/mpc"
	"github.com/srcfl/ftw/go/protocol"
)

type testBatteryPlans struct {
	calls      int
	goal       *mpc.BatteryGoal
	reserve    mpc.BackupReserve
	band       mpc.SocBand
	cleared    string
	clearedAll bool
	err        error
	// noPlanner is a box that plans nothing.
	noPlanner bool
}

func (p *testBatteryPlans) HasPlanner() bool { return !p.noPlanner }

func (p *testBatteryPlans) ApplyBatteryGoal(g *mpc.BatteryGoal) error {
	p.calls++
	p.goal = g
	return p.err
}
func (p *testBatteryPlans) ApplyBackupReserve(r mpc.BackupReserve) error {
	p.calls++
	p.reserve = r
	return p.err
}
func (p *testBatteryPlans) ApplySocBand(b mpc.SocBand) error {
	p.calls++
	p.band = b
	return p.err
}
func (p *testBatteryPlans) ClearSocBand(id string) error {
	p.calls++
	p.cleared = id
	p.clearedAll = id == ""
	return p.err
}

func TestBatteryCommands(t *testing.T) {
	for _, tc := range []struct {
		name, op    string
		args        map[string]any
		valid, fail bool
	}{
		{"set", OpBatteryGoalSet, map[string]any{"soc": 0.8, "by_ms": int64(1760003600000)}, true, false},
		{"cancel", OpBatteryGoalSet, map[string]any{"cancel": true}, true, false},
		{"expired", OpBatteryGoalSet, map[string]any{"soc": 0.8, "by_ms": int64(1)}, false, false},
		{"ambiguous", OpBatteryGoalSet, map[string]any{"cancel": true, "soc": 0.8}, false, false},
		{"percent", OpBatteryReserveSet, map[string]any{"kind": "percent", "value": 30.0}, true, false},
		{"hours", OpBatteryReserveSet, map[string]any{"kind": "hours", "value": 4.0}, true, false},
		{"off", OpBatteryReserveSet, map[string]any{"kind": "off"}, true, false},
		{"too long", OpBatteryReserveSet, map[string]any{"kind": "hours", "value": 49.0}, false, false},
		{"persist", OpBatteryReserveSet, map[string]any{"kind": "hours", "value": 4.0}, true, true},
		{"band", OpBatterySocBandSet, map[string]any{"min_soc": 0.95, "from_ms": int64(1760003600000), "until_ms": int64(1760022000000)}, true, false},
		{"point band", OpBatterySocBandSet, map[string]any{"min_soc": 0.8, "from_ms": int64(1760003600000)}, true, false},
		{"target band", OpBatterySocBandSet, map[string]any{"min_soc": 0.6, "max_soc": 0.6, "from_ms": int64(1760003600000), "until_ms": int64(1760022000000)}, true, false},
		{"clear band", OpBatterySocBandSet, map[string]any{"id": "storm", "clear": true}, true, false},
		{"clear bands", OpBatterySocBandSet, map[string]any{"clear_all": true}, true, false},
		{"band too far", OpBatterySocBandSet, map[string]any{"min_soc": 0.4, "until_ms": int64(1760000000000 + 15*24*3600*1000)}, false, false},
		{"band crossed", OpBatterySocBandSet, map[string]any{"min_soc": 0.7, "max_soc": 0.4, "from_ms": int64(1760003600000)}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, rec, _ := newRig(t)
			mem := &testBatteryPlans{}
			if tc.fail {
				mem.err = errors.New("write failed")
			}
			h.cfg.BatteryPlans = mem
			subscribe(t, h, rec)
			rec.reset()
			cmd := cmdPlannerPrefs(0, "")
			cmd.Op = tc.op
			cmd.Args = tc.args
			deliver(t, h, MsgCmd, nil, cmd)
			res := body[CmdResult](t, rec.only(t, MsgCmdResult))
			if (mem.calls == 1) != tc.valid || (res.State == CmdApplied) != (tc.valid && !tc.fail) {
				t.Fatalf("calls=%d result=%+v", mem.calls, res)
			}
			if tc.name == "set" && (mem.goal == nil || mem.goal.SoC != 0.8 || mem.goal.ByMs != 1760003600000) {
				t.Fatal(mem.goal)
			}
			if tc.name == "percent" && mem.reserve.Value != 30 {
				t.Fatal(mem.reserve)
			}
		})
	}
}

// A box without a planner keeps no goal and no reserve: the agent hears it
// at once, and no owner is asked.
func TestAgentAsksForNoBatteryPlanWithoutAPlanner(t *testing.T) {
	r := newAgentRig(t)
	row, _ := r.grant(apiauth.RoleAgent, []string{protocol.ScopeGoalsRequest}, []string{OpBatteryReserveSet}, protocol.Caps{PerMin: 6}, time.Hour, protocol.Principal{})
	h, rec := r.agentSession(row)
	h.cfg.BatteryPlans = &testBatteryPlans{noPlanner: true}
	deliver(t, h, protocol.MsgAgentRequest, ptrU32(1), protocol.AgentRequest{Op: OpBatteryReserveSet, Args: map[string]any{"kind": "hours", "value": 4.0}})
	if got := errCode(t, rec); got != ErrUnavailable {
		t.Errorf("without a planner: %s", got)
	}
}

func TestAgentBatteryReserveWaitsForOwner(t *testing.T) {
	r := newAgentRig(t)
	row, _ := r.grant(apiauth.RoleAgent, []string{protocol.ScopeGoalsRequest}, []string{OpBatteryReserveSet}, protocol.Caps{PerMin: 6}, time.Hour, protocol.Principal{})
	h, rec := r.agentSession(row)
	mem := &testBatteryPlans{}
	h.cfg.BatteryPlans = mem
	deliver(t, h, protocol.MsgAgentRequest, ptrU32(1), protocol.AgentRequest{Op: OpBatteryReserveSet, Args: map[string]any{"kind": "hours", "value": 4.0}})
	reqID, _ := body[map[string]any](t, rec.last(t, protocol.MsgAgentOK))["reqId"].(string)
	if reqID == "" || mem.calls != 0 {
		t.Fatal("request must wait for owner")
	}

	owner, orec := r.ownerSession()
	owner.cfg.BatteryPlans = mem
	deliver(t, owner, protocol.MsgAgentList, ptrU32(2), struct{}{})
	list := body[protocol.AgentList](t, orec.last(t, protocol.MsgAgentOK))
	if len(list.Requests) != 1 {
		t.Fatal(list.Requests)
	}
	deliver(t, owner, protocol.MsgAgentConfirm, ptrU32(3), r.signer.Confirm(r.signedFor(), protocol.AgentConfirm{ReqID: reqID, Approve: true, AtMs: r.ms()}, list.Requests[0]))
	if mem.calls != 1 || mem.reserve.Kind != mpc.BackupReserveHours || mem.reserve.Value != 4 {
		t.Fatalf("owner approval: %+v %v", mem, orec.types())
	}
}
