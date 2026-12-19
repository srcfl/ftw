package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/srcfl/ftw/go/internal/mpc"
)

// StateKeyBatterySocBands is the stored list of SoC bands. A band stays
// until it ends, including across a restart. The battery goal is the band
// with id "goal".
const StateKeyBatterySocBands = "battery_soc_bands"

// StateKeyBatteryReserveWindows is the previous list, read once when a box
// has not yet stored soc bands.
const StateKeyBatteryReserveWindows = "battery_reserve_windows"

// ErrNoSocBand is returned when a delete names an id that is not stored.
var ErrNoSocBand = errors.New("no soc band with that id")

// LoadSocBands reads the stored bands. A box that has not saved this key
// yet is read from the older reserve-window list and from the battery goal,
// so one restart brings them into the one list.
func LoadSocBands(load func(key string) (string, bool), now time.Time) []mpc.SocBand {
	if raw, ok := load(StateKeyBatterySocBands); ok {
		if raw == "" {
			return nil
		}
		var list []mpc.SocBand
		if err := json.Unmarshal([]byte(raw), &list); err != nil {
			slog.Warn("soc band: ignoring the stored list", "err", err)
			return nil
		}
		return keepSocBands(list, now)
	}
	var list []mpc.SocBand
	if raw, ok := load(StateKeyBatteryReserveWindows); ok && raw != "" {
		var old []struct {
			ID      string  `json:"id"`
			SoC     float64 `json:"soc"`
			FromMs  int64   `json:"from_ms"`
			UntilMs int64   `json:"until_ms"`
		}
		if err := json.Unmarshal([]byte(raw), &old); err != nil {
			slog.Warn("soc band: ignoring the stored reserve windows", "err", err)
		} else {
			for _, w := range old {
				list = append(list, mpc.SocBand{ID: w.ID, MinSoC: w.SoC, FromMs: w.FromMs, UntilMs: w.UntilMs})
			}
		}
	}
	if !hasGoalBand(list) {
		if g := LoadBatteryGoal(load, now); g != nil {
			list = append(list, mpc.SocBand{ID: mpc.SocBandGoalID, MinSoC: g.SoC, FromMs: g.ByMs})
		}
	}
	return keepSocBands(list, now)
}

func hasGoalBand(list []mpc.SocBand) bool {
	for _, b := range list {
		if b.ID == mpc.SocBandGoalID {
			return true
		}
	}
	return false
}

func keepSocBands(list []mpc.SocBand, now time.Time) []mpc.SocBand {
	kept := make([]mpc.SocBand, 0, len(list))
	for _, b := range list {
		if err := b.Validate(now); err != nil {
			slog.Warn("soc band: ignoring a stored band", "id", b.ID, "err", err)
			continue
		}
		kept = append(kept, b)
	}
	return kept
}

type socBandsResponse struct {
	Bands []mpc.SocBand  `json:"bands"`
	Plans []mpc.BandPlan `json:"plans,omitempty"`
	// EffectiveFloorSoC is the highest minimum in force now. Zero when
	// none holds, and while the site is off the grid.
	EffectiveFloorSoC float64 `json:"effective_floor_soc"`
	// EffectiveCeilingSoC is the lowest maximum in force now. Null when
	// no band sets a maximum, and while the site is off the grid.
	EffectiveCeilingSoC *float64 `json:"effective_ceiling_soc"`
	// Released is set while the site is off the grid. Minimum and maximum
	// are both let go.
	Released bool `json:"released,omitempty"`
	// ShortWh is the largest shortfall in the latest plan.
	ShortWh float64 `json:"short_wh,omitempty"`
}

func (s *Server) bandsReleased() bool {
	if s.deps.OffGridHeld != nil && s.deps.OffGridHeld() {
		return true
	}
	return s.deps.MPC != nil && s.deps.MPC.SiteOffGrid()
}

func (s *Server) socBandsResponse(now time.Time) socBandsResponse {
	released := s.bandsReleased()
	bands := s.deps.MPC.SocBands(now)
	if bands == nil {
		bands = []mpc.SocBand{}
	}
	out := socBandsResponse{Bands: bands, Released: released}
	if !released {
		out.EffectiveFloorSoC = s.deps.MPC.SocBandFloorSoC(now)
		if ceil := s.deps.MPC.SocBandCeilingSoC(now); ceil > 0 {
			out.EffectiveCeilingSoC = &ceil
		}
	}
	plan := s.deps.MPC.Latest()
	if plan == nil {
		return out
	}
	for _, b := range bands {
		for _, p := range plan.Bands {
			if p.Band != b {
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

// socBandsStatus is the /api/status block. Nil when the planner is not running.
func (s *Server) socBandsStatus(now time.Time) map[string]any {
	if s.deps.MPC == nil {
		return nil
	}
	body := s.socBandsResponse(now)
	out := map[string]any{
		"bands":                 body.Bands,
		"effective_floor_soc":   body.EffectiveFloorSoC,
		"effective_ceiling_soc": body.EffectiveCeilingSoC,
	}
	if body.Released {
		out["released"] = true
	}
	if body.ShortWh > 0 {
		out["short_wh"] = body.ShortWh
	}
	return out
}

// saveSocBands stores the list and the goal keys an older Core reads, in one
// write, so a failed save leaves none of them changed.
func (s *Server) saveSocBands(list []mpc.SocBand) error {
	if s.deps.State == nil {
		return nil
	}
	values := map[string]string{StateKeyBatterySocBands: "", StateKeyBatteryGoalSoC: "", StateKeyBatteryGoalByMs: ""}
	if len(list) > 0 {
		b, err := json.Marshal(list)
		if err != nil {
			return err
		}
		values[StateKeyBatterySocBands] = string(b)
	}
	if g := goalFromBands(list); g != nil {
		values[StateKeyBatteryGoalSoC] = strconv.FormatFloat(g.SoC, 'f', -1, 64)
		values[StateKeyBatteryGoalByMs] = strconv.FormatInt(g.ByMs, 10)
	}
	return s.deps.State.SaveConfigValues(values)
}

func (s *Server) commitSocBands(list []mpc.SocBand, reason string) error {
	if err := mpc.BandsConflict(list); err != nil {
		return err
	}
	if err := s.saveSocBands(list); err != nil {
		return err
	}
	s.deps.MPC.SetSocBands(list)
	s.deps.MPC.RequestReplan(reason)
	return nil
}

func goalFromBands(list []mpc.SocBand) *mpc.BatteryGoal {
	for _, b := range list {
		if b.ID == mpc.SocBandGoalID && b.Point() && b.HasMin() && !b.HasMax() {
			return &mpc.BatteryGoal{SoC: b.MinSoC, ByMs: b.FromMs}
		}
	}
	return nil
}

func newSocBandID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "b" + hex.EncodeToString(b[:]), nil
}

func upsertSocBand(list []mpc.SocBand, b mpc.SocBand) ([]mpc.SocBand, error) {
	for i := range list {
		if list[i].ID == b.ID {
			next := append([]mpc.SocBand(nil), list...)
			next[i] = b
			return next, nil
		}
	}
	if len(list) >= mpc.SocBandMaxCount {
		return nil, errors.New("at most 16 soc bands")
	}
	return append(append([]mpc.SocBand(nil), list...), b), nil
}

func writeBandError(w http.ResponseWriter, err error) {
	var crossed *mpc.BandConflictError
	if errors.As(err, &crossed) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": crossed.Error(), "reason": "band_conflict"})
		return
	}
	if errors.Is(err, errSocBandRejected) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
}

// GET /api/battery/soc-bands lists the bands that have not ended, the floor
// and ceiling in force now, and what the latest plan does for them.
func (s *Server) handleGetSocBands(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planner not available"})
		return
	}
	writeJSON(w, http.StatusOK, s.socBandsResponse(time.Now()))
}

// POST /api/battery/soc-bands adds a band, or replaces the one with the
// same id. Send at least one of min_soc / min_soc_pct and max_soc /
// max_soc_pct. from_ms defaults to now. Without until_ms the band is a
// point at from_ms. min equal to max is a target. Overlapping bands whose
// minimum would sit above a maximum are refused with 409.
func (s *Server) handlePostSocBand(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planner not available"})
		return
	}
	var req struct {
		ID        string   `json:"id"`
		MinSoC    *float64 `json:"min_soc,omitempty"`
		MinSoCPct *float64 `json:"min_soc_pct,omitempty"`
		MaxSoC    *float64 `json:"max_soc,omitempty"`
		MaxSoCPct *float64 `json:"max_soc_pct,omitempty"`
		FromMs    int64    `json:"from_ms"`
		UntilMs   int64    `json:"until_ms"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if req.MinSoC != nil && req.MinSoCPct != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "send one of min_soc (0..1) or min_soc_pct (0..100)"})
		return
	}
	if req.MaxSoC != nil && req.MaxSoCPct != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "send one of max_soc (0..1) or max_soc_pct (0..100)"})
		return
	}
	if req.MinSoC == nil && req.MinSoCPct == nil && req.MaxSoC == nil && req.MaxSoCPct == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "send a minimum or a maximum"})
		return
	}
	band := mpc.SocBand{ID: req.ID, FromMs: req.FromMs, UntilMs: req.UntilMs}
	if req.MinSoC != nil {
		band.MinSoC = *req.MinSoC
	} else if req.MinSoCPct != nil {
		band.MinSoC = *req.MinSoCPct / 100
	}
	if req.MaxSoC != nil {
		band.MaxSoC = *req.MaxSoC
	} else if req.MaxSoCPct != nil {
		band.MaxSoC = *req.MaxSoCPct / 100
	}
	omittedFrom := band.FromMs == 0
	if err := s.ApplySocBand(&band); err != nil {
		msg := err.Error()
		if omittedFrom && band.Point() && strings.Contains(msg, "from must be in the future") {
			msg = "a point needs from_ms in the future; a hold may omit from_ms to start now"
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
			return
		}
		writeBandError(w, err)
		return
	}
	slog.Info("soc band set", "id", band.ID, "min", band.MinSoC, "max", band.MaxSoC,
		"from", time.UnixMilli(band.FromMs).UTC(), "until_ms", band.UntilMs)
	writeJSON(w, http.StatusOK, s.socBandsResponse(time.Now()))
}

// errSocBandRejected marks a band the planner will not store.
var errSocBandRejected = errors.New("soc band rejected")

type rejectedBand struct{ error }

func (rejectedBand) Is(target error) bool { return target == errSocBandRejected }

// ApplySocBand is the common commit point for the HTTP route and the app
// command. An empty id is minted. An empty from is now. id "goal" is
// reserved for /api/battery/goal.
func (s *Server) ApplySocBand(b *mpc.SocBand) error {
	if s.deps.MPC == nil {
		return errors.New("planner not available")
	}
	if b == nil {
		return errors.New("missing soc band")
	}
	if b.ID == mpc.SocBandGoalID {
		return rejectedBand{errors.New("id goal is /api/battery/goal")}
	}
	s.socBandsMu.Lock()
	defer s.socBandsMu.Unlock()
	now := time.Now()
	if b.FromMs == 0 {
		b.FromMs = now.UnixMilli()
	}
	if b.ID == "" {
		id, err := newSocBandID()
		if err != nil {
			return err
		}
		b.ID = id
	}
	if err := b.Validate(now); err != nil {
		return rejectedBand{err}
	}
	next, err := upsertSocBand(s.deps.MPC.SocBands(now), *b)
	if err != nil {
		return rejectedBand{err}
	}
	if err := mpc.BandsConflict(next); err != nil {
		return err
	}
	return s.commitSocBands(next, "soc_band_changed")
}

// DELETE /api/battery/soc-bands/{id} removes one band, including the goal.
func (s *Server) handleDeleteSocBand(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planner not available"})
		return
	}
	id := r.PathValue("id")
	if err := s.ClearSocBand(id); err != nil {
		if errors.Is(err, ErrNoSocBand) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	slog.Info("soc band cleared", "id", id)
	writeJSON(w, http.StatusOK, s.socBandsResponse(time.Now()))
}

// DELETE /api/battery/soc-bands removes every band, including the goal.
func (s *Server) handleClearSocBands(w http.ResponseWriter, r *http.Request) {
	if s.deps.MPC == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planner not available"})
		return
	}
	if err := s.ClearSocBand(""); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	slog.Info("soc bands cleared")
	writeJSON(w, http.StatusOK, s.socBandsResponse(time.Now()))
}

// ClearSocBand removes one band, or all of them when id is empty.
func (s *Server) ClearSocBand(id string) error {
	if s.deps.MPC == nil {
		return errors.New("planner not available")
	}
	s.socBandsMu.Lock()
	defer s.socBandsMu.Unlock()
	now := time.Now()
	if id == "" {
		return s.commitSocBands(nil, "soc_bands_cleared")
	}
	if !mpc.ValidSocBandID(id) {
		return ErrNoSocBand
	}
	list := s.deps.MPC.SocBands(now)
	next := make([]mpc.SocBand, 0, len(list))
	found := false
	for _, b := range list {
		if b.ID == id {
			found = true
			continue
		}
		next = append(next, b)
	}
	if !found {
		return ErrNoSocBand
	}
	return s.commitSocBands(next, "soc_band_cleared")
}
