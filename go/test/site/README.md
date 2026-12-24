# Site test: FTW against a simulated house

`TestSite` runs the real `ftw` binary against a house from
[srcfl/device-simulator](https://github.com/srcfl/device-simulator): its
headless run (`simulator run`, docs/HEADLESS_RUN.md there) builds a Sungrow
hybrid whose battery follows FTW's EMS writes after 2 s, an SDM630 site
meter behind an IEC gG fuse on each phase, and OCPP 1.6 chargers with the
car on them. FTW talks to it over Modbus and OCPP as on a real site. Each
scenario starts a fresh house and a fresh `state.db`, drives the house and
FTW, and judges the run against fixed criteria from what flowed through the
fuse (the house's record) and what FTW said (its API, once a second). FTW
runs what a beta box runs: Energyplan in `planner_passive_arbitrage`, unless
the scenario names another mode. Every mode an owner can select has at least
one scenario (`m1`-`m4`, and `self_consumption` where a scenario needs PV
surplus to charge the battery); `TestEveryModeHasAScenario` fails when a mode
has none. Its
prices are pinned: the test serves 24 h of fixed prices from the quarter the
run starts in ([`prices_test.go`](prices_test.go)) through `price.base_url`,
so a run does not depend on the day or the internet.

The house lives in device-simulator; this directory keeps only what is
FTW's: the scenarios, FTW's configuration, the criteria and the pinned
simulator commit in [`devsim.version`](devsim.version).

## Run it

```bash
make siterig                          # the short set, two lanes
make siterig-full                     # every scenario
make siterig-fast SITERIG_LANES=10    # every scenario, five times as fast
make siterig SITERIG_SET=s1-25,s9-25  # named scenarios
make siterig-replay                   # real households' days, nightly
make siterig-coverage CATALOG=../reports/felkatalog/catalog.yaml
make siterig-judge DIR=/tmp/ftw-site-123  # judge a recorded run again
```

| Variable | Meaning |
|---|---|
| `FTW_SITE` | `short`, `full`, or names. Unset skips the test. |
| `FTW_SITE_LANES` | scenarios at once (`SITERIG_LANES`, default 2), each lane on its own 100 ports |
| `FTW_SITE_PORT_BASE` | first port on 127.0.0.1 (default 18700): the house on base+0..59, FTW on base+90 and +91, a standby box (`f1-standby`) on base+92 and its Modbus proxies from base+94 |
| `FTW_SITE_SHARD` | `k/n`: shard k of n, for several machines |
| `FTW_SITE_OUT` | run directories, `summary.md` and `summary.json` (default: a new temporary directory) |
| `FTW_SITE_ENGINE` | the planner: `energyplan` (default), the worker in `optimizer/native/bundle`, or `core` |
| `FTW_SITE_DEVSIM_SRC` | a device-simulator checkout at the pinned commit; without it the test clones the pin into the user cache |
| `FTW_SITE_FTW_BIN`, `FTW_SITE_DEVSIM_BIN` | prebuilt binaries |
| `FTW_SITE_CATALOG` | the fault catalog, for `TestCatalogCoverage` |
| `FTW_RESEARCH_DATA` | the households' research days (`<research_id>/YYYY-MM-DD.json`) the `replay` set reads; unset, `~/.local/share/ftw-research/episodes` where it exists, else the replays skip |
| `FTW_SITE_REPLAY_HOURS` | replay only the first hours of each day, for a quick look (default 24) |
| `FTW_SITE_JUDGE` | a results directory: `TestJudge` judges its runs again with the criteria as they are now, random seeds included (from each run's `plan.json`), and rewrites their `result.json` and the summary |

Each run directory keeps `house/plant.jsonl` (the house once a second, with
every event and mark), `house/ocpp-<charger>.jsonl` (every OCPP frame the
charger read or wrote), `ftw.jsonl` (FTW's `/api/status` and
`/api/loadpoints` once a second), `ftw-history.json` (its stored
history at the end), `ftw.log`, `house.log`, `config.yaml`,
`house.json` and `result.json`.

A run whose record has a hole over 15 s fails as "host paused": a sleeping
laptop stretches every wait and proves nothing.

## Where it runs

The full set runs on a machine of its own, not in GitHub Actions and not on
your laptop. `siterig-runner` ([runner/](runner/README.md)) watches `master`
and this repository's open pull requests there, and posts the result on the
exact commit: the status `siterig/fast` for a pull request that touches a
[watched path](runner/README.md), `siterig/full` for each new `master` commit
and `siterig/random` once a night. A beta needs `siterig/full` on its commit.

1. While you work, run the scenarios you change:
   `make siterig SITERIG_SET=m2-25`.
2. Open the pull request, as a draft if it is not ready. The runner merges it
   with the latest `master` and runs every scenario: about 15 minutes, once
   the runs before it are done.
3. Merge when `siterig/fast` is green. If it is red, the status names the
   scenarios that failed. `result.json` in the scenario's directory on the
   runner's machine names the criterion, beside the logs.

A new scenario needs no setup there. The runner takes the scenarios from the
commit it tests, so a scenario runs on the pull request that adds it and, once
merged, on every one after it.

## The fast clock

`make siterig-fast` and `siterig/fast` build FTW, the house and the test with
[fastclock](fastclock/fastclock.go): every clock, timer and deadline in them
runs five times as fast, and the full set takes about 10 minutes in ten
lanes. It needs Linux and changes no code of FTW's. Real work is not faster,
so a start or a plan takes five times as long on that clock, as on a slow
box. Trust `siterig/full` where the two disagree, and then read why: the
fast run meets other orders of events. At ten times the speed two scenarios
failed on 16 December 2026.

On the fast clock the full set reports the scenarios marked `long` skipped
(today `w2-25`), with the reason in `summary.json`: one of them would set a
pull request's wall time. The test knows the fast clock by the fastclock
overlay in `GOFLAGS`. `siterig/full` runs them.

## The history verdict

Every scenario also judges what FTW stored, as an owner sees it looking back
([history_test.go](history_test.go)). Just before the rig stops FTW it reads
`/api/history` (per minute), `/api/energy/daily` and `/api/energy/history`
into `ftw-history.json`, and compares them with `house/plant.jsonl`. A judged
minute is closed before the read, after Core's first meter reading, and
in a gap Core may hold as a whole (at most the two minutes of
[site-convention.md](../../../docs/site-convention.md)), and after Core has
read every driver once and shows Home use as `measured` since a start or
a longer stop: before that it has nothing to hold.

| Criterion | Tolerance |
|---|---|
| Home use known (not "?") in every judged minute, unless a driver was silent past the hold, or a source Core held moved while unread (solar counts as held for 15 s only) | none |
| a minute with Core down or a driver silent is not `complete` | none |
| a minute every driver read is `complete`: recorded, not judged, since Core marks every source-energy minute estimated by design | none |
| Home use matches the house in minutes every driver read | each minute 30 % or 600 W, plus 10 s of a charger step in it or the minute before (OCPP MeterValues lag); in total, without the minutes a charger steps, 3 % + 10 Wh |
| grid import and export, solar and battery over the judged minutes, against the house over the seconds Core ran in each | 3 % + 10 Wh |
| the day counts nothing twice: daily totals at most the house's over the recorded span | 3 % + 10 Wh, plus what the convention's hold may book beyond the house; Home use also 10 s of each charger step, the rig's OCPP MeterValues interval |
| the day keeps the grid energy of every judged minute, where its total is known | 3 % + 10 Wh |
| the day's Home use known when under 5 % of the recorded span is outside judged minutes | none |

The house books a charger's step a second before the site power that
carries it, so the verdict takes the chargers' draw a second late. A
meter or inverter driver counts as read while its last reading is under
3 s old: Core polls each second and holds a source from its first missed
poll, while a driver whose reads time out still says `ok` for some 30 s.
Core cannot tell an inverter that stopped from one whose link went silent,
nor see what the battery does while Core itself is stopped and has handed
it back. It holds the last reading: the meter and the battery for two
minutes, solar for 15 s while it runs, everything across a stop of at most
two minutes. Where that held value is above what the house did, the day
counts the difference, marked estimated; the verdict replays the holds
(`histHolds`) and allows it, reported as `history_hold_wh`. An
inverter the house has taken offline makes nothing, though its record keeps
the last values. Core leaves a day's flow unknown once a tenth of the span
is, so a short run's first and last partial minutes alone can blank the
day; where they start in the minute depends on timing, most of all on the
fast clock, and the day's Home use is judged only on longer runs.
`historyKnown` in history_test.go holds what fails in every scenario; a
scenario's own known line holds the rest. A run recorded before the verdict has no `ftw-history.json` and is not
judged on it. `make siterig-judge` judges a run again, s7s included.

## Known failures

A criterion named in a scenario's `known` map fails on master for the
finding it names. The run passes while it keeps failing, and fails once it
passes: a fix deletes its line in the same pull request. The `r`
scenarios are R1-R5 of the stable plan; their known lines name the Wave 1
item whose fix deletes them.

A scenario with a `skip` waits for a device-simulator change the pinned
commit lacks. `TestSite` reports it as `skip` with the knob it needs; the
pull request that pins a simulator with the knob deletes the skip.

## Real days

`FTW_SITE=replay` (`make siterig-replay`) runs FTW through days that
households shared for research ([replay_test.go](replay_test.go)). Each
quarter's Home use (spread over the three phases) and solar drive the
house; the household's spot prices go through the price server, its grid
tariff and 25 % VAT through FTW's price config, so FTW prices import as
that box did; its battery's size and charge and its fuse size the house.
FTW runs in a zone whose midnight is the day's start and starts half an
hour before it. The next day's prices, where the household shared that
day, come out at 13:00.

The sample is one day of each kind, the same days from the same data:
`winter` (December to February), `summer` (May to August, 5 kWh of sun or
more), `snow` (under 0.2 kWh of sun from panels that made 2 kWh or more on
another day that month), `highload` (the top 5 % of days by Home use) and
`gaps` (under 95 % of the day's load known; a hole holds the last value).
`FTW_SITE=replay:winter,snow` runs some. Each needs a battery and every
price.

The verdict: the house ran the whole day; no fuse blew and no phase was
over its rating while the battery charged for more than 10 s; the battery
exported at most 50 Wh and 1 % of its discharge in quarters whose plan
did not export (`plan_now` in `/api/status`); and the day, less the
battery's change in charge at the day's mean import price, cost no more
than the same house without a battery (1 SEK or 3 % of slack). The
history verdict applies as everywhere. `result.json` also has the day's
cost beside the household's own, without its car, over the quarters its
meter has.

The days are private. They are read where they lie and never copied
into the repository, a commit, a pull request or an issue. The scenario
names a day by its kind; only its own run directory keeps the series its
verdict needs. Cite aggregates only.

Limits: the house's battery charges and discharges at 5 kW, whatever the
household's did; FTW starts on a fresh `state.db`, with no forecast learnt
from the house and no weather; the fast clock's date is not the day's, so
the sun's height is not either. Not checked: the car (the days' car
charging is left out), heat pumps and demand tariffs.

## The fault catalog

Each scenario names the entries of FTW's field fault catalog it covers and
its sources (`provenance` in [catalog_test.go](catalog_test.go)).
`make siterig-coverage` lists, per area, which faults have a scenario.

## Scenarios

"Over the limit" is the worst phase above the fuse rating, measured through
the fuse. A device's response time counts as 2 s, the meter and control
tick as 2 s more. The random cases, `r3` and `r5a` judge a phase between
the fuse and 1.2 × the fuse as Core does: it counts only once its 60 s heat
(I² filter) is above the fuse too.

| Scenario | House and steps | Criteria | Short |
|---|---|---|---|
| `s0-25` Idle charger | 25 A, 3 A per phase, a charger with no car, heartbeat 60 s, 300 s | Home use `measured` in 95 % of samples; no OCPP disconnect | yes |
| `s0b-25` | as s0, Core's heartbeat | as s0 | |
| `s1-16`, `s1-25` Charge now | 3 A per phase, Charge now 16 A for 180 s | the room the fuse gives (16 A: 8 970 W; 25 A: 11 040 W) within 60 s; held 95 %; fuse holds; on 25 A no `fuse_limit` | yes |
| `s2-16` Charge now during export | 16 A, 1 A house, 7 kW PV, full battery: 9.1 A export per phase | car starts within 60 s (**known**: export counted as import); fuse holds | |
| `s3-16`, `s3-25` Load step | car and a 3 kW battery hold charging, then 13 A (16 A) or 21 A (25 A) per phase for 180 s | fuse holds; over the limit at most 7 s after the step | yes |
| `s4-25`, `s4b-25` Saved unlock | `surplus_unlock_bat_soc` 0.9 saved, not armed; Charge now 3p, and bare (s4b) | no stops; no offer drops to 0 W; full power over the last minute | |
| `s5-25`, `s5s-25` Surplus only | 25 A, 9.3 kW surplus, `auto`; s5 without steps, s5s with Easee's | no offer above 16 A; fuse holds; only 6–16 A; ≥ 4 140 W 90 % of the time | |
| `s5t-25` Surplus with a goal | as s5s with a goal, 3.8 kW of export, a charger that switches phases | no offer above 16 A; fuse holds; ≥ 6 A on one phase 90 % of the time | |
| `s6-25` Inverter offline | 1.5 kW PV, the inverter silent for 300 s | Home use shown and marked estimated throughout; measured before and after; never estimated while every driver reads | |
| `s7-25` Restart | Charge now, 16-26 min, Core down 20 s early in a minute, 420 s after | the day's Home use is kept; Home use back within 30 s; Charge now never below 4 140 W, but for the seconds before FTW has read the meter; full power within 420 s | |
| `s7s-25` Short restart | as s7, restarted after 60 s | as s7 without the day total, which needs the long run (10 % rule) | yes |
| `s8-60-25`, `s8-120-25` Slow charger | 15 A per phase, battery at its 5 % floor, profiles applied 60 or 120 s late | fuse holds; over the limit at most the delay + 7 s | 60 s |
| `s9-25` 3p to 1p | 10 A per phase, a 32 A charger that switches phases; Charge now 7 360 W on 3p, after 90 s on 1p | fuse holds; over the limit at most 3 s before and after the switch | |
| `s9r-25` 1p to 3p beside a loaded L2 | house 2/20/2 A, the 32 A charger; Charge now 7 360 W on 1p, after 90 s on 3p | as s9 | |
| `s10-25` Two chargers | `carport` 60 s late; cut 6 A and raise 16 A together | fuse holds; over the limit at most 3 s after the step | |
| `s11-25` Pause, then restart | a charger applying 5 s late; Charge now 16 A, 0 W for 25 s, then 6 A | an offer within 60 s of the restart; over the limit at most 3 s; fuse holds | |
| `s12-20` One-phase night | 3 × 20 A, house 1.6/1.7/2.3 A, a charger applying 40 s late, the field's step table on `auto`, a plan that needs 7.5-9 kW until the first quarter hour 20 min out | fuse holds; planned charging never orders one phase; no order cut while every phase has room, unless the plan paused; 90 % of the plan by the ready time | |
| `s13-25` Socket reconnect | Charge now 16 A, the charger's connection gone for 10 s | Charge now goes on after the charger returns; no unplug seen | |
| `s15-25` One-phase charger, Charge now | 25 A, 3 A per phase, an Easee wired on L1 (6-16 A, steps to 3 680 W, no phase mode); Charge now on the phases `/api/loadpoints` reports, as the app sends it, 180 s | 16 A on L1 within 60 s; held 95 %; fuse holds; no `fuse_limit` | yes |
| `s15b-25`, `s15c-25` | as s15, phase mode `1p` and `auto` | as s15 | |
| `s15bat-16` One-phase charger, battery rising | 16 A, 3 A per phase, the s15 charger, battery at 50 % following its EMS 8 s late, `self_consumption`; PV 2.1 kW rising every 30 s (+2.5 kW, then 1.5 kW) so Core charges the battery in steps; Charge now 6 s after the second step, while the raise is on its way | the battery order rose over 1 150 W in the 20 s before (setup check); car charging within 10 s; fuse holds; over the limit at most 3 s | |
| `s15p-25` One-phase charger, planned | as s15, a plan for 600 Wh by the first quarter hour 15 min out | fuse holds; 90 % of the plan by the ready time; never called not following | |
| `s14-25` One-phase car | an 11 kW charger with a one-phase car, a plan it cannot meet, 20 min | 3.4–3.8 kW over the last 10 min; never called not following | |
| `r1-25` Meter silent, then offline | 25 A, 15 A per phase, battery at 50 %, Charge now 16 A; the site meter silent (Modbus timeouts) for 120 s, then gone for 90 s. **Skipped**: the pinned simulator cannot silence the site meter | the battery relieved the fuse (setup); while silent no offer rises and the battery order only moves toward 0 (**known**: A1); a 0 W order and the battery back on its own within 64 s; the meter never shows live; Charge now back within 95 s of each return and held until the next event; fuse holds | |
| `r2-25`, `r2-60-25` Battery drops out | 25 A, 20 A per phase, the battery held at a 3 kW discharge, a car taking 10 A on Charge now, the charger at once or 60 s late; the inverter gone for 180 s. The site stays under 1.2 × the fuse, where Core cuts the car on its 60 s heat budget, not at once | the battery discharged (setup); fuse holds; over 1.2 × the fuse at most the charger's delay + 7 s; the 60 s heat under 1.13 × the fuse; no offer rises while it is gone; Home use shown as estimated throughout. The time over the fuse and when Core sends the cut are recorded | |
| `r3-25` Planner floor | 25 A, 15 A per phase, battery at 12 %, planner `soc_min` 10 %, inverter floor 5 %, charger 60 s late, Charge now 16 A for 600 s | the battery reaches the floor (setup); no discharge ordered below it; the measured SoC stays at or above it; the battery order swings at most 100 W over the last 5 min; over the fuse at most the delay + 7 s; fuse holds | |
| `r4-25` Hard kill | 25 A, 12 A per phase, Charge now 16 A; once the day's Home use is known and 25 min more, the battery held at a 3 kW discharge; 5 min later SIGKILL for 20 s, and 2 min after that for 120 s while the house steps to 16 A | Charge now back at its minimum within 60 s of each restart and held until the next kill or the end; the day's Home use kept within 1 % across the first kill; session energy counts again; no state.db recovery in the log; fuse holds | |
| `r5a-25` Start beside a charging car | 25 A, 14 A per phase, battery at its 5 % floor, a car charging on its own at 16 A: 30 A per phase for 60 s before Core starts | the car charged and the site was over the fuse (setup); under the fuse within 30 s of Core answering, and over it at most 3 s after; Home use shown within 30 s; fuse holds | |
| `r5b-25` Start on a stale plan | a goal 40 → 60 % 8 h out, Core stopped for 20 min | no positive order in the first 30 s before a fresh plan; Home use shown within 30 s; fuse holds. It does not reach D6 on master: the saved plan is younger than 30 min and a fresh one lands within seconds | |
| `r5c-25` Start into a new session | Charge now, Core stopped for 10 min while the car leaves and another plugs in | Core sees the car within 60 s; Home use shown within 30 s; fuse holds. Whether Charge now carries over is recorded, not judged: ev-088 waits for the owner | |
| `s16-25` Import ceiling | 25 A, house 1.3 kW, battery idle at its floor, `peak_import_ceiling_w` 4 500, Charge now 16 A: house and the car's 4 140 W minimum are above the ceiling. FTW runs in a zone whose clock hour is 30 min old at the start, so it runs the rest of that hour and 3 min of the next without a wait | the car starts on the hour's room within 15 min; every clock hour's recorded import averages at most the ceiling + 1 %; the next hour stops the car within 60 s; while held it says `import_limit` 90 % of the time and never `fuse_limit`; fuse holds | |
| `c0-25` Cold start, day 0 | 25 A, a heat pump home's 3 510 W, battery at 50 %, no PV, a fresh `state.db` and Energyplan; the plan polled every 30 s for 15 min | a plan within 120 s (setup); the first plan's slot in flight carries the measured load; the day ahead within a factor 2 of it (**known**: the generic 33.5 kWh/day prior until Energyplan's load leaves cold start after 24-30 h); no battery export in passive arbitrage; grid charging only in the cheapest third of prices; the battery reverses at most twice; fuse holds | |
| `s17-25` Two equal batteries | 25 A, house 3 kW, no PV, two hybrids with 10 kWh at 74 % and 60 %, Energyplan whatever `FTW_SITE_ENGINE` says (Core DP plans one battery), a 6 h horizon. Waits up to an hour for a quarter the plan discharges, then 15 min | Energyplan's plan moves the batteries in half the polls (setup); while the fleet moves 500 W or more, each battery takes at least a quarter of it 90 % of the time; while the plan moves them, the charge gap shrinks by over 0.2 points; fuse holds | |
| `e1-25` Flapping hybrid | 25 A, 17 A per phase, the battery held at a 3 kW discharge, Charge now 10 A; the inverter gone 25 s and back 15 s, six times, then 120 s | the battery discharged (setup); fuse holds; over the fuse at most 7 s; the 60 s heat under 1.13 × the fuse; Home use never `measured` while the inverter is gone; battery and car back at work once the link stays. At 20 A per phase, as in r2, Core gives the car no room the battery's discharge makes, so it never starts | |
| `w1-25` PV silent under snow, then a restart | 25 A, house 4 A per phase, a hybrid without PV and a 1.5 kW PV-only inverter (a Sungrow whose battery stands still), panels declared (`pv_rated_w`), a site placed where the sun is up. After 6 min the panels give 0 W and the inverter goes silent (Modbus timeouts) while the meter reads; 8 min later a 20 s restart, 7 min after. History is kept from `/api/history` (`history.json`) | the panels produced before (setup); Home use stored in every minute after the snow; from 240 s after it (the watchdog's 60 s and the 2 min hold) Home use is the house's (fails before #2393: the held PV stays) and Solar stored as missing before the restart (the panels may be under snow or producing behind a lost link); after the restart the silent PV drops out as an optional flow and shows 0 W, estimated, which is recorded, not judged; no stretch of history missing across the restart; Home use shown live. How long Home use read the held PV is recorded | |
| `w2-25` Snow on the panels | 25 A, house 4 A per phase, battery at 30 %, 6 kW of panels on met.no with 48 h of cloudless rows seeded (the fetch is blocked), the hybrid answering 0 W, the sun up. 2 h 15 min; the plan kept once a minute (`plan.jsonl`), the twin's stored state after the run (`pvmodel.json`); the rig writes the forecast again every 30 min, as FTW's fetch would | the PV twin takes the panels as covered within the run (fails before #2394); no plan made from then on forecasts sun (fails before #2403). The plans' forecast PV and grid charging, and how long the plan made before stood (up to the 15 min replan), are recorded. 2 h 20 min. Long: `siterig/fast` and `make siterig-fast` report it skipped, `siterig/full` runs it on the real clock; name it (`FTW_SITE=w2-25`) to run it on the fast clock | |
| `w3-25` Restart with PV and the battery working | 25 A, house 6 A per phase, 3 kW PV on the hybrid, battery at 60 % covering the rest in `self_consumption`; a 20 s restart (SIGTERM) after 6 min and once the day's Home use is known, 1 min later; 8 min after | the battery covered the house (setup); the site's grid power back where Core held it within 60 s and held; fuse holds; Home use stored in every minute across the restart (fails before #2404); every stored minute the house's; no stretch missing beyond the stop; the day's Home use grows by what the house used, within 10 % | |
| `m1-25` Stop batteries | 25 A, battery at 60 %, mode `idle`: house 6 A per phase, then 2 A under 7 kW of sun, then Charge now 16 A | the surplus is sold and the car charges (setup); the battery stays within 100 W of rest throughout; fuse holds | |
| `m2-25` Peak shaving | 25 A, battery at 60 %, mode `peak_shaving` at 4 kW: house 2.1 kW, 6.9 kW for 2 min, 2.1 kW again; then 6 kW of sun for 90 s and none | import at the limit within 30 s of the peak, and the battery takes only what is over it; the battery takes the surplus; the battery rests before the peak, rests after it and does not charge from the grid once the sun is gone; fuse holds | |
| `m3-16` Charge | 16 A, battery at 40 %, mode `charge`: house 3 A per phase, 13 A for 2 min, 3 A again | full power with room, before and after; over the fuse at most 9 s after the house steps; the battery keeps charging in the room that is left; fuse holds | |
| `m4-25` Arbitrage, evening peak | 25 A, 30 kWh at 90 %, mode `planner_arbitrage`. FTW's clock starts 6-21 min before 17:00 on a winter day: a cheap night, dear from 06, the dearest at 17-21. Tomorrow's prices are not out. To 17:06 | a plan before the peak that ends at midnight (setup); every plan before the peak uses at least 60 % of the battery in it; from 17:01 the battery discharges at 3 kW or more and the site sells at least 2 kW; fuse holds. Fails when the energy left at midnight is valued at the evening's own price | |
| `k1-25` Known sauna on L1 | 25 A, house 2 A per phase, battery at 20 %, mode `planner_arbitrage`. The sauna is reported with `PUT /api/consumers/sauna`, as an automation does: announced at 4.6 kW for the hour ahead in which the battery charges the most, then at 5.5 kW, which leaves L1 nothing, and called off; then on (L1 +20 A) and reported every 15 s, with five inputs Core must refuse, a 10 s restart while it runs, and a `DELETE` | the plan holds the sauna within a minute each time and forgets it once cleared; the announced hour's load rises by the sauna and L1 stays under the fuse in the plan; the 5.5 kW leaves the forecast caution in the plan; a refused input changes nothing; the restart remembers the sauna without claiming a draw; fuse holds. Fails without the phase rule: 28 A planned on L1 | |
| `f1-standby` Two boxes on one house | 25 A, battery at 60 % covering the house in `self_consumption`, no charger. A second Core with `site.standby_for` on the primary (API on base+92, its own state in `standby/`, `ftw-standby.log`) reads the meter and the inverter through a Modbus proxy on base+94 on that records every write it sends (`standby-writes.jsonl`); its `/api/health` once a second in `standby-health.jsonl`. House steps 3-7-5-3 A with both up; the primary killed (SIGKILL); once the standby says `ready` the owner takes over and the house steps 3-8-4 A; the primary starts again, then 7-3 A | the standby holds while the primary runs and refuses a takeover with 409 `primary_healthy`; (a) no write before the takeover; (b) the primary's meter `live` in 99 % of samples with the standby attached; the takeover answers 200 `active`; (c) the standby writes the inverter and the battery discharges 2 kW more on the step; fuse holds; (d) the standby holds within 25 s (a poll, its timeout and 5 s) of the primary's first healthy answer and writes nothing after. The history verdict tolerates the minute the kill falls in (r4's power cut) | |
