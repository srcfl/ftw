---
"ftw": patch
---

If the Energyplan worker stops between plans, for example when the system kills it for memory, the next plan now starts a fresh worker. Before, that one plan failed and fell back to the simpler built-in plan.
