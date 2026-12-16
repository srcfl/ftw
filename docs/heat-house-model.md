# The common house model and how to try it in shadow

The house model (`heattwin`) learns a whole house at once: supply water, hot
water, electricity, water-heated rooms and rooms with their own electric
heater. This page is for an owner who wants to try it. Nothing here writes to
a device unless `heat.write` is on, and the rules in section 4 need a setting
of their own too.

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
own electric heater, and leave `heat.write` off. The plan is in
`/api/heat/plan`, and each slot's outcome in `heat-shadow.jsonl`.

## 4. The household's own rules

`heat.rules` holds rules a planner does not know: when to pause a heat pump,
preheat before it, time the hot water, close and reopen the rooms' loops, how
warm an electric floor should be, and what to do with a fire in the stove.
[heat-rules.example.yaml](heat-rules.example.yaml) has all of them, with the
numbers one house runs. A rule that is left out does nothing.

What they would do now is under `rules` in `/api/heat/plan`, and every change
in `heat-rules.jsonl`. Their state survives a restart, so a pause under way
and the day's limit are kept.

They are in shadow until **both** `heat.write` is on and `heat.rules.write`
names the heat pump's controls:

```yaml
heat:
  write: true
  rules:
    write:
      pause: { control: HP/set_smartgrid, value: 3 }
      curve: HP/set_curve_offset
      hot_water: { control: HP/set_dhw_mode, economy: 0, comfort: 2 }
      tank: { floor_c: 50, max_under_minutes: 120, min_c: 45 }   # the default
      floors: { bathroom: BATH/set_setpoint }   # by the room's name in floors.rooms
```

Name one or several. Core then holds each control at what the rules say and looks again every half
minute. What it did is under `rules.writes`. A control goes back to the device
when the rules leave it alone, the site meter goes stale, the rules have not
been asked lately, or either setting is turned off. One that someone else holds
is left alone.

- The driver must declare, on each control, `release_alone`
  ([writing-a-driver.md](writing-a-driver.md#several-controls-held-at-once)),
  `device_hold_max_s`, `asset = "space_heat"` (`"dhw"` for the hot water mode)
  and a strategy. The device then takes itself back if FTW stops.
- `tank` is the hot-water floor of ADR 0012, and Core keeps it whatever the
  rules say. A pause and the economy mode end when the top of the tank has been
  under `floor_c` for `max_under_minutes`, is under `min_c`, or has no fresh
  reading. They may start again once the tank is back at `floor_c`. The timer
  survives a restart.
- An electric floor is held only while the rules want something else than its
  `setpoint_c`, which must be the thermostat's own. It needs a thermostat whose
  override ends by itself.
- The rooms' loops are **never written**: their thermostats keep a setpoint when
  FTW stops. They stay in shadow.

Turn it on only after comparing in shadow, and stop any script that controls
the same pump first.

On an economy day `curve_offset` is all of the lowering. With `economy.tank` it
is no more than the tank can follow. Under the tank's least setpoint a lower
curve only mixes colder water for the rooms, and the pump is no more efficient.
Read the tank's setpoint at a few outdoor temperatures with the curve not
lowered to find the numbers.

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
