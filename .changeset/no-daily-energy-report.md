---
"ftw": patch
---

The box no longer sends the daily energy report: six whole-kWh sums for each day. The hourly statistics already carry those six kinds of energy, and they do not change. With FTW Cloud on, a box now sends two kinds of statistics: the hourly values, which Sourceful links to your Cloud home for 48 hours so it can delete them, and one daily fleet report with no box id. Settings → FTW app → Statistics says what each one carries. `GET /api/fleet-ping` no longer has `energy`. Boxes on older releases send the report until they update; FTW Cloud accepts it and stores nothing.
