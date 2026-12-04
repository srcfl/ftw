---
"ftw": patch
---

A car with a departure goal no longer loses its cheaper charging slots when the battery discharges into export ahead of a solar peak in arbitrage mode. Core's reserve plan gave the car's last bit of energy to such a slot, where the plan's own checks forbid a car charging while the battery drives export, and then kept the first plan, charging the car at the price of the earliest hours. It now gives that energy to the next cheapest slot.
