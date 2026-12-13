package appproto

import (
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
)

// BatteryPlans saves planning intent. Dispatch remains subject to Core's
// live constraints. A nil goal explicitly cancels the previous one.
type BatteryPlans interface {
	ApplyBatteryGoal(*mpc.BatteryGoal) error
	ApplyBackupReserve(mpc.BackupReserve) error
	ApplySocBand(mpc.SocBand) error
	// ClearSocBand removes one band. An empty id removes every band.
	ClearSocBand(id string) error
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
	if op == OpBatterySocBandSet {
		return socBandArgs(plans, args, h.wall)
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

// socBandArgs checks a band before the owner is asked and again at
// execution. An empty id is filled in when the band is stored.
func socBandArgs(plans BatteryPlans, args map[string]any, wall func() (int64, bool)) (func() error, *ErrorBody) {
	op := OpBatterySocBandSet
	if args["clear_all"] == true {
		if len(args) != 1 {
			return nil, badArg(op, "clear_all", true)
		}
		return func() error { return plans.ClearSocBand("") }, nil
	}
	if args["clear"] == true {
		id, _ := args["id"].(string)
		if len(args) != 2 || id == "" {
			return nil, badArg(op, "id", args["id"])
		}
		return func() error { return plans.ClearSocBand(id) }, nil
	}
	if _, ok := args["clear"]; ok {
		return nil, badArg(op, "clear", args["clear"])
	}
	if _, ok := args["clear_all"]; ok {
		return nil, badArg(op, "clear_all", args["clear_all"])
	}
	b := mpc.SocBand{}
	if _, present := args["min_soc"]; present {
		minSoC, ok := argNum(args, "min_soc")
		if !ok || minSoC <= 0 || minSoC > 1 {
			return nil, badArg(op, "min_soc", args["min_soc"])
		}
		b.MinSoC = minSoC
	}
	if _, present := args["max_soc"]; present {
		maxSoC, ok := argNum(args, "max_soc")
		if !ok || maxSoC <= 0 || maxSoC > 1 {
			return nil, badArg(op, "max_soc", args["max_soc"])
		}
		b.MaxSoC = maxSoC
	}
	if !b.HasMin() && !b.HasMax() {
		return nil, badArg(op, "min_soc", nil)
	}
	if _, present := args["id"]; present {
		id, _ := args["id"].(string)
		if !mpc.ValidSocBandID(id) {
			return nil, badArg(op, "id", args["id"])
		}
		b.ID = id
	}
	if _, present := args["from_ms"]; present {
		from, ok := argInt(args, "from_ms")
		if !ok || from <= 0 {
			return nil, badArg(op, "from_ms", args["from_ms"])
		}
		b.FromMs = from
	}
	if _, present := args["until_ms"]; present {
		until, ok := argInt(args, "until_ms")
		if !ok || until <= 0 {
			return nil, badArg(op, "until_ms", args["until_ms"])
		}
		b.UntilMs = until
	}
	now, known := wall()
	if !known {
		return nil, batteryUnavailable(op)
	}
	if b.FromMs == 0 {
		b.FromMs = now
	}
	if err := b.Validate(time.UnixMilli(now)); err != nil {
		return nil, badArg(op, bandArgName(err), err.Error())
	}
	return func() error { return plans.ApplySocBand(b) }, nil
}

func bandArgName(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "until"):
		return "until_ms"
	case strings.Contains(msg, "from"):
		return "from_ms"
	case strings.Contains(msg, "max"):
		return "max_soc"
	case strings.Contains(msg, "id"):
		return "id"
	default:
		return "min_soc"
	}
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
