package state

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// DiagnosticsRecentRetention is how long planner snapshots stay in SQLite.
// Plain history maintenance deletes older rows.
const DiagnosticsRecentRetention = 7 * 24 * time.Hour

// storedPlans are the snapshots from planner_plans, and those that an older
// release left in planner_diagnostics until they have aged out. json holds at
// least the solver's part of each snapshot.
const storedPlans = `(
	SELECT ts_ms, reason, zone, total_cost_ore, horizon_slots, solver_json AS json FROM planner_plans
	UNION ALL
	SELECT ts_ms, reason, zone, total_cost_ore, horizon_slots, json FROM planner_diagnostics)`

// DiagnosticSummary is the light-weight row the timeline UI consumes. No
// full JSON blob — the UI fetches that on demand via LoadDiagnosticAt.
type DiagnosticSummary struct {
	TsMs         int64   `json:"ts_ms"`
	Reason       string  `json:"reason"`
	Zone         string  `json:"zone"`
	TotalCostOre float64 `json:"total_cost_ore"`
	HorizonSlots int     `json:"horizon_slots"`
}

// DiagnosticRow is the full persisted record the detail view shows.
type DiagnosticRow struct {
	DiagnosticSummary
	JSON string `json:"json"`
}

// SaveDiagnostic persists one planner replan snapshot. Upserts on conflict
// so a replan that happens to reuse a ts_ms (should not in practice —
// time.Now().UnixMilli() has ms precision and replans are minutes apart)
// overwrites cleanly rather than failing.
func (s *Store) SaveDiagnostic(tsMs int64, reason, zone string,
	totalCostOre float64, horizonSlots int, js string) error {
	if tsMs <= 0 {
		return fmt.Errorf("SaveDiagnostic: ts_ms must be positive")
	}
	// What the summaries read stays plain text. The rest is some 95 kB of JSON
	// in each replan, which gzip makes ten times smaller.
	var facts struct {
		Solver json.RawMessage `json:"solver,omitempty"`
	}
	_ = json.Unmarshal([]byte(js), &facts) // what is not JSON has no solver
	solver, err := json.Marshal(facts)
	if err != nil {
		return err
	}
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	if _, err := io.WriteString(w, js); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO planner_plans
		 (ts_ms, reason, zone, total_cost_ore, horizon_slots, solver_json, json_gz)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (ts_ms) DO UPDATE SET
		   reason=excluded.reason, zone=excluded.zone,
		   total_cost_ore=excluded.total_cost_ore,
		   horizon_slots=excluded.horizon_slots,
		   solver_json=excluded.solver_json, json_gz=excluded.json_gz`,
		tsMs, reason, zone, totalCostOre, horizonSlots, string(solver), packed.Bytes())
	return err
}

// LoadDiagnosticsInRange returns summaries for replans in [sinceMs, untilMs],
// newest first. Caller-chosen `limit` caps the result; 0 = no limit. Used
// by the timeline list in the UI.
func (s *Store) LoadDiagnosticsInRange(sinceMs, untilMs int64,
	limit int) ([]DiagnosticSummary, error) {
	var args []any
	q := `SELECT ts_ms, reason, zone, total_cost_ore, horizon_slots
	      FROM ` + storedPlans + `
	      WHERE ts_ms >= ? AND ts_ms <= ?
	      ORDER BY ts_ms DESC`
	args = append(args, sinceMs, untilMs)
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DiagnosticSummary, 0, 32)
	for rows.Next() {
		var r DiagnosticSummary
		if err := rows.Scan(&r.TsMs, &r.Reason, &r.Zone,
			&r.TotalCostOre, &r.HorizonSlots); err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PlannerReplan is a stored replan with the solver fields the support week
// counts: which engine made the plan, and whether it was Core's fallback.
type PlannerReplan struct {
	DiagnosticSummary
	Engine         string `json:"engine,omitempty"`
	Backend        string `json:"backend,omitempty"`
	Status         string `json:"status,omitempty"`
	Fallback       bool   `json:"fallback,omitempty"`
	FallbackReason string `json:"fallback_reason,omitempty"`
}

// PlannerReplans returns the replans in [sinceMs, untilMs], oldest first.
// A positive limit keeps the newest. SQLite reads the solver fields from
// each blob, so Go never holds the full snapshots.
func (s *Store) PlannerReplans(ctx context.Context, sinceMs, untilMs int64, limit int) ([]PlannerReplan, error) {
	q := `SELECT ts_ms, reason, zone, total_cost_ore, horizon_slots,
	        COALESCE(json_extract(json, '$.solver.engine'), ''),
	        COALESCE(json_extract(json, '$.solver.backend'), ''),
	        COALESCE(json_extract(json, '$.solver.status'), ''),
	        COALESCE(json_extract(json, '$.solver.fallback') = 1, 0),
	        COALESCE(json_extract(json, '$.solver.fallback_reason'), '')
	      FROM ` + storedPlans + ` WHERE ts_ms >= ? AND ts_ms <= ?
	      ORDER BY ts_ms DESC`
	args := []any{sinceMs, untilMs}
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlannerReplan{}
	for rows.Next() {
		var r PlannerReplan
		if err := rows.Scan(&r.TsMs, &r.Reason, &r.Zone, &r.TotalCostOre, &r.HorizonSlots,
			&r.Engine, &r.Backend, &r.Status, &r.Fallback, &r.FallbackReason); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// PlannerDay sums the plans kept since sinceMs: how many, the longest any
// took to solve in milliseconds, and how many were a fallback plan. The
// anonymous fleet report coarsens these into buckets; nothing else of a plan
// leaves this query.
func (s *Store) PlannerDay(sinceMs int64) (plans int, slowestMs float64, fallbacks int, err error) {
	err = s.db.QueryRow(
		`SELECT COUNT(*),
		        COALESCE(MAX(json_extract(json, '$.solver.solve_ms')), 0),
		        COALESCE(SUM(json_extract(json, '$.solver.fallback') = 1), 0)
		 FROM `+storedPlans+` WHERE ts_ms >= ?`, sinceMs).Scan(&plans, &slowestMs, &fallbacks)
	return plans, slowestMs, fallbacks, err
}

// LoadDiagnosticAt returns the snapshot that was active at tsMs — the
// most recent one with ts_ms <= tsMs. This is the correct semantics for
// "what plan was driving the EMS at this moment?": if a replan ran at
// 02:00:00 and another at 02:15:00, then asking for 02:07:00 returns the
// 02:00 snapshot. Returns (nil, nil) when no snapshot is ≤ tsMs.
func (s *Store) LoadDiagnosticAt(tsMs int64) (*DiagnosticRow, error) {
	var newest *DiagnosticRow
	for _, q := range []string{
		`SELECT ts_ms, reason, zone, total_cost_ore, horizon_slots, json_gz FROM planner_plans`,
		`SELECT ts_ms, reason, zone, total_cost_ore, horizon_slots, json FROM planner_diagnostics`,
	} {
		var r DiagnosticRow
		var data []byte
		err := s.db.QueryRow(q+` WHERE ts_ms <= ? ORDER BY ts_ms DESC LIMIT 1`, tsMs).
			Scan(&r.TsMs, &r.Reason, &r.Zone, &r.TotalCostOre, &r.HorizonSlots, &data)
		if err == sql.ErrNoRows || err == nil && newest != nil && newest.TsMs >= r.TsMs {
			continue
		}
		if err != nil {
			return nil, err
		}
		if z, err := gzip.NewReader(bytes.NewReader(data)); err == nil {
			if data, err = io.ReadAll(z); err != nil {
				return nil, fmt.Errorf("read planner snapshot of %d: %w", r.TsMs, err)
			}
		}
		r.JSON = string(data)
		newest = &r
	}
	return newest, nil
}

// pruneDiagnosticsBefore deletes snapshots older than cutoffMs in bounded
// batches. The rows of an older release are 85-170 kB of JSON each, so one
// unbounded DELETE would free hundreds of MB inside a single write lock and
// starve live writers, as in the 2026-07-16 prune incident. The IN-subquery
// form works without the DELETE...LIMIT compile flag.
func (s *Store) pruneDiagnosticsBefore(ctx context.Context, cutoffMs int64) (int64, error) {
	const batch = 32
	var deleted int64
	for _, table := range []string{"planner_plans", "planner_diagnostics"} {
		for {
			if err := ctx.Err(); err != nil {
				return deleted, err
			}
			res, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE ts_ms IN (
				SELECT ts_ms FROM `+table+` WHERE ts_ms < ? ORDER BY ts_ms LIMIT ?)`, cutoffMs, batch)
			if err != nil {
				return deleted, fmt.Errorf("delete old planner snapshots: %w", err)
			}
			n, _ := res.RowsAffected()
			deleted += n
			if n < batch {
				break
			}
			if err := pauseMaintenance(ctx); err != nil {
				return deleted, err
			}
		}
	}
	return deleted, nil
}
