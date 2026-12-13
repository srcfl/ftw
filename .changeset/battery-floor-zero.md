---
"ftw": minor
---

The house reserve can now be under 5 %, down to 0, so FTW uses the whole
battery. Set it in Settings → Planner. Until you do, nothing changes: FTW plans
to 10 % and never discharges under 5 %. A minimum level the inverter reports
still holds, and a Ferroamp battery stops at 15 % until you set its own Min SoC
under Settings → Batteries. A config file that already says
`planner.soc_min: 0` used to mean 10 % and now means 0.
