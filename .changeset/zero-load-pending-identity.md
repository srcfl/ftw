---
"ftw": patch
---

The plan no longer assumes an empty house after a restart while FTW waits to confirm a device's identity, for example when the solar inverter does not answer yet. It now plans with a typical household load at the configured yearly level until the learned model can be used. A house load of 0 W now counts as missing data: Core falls back to the older forecast or `planner.base_load_w`, and if neither gives a load it reports the failure instead of publishing a plan that holds the battery idle while the house imports.
