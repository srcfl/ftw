package appproto

import "testing"

type memStandby struct {
	refusal string
	asked   []bool
}

func (m *memStandby) SetStandby(active bool) (string, error) {
	m.asked = append(m.asked, active)
	if active {
		return m.refusal, nil
	}
	return "", nil
}

func cmdStandbySet(id string, active any) Cmd {
	return Cmd{CmdID: id, Op: OpStandbySet, Args: map[string]any{"active": active}, NotValidAfterMs: 200_000, Expect: Expect{Rev: 7}}
}

func standbyRig(t *testing.T, sb Standby) (*Handler, *recorder) {
	t.Helper()
	h, _, rec, _ := newRig(t)
	h.cfg.Standby = sb
	subscribe(t, h, rec)
	rec.reset()
	return h, rec
}

func TestStandbySetTakesOverOrHolds(t *testing.T) {
	sb := &memStandby{}
	h, rec := standbyRig(t, sb)
	deliver(t, h, MsgCmd, nil, cmdStandbySet("0192f2a0-7c1e-7000-8000-0123456789c0", true))
	if res := body[CmdResult](t, rec.only(t, MsgCmdResult)); res.State != CmdApplied || len(sb.asked) != 1 || !sb.asked[0] {
		t.Fatalf("result %+v asked %v, want an applied takeover", res, sb.asked)
	}
}

func TestStandbySetRefusalNamesTheReason(t *testing.T) {
	sb := &memStandby{refusal: "primary_healthy"}
	h, rec := standbyRig(t, sb)
	deliver(t, h, MsgCmd, nil, cmdStandbySet("0192f2a0-7c1e-7000-8000-0123456789c1", true))
	res := body[CmdResult](t, rec.only(t, MsgCmdResult))
	if res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrPrecondition || res.Error.Args["reason"] != "primary_healthy" {
		t.Fatalf("result %+v, want E_PRECONDITION primary_healthy", res)
	}
}

func TestStandbySetNeedsABoolAndAGuard(t *testing.T) {
	sb := &memStandby{}
	h, rec := standbyRig(t, sb)
	deliver(t, h, MsgCmd, nil, cmdStandbySet("0192f2a0-7c1e-7000-8000-0123456789c2", "yes"))
	if res := body[CmdResult](t, rec.only(t, MsgCmdResult)); res.State != CmdRejected || len(sb.asked) != 0 {
		t.Fatalf("result %+v asked %v, want a refused arg", res, sb.asked)
	}
	h, rec = standbyRig(t, nil)
	deliver(t, h, MsgCmd, nil, cmdStandbySet("0192f2a0-7c1e-7000-8000-0123456789c3", true))
	if res := body[CmdResult](t, rec.only(t, MsgCmdResult)); res.State != CmdRejected || res.Error == nil || res.Error.Code != ErrUnavailable {
		t.Fatalf("result %+v, want E_UNAVAILABLE on a box that is no standby", res)
	}
}
