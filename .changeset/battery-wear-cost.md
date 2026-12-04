---
"ftw": minor
---

Settings → Planner has a Battery wear field: what each kWh the battery delivers costs you in wear, in öre (or your currency's minor unit) per kWh. Both planners count it in every mode, so the battery cycles only when a cycle earns more than it wears. It defaults to 0, which keeps today's plans. Savings figures stay on real prices. Energyplan receives it as each battery's `cycle_cost_per_kwh`; the YAML key is `planner.battery_wear_ore_kwh`.
