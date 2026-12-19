# Local API

Read FTW over HTTP on the home network, for a bridge, a script or another
home system. It needs no cloud, account or MQTT broker.

**The fields on this page keep their name, unit, sign and meaning.** FTW may
add fields, so ignore the ones you do not know. Every other field and route
may change in any release. [A test](../go/internal/api/local_api_test.go)
checks this page against what Core sends.

## Before you start

- Use `http://ftw.local:8080` or the box's address. These five reads need no
  sign-in on the home network, also when the box has a house password.
- **The Home Assistant app has no port on the network.** Use
  [MQTT](ha-integration.md) there.
- `null` means FTW does not know the value now. It is not zero. A home without
  solar has `null` in `pv_w`, and one without a battery has it in `bat_soc`.
- Power is in watts: positive into the site, negative out of it
  ([sign convention](site-convention.md)). Energy is in watt-hours and never
  negative. State of charge runs from 0 to 1. Times ending in `_ms` are Unix
  milliseconds.
- Read `/api/status` at most every 5 seconds and the others once a minute. The
  status answer also holds details for every driver and can exceed 60 kB.
- Web pages on other addresses cannot read the API, since FTW sends no CORS
  headers. Call it from a program or a server.

This page covers reading only. It promises nothing about routes that change
something. For lifetime energy totals, use the `Total …` sensors over
[MQTT](ha-integration.md); no field here holds them.

## `/api/status`

What the home does now.

| Field | Unit | Meaning |
|---|---|---|
| `grid_w` | W | The site meter. Positive is import, negative export |
| `pv_w` | W | All solar. Zero or negative |
| `bat_w` | W | All batteries. Positive is charging, negative discharging |
| `bat_soc` | 0–1 | State of charge, weighted by battery size |
| `ev_w` | W | All car chargers |
| `load_w` | W | The rest of the home, without batteries and car chargers |
| `load_quality` | text | `measured`, `estimated` or `unknown`. An estimate leaves out a device FTW could not read |
| `energy.today.import_wh` | Wh | Bought since local midnight |
| `energy.today.export_wh` | Wh | Sold since local midnight |
| `energy.today.pv_wh` | Wh | Solar since local midnight |
| `energy.today.bat_charged_wh` | Wh | Into the batteries since local midnight |
| `energy.today.bat_discharged_wh` | Wh | Out of the batteries since local midnight |
| `energy.today.load_wh` | Wh | Used by the rest of the home since local midnight |

`energy.today` is missing until the day has its first measurements.

## `/api/prices`

From one hour back to 48 hours ahead, as far as prices are known. `items` is
empty when the box has no prices.

| Field | Unit | Meaning |
|---|---|---|
| `currency` | text | Such as `SEK` or `EUR`. Missing when prices are off |
| `items[].slot_ts_ms` | ms | When the price starts |
| `items[].slot_len_min` | minutes | How long it lasts. Read it; not every area has quarters |
| `items[].spot_ore_kwh` | öre or cent per kWh | Market price, without grid fee and VAT |
| `items[].total_ore_kwh` | öre or cent per kWh | Price to buy, with the grid fee and VAT the owner has set |

## `/api/mpc/plan`

What FTW plans to do. It is a forecast and can change at any time. `plan` is
`null` when there is none to follow.

| Field | Unit | Meaning |
|---|---|---|
| `plan.actions[].slot_start_ms` | ms | When the slot starts |
| `plan.actions[].slot_len_min` | minutes | How long it lasts |
| `plan.actions[].grid_w` | W | Planned grid power |
| `plan.actions[].battery_w` | W | Planned battery power |
| `plan.actions[].pv_w` | W | Expected solar |
| `plan.actions[].load_w` | W | Expected use by the rest of the home |
| `plan.actions[].soc` | 0–1 | State of charge when the slot ends |

## `/api/energy/daily`

One row per day, oldest first. `?days=30` sets how many, up to 90; the default
is 7. `?month=2026-12` gives a calendar month instead.

| Field | Unit | Meaning |
|---|---|---|
| `days[].day` | date | Local date, `YYYY-MM-DD` |
| `days[].import_wh` | Wh | Bought |
| `days[].export_wh` | Wh | Sold |
| `days[].pv_wh` | Wh | Solar |
| `days[].bat_charged_wh` | Wh | Into the batteries |
| `days[].bat_discharged_wh` | Wh | Out of the batteries |
| `days[].load_wh` | Wh | Used by the rest of the home |

## `/api/loadpoints`

One row per car charger.

| Field | Unit | Meaning |
|---|---|---|
| `loadpoints[].id` | text | The charger's name in FTW |
| `loadpoints[].charger.available` | true or false | False when FTW has no fresh reading. Then ignore the values below |
| `loadpoints[].plugged_in` | true or false | A car is plugged in |
| `loadpoints[].current_power_w` | W | Charging power |
| `loadpoints[].delivered_wh_session` | Wh | Charged in this session. Can keep the last session's value after the car leaves |
