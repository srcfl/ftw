---
"ftw": minor
---

The common house model now reads houses without a heat pump or floor sensors: each reading can be named on its own in `heat-twin.json`, and a room can have an electric radiator. A room in `heat.zones` can be planned with it by setting `model: house`. `heat.rules` holds a household's own rules in shadow: when to pause a heat pump, preheat, time the hot water, close the rooms' loops, how warm electric floors should be, and a fire in the stove. What they would do is shown in `/api/heat/plan` and logged, and never written. All of it is off until the owner sets it.

Several controls on one device can now be held at the same time, such as a heat pump's curve and hot water, when its driver declares `release_alone` on them. One ending leaves the others. Other drivers work as before.
