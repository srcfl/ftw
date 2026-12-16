---
"ftw": minor
---

A household's own heat rules can now control the heat pump (its pauses, curve and hot water mode) and the electric floors, when both `heat.write` and the new `heat.rules.write` are set. It is off until then. Core keeps the hot water warm whatever the rules say: by default at most two hours under 50 °C and never under 45 °C while its heat is held back. The rooms' loops stay in shadow. An economy day can lower the curve no further than the tank follows. A driver may declare a mode it counts with whole numbers as `discrete_mode`.
