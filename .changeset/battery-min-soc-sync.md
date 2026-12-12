---
"ftw": minor
---

FTW follows the minimum charge level the inverter itself holds. When a driver
reports `min_soc_on_grid_fract` and `min_soc_off_grid_fract` on the battery,
the on-grid value replaces the configured minimum for dispatch and for the
planner and for the battery-boost reserve check; the configured `soc_min` is
only a fallback for inverters that do not report it. The app shows each level
and where it came from (inverter, config or unknown, also in Settings →
Batteries), notes when the config differs, and, while the house is off the
grid, shows how much backup energy is left above the off-grid minimum and how
long it lasts at the current load. Off the grid FTW still only observes.
`batteries.<name>.soc_min_off_grid` is the config fallback for the off-grid
level. With no value from either source, the level reads unknown and the
planner keeps its existing behaviour.
