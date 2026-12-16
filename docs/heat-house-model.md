# The common house model and how to try it in shadow

The house model (`heattwin`) learns a whole house at once: supply water, hot
water, electricity, water-heated rooms and rooms with their own electric
heater. This page is for an owner who wants to try it. Nothing here writes to
a device unless `heat.write` is on, and the rules in section 4 never do.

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
in a stove is noticed when a water-heated room rises 1.5 °C in an hour, another
rises far less, and the sun does not shine. The hours until the rooms have
stopped cooling, 12 to 16 after the warmest, then teach nothing. That takes two
water-heated rooms, or one and `"stove": "driver/metric"`: a temperature in the
room with the stove, left out of `loops`. A small or steady fire is missed, and
so is a stove that heats the radiators' water; avoid judging a week
with one.

## 3. Plan with it, in shadow

Set `model: house` on a zone in `heat.zones` for the air of a room with its
own electric heater, and leave `heat.write` off. The plan is in
`/api/heat/plan`, and each slot's outcome in `heat-shadow.jsonl`.

## 4. The household's own rules, in shadow

`heat.rules` holds rules a planner does not know: when to pause a heat pump,
preheat before it, time the hot water, close and reopen the rooms' loops, how
warm an electric floor should be, and what to do with a fire in the stove.
[heat-rules.example.yaml](heat-rules.example.yaml) has all of them, with the
numbers one house runs. A rule that is left out does nothing.

What they would do now is under `rules` in `/api/heat/plan`, and every change
in `heat-rules.jsonl`. Their state survives a restart, so a pause under way
and the day's limit are kept.

They are **never written**, whatever `heat.write` says:

- Core can hold a pause, a curve and a hot water mode together only when the
  pump's driver declares `release_alone` on each
  ([writing-a-driver.md](writing-a-driver.md#several-controls-held-at-once)).
  No driver does yet, and the rules are not wired to write.
- Core does not keep the hot-water floor and timer of ADR 0012 yet.

A household whose own script already controls the devices can compare the two:
the rules read the same house and say what they would have done.

## 5. What to judge

After at least two weeks with ordinary weather:

- every zone to be controlled is `trusted`, and has been for a week;
- `model_end_c` in the log agrees with `end_c`;
- the proposed values are ones you would have accepted at the time;
- the saving is worth it to you, in your own prices.

Report the house's heating, which zones became trusted, and how long it took.
Readings and room names are yours; leave them out.
