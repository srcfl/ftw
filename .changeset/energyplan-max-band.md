---
"ftw": patch
---

A battery band with a maximum, such as "at most 60 % until 18:00", now reaches Energyplan when its worker can take it. Before, Energyplan never saw the maximum, charged past it, and FTW threw its plan away on every replan while the band held. On a site with more than one battery or car that left the last plan in place. This needs an Energyplan worker that announces `storage_max_energy_schedule`; until FTW bundles one, nothing changes.
