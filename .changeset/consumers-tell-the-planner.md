---
"ftw": minor
---

The parts of a home's load can now be known parts: a sauna, a heat pump, a
stove, a charger another service controls. Each reports what it draws, from a
driver given a `consumer:` block (a Shelly on the sauna, a heat pump driver's
`hp_power_w`), from Home Assistant on `ftw/cmd/consumer/<name>`, or with
`PUT /api/consumers/{name}`, and may send its own forecast, such as a charge
plan. FTW measures each part and the household on each phase; the Energyplan
forecast learns how each part runs and how the rest of the home splits across
the phases, so a sauna that starts is planned for at once, nothing is counted
twice and a single-phase load narrows what a three-phase battery may import.
FTW scores the forecast with the parts against the one without them at each
lead time and uses the better one. What a part announces always counts, until
its time has passed or an empty `forecast` takes it back; a load announced some
hours ahead helps the plan most, above all under a peak-power tariff. The box's
Plan page shows the parts, what they are expected to draw and the score.
Without Energyplan the plan counts each part's own forecast. FTW only reads
these loads; it never controls them.

This bundles Energyplan 0.11.0. A box with known parts keeps their learning
in the forecast state, which Energyplan 0.10.0 cannot read: after `ftw
rollback` to a release with 0.10.0, such a box plans on Core's own forecast
until FTW updates again. A box without known parts is not affected.
