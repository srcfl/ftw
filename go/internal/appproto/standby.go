package appproto

// setStandby runs standby.set: control of the home moves to this standby box,
// or it holds again. The guard decides; a refusal is E_PRECONDITION with the
// reason.
func (h *Handler) setStandby(cmd Cmd, uptimeMs int64) error {
	if h.cfg.Standby == nil {
		return h.rejectWith(cmd, &ErrorBody{
			Code:      ErrUnavailable,
			Retryable: ErrorRetryable[ErrUnavailable],
			Args:      map[string]any{"op": cmd.Op},
		})
	}
	active, ok := cmd.Args["active"].(bool)
	if !ok {
		return h.rejectWith(cmd, badArg(cmd.Op, "active", cmd.Args["active"]))
	}
	if took, err := h.acceptCmd(cmd, uptimeMs); !took || err != nil {
		return err
	}
	res := CmdResult{CmdID: cmd.CmdID, State: CmdApplied}
	refusal, err := h.cfg.Standby.SetStandby(active)
	switch {
	case err != nil:
		h.log.Warn("standby.set failed", "active", active, "err", err)
		res.State = CmdRejected
		res.Error = &ErrorBody{Code: ErrUnavailable, Retryable: ErrorRetryable[ErrUnavailable], Args: map[string]any{"op": cmd.Op}}
	case refusal != "":
		res.State = CmdRejected
		res.Error = &ErrorBody{Code: ErrPrecondition, Retryable: ErrorRetryable[ErrPrecondition],
			Args: map[string]any{"op": cmd.Op, "reason": refusal}}
	}
	return h.settleAndReport(cmd.CmdID, res)
}
