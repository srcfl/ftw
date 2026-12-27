package api

import (
	"net/http"
	"time"

	"github.com/srcfl/ftw/go/internal/loadmodel"
)

type loadModelStats struct {
	Samples         int64   `json:"samples"`
	MAEW            float64 `json:"mae_w"`
	PeakW           float64 `json:"peak_w"`
	Quality         float64 `json:"quality"`
	LastMs          int64   `json:"last_ms"`
	HeatingWPerDegC float64 `json:"heating_w_per_degc"`
	BucketsWarm     int     `json:"buckets_warm"`
	BucketsTotal    int     `json:"buckets_total"`
}

func (s *Server) handleLoadModel(w http.ResponseWriter, r *http.Request) {
	if s.deps.LoadModel == nil {
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	snap := s.deps.LoadModel.Snapshot()
	active := snap.Profiles[snap.ActiveProfile]
	profiles := make(map[loadmodel.Profile]loadModelStats, len(snap.Profiles))
	for _, profile := range loadmodel.Profiles() {
		if m, ok := snap.Profiles[profile]; ok {
			profiles[profile] = loadModelStatsFrom(m)
		}
	}
	stats := loadModelStatsFrom(active)
	awayUntilMS := int64(0)
	if snap.ActiveProfile == loadmodel.ProfileAway {
		awayUntilMS = snap.Away.UntilMS
	}
	writeJSON(w, 200, map[string]any{
		"enabled":            true,
		"profile":            snap.ActiveProfile,
		"active_profile":     snap.ActiveProfile,
		"away_until_ms":      awayUntilMS,
		"profiles":           profiles,
		"samples":            stats.Samples,
		"mae_w":              stats.MAEW,
		"peak_w":             stats.PeakW,
		"quality":            stats.Quality,
		"last_ms":            stats.LastMs,
		"heating_w_per_degc": stats.HeatingWPerDegC,
		"buckets_warm":       stats.BucketsWarm,
		"buckets_total":      stats.BucketsTotal,
		"learning":           s.forecastLearningStatus("load"),
	})
}

func (s *Server) handleLoadModelProfile(w http.ResponseWriter, r *http.Request) {
	if s.deps.LoadModel == nil {
		writeJSON(w, 400, map[string]string{"error": "loadmodel disabled"})
		return
	}
	var req struct {
		Profile string `json:"profile"`
		Mode    string `json:"mode"`
		UntilMS int64  `json:"until_ms"`
	}
	if err := readJSON(r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	raw := req.Profile
	if raw == "" {
		raw = req.Mode
	}
	profile, ok := loadmodel.ParseProfile(raw)
	if !ok {
		writeJSON(w, 400, map[string]string{"error": "unknown load profile: " + raw})
		return
	}
	var until time.Time
	if req.UntilMS != 0 {
		until = time.UnixMilli(req.UntilMS)
		ahead := time.Until(until)
		switch {
		case profile != loadmodel.ProfileAway:
			writeJSON(w, 400, map[string]string{"error": "until_ms goes with the away profile"})
			return
		case ahead <= 0:
			writeJSON(w, 400, map[string]string{"error": "until_ms must be in the future"})
			return
		case ahead > loadmodel.MaxAway:
			writeJSON(w, 400, map[string]string{"error": "until_ms must be within a year"})
			return
		}
	}
	if err := s.deps.LoadModel.SetProfileUntil(profile, until); err != nil {
		writeJSON(w, 500, map[string]string{"error": "persist failed: " + err.Error()})
		return
	}
	if s.deps.MPC != nil {
		s.deps.MPC.RequestReplan("load_profile_changed")
	}
	writeJSON(w, 200, map[string]any{"status": "ok", "profile": profile, "away_until_ms": req.UntilMS})
}

func (s *Server) handleLoadModelReset(w http.ResponseWriter, r *http.Request) {
	s.handleForecastLearningReset(w, r, "load")
}

func loadModelStatsFrom(m loadmodel.Model) loadModelStats {
	warm := 0
	for i := 0; i < loadmodel.Buckets; i++ {
		if m.Bucket[i].Samples >= loadmodel.MinTrustSamples {
			warm++
		}
	}
	return loadModelStats{
		Samples:         m.Samples,
		MAEW:            m.MAE,
		PeakW:           m.PeakW,
		Quality:         m.Quality(),
		LastMs:          m.LastMs,
		HeatingWPerDegC: m.HeatingW_per_degC,
		BucketsWarm:     warm,
		BucketsTotal:    loadmodel.Buckets,
	}
}
