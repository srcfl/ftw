---
"ftw": minor
---

The plan an app reads (`plan.get` and the plan the box pushes) now carries each heat zone's plan as `heat`: the zone's id and name, the value the plan holds on its control in each quarter (a setpoint in °C or a heat-curve offset), the electricity it expects the zone to draw, and `write`, which says whether Core writes the plan to the device or only shows it in shadow. The box pushes the plan after each heat plan and when it hands a zone back to its device. A site without heat zones sends the plan as before, and older apps ignore the field. `GET /api/heat/plan` gains `written` and `strategy` per zone.
