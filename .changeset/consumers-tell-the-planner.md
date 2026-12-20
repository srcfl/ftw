---
"ftw": minor
---

A consumer can tell the planner what it does. Give a driver that measures one
load a `consumer:` block, such as a Shelly on the sauna or a heat pump driver's
`hp_power_w`, and the plan expects its draw from the moment it starts.
Home Assistant, other automation or an assistant can say what a consumer will
draw with `PUT /api/consumers/{name}` or on `ftw/cmd/consumer/<name>`, for
example a NIBE pump read over its MODBUS 40 gateway. The plan shows the added
load as `consumer_load_w`. FTW only reads these loads; it never controls them.
