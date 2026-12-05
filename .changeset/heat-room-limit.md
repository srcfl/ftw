---
"ftw": minor
---

A heat zone can name the room it heats and the least that room may be (`room: {sensor, min_c}`). The plan holds the floor warm enough for it, and a room that cannot be read leaves the zone to its own thermostat. `shared_gain_k_per_h` leaves the neighbours' heat out of the plan in dear slots. Where the candidate twin has shown that it predicts better, it checks the next six hours of each plan and adds margin where the floor would pass its limit. Writing is unchanged and off by default.
