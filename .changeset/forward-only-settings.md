---
"ftw": patch
---

Removed one-time fixes that only a box older than v0.155.1 needed, and four settings that did nothing: `planner.soc_safety_floor_pct`, `planner.safety_floor_penalty_ore_kwh_hour`, `state.cold_retention_days` and `nova.reconcile_interval_h`. An old `config.yaml` or a restored backup that still holds them starts as before, and Core ignores them. A setup you began before the update opens as you left it.
