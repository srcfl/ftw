---
"ftw": patch
---

Home use history keeps going when the solar inverter goes silent in daylight, for example under snow, as long as the electricity meter reads. After two minutes without a reading the solar power counts as 0 W, and those minutes are marked as an estimate and left out of forecast learning. Before, a restart while the inverter was silent left gaps until it reported again. If the site exports meanwhile, the panels are producing after all, and those minutes stay unknown.
