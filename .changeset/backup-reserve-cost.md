---
"ftw": minor
---

`GET /api/backup_reserve` shows what the backup reserve costs: `cost_ore`
over the plan's horizon and `cost_per_day_ore`, the grid cost of holding it
back net of the energy it keeps stored. Core prices it in the background
after each plan with a reserve; with several batteries it stays unknown.
