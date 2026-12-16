---
"ftw": minor
---

FTW no longer imports history from its older releases: raw readings in `state.db` from before v0.131 and the Parquet files in `cold/`. A box that has run v0.155.1 or later has finished that work, unless the import was still running when it updated. Its charts, costs and energy totals do not change. If something is left, FTW starts as usual and keeps the old files. The dashboard and `ftw status` then say that some older device charts are missing; site charts, energy and cost are complete. v0.198 can still import the rest: see "Finish an old history import" in `docs/backup-and-restore.md`, which also shows how to check before you update. The planner page shows the last seven days and no longer reads older plans from files.
