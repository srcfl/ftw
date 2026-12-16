---
"ftw": patch
---

The modes `planner_self` and `planner_cheap` are gone, and passive arbitrage takes over from both. The dashboard and the apps already hid them; Home Assistant's mode select now loses both. If an automation or a script sets one, change it to `planner_passive_arbitrage`: the box refuses the old names and says which mode to use. A refused mode changes nothing, so the box stays in the mode it had. An automation that sets `charge` at night and `planner_self` in the morning would leave the box in `charge` all day, so change it before you update. Like the old modes, passive arbitrage never sells from the battery. It may charge the battery from the grid when power is cheap, which `planner_self` never did. A box that has an old mode saved, or gets one back from a backup, starts in passive arbitrage. The old setting `planner.mode: cheap_charge` becomes `passive_arbitrage`.
