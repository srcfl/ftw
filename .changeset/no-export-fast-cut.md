---
"ftw": patch
---

In planner_self, planner_cheap and passive arbitrage, a battery that
discharges while the meter shows export now cuts that discharge on the next
tick, past the slew limit. With the setup guide's 500 W a tick, each drop in
house load, such as a heat pump's compressor stopping, sold battery energy
for about half a minute. Raising the discharge again still follows the slew
limit, and a discharge that feeds a car the battery does not cover keeps its
ramp.
