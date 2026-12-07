---
"ftw": minor
---

While the house is off the grid, FTW leaves it to the inverter. A fresh
off-grid report from an inverter stops control at once, before the outage
debounce, and an unknown grid reading, a config reload or a restarting
driver does not turn it back on; only a fresh on-grid report from every
inverter does. Dispatch closes with the reason `off_grid`, and FTW sends the
battery and inverter nothing: no setpoint, no PV curtailment, no phase
change, no resume and no default mode, not even once on the way in. The
house runs on the inverter's own backup logic. Chargers stay at a plain
0 W hold, so a car does not drain the battery that keeps the house up.
Manual commands are refused with `off_grid`.

To charge a car anyway, send `force_off_grid: true` with Start or Resume on
`POST /api/ev/command`, or with a charge on `POST /api/v2x/command`. That
one charger then charges, within the main fuse and import limits and without
a phase change, until its session ends or the grid is back; a restart or the
next outage starts at 0 W again. FTW does not know how much power the
inverter can give off grid, so the risk is yours. Before it forces a charge (the
V2X panel, or Charge now on a charger) the dashboard asks for confirmation
with that warning; cancel sends nothing. A forced command's
response carries a `warning` field and FTW logs a warning line. `/api/status` shows
`control_authority: inverter`, the plan as suspended, the forced chargers in
`off_grid_forced`, and the battery level and backup load the inverter
reports. The dashboard shows an off-grid banner in English and Swedish. A
site whose inverters report no grid state behaves as before.
