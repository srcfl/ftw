---
"ftw": minor
---

While the house is off the grid, FTW leaves it to the inverter. Once the
site counts as islanded, dispatch closes with the reason `off_grid`: every
driver gets its autonomous default mode once, so the battery runs on the
inverter's own backup logic, and chargers stand down at 0 W so a car does
not drain the battery that keeps the house up. Planned grid import and export
stop with it. When the grid has been back for a minute, control resumes. A
site whose inverters report no grid state behaves as before.
