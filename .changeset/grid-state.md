---
"ftw": minor
---

FTW now knows when the house is islanded. A hybrid inverter's driver that
reads an explicit vendor status reports `grid_state` on its inverter stream
(`foxess_h3_smart` 0.11.0 and `konja-261-svk` 0.5.0, once the bundled
drivers' pin includes them). The site is
off grid once a fresh report has said so for 30 seconds, and back on grid
after every report has said so for a minute; with no report it is unknown,
and nothing behaves differently. `/api/status` shows `grid_state` with when
it began and the reports it rests on, and the control journal keeps each
outage as a warning. A device fault the inverter raises while islanded does
not hide its grid state. The site does not yet act on it, and the push
notifications follow with the app.
