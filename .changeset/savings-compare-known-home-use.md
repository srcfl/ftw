---
"ftw": patch
---

`/api/savings/daily` no longer charges the saving for time it has nothing to compare with. While Home use is unknown, for example while a charger's power is unknown, that time has no baseline, so its import now stays out of `saved_ore` too. A day with no known Home use saves 0 at 0 % coverage instead of minus its whole bill. The bill is unchanged: `import_cost_ore`, `export_revenue_ore` and `actual_cost_ore` still count all measured import and export. A new `compared_actual_cost_ore` is the bill for the time that has a baseline, and `saved_ore` is `baseline_cost_ore` minus it. Totals and `self_consumption_saved_ore` follow the same rule. On days recorded before source intervals, the bill now also counts import while Home use was unknown.
