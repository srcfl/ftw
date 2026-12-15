package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
)

// State keys for the battery goal (#2125). It persists until it is due.
const (
	StateKeyBatteryGoalSoC  = "battery_goal_soc"
	StateKeyBatteryGoalByMs = "battery_goal_by_ms"
)

// LoadBatteryGoal reads the stored goal: nil when none is stored, its time
// has passed, or it cannot be planned.
func LoadBatteryGoal(load func(key string) (string, bool), now time.Time) *mpc.BatteryGoal {
	rawSoC, ok := load(StateKeyBatteryGoalSoC)
	if !ok || rawSoC == "" {
		return nil
	}
	rawBy, _ := load(StateKeyBatteryGoalByMs)
	soc, errSoC := strconv.ParseFloat(rawSoC, 64)
	by, errBy := strconv.ParseInt(rawBy, 10, 64)
	g := mpc.BatteryGoal{SoC: soc, ByMs: by}
	if errSoC != nil || errBy != nil || g.Validate(now) != nil {
		return nil
	}
	return &g
}

type batteryGoalResponse struct {
	Active bool             `json:"active"`
	Goal   *mpc.BatteryGoal `json:"goal,omitempty"`
	// Plan is what the latest plan does for the goal.
	Plan *mpc.GoalPlan `json:"plan,omitempty"`
}

func (s *Server) batteryGoalResponse() batteryGoalResponse {
	out := batteryGoalResponse{Goal: s.deps.MPC.BatteryGoal(time.Now())}
	out.Active = out.Goal != nil
	if plan := s.deps.MPC.Latest(); plan != nil && out.Goal != nil && plan.Goal != nil && plan.Goal.Goal == *out.Goal {
		out.Plan = plan.Goal
	}
	return out
}

func (s *Server) saveBatteryGoal(g *mpc.BatteryGoal) error {
	if s.deps.State == nil {
		return nil
	}
	values := map[string]string{StateKeyBatteryGoalSoC: "", StateKeyBatteryGoalByMs: ""}
	if g != nil {
		values[StateKeyBatteryGoalSoC] = strconv.FormatFloat(g.SoC, 'f', -1, 64)
		values[StateKeyBatteryGoalByMs] = strconv.FormatInt(g.ByMs, 10)
	}
	return s.deps.State.SaveConfigValues(values)
}

// GET /api/battery/goal: the active battery goal and what the latest plan
// does for it.
func (s *Server) handleGetBatteryGoal(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, 503, map[string]string{"error": "planner not available"})
		return
	}
	writeJSON(w, 200, s.batteryGoalResponse())
}

// POST /api/battery/goal sets "at least soc by by_ms", replacing any other
// goal: {"soc_pct":80,"by_ms":...} or {"soc":0.8,"by_ms":...}. It is due at
// most 7 days ahead, ends when it is due, and holds across restarts until
// then. A soc above the battery's top is planned at the top, and the plan
// says so in planned_soc.
func (s *Server) handleSetBatteryGoal(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, 503, map[string]string{"error": "planner not available"})
		return
	}
	var req struct {
		SoC    *float64 `json:"soc,omitempty"`
		SoCPct *float64 `json:"soc_pct,omitempty"`
		ByMs   int64    `json:"by_ms"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if (req.SoC == nil) == (req.SoCPct == nil) {
		writeJSON(w, 400, map[string]string{"error": "send one of soc (0..1) or soc_pct (0..100)"})
		return
	}
	g := mpc.BatteryGoal{ByMs: req.ByMs}
	if req.SoC != nil {
		g.SoC = *req.SoC
	} else {
		g.SoC = *req.SoCPct / 100
	}
	if err := g.Validate(time.Now()); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := s.ApplyBatteryGoal(&g); err != nil {
		writeBandError(w, err)
		return
	}

	slog.Info("battery goal set", "soc", g.SoC, "by", time.UnixMilli(g.ByMs).UTC())
	writeJSON(w, 200, s.batteryGoalResponse())
}

// DELETE /api/battery/goal clears the goal.
func (s *Server) handleClearBatteryGoal(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, 503, map[string]string{"error": "planner not available"})
		return
	}
	if err := s.ApplyBatteryGoal(nil); err != nil {
		writeBandError(w, err)
		return
	}

	slog.Info("battery goal cleared")
	writeJSON(w, 200, s.batteryGoalResponse())
}

// HasPlanner says whether this box plans, for what only a planner can keep.
func (s *Server) HasPlanner() bool { return s.deps.MPC != nil }

// ApplyBatteryGoal is the common commit point for local and session writes.
func (s *Server) ApplyBatteryGoal(g *mpc.BatteryGoal) error {
	if s.deps.MPC == nil {
		return errors.New("planner not available")
	}
	now := time.Now()
	if g != nil {
		if err := g.Validate(now); err != nil {
			return err
		}
	}
	bands := s.deps.MPC.SocBands(now)
	next := make([]mpc.SocBand, 0, len(bands)+1)
	for _, b := range bands {
		if b.ID != mpc.SocBandGoalID {
			next = append(next, b)
		}
	}
	if g != nil {
		next = append(next, mpc.SocBand{ID: mpc.SocBandGoalID, MinSoC: g.SoC, FromMs: g.ByMs})
	}
	if err := mpc.BandsConflict(next); err != nil {
		return err
	}
	if err := s.saveSocBands(next); err != nil {
		return err
	}
	if err := s.saveBatteryGoal(g); err != nil {
		return err
	}
	s.deps.MPC.SetSocBands(next)
	s.deps.MPC.RequestReplan("battery_goal_changed")
	return nil
}
