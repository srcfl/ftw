package appproto

import (
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
)

// BatteryPlans saves planning intent. Dispatch remains subject to Core's
// live constraints. A nil goal explicitly cancels the previous one.
type BatteryPlans interface {
	ApplyBatteryGoal(*mpc.BatteryGoal) error
	ApplyBackupReserve(mpc.BackupReserve) error
	// HasPlanner says whether the box plans at all: without a planner no
	// owner is asked for a goal the box cannot keep.
	HasPlanner() bool
}

func batteryUnavailable(op string) *ErrorBody {
	return &ErrorBody{Code: ErrUnavailable, Retryable: ErrorRetryable[ErrUnavailable], Args: map[string]any{"op": op}}
}

// Validate before asking the owner and again at execution. Approval may
// arrive after a goal expired. Never infer cancellation from missing input.
func (h *Handler) batteryPlanArgs(op string, args map[string]any) (func() error, *ErrorBody) {
	plans := h.cfg.BatteryPlans
	if plans == nil || !plans.HasPlanner() {
		return nil, batteryUnavailable(op)
	}
	if op == OpBatteryReserveSet {
		kind, _ := args["kind"].(string)
		r := mpc.BackupReserve{Kind: mpc.BackupReserveKind(kind)}
		if kind == "" {
			return nil, badArg(op, "kind", kind)
		}
		if r.Kind == mpc.BackupReserveOff {
			if len(args) != 1 {
				return nil, badArg(op, "value", args["value"])
			}
		} else {
			value, ok := argNum(args, "value")
			if !ok || len(args) != 2 {
				return nil, badArg(op, "value", args["value"])
			}
			r.Value = value
		}
		if r.Validate() != nil {
			return nil, badArg(op, "value", r.Value)
		}
		return func() error { return plans.ApplyBackupReserve(r) }, nil
	}
	if op != OpBatteryGoalSet {
		return nil, badArg(op, "op", op)
	}
	if args["cancel"] == true && len(args) == 1 {
		return func() error { return plans.ApplyBatteryGoal(nil) }, nil
	}
	soc, ok := argNum(args, "soc")
	if !ok || soc <= 0 || soc > 1 {
		return nil, badArg(op, "soc", args["soc"])
	}
	by, ok := argInt(args, "by_ms")
	g := mpc.BatteryGoal{SoC: soc, ByMs: by}
	now, known := h.wall()
	if !known {
		return nil, batteryUnavailable(op)
	}
	if !ok || len(args) != 2 || g.Validate(time.UnixMilli(now)) != nil {
		return nil, badArg(op, "by_ms", args["by_ms"])
	}
	return func() error { return plans.ApplyBatteryGoal(&g) }, nil
}

func (h *Handler) setBatteryPlan(cmd Cmd, uptimeMs int64) error {
	apply, bad := h.batteryPlanArgs(cmd.Op, cmd.Args)
	if bad != nil {
		return h.rejectWith(cmd, bad)
	}
	if took, err := h.acceptCmd(cmd, uptimeMs); !took || err != nil {
		return err
	}
	result := CmdResult{CmdID: cmd.CmdID, State: CmdApplied}
	if err := apply(); err != nil {
		result.State = CmdRejected
		result.Error = batteryUnavailable(cmd.Op)
	}
	return h.settleAndReport(cmd.CmdID, result)
}
