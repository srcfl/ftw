# The common house model and how to try it in shadow

The house model (`heattwin`) learns a whole house at once: supply water, hot
water, electricity, water-heated rooms and rooms with their own electric
heater. This page is for an owner who wants to try it. Nothing here writes to
a device unless `heat.write` is on, and the pause never does.

It has run in one house. What it does in another is not known, which is what
a trial is for.

## What it can read

| Heating | Today |
|---|---|
| Water-heated rooms from a heat pump, with temperatures per room | yes |
| Water-heated rooms from something else (district heating, a boiler) | yes, with the supply water temperature; untried |
| Electric floors with room, floor and power readings | yes |
| Electric radiators with a room sensor and a power reading | yes; untried |
| Air-to-air heat pump | guessed in `/api/thermal/twins`, not planned; untried |
| More than one supply water circuit or heat pump | no |

## 1. Say where the readings are

Put `heat-twin.json` in the data directory and restart FTW. Each reading is
`"<driver>/<metric>"`. A house with a heat pump and room sensors on a gateway:

```json
{
  "pump": "HP",
  "gateway": "GW",
  "loops": [{ "zone": 1, "name": "Living room" }],
  "floors": [{ "driver": "bath", "name": "Bathroom", "kw": 0.6 }],
  "meter": "METER/meter_w",
  "pv": "PV/pv_w"
}
```

A house without one names its readings one by one:

```json
{
  "signals": { "flow": "dh/supply_c" },
  "loops": [{ "zone": 1, "name": "Living room", "sensor": "z1/temp_c", "open": "z1/valve_pct" }],
  "rooms": [{ "id": "study", "name": "Study", "sensor": "z2/temp_c", "power": "plug/power_w", "kw": 0.8 }]
}
```

`signals` may name `out`, `flow`, `hw`, `el` and `vh`. Without `out` the
weather forecast is used. A file that cannot be read one way is refused, and
the log says why.

## 2. Wait until it is trusted

It needs weeks, not days: a room is trusted when, over its latest 336 judged
half-hours, it misses at most 80 % as much as "nothing changes" does and is
seldom too warm a guess. `/api/thermal/twins` shows each under `zones`. A fire
in a stove is not noticed and teaches the rooms wrong; avoid judging a week
with one.

## 3. Plan with it, in shadow

Set `model: house` on a zone in `heat.zones` for the air of a room with its
own electric heater, and leave `heat.write` off. `heat.pause` proposes when a
heat pump would stand still. `config.example.yaml` shows both. The plan is in
`/api/heat/plan`, and each slot's outcome in `heat-shadow.jsonl`.

A pause is proposed only while the power, hot water and every listed room are
trusted, and the model expects each to stay above its floor less its own mean
error. It is not written because Core does not yet keep the hot-water timer
and the pauses begun across a restart.

## 4. What to judge

After at least two weeks with ordinary weather:

- every zone to be controlled is `trusted`, and has been for a week;
- `model_end_c` in the log agrees with `end_c`;
- the proposed values are ones you would have accepted at the time;
- the saving is worth it to you, in your own prices.

Report the house's heating, which zones became trusted, and how long it took.
Readings and room names are yours; leave them out.
