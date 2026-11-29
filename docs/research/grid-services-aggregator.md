# Research: FTW and ancillary services through an aggregator

> **Status: research, not a plan of record.** Nothing here has shipped or been
> decided. This branch keeps the findings for later; it is not meant to be
> merged as is. Market figures are a snapshot from public sources in November
> 2026 and were not checked against current Svenska kraftnät (SvK) terms.
> Partner-confidential aggregator material and Sourceful-internal commercial
> material are deliberately left out.

## 1. Question and short answer

Can an FTW household take part in Swedish ancillary services (FCR-N, FCR-D,
FFR, mFRR, aFRR) or in a retailer scheme such as Tibber Grid Rewards?

- **Tibber.** There is no third-party route into Grid Rewards. Tibber is
  the aggregator and controls the equipment itself, through vendor clouds (in
  part via Enode), the Tibber Bridge (local Modbus TCP) or its own Homevolt.
  Both public Tibber APIs are read-only. See section 2.
- **An aggregator with a market role (for example Flower).** This is the
  realistic route. The aggregator holds the BSP/BRP roles, bids into the
  markets and sends power setpoints. FTW reports its measured power, baseline
  and availability, and Core still validates and dispatches every command.
- **The likely first product is mFRR** (minute-scale), which FTW's current
  control loop can serve. Static FCR-D up could come second. Dynamic FCR-D
  and FCR-N need a sub-second path that FTW does not have.
- **The main FTW gaps** are a renewable, expiring activation source, two control
  loops that would undo an activation, evidence logging, honest availability
  and planner reservations (an SoC ceiling and power headroom).

## 2. Tibber

| Route | What it gives | Control | Assessment |
|---|---|---|---|
| GraphQL API ([developer.tibber.com](https://developer.tibber.com/docs)), personal token | Prices, consumption, live Pulse | No | FTW already has an experimental `tibber` driver that reads Pulse live as a site meter. Rate limit 100 requests per 5 min per IP. |
| Data API ([data-api.tibber.com](https://data-api.tibber.com/docs/)), OAuth 2.0 | State and history of devices Tibber connects (batteries, chargers, vehicles, heat pumps), Pulse over SSE, prices | No. Every scope is `-read`. | Official. Any Tibber customer can register a client. No Grid Rewards data. |
| Unofficial app API (used by community Home Assistant integrations) | Grid Rewards state, earnings, battery activity and its reason | Partial | Undocumented and needs the customer's password. Not suitable as a product feature. |
| Becoming a device Tibber controls | Grid Rewards for FTW households | Tibber sends goals; FTW validates | Requires a partnership. No public onboarding path. |

Grid Rewards is part of a Tibber electricity contract. Tibber says it shares
the revenue but publishes no split. The useful near-term item for FTW is **conflict
detection**. A household battery already in Grid Rewards must not also be
controlled by FTW, so FTW should detect that case and yield.

## 3. Aggregator landscape (public sources)

| Player | Markets | How devices connect | Public API |
|---|---|---|---|
| Flower (Flower Hub) | BRP in Sweden; listed as BSP. Pays the household a fixed SEK/kW/month (about 55–60 in autumn 2026). | Hub box on the household LAN (Huawei, SAJ, Sungrow). Since April 2026, OEM cloud APIs (Polarium first). | None public; integrations are negotiated one partner at a time |
| CheckWatt / Emaldo | FCR-D, FCR-N, FFR | Own meter/controller or own batteries | No |
| Greenely VPP | FCR-D; mFRR for home batteries in SE3/SE4 since Feb 2026 | Vendor cloud integrations | No |
| Tibber Grid Rewards | Unspecified (FCR, FRR and intraday per Tibber) | Vendor clouds, Bridge, Homevolt | Read-only |
| Ferroamp | FCR-D through a utility service | EnergyHub | Local MQTT, Modbus TCP, cloud API |

Until a standalone BSP role arrives (SvK's estimate is onboarding in 2029),
the household's electricity contract has to sit with the aggregator's BRP. Flower ties
Flower Hub to Rebel Flex, and every other player has a similar tie. The new
electricity market act (in force 1 Jan 2027) puts BSP and BRP into law and
creates no separate role for independent aggregators.

## 4. SvK requirements that shape the design

Source: Nordic *Technical Requirements for FCR Provision* v1.1 (28 Mar 2025,
valid from 2 Jun 2025) and SvK's prequalification and market pages (section
10).

- **FCR-D up/down.** Ramp test: ΔP at 7.5 s ≥ 0.86 × steady state, and energy
  delivered in 0–7.5 s ≥ 3.2 s × steady state. Frequency-domain stability limits
  total dead time to roughly 0.7–1.7 s, depending on the frequency-measurement
  time constant.
- **Static FCR-D** (§3.1.3). Response must start within 2.5 s and stay until
  frequency recovers, then the resource must be ready again within 15 min. It
  has no frequency-domain stability test. Static resources are capped at 50 %
  of Nordic FCR-D up demand.
- **FCR-N.** Linear across 49.9–50.1 Hz, judged with sine tests.
- **FFR.** Full activation in 0.7–1.3 s using local frequency only.
- **mFRR.** 15-minute energy activation market since March 2025. Activation
  is sent 7.5 min before the quarter-hour. The minimum bid is 1 MW, so
  aggregation is needed. The capacity market is a daily D-1 auction.
- **aFRR.** Needs a real-time ICCP/ELCOM link, so it is out of reach for small sites.
- **Limited energy reservoirs (§3.5).**
  - FCR-N needs 60 min of endurance in each direction and ±1.34 × capacity of power.
  - FCR-D needs 20 min in total and 1/3 h × capacity of energy, plus a
    reservation of **0.2 × capacity in the opposite direction**.
  - Normal-state and alert-state energy management are mandatory.
- **Central control (§3.12).** It is allowed only by agreement with the TSO.
  The central functions need 99.95 % availability plus redundancy or a local
  fall-back, and frequency must be measured in the same bidding zone. "Local
  control shall always be implemented whenever feasible."
- **Logging (§4, §6).**
  - Operations: P, f and baseline at ≥ 1 Hz, kept 14 days, delivered as CSV
    within 5 working days.
  - Prequalification tests: ≥ 10 Hz (FCR-D) or ≥ 5 Hz (FCR-N).
  - Accuracy: power ±5 % below 1.5 MW, frequency ±10 mHz.
- **Aggregation (§3.11).**
  - Type qualification covers practically identical units of at most 100 kW.
  - All units in a group share one BSP, one control type and one bidding area.
  - A substantial change to the control system triggers reassessment.
- **Baseline (§3.8, §3.10).** A setpoint can serve as baseline only for
  output that is controllable and predetermined. Anything else needs an
  approved method.

## 5. Value (public prices, EUR/MW/h)

| Product | Oct 2026 | Note |
|---|---|---|
| FCR-D up / down | 2.7 / 2.6 | Saturated: about 1,590 MW of storage prequalified for FCR-D up against about 600 MW traded |
| FCR-N | 15.9 | Best FCR price, but needs 1.34× power and 1 h each way |
| mFRR capacity up | SE3 3.0, SE4 44.6 | One month is not a business case |
| aFRR capacity up | SE3 10.8, SE4 31.2 | Not reachable for small sites |

At about 11 SEK/EUR, 1 EUR/MW/h is about 96 SEK/kW per year, before the
aggregator's share and the reserved headroom. FTW's offer has to beat a
household simply buying the aggregator's own box, and the two cannot control
the same inverter.

## 6. Architecture options

| Option | Path | Fit |
|---|---|---|
| **A. Box-direct** | Aggregator ↔ FTW box over its own authenticated session; setpoints enter Core as an expiring control source | Shortest path. Survives loss of any Sourceful cloud. Keeps ADR 0008 unchanged. |
| **B. Cloud-to-cloud** | Aggregator ↔ Sourceful service ↔ FTW Cloud ↔ box | Two extra internet hops, and Sourceful's cloud enters the 99.95 % central-control chain. Conflicts with ADR 0008 ("FTW Cloud reads and never controls"). Fallback only. |
| **C. Hybrid (recommended)** | Hot path as A. A cloud handles the cold path: provisioning credentials once, summing box offers into the portfolio, reconciling payouts. | Same invariants as A. The cloud only reads box offers and writes to the aggregator, never to the box. |

How option C fits FTW's invariants:

- **Planner output never goes to hardware.** The aggregator setpoint is a
  control source on top of the plan baseline. It is not plan output.
- **Core validates and dispatches.** The setpoint runs through the full safety
  pipeline: fuse guard, SoC limits, reserves, stale gates, per-driver caps.
- **Temporary control expires.** Every activation carries an end time. The
  plan resumes at expiry, on link loss (rules per product), on a stale meter,
  on a driver failure and on restart.
- **One controller per site.** Onboarding excludes other aggregators or
  vendor-cloud control on the same inverter. At runtime, a persistent gap
  between commanded power and readback while the meter is fresh sets
  availability to 0.
- **Sign conversion at the driver boundary.** An aggregator adapter would
  convert *inbound commands*. The Nova adapter only flips the sign of outbound
  telemetry, so this needs an explicit owner decision, kept in one named file
  with a table test.
- **Credentials keyed by hardware identity.** Partner-wide credentials never
  go on the box.

Priority, highest first:

1. Safety pipeline and stale gates.
2. Owner manual hold or mode change. The owner always wins, and availability
   is reported as 0 at once.
3. Committed aggregator activation.
4. Plan, PI or mode baseline.

## 7. Gaps in FTW today

1. **No activation primitive.** The battery manual hold is absolute, global
   and capped at 30 min (`maxBatteryManualHoldS` in
   `go/internal/api/api_battery_manual.go`). The roadmap lists renewable
   external control as undefined (`docs/roadmap.md`, "External control and
   agents").
2. **Two loops would undo an activation.**
   - The slot energy accumulator counts measured battery power as plan delivery
     (`state.slotDelivered` in `ComputeDispatch`, `go/internal/control/dispatch.go`).
   - The outer PI measures grid power (`piMeasurement = biasedGridW`), so an
     added discharge looks like export and is regulated away on the next tick.

   Both must subtract the activation. Test every mode: self-consumption,
   peak shaving, idle and planner.
3. **Speed.** A 2 s tick and commands queued behind driver polls are fine for
   mFRR. They are not fine for dynamic FCR. Static FCR-D may be reachable
   with an event-driven command path, where a command on arrival pre-empts the
   next poll, bounded by an envelope that the last full tick computed.
4. **Evidence.** FTW needs a 1 Hz ring buffer of battery power, site power,
   baseline, setpoint, accepted delta and frequency, timestamped at read time,
   kept ≥ 14 days, with an SvK CSV exporter. For FCR prequalification it also
   needs 10/5 Hz test logging. Each pilot driver's poll rate and register
   accuracy should be recorded.
5. **Honest availability.** What FTW reports must come from the same limits
   that enforce it. That means `MaxCommandW` (5000 W by default), `PeakLimitW`,
   slew, fuse and export limits, tariff ceilings, concurrent EV and heat-pump
   load, and the AC rating that a hybrid inverter shares with PV. Today a clamp
   only sets `DispatchTarget.Clamped`; each cut needs a reason code. The AC
   envelope needs metadata from the drivers (in `srcfl/device-drivers`).
6. **Updates on an enrolled box.** Prequalification covers the whole control
   chain. An enrolled box should run a qualified Core and driver pair, set
   availability to 0 before an update, and require an explicit owner action.
   A step-response e2e test should act as a release gate for changes on the
   activation path.

## 8. Planner: reservations

A reservation is **power headroom plus an SoC band per slot**. The per-slot
SoC floor and target work and the backup reserve held by dispatch (branches
`feat/planner-soc-target` and `feat/backup-reserve`, not on master yet) are
the right building blocks.

| Need | Status |
|---|---|
| Discharge/charge headroom per slot | The per-slot storage power limits (`storage_slot_limits`) exist but are only filled from learned limits. They need a second source. |
| Grid room for the activation | Per-slot grid limits exist, but zero means unlimited, so "no room" needs an explicit encoding |
| Energy floor (up direction) | The per-slot floor exists on the branch. It must hold at every slot end through the window, not only before it. |
| Energy ceiling (down direction, and FCR-D up's 0.2× opposite reservation) | **Missing.** Needed in Core DP, `ValidatePlan`, the Energyplan wire contract (paired PR) and runtime, including the cap on PV surplus absorption. |
| Reach the band before a window | The per-slot target exists on the branch |
| Optimizer support | The bundled Energyplan does not announce the floor and target features yet |

Product rules for the reservation (section 4):

- **mFRR up:** a floor only.
- **FCR-D up:** a floor, plus charge headroom and room under the ceiling for the
  0.2× opposite reservation.
- **FCR-N:** symmetric, near 50 % SoC. With a 10 kWh home battery and normal
  SoC limits, it tops out at around 2–3 kW.

How offers, commitments and activations differ:

- **Offer.** It comes from an owner policy (kW up/down and an SoC band), not
  from a solved plan. FCR capacity is auctioned D-1 or earlier, often before
  FTW's horizon covers the window.
- **Commitment.** Once the bid gate closes, it becomes a durable record keyed
  by hardware identity. The planner takes it as an exogenous constraint, and a
  shortfall is reported, never silently absorbed.
- **Activation.** It is temporary control with an end time. At replan, energy
  starts from the measured SoC. A battery-energy divergence trigger is needed,
  because today only PV/load, EV SoC and twin drift trigger a reactive replan.
- **Revenue.** Revenue from a commitment is a constant and is reported apart
  from the objective. Opportunity-cost pricing and co-optimization come later,
  if ever. The default battery wear cost stays at zero; efficiency losses
  count.
- **Activation energy.** It goes into its own ledger, kept apart from plan
  delivery in savings and analysis.

## 9. Proposed order

| Step | Content | Evidence |
|---|---|---|
| 0 (no code) | Questions to the aggregator (section 9a); ADR "external flex activation" (marked proposed); a roadmap entry marked proposed; the owner decision on sign conversion | Written answers; ADR merged as proposed |
| 1a (no aggregator needed) | Activation primitive with the accumulator and PI fixes, release rules per product, today's backup reserve as the only floor, a 1 Hz evidence log and exporter, an e2e test against a simulated aggregator and battery, and command-to-readback latency measured on a real box | e2e: step reached, measured − baseline = setpoint ±5 %; expiry returns to the plan; a stale meter gives availability 0; the owner wins; no PI wind-up in any mode |
| 1b | A real aggregator test asset, one battery, no planner-managed EV, availability set by hand | The aggregator's validation test passes in both directions |
| 2 | Policy-driven offers, reservations per product (ceiling only if FCR is sold), cold-path portfolio summing, a pilot of 3–7 sites on one inverter model | Two weeks of commitments held with no unreported shortfall; delivered energy reconciled with payouts |

The UI should be a generic "Grid services" row that names the partner as a
fact and shows:

- link state and freshness;
- the activation: requested, accepted (with the clamp reason), commanded,
  device readback and measured effect;
- the commitment and any shortfall.

A human reviews it in a browser.

### 9a. Questions for an aggregator

1. Setpoint cadence per product, and the frequency-measurement time constant.
   These decide whether FCR is feasible.
2. Does a site learn which product a window carries? What link-loss
   behaviour do you expect per product (drop to baseline for FCR, hold for
   mFRR)?
3. Is there an mFRR-only portfolio for small assets? Is static FCR-D sold?
4. Is availability reported as absolute reachable power, or relative to the
   baseline?
5. Is the planned slot power acceptable as the baseline for a self-consuming
   home?
6. Who runs normal-state and alert-state energy management in remote mode,
   and who holds FCR-D's 0.2× opposite reservation?
7. May a third-party EMS hold per-asset credentials? Is there a test
   environment?
8. Does a Core or driver update on an enrolled box count as a substantial change?
9. Gate-closure times per product compared with day-ahead price publication.
10. How are activation energy, recovery energy and imbalance settled with the
    household's retailer?
11. What penalty does an owner override during a commitment carry?
12. Measurement point and accuracy class accepted for a battery-measured asset.

## 10. Public sources

- Tibber: [Data API](https://data-api.tibber.com/docs/), [GraphQL API](https://developer.tibber.com/docs), [Grid Rewards](https://tibber.com/se/grid-rewards), [solcellsbatteri](https://tibber.com/se/solcellsbatteri), [Bridge](https://tibber.com/se/store/produkt/bridge), [Enode × Tibber](https://enode.com/customers/tibber)
- Flower: [Flower Hub](https://www.flower.se/hub/), [Hub launch](https://www.flower.se/news/flower-launches-flower-hub-creates-new-passive-income-source-for-homeowners/), [DER platform (Apr 2026)](https://via.tt.se/pressmeddelande/4347957/flower-expands-into-new-business-segments-introduces-cloud-based-optimization-of-ders?publisherId=3237122&lang=en), [BRP approval](https://www.mynewsdesk.com/se/flower/pressreleases/flower-oeppnar-nya-intaektsstroemmar-foer-tillgaangsaegare-blir-balansansvarig-part-brp-i-sverige-3332488)
- SvK and Nordic rules: [FCR technical requirements v1.1](https://www.svk.se/495d28/siteassets/aktorsportalen/bidra-med-reserver/om-olika-reserver/fcr/fcr-technical-requirements_v1.1_28_march_2025.pdf), [Fingrid copy](https://www.fingrid.fi/globalassets/dokumentit/fi/sahkomarkkinat/reservit/appendix-2-the-technical-requirements-and-the-prequalification-process-of-frequency-containment-reserves-fcr.pdf), [become a provider](https://www.svk.se/en/stakeholders-portal/electricity-market/provision-of-ancillary-services/become-a-provider-of-ancillary-services/provide-fcr-afrr-or-mfrr), [prequalification](https://www.svk.se/en/stakeholders-portal/electricity-market/provision-of-ancillary-services/prequalification), [type qualification update](https://www.svk.se/en/about-us/news/news/update-of-routines-concerning-type-qualification/), [static FCR-D cap](https://www.svk.se/en/about-us/news/news/volume-limitation-on-static-fcr-d-in-the-nordic-synchronous-area/), [15-min balancing](https://www.svk.se/press-och-nyheter/nyheter/balansansvar/2025/15-minuters-balansering-av-elsystemet-ar-nu-permanent/), [standalone BSP](https://www.svk.se/4a6c69/siteassets/2.utveckling-av-kraftsystemet/systemansvar-o-elmarknad/bspbrp/aktorsdialog-fristaende-bsp-20250918.pdf), [NU25](https://www.riksdagen.se/sv/dokument-och-lagar/dokument/betankande/nya-lagar-om-elsystemet_hd01nu25/html/)
- Prices: [SvK monthly report Oct 2026](https://www.svk.se/4acc57/siteassets/aktorsportalen/bidra-med-reserver/handel-och-prissattning/marknadsanalys-balanstjanster/manadsrapport-balansmarknader-oktober-2026.pdf), [Balancing Market Outlook 2030 (2026)](https://www.svk.se/49db02/siteassets/aktorsportalen/bidra-med-reserver/behov-av-reserver-idag/framtidsrapport-om-balansmarknaderna/balancing-market-outlook-2030-2026-update.pdf), [Optimera FCR-D](https://optimeraenergi.se/batteriskolan/fcr-d)
- Others: [Greenely mFRR](https://energiguiden.se/greenely-kopplar-hembatterier-till-elnatets-stodtjanster-i-sodra-sverige-495/), [Ferroamp API](https://ferroamp.com/en/kundservice/api/), [Ferroamp ancillary services](https://ferroamp.com/en/kundservice/stodtjanster/)
