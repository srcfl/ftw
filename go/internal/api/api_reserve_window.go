package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
)

// StateKeyBatteryReserveWindows is the stored list of reserve windows. A
// window stays until it ends, including across a restart.
const StateKeyBatteryReserveWindows = "battery_reserve_windows"

// ErrNoReserveWindow is returned when a delete names an id that is not stored.
var ErrNoReserveWindow = errors.New("no reserve window with that id")

// LoadReserveWindows reads the stored windows, dropping any that have ended
// or cannot be planned. A missing or unreadable value is no windows.
func LoadReserveWindows(load func(key string) (string, bool), now time.Time) []mpc.ReserveWindow {
	raw, ok := load(StateKeyBatteryReserveWindows)
	if !ok || raw == "" {
		return nil
	}
	var list []mpc.ReserveWindow
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		slog.Warn("reserve window: ignoring the stored list", "err", err)
		return nil
	}
	kept := make([]mpc.ReserveWindow, 0, len(list))
	for _, w := range list {
		if err := w.Validate(now); err != nil {
			slog.Warn("reserve window: ignoring a stored window", "id", w.ID, "err", err)
			continue
		}
		kept = append(kept, w)
	}
	return kept
}

type reserveWindowsResponse struct {
	Windows []mpc.ReserveWindow `json:"windows"`
	// Plans is what the latest plan does for the windows it was built with.
	Plans []mpc.WindowPlan `json:"plans,omitempty"`
	// EffectiveFloorSoC is the floor in force now: the highest hold that
	// covers now, capped at the battery's top. Zero when none does, and
	// while the site is off the grid.
	EffectiveFloorSoC float64 `json:"effective_floor_soc"`
	// Released is set while the site is off the grid. The windows stay;
	// the floor is not enforced.
	Released bool `json:"released,omitempty"`
	// ShortWh is the largest shortfall in the latest plan.
	ShortWh float64 `json:"short_wh,omitempty"`
}

func (s *Server) reserveReleased() bool {
	if s.deps.OffGridHeld != nil && s.deps.OffGridHeld() {
		return true
	}
	return s.deps.MPC != nil && s.deps.MPC.SiteOffGrid()
}

func (s *Server) reserveWindowsResponse(now time.Time) reserveWindowsResponse {
	released := s.reserveReleased()
	windows := s.deps.MPC.ReserveWindows(now)
	if windows == nil {
		windows = []mpc.ReserveWindow{}
	}
	out := reserveWindowsResponse{Windows: windows, Released: released}
	if !released {
		out.EffectiveFloorSoC = s.deps.MPC.ReserveWindowFloorSoC(now)
	}
	plan := s.deps.MPC.Latest()
	if plan == nil {
		return out
	}
	for _, w := range windows {
		for _, p := range plan.Windows {
			if p.Window != w {
				continue
			}
			out.Plans = append(out.Plans, p)
			if p.ShortWh > out.ShortWh {
				out.ShortWh = p.ShortWh
			}
		}
	}
	return out
}

// reserveWindowsStatus is the /api/status block. Nil when the planner is
// not running, so a status from a test box without one stays as it was.
func (s *Server) reserveWindowsStatus(now time.Time) map[string]any {
	if s.deps.MPC == nil {
		return nil
	}
	body := s.reserveWindowsResponse(now)
	out := map[string]any{
		"windows":             body.Windows,
		"effective_floor_soc": body.EffectiveFloorSoC,
	}
	if body.Released {
		out["released"] = true
	}
	if body.ShortWh > 0 {
		out["short_wh"] = body.ShortWh
	}
	return out
}

func (s *Server) saveReserveWindows(list []mpc.ReserveWindow) error {
	if s.deps.State == nil {
		return nil
	}
	raw := ""
	if len(list) > 0 {
		b, err := json.Marshal(list)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	return s.deps.State.SaveConfigValues(map[string]string{StateKeyBatteryReserveWindows: raw})
}

func (s *Server) commitReserveWindows(list []mpc.ReserveWindow, reason string) error {
	if err := s.saveReserveWindows(list); err != nil {
		return err
	}
	s.deps.MPC.SetReserveWindows(list)
	s.deps.MPC.RequestReplan(reason)
	return nil
}

func newReserveWindowID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "w" + hex.EncodeToString(b[:]), nil
}

func upsertReserveWindow(list []mpc.ReserveWindow, w mpc.ReserveWindow) ([]mpc.ReserveWindow, error) {
	for i := range list {
		if list[i].ID == w.ID {
			next := append([]mpc.ReserveWindow(nil), list...)
			next[i] = w
			return next, nil
		}
	}
	if len(list) >= mpc.ReserveWindowMaxCount {
		return nil, errors.New("at most 16 reserve windows")
	}
	return append(append([]mpc.ReserveWindow(nil), list...), w), nil
}

// GET /api/battery/reserve-windows lists the windows that have not ended,
// the floor in force now, and what the latest plan does for them.
func (s *Server) handleGetReserveWindows(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planner not available"})
		return
	}
	writeJSON(w, http.StatusOK, s.reserveWindowsResponse(time.Now()))
}

// POST /api/battery/reserve-windows adds a window, or replaces the one with
// the same id. {"soc_pct":40,"until_ms":…} holds 40 % from now.
// {"soc":0.95,"from_ms":…} is a point goal, the list form of
// /api/battery/goal. {"soc":0.95,"from_ms":…,"until_ms":…} reaches 95 % by
// from_ms and holds it until until_ms. A soc above the battery's top is
// planned at the top. The window is stored until it ends.
func (s *Server) handlePostReserveWindow(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planner not available"})
		return
	}
	var req struct {
		ID      string   `json:"id"`
		SoC     *float64 `json:"soc,omitempty"`
		SoCPct  *float64 `json:"soc_pct,omitempty"`
		FromMs  int64    `json:"from_ms"`
		UntilMs int64    `json:"until_ms"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if (req.SoC == nil) == (req.SoCPct == nil) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "send one of soc (0..1) or soc_pct (0..100)"})
		return
	}
	window := mpc.ReserveWindow{ID: req.ID, FromMs: req.FromMs, UntilMs: req.UntilMs}
	if req.SoC != nil {
		window.SoC = *req.SoC
	} else {
		window.SoC = *req.SoCPct / 100
	}
	omittedFrom := window.FromMs == 0
	if err := s.ApplyReserveWindow(&window); err != nil {
		code := http.StatusBadRequest
		if !errors.Is(err, errReserveWindowRejected) {
			code = http.StatusInternalServerError
		}
		msg := err.Error()
		if omittedFrom && window.Point() && strings.Contains(msg, "from must be in the future") {
			msg = "a point goal needs from_ms in the future; a hold may omit from_ms to start now"
		}
		writeJSON(w, code, map[string]string{"error": msg})
		return
	}
	slog.Info("reserve window set", "id", window.ID, "soc", window.SoC,
		"from", time.UnixMilli(window.FromMs).UTC(), "until_ms", window.UntilMs)
	writeJSON(w, http.StatusOK, s.reserveWindowsResponse(time.Now()))
}

// errReserveWindowRejected marks a window the planner will not store.
// Persist failures are not wrapped with it. The error text is the cause.
var errReserveWindowRejected = errors.New("reserve window rejected")

type rejectedWindow struct{ error }

func (rejectedWindow) Is(target error) bool { return target == errReserveWindowRejected }

// ApplyReserveWindow is the common commit point for the HTTP route and the
// app command. An empty id is minted. An empty from is now. A window that
// cannot be planned is refused and nothing is stored.
func (s *Server) ApplyReserveWindow(w *mpc.ReserveWindow) error {
	if s.deps.MPC == nil {
		return errors.New("planner not available")
	}
	if w == nil {
		return errors.New("missing reserve window")
	}
	now := time.Now()
	if w.FromMs == 0 {
		w.FromMs = now.UnixMilli()
	}
	if w.ID == "" {
		id, err := newReserveWindowID()
		if err != nil {
			return err
		}
		w.ID = id
	}
	if err := w.Validate(now); err != nil {
		return rejectedWindow{err}
	}
	next, err := upsertReserveWindow(s.deps.MPC.ReserveWindows(now), *w)
	if err != nil {
		return rejectedWindow{err}
	}
	return s.commitReserveWindows(next, "reserve_window_changed")
}

// DELETE /api/battery/reserve-windows/{id} removes one window.
func (s *Server) handleDeleteReserveWindow(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planner not available"})
		return
	}
	id := r.PathValue("id")
	if err := s.ClearReserveWindow(id); err != nil {
		if errors.Is(err, ErrNoReserveWindow) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	slog.Info("reserve window cleared", "id", id)
	writeJSON(w, http.StatusOK, s.reserveWindowsResponse(time.Now()))
}

// DELETE /api/battery/reserve-windows removes every window.
func (s *Server) handleClearReserveWindows(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planner not available"})
		return
	}
	if err := s.ClearReserveWindow(""); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	slog.Info("reserve windows cleared")
	writeJSON(w, http.StatusOK, s.reserveWindowsResponse(time.Now()))
}

// ClearReserveWindow removes one window, or all of them when id is empty.
// Removing an id that is not stored returns ErrNoReserveWindow and changes
// nothing. Removing all is not an error when the list is already empty.
func (s *Server) ClearReserveWindow(id string) error {
	if s.deps.MPC == nil {
		return errors.New("planner not available")
	}
	now := time.Now()
	if id == "" {
		return s.commitReserveWindows(nil, "reserve_windows_cleared")
	}
	if !mpc.ValidReserveWindowID(id) {
		return ErrNoReserveWindow
	}
	list := s.deps.MPC.ReserveWindows(now)
	next := make([]mpc.ReserveWindow, 0, len(list))
	found := false
	for _, w := range list {
		if w.ID == id {
			found = true
			continue
		}
		next = append(next, w)
	}
	if !found {
		return ErrNoReserveWindow
	}
	return s.commitReserveWindows(next, "reserve_window_cleared")
}
