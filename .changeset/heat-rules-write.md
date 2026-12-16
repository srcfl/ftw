---
"ftw": minor
---

A household's own heat rules can now control the heat pump: its pauses, curve and hot water mode, when both `heat.write` and the new `heat.rules.write` are set. It is off until then. Core keeps the hot water warm whatever the rules say: by default at most two hours under 50 °C and never under 45 °C while its heat is held back. The rooms' loops and the electric floors stay in shadow. A driver may declare a mode it counts with whole numbers as `discrete_mode`.
