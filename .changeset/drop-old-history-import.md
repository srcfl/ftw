---
"ftw": patch
---

FTW no longer imports history from before v0.131: raw readings in `state.db` and the Parquet files in `cold/`. A box that has run v0.155.1 or later has finished that work, and its charts, costs and energy totals do not change. If a box still has old history to import, FTW starts as usual, leaves it on disk and says in the log that v0.197 can still import it. The planner page shows the last seven days and no longer reads older plans from files.
