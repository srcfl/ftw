package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/srcfl/ftw/go/internal/mpc"
)

// State keys for the owner's backup reserve (#2125), a durable goal.
const (
	StateKeyBackupReserveKind  = "backup_reserve_kind"
	StateKeyBackupReserveValue = "backup_reserve_value"
)

// LoadBackupReserve reads the stored reserve; Off when none is stored or the
// stored one cannot be planned.
func LoadBackupReserve(load func(key string) (string, bool)) mpc.BackupReserve {
	kind, ok := load(StateKeyBackupReserveKind)
	if !ok {
		return mpc.BackupReserve{Kind: mpc.BackupReserveOff}
	}
	r := mpc.BackupReserve{Kind: mpc.BackupReserveKind(kind)}
	if raw, ok := load(StateKeyBackupReserveValue); ok {
		r.Value, _ = strconv.ParseFloat(raw, 64)
	}
	if err := r.Validate(); err != nil {
		slog.Warn("backup reserve: ignoring the stored reserve", "kind", kind, "err", err)
		return mpc.BackupReserve{Kind: mpc.BackupReserveOff}
	}
	if !r.Active() {
		return mpc.BackupReserve{Kind: mpc.BackupReserveOff}
	}
	return r
}

type backupReserveResponse struct {
	mpc.BackupReserve
	// Plan is what the latest plan does for the reserve; absent with no
	// reserve or no plan yet.
	Plan *mpc.ReservePlan `json:"plan,omitempty"`
}

func (s *Server) backupReserveResponse() backupReserveResponse {
	out := backupReserveResponse{BackupReserve: s.deps.MPC.BackupReserve()}
	if out.Kind == "" {
		out.Kind = mpc.BackupReserveOff
	}
	if plan := s.deps.MPC.Latest(); plan != nil && plan.Reserve != nil && plan.Reserve.Reserve == out.BackupReserve {
		out.Plan = plan.Reserve
	}
	return out
}

// GET /api/backup_reserve: the owner's backup reserve and what the latest
// plan does for it.
func (s *Server) handleGetBackupReserve(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, 503, map[string]string{"error": "planner not available"})
		return
	}
	writeJSON(w, 200, s.backupReserveResponse())
}

// POST /api/backup_reserve sets the reserve: {"kind":"percent","value":30}
// holds 30 % of capacity, {"kind":"hours","value":4} what the house draws
// over the next four hours by the cautious forecast, {"kind":"off"}
// nothing. It is stored, so it holds across restarts, and replans at once.
func (s *Server) handleSetBackupReserve(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, 503, map[string]string{"error": "planner not available"})
		return
	}
	var req mpc.BackupReserve
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if req.Kind == "" {
		writeJSON(w, 400, map[string]string{"error": "send kind: off, percent or hours"})
		return
	}
	if err := req.Validate(); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := s.ApplyBackupReserve(req); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, s.backupReserveResponse())
}

// ApplyBackupReserve persists the setting before changing the planner.
func (s *Server) ApplyBackupReserve(req mpc.BackupReserve) error {
	if s.deps.MPC == nil {
		return errors.New("planner not available")
	}
	if req.Kind == "" {
		return errors.New("missing reserve kind")
	}
	if err := req.Validate(); err != nil {
		return err
	}
	if req.Kind == mpc.BackupReserveOff {
		req.Value = 0
	}
	if s.deps.State != nil {
		if err := s.deps.State.SaveConfigValues(map[string]string{
			StateKeyBackupReserveKind:  string(req.Kind),
			StateKeyBackupReserveValue: strconv.FormatFloat(req.Value, 'f', -1, 64),
		}); err != nil {
			return err
		}
	}
	s.deps.MPC.SetBackupReserve(req)
	s.deps.MPC.RequestReplan("backup_reserve_changed")
	slog.Info("backup reserve changed", "kind", req.Kind, "value", req.Value)
	return nil
}
