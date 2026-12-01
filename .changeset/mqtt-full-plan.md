---
"ftw": patch
---

The MQTT topic `ftw/state/plan_schedule_json` now carries the
whole plan, not only the next 24 hours, with `generated_at_ms`, `baselines`
and `forecast_pv_w` and `forecast_load_w` per slot. The Home Assistant app
closes FTW's API to the home network, so automations that read
`/api/mpc/plan` can read this topic instead. The Plan entity still holds 24
hours.
